package main

// In-process multi-node Raft cluster harness for the integration tests.
//
// Why it lives in package main under cmd/node: newAPI, RaftServer and
// stateMachine are all unexported members of this package, and the tests need
// to exercise the *whole* stack the dashboard talks to — the HTTP surface, the
// gRPC transport, the Raft core and the bbolt store together. Testing the raft
// package alone would prove consensus works while leaving exactly the gap this
// audit was about: whether the API the dashboard reads reflects real state.
//
// Each node here is assembled the same way main() assembles one:
//
//	metrics registry -> kv.Store -> stateMachine -> raft.NewRaftWithOptions
//	  -> gRPC server (RaftService) -> httptest server (newAPI(...).routes())
//
// Three things make an in-process cluster possible at all, and all three were
// deliberate changes made earlier in this work:
//
//  1. metrics.NewRaftMetrics uses a *private* prometheus registry, so three
//     nodes in one process do not panic on duplicate metric registration.
//  2. Each node gets its own DataDir. bbolt takes an exclusive file lock, so
//     sharing one directory would wedge nodes 2 and 3 on startup.
//  3. Options.Apply runs the state machine synchronously, so lastApplied means
//     "visible in the store" and WaitForApplied is a real barrier.
//
// Timing: elections are 3000-6000ms with a ~1s heartbeat (raft/election.go), so
// these tests are slow by construction. They are skipped under `go test -short`.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	"distributed-kv-raft/kv"
	"distributed-kv-raft/metrics"
	"distributed-kv-raft/raft"
	"distributed-kv-raft/rpc"
)

const (
	// electionBudget covers a worst-case election: a full 6s timeout, a split
	// vote, then another full timeout, plus RPC round trips. Generous on
	// purpose — a flaky consensus test is worse than a slow one.
	electionBudget = 45 * time.Second
	// applyBudget covers a write reaching a quorum and being applied.
	applyBudget = 25 * time.Second
	// convergeBudget covers a lagging or restarted follower catching up.
	convergeBudget = 40 * time.Second
	// pollInterval is how often the wait helpers re-check a condition.
	pollInterval = 100 * time.Millisecond
)

// ---------------------------------------------------------------------------
// testNode
// ---------------------------------------------------------------------------

// testNode is one cluster member, restartable in place so recovery can be
// tested against the same on-disk state the node had before it died.
type testNode struct {
	id        string
	raftAddr  string
	dataDir   string
	peers     []string
	chaos     bool
	intercept grpc.UnaryServerInterceptor

	mu sync.Mutex
	// t is the *currently running* test. Subtests that share a cluster rebind
	// it via testCluster.bind, because calling Fatalf on a parent's T from a
	// subtest's goroutine is not allowed by the testing package.
	t       *testing.T
	rf      *raft.Raft
	store   *kv.Store
	metrics *metrics.RaftMetrics
	grpcSrv *grpc.Server
	httpSrv *httptest.Server
	up      bool
}

// test returns the test this node should report failures against. Callers that
// already hold n.mu must use n.t directly instead.
func (n *testNode) test() *testing.T {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.t
}

// start brings the node up on its fixed Raft address. Restarting reuses the
// same address and data directory, which is what makes it a *recovery* rather
// than a new member joining.
func (n *testNode) start() {
	n.t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.up {
		return
	}

	lis, err := net.Listen("tcp", n.raftAddr)
	if err != nil {
		n.t.Fatalf("%s: listen on %s: %v", n.id, n.raftAddr, err)
	}

	// The HTTP listener is created before Raft so the node can report its own
	// HTTP address in /api/node exactly as the real binary does.
	hs := httptest.NewUnstartedServer(http.NotFoundHandler())

	m := metrics.NewRaftMetrics(n.id)
	store := kv.NewStore()
	store.SetMetrics(m)
	sm := &stateMachine{store: store}

	rf, err := raft.NewRaftWithOptions(n.id, n.peers, nil, raft.Options{
		DataDir:      n.dataDir,
		ChaosEnabled: n.chaos,
		RaftAddr:     n.raftAddr,
		HTTPAddr:     hs.Listener.Addr().String(),
		Apply:        sm.apply, Restore: store.Restore, Capture: store.Serialize,
	})
	if err != nil {
		_ = lis.Close()
		hs.Close()
		n.t.Fatalf("%s: NewRaftWithOptions: %v", n.id, err)
	}
	rf.SetMetrics(m)

	var options []grpc.ServerOption
	if n.intercept != nil {
		options = append(options, grpc.UnaryInterceptor(n.intercept))
	}
	gs := grpc.NewServer(options...)
	rpc.RegisterRaftServiceServer(gs, &RaftServer{rf: rf})
	go func() { _ = gs.Serve(lis) }()

	hs.Config.Handler = newAPI(rf, store, m).routes()
	hs.Start()

	n.rf, n.store, n.metrics, n.grpcSrv, n.httpSrv, n.up = rf, store, m, gs, hs, true
}

// stop kills the node the way a crash would: the gRPC transport goes away, so
// peers see RPC failures rather than a polite refusal.
func (n *testNode) stop() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.up {
		return
	}
	// Sever SSE streams first. httptest.Server.Close waits for in-flight
	// requests, and /api/events/stream never returns on its own.
	n.httpSrv.CloseClientConnections()
	n.httpSrv.Close()
	n.grpcSrv.Stop()
	n.rf.Shutdown()
	if err := n.rf.Close(); err != nil {
		n.t.Logf("%s: closing raft storage: %v", n.id, err)
	}
	n.up = false
}

func (n *testNode) isUp() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.up
}

// status reads the node's Raft status, or the zero value if it is down.
func (n *testNode) status() raft.RaftStatus {
	n.mu.Lock()
	rf, up := n.rf, n.up
	n.mu.Unlock()
	if !up {
		return raft.RaftStatus{}
	}
	return rf.Status()
}

func (n *testNode) url() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.up {
		return ""
	}
	return n.httpSrv.URL
}

func (n *testNode) raftNode() *raft.Raft {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.rf
}

func (n *testNode) kvStore() *kv.Store {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.store
}

// ---------------------------------------------------------------------------
// HTTP helpers
// ---------------------------------------------------------------------------

// request issues an HTTP call against this node's API and returns the status
// code and raw body. It never fails the test on a non-2xx: the error paths are
// under test too.
func (n *testNode) request(method, path string, payload any) (int, []byte) {
	tt := n.test()
	tt.Helper()
	base := n.url()
	if base == "" {
		tt.Fatalf("%s: HTTP requested while the node is down", n.id)
	}

	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			tt.Fatalf("%s: marshal request body: %v", n.id, err)
		}
		body = bytes.NewReader(raw)
	}

	req, err := http.NewRequest(method, base+path, body)
	if err != nil {
		tt.Fatalf("%s: build request %s %s: %v", n.id, method, path, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		tt.Fatalf("%s: %s %s: %v", n.id, method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		tt.Fatalf("%s: read response from %s: %v", n.id, path, err)
	}
	return resp.StatusCode, raw
}

// requestJSON is request plus a JSON decode of the body.
func (n *testNode) requestJSON(method, path string, payload any) (int, map[string]any) {
	tt := n.test()
	tt.Helper()
	code, raw := n.request(method, path, payload)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		tt.Fatalf("%s: %s %s returned non-JSON (status %d): %s", n.id, method, path, code, truncate(raw, 400))
	}
	return code, out
}

func (n *testNode) getJSON(path string) (int, map[string]any) {
	n.test().Helper()
	return n.requestJSON(http.MethodGet, path, nil)
}

func (n *testNode) postJSON(path string, payload any) (int, map[string]any) {
	n.test().Helper()
	return n.requestJSON(http.MethodPost, path, payload)
}

// scrapeMetrics returns this node's /metrics exposition text.
func (n *testNode) scrapeMetrics() string {
	tt := n.test()
	tt.Helper()
	code, raw := n.request(http.MethodGet, "/metrics", nil)
	if code != http.StatusOK {
		tt.Fatalf("%s: /metrics returned %d", n.id, code)
	}
	return string(raw)
}

// ---------------------------------------------------------------------------
// testCluster
// ---------------------------------------------------------------------------

type testCluster struct {
	// root is the top-level test that owns the cluster's lifetime; t is the
	// test currently running, which may be a subtest. Teardown always reports
	// against root, because by then the subtests are long finished and logging
	// to a completed T panics.
	root  *testing.T
	t     *testing.T
	nodes []*testNode
}

// bind points the cluster and all its nodes at the currently running test.
// Every subtest that shares a cluster must call it first:
//
//	t.Run("something", func(t *testing.T) {
//	    c.bind(t)
//	    ...
//	})
//
// Without this, a failure inside a subtest would call Fatalf on the parent's T
// from the subtest's goroutine, which the testing package does not allow.
// Subtests here are sequential (none call t.Parallel), so the rebinding is
// always ordered with respect to the calls that read it.
func (c *testCluster) bind(t *testing.T) {
	c.t = t
	for _, n := range c.nodes {
		n.mu.Lock()
		n.t = t
		n.mu.Unlock()
	}
}

// newTestCluster builds and starts a cluster of `size` nodes that all know
// about each other from the start.
func newTestCluster(t *testing.T, size int, chaos bool) *testCluster {
	t.Helper()
	return newTestClusterWithTransport(t, size, chaos, nil)
}

func newTestClusterWithTransport(t *testing.T, size int, chaos bool, intercept grpc.UnaryServerInterceptor) *testCluster {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: starts a real multi-node cluster and waits on real election timeouts")
	}

	addrs := reserveAddrs(t, size)
	root := t.TempDir()

	c := &testCluster{root: t, t: t}
	for i := 0; i < size; i++ {
		peers := make([]string, 0, size-1)
		for j, a := range addrs {
			if j != i {
				peers = append(peers, a)
			}
		}
		id := fmt.Sprintf("node%d", i+1)
		c.nodes = append(c.nodes, &testNode{
			t:         t,
			id:        id,
			raftAddr:  addrs[i],
			dataDir:   filepath.Join(root, id),
			peers:     peers,
			chaos:     chaos,
			intercept: intercept,
		})
	}

	for _, n := range c.nodes {
		n.start()
	}
	t.Cleanup(func() {
		c.bind(c.root)
		c.stopAll()
	})
	return c
}

func (c *testCluster) stopAll() {
	for _, n := range c.nodes {
		n.stop()
	}
}

// node returns the member with the given id.
func (c *testCluster) node(id string) *testNode {
	c.t.Helper()
	for _, n := range c.nodes {
		if n.id == id {
			return n
		}
	}
	c.t.Fatalf("no such node %q", id)
	return nil
}

func (c *testCluster) running() []*testNode {
	var out []*testNode
	for _, n := range c.nodes {
		if n.isUp() {
			out = append(out, n)
		}
	}
	return out
}

func (c *testCluster) quorum() int { return len(c.nodes)/2 + 1 }

// reserveAddrs picks `n` free loopback ports.
//
// The listeners are closed before the nodes bind them, which leaves a small
// race window against anything else on the machine grabbing a port in between.
// There is no way to avoid it entirely while also letting a node be restarted
// on the same address later, which the recovery test needs.
func reserveAddrs(t *testing.T, n int) []string {
	t.Helper()
	lns := make([]net.Listener, 0, n)
	addrs := make([]string, 0, n)
	for i := 0; i < n; i++ {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("reserve port: %v", err)
		}
		lns = append(lns, l)
		addrs = append(addrs, l.Addr().String())
	}
	for _, l := range lns {
		_ = l.Close()
	}
	return addrs
}

// ---------------------------------------------------------------------------
// Waiting on cluster conditions
// ---------------------------------------------------------------------------

// waitFor polls until cond returns true, then returns. It fails the test with
// `desc` on timeout, appending whatever diagnostic the last call left behind.
func (c *testCluster) waitFor(timeout time.Duration, desc string, cond func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(pollInterval)
	}
	c.t.Fatalf("timed out after %s waiting for %s\n%s", timeout, desc, c.describe())
}

// leader returns the unique leader if the running nodes currently agree on
// one, or nil. "Agree" means a quorum of the *full* cluster names the same
// node — a lone leader in a minority partition does not count, which is the
// whole point of the partition test.
func (c *testCluster) leader() *testNode {
	var claimants []*testNode
	highestTerm := int32(-1)
	for _, n := range c.running() {
		st := n.status()
		if st.IsLeader {
			claimants = append(claimants, n)
			if st.Term > highestTerm {
				highestTerm = st.Term
			}
		}
	}
	// A deposed leader can briefly still think it is one. Only the highest term
	// can possibly be the real leader.
	var candidate *testNode
	for _, n := range claimants {
		if n.status().Term == highestTerm {
			if candidate != nil {
				return nil // two leaders in the same term: not settled
			}
			candidate = n
		}
	}
	if candidate == nil {
		return nil
	}

	agree := 0
	for _, n := range c.running() {
		st := n.status()
		if st.NodeID == candidate.id || (st.LeaderID == candidate.id && st.Term == highestTerm) {
			agree++
		}
	}
	if agree < c.quorum() {
		return nil
	}
	return candidate
}

// waitForLeader blocks until a quorum-backed leader exists and returns it.
func (c *testCluster) waitForLeader(timeout time.Duration) *testNode {
	c.t.Helper()
	var found *testNode
	c.waitFor(timeout, "a quorum-backed leader", func() bool {
		found = c.leader()
		return found != nil
	})
	return found
}

// waitForNoLeader blocks until no running node is a quorum-backed leader.
func (c *testCluster) waitForNoLeader(timeout time.Duration) {
	c.t.Helper()
	c.waitFor(timeout, "the cluster to lose its leader", func() bool {
		return c.leader() == nil
	})
}

// waitForLeaderOtherThan blocks until a quorum-backed leader exists whose id
// differs from `old`.
func (c *testCluster) waitForLeaderOtherThan(old string, timeout time.Duration) *testNode {
	c.t.Helper()
	var found *testNode
	c.waitFor(timeout, "a new leader distinct from "+old, func() bool {
		l := c.leader()
		if l == nil || l.id == old {
			return false
		}
		found = l
		return true
	})
	return found
}

// waitForKey blocks until every listed node has applied key=value into its
// state machine. This reads the store directly rather than over HTTP so it
// asserts replication, not API behaviour.
func (c *testCluster) waitForKey(nodes []*testNode, key, value string, timeout time.Duration) {
	c.t.Helper()
	ids := make([]string, len(nodes))
	for i, n := range nodes {
		ids[i] = n.id
	}
	c.waitFor(timeout, fmt.Sprintf("%s=%q on %s", key, value, strings.Join(ids, ",")), func() bool {
		for _, n := range nodes {
			if !n.isUp() {
				return false
			}
			got, ok := n.kvStore().Get(key)
			if !ok || got != value {
				return false
			}
		}
		return true
	})
}

// write proposes a SET through the Raft leader and waits for it to be applied
// on the leader. Returns the log index it committed at.
func (c *testCluster) write(leader *testNode, key, value string) int32 {
	c.t.Helper()
	idx, term, ok := leader.raftNode().StartCommand(fmt.Sprintf("SET %s %s", key, value))
	if !ok {
		c.t.Fatalf("%s refused SET %s: not the leader\n%s", leader.id, key, c.describe())
	}
	if err := leader.raftNode().WaitForApplied(idx, term, applyBudget); err != nil {
		c.t.Fatalf("%s: SET %s never applied at index %d term %d: %v\n%s",
			leader.id, key, idx, term, err, c.describe())
	}
	return idx
}

// describe renders the whole cluster's view, used in every failure message so
// a red test says what the cluster actually thought was going on.
func (c *testCluster) describe() string {
	var b strings.Builder
	b.WriteString("cluster state:\n")
	for _, n := range c.nodes {
		if !n.isUp() {
			fmt.Fprintf(&b, "  %-6s DOWN\n", n.id)
			continue
		}
		st := n.status()
		fmt.Fprintf(&b,
			"  %-6s state=%-9s term=%-3d leader=%-6s commit=%-3d applied=%-3d lastLog=%-3d keys=%d chaos=%+v\n",
			n.id, st.State, st.Term, orDash(st.LeaderID), st.CommitIndex, st.LastApplied,
			st.LastLogIndex, n.kvStore().Count(), st.Chaos)
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "..."
}

// ---------------------------------------------------------------------------
// Prometheus helpers
// ---------------------------------------------------------------------------

// metricValue extracts a single sample from an exposition text body. All
// `labelParts` must appear in the sample's label set, which keeps the matching
// readable without pulling in a full parser.
//
// Returns (value, true) when exactly one line matches.
func metricValue(body, name string, labelParts ...string) (float64, bool) {
	var (
		value float64
		found bool
	)
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, name) {
			continue
		}
		rest := line[len(name):]
		// Guard against name being a prefix of a longer metric, e.g. asking for
		// kv_operations_total and matching kv_operations_failed_total.
		if rest != "" && rest[0] != '{' && rest[0] != ' ' {
			continue
		}
		ok := true
		for _, part := range labelParts {
			if !strings.Contains(line, part) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		fields := strings.Fields(line)
		v, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		if err != nil {
			continue
		}
		if found {
			return 0, false // ambiguous: caller must narrow the labels
		}
		value, found = v, true
	}
	return value, found
}

// metricSum adds up every sample of `name` whose labels contain all
// `labelParts`. Useful for counters split across label values.
func metricSum(body, name string, labelParts ...string) float64 {
	var total float64
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.HasPrefix(line, name) {
			continue
		}
		rest := line[len(name):]
		if rest != "" && rest[0] != '{' && rest[0] != ' ' {
			continue
		}
		ok := true
		for _, part := range labelParts {
			if !strings.Contains(line, part) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		fields := strings.Fields(line)
		if v, err := strconv.ParseFloat(fields[len(fields)-1], 64); err == nil {
			total += v
		}
	}
	return total
}

// ---------------------------------------------------------------------------
// Assorted assertion helpers
// ---------------------------------------------------------------------------

func jsonString(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("response has no %q field: %v", key, m)
	}
	s, ok := v.(string)
	if !ok {
		t.Fatalf("field %q is %T, want string: %v", key, v, m)
	}
	return s
}

func jsonNumber(t *testing.T, m map[string]any, key string) float64 {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("response has no %q field: %v", key, m)
	}
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("field %q is %T, want number: %v", key, v, m)
	}
	return f
}

func jsonBool(t *testing.T, m map[string]any, key string) bool {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("response has no %q field: %v", key, m)
	}
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("field %q is %T, want bool: %v", key, v, m)
	}
	return b
}

func jsonObject(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("response has no %q field: %v", key, m)
	}
	o, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("field %q is %T, want object: %v", key, v, m)
	}
	return o
}

func jsonArray(t *testing.T, m map[string]any, key string) []any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("response has no %q field: %v", key, m)
	}
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("field %q is %T, want array: %v", key, v, m)
	}
	return a
}

// readSSE opens the event stream and returns the raw bytes received within
// `window`, then closes the connection. Used to prove the dashboard's live
// channel actually emits.
//
// It returns an error rather than calling t.Fatal because callers run it on a
// background goroutine while they trigger cluster activity, and the testing
// package forbids Fatal outside the goroutine running the test.
func readSSE(n *testNode, window time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), window)
	defer cancel()

	base := n.url()
	if base == "" {
		return "", fmt.Errorf("%s is down", n.id)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/events/stream", nil)
	if err != nil {
		return "", fmt.Errorf("build SSE request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("open SSE stream on %s: %w", n.id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("SSE stream on %s returned %d", n.id, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		return "", fmt.Errorf("SSE stream Content-Type is %q, want text/event-stream", ct)
	}

	// The read ends when the context deadline fires; that is the intended exit,
	// so the resulting error is not a failure.
	buf := make([]byte, 0, 8192)
	tmp := make([]byte, 1024)
	for {
		nRead, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:nRead]...)
		if err != nil {
			break
		}
		if len(buf) > 256*1024 {
			break
		}
	}
	return string(buf), nil
}
