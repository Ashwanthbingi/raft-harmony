package main

// End-to-end integration tests for the Raft cluster and the HTTP API the
// dashboard consumes.
//
// These tests exist because reading code cannot answer the question this work
// started from: does what the dashboard displays correspond to what the cluster
// is actually doing? Each test therefore asserts against real runtime state —
// the Raft core, the replicated state machine and the Prometheus registry — and
// compares it with what the API returns.
//
// Run them with:
//
//	go test ./cmd/node -v -timeout 20m
//
// They are skipped by `go test -short`, which is what the unit-test pass uses.

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// The happy path: one cluster, many assertions.
//
// Forming a cluster costs a real election (3-6s), so the tests that do not need
// to destroy it share one. Chaos is deliberately left DISABLED here, which also
// lets the last subtest prove the endpoints are inert unless opted in.
// ---------------------------------------------------------------------------

func TestClusterFormsAndServesRealData(t *testing.T) {
	c := newTestCluster(t, 3, false)
	leader := c.waitForLeader(electionBudget)

	t.Run("ElectsExactlyOneLeader", func(t *testing.T) {
		c.bind(t)
		st := leader.status()
		if !st.IsLeader || st.State != "Leader" {
			t.Fatalf("%s: state=%q isLeader=%v, want Leader/true", leader.id, st.State, st.IsLeader)
		}
		if st.Term < 1 {
			t.Errorf("%s: term is %d, want >= 1", leader.id, st.Term)
		}
		if st.ElectionsWon < 1 {
			t.Errorf("%s: electionsWon is %d, want >= 1", leader.id, st.ElectionsWon)
		}

		// A majority can elect before the last voter receives its first heartbeat.
		c.waitFor(5*time.Second, "all three voters to learn the elected leader", func() bool {
			for _, member := range c.nodes {
				status := member.status()
				if status.IsLeader && member.id != leader.id && status.Term == st.Term {
					t.Fatalf("two leaders in term %d: %s and %s", st.Term, leader.id, member.id)
				}
				if status.LeaderID != leader.id || status.Term != st.Term {
					return false
				}
			}
			return true
		})

		// Every other node must now be a follower that names this leader.
		for _, n := range c.nodes {
			if n.id == leader.id {
				continue
			}
			fs := n.status()
			if fs.State != "Follower" || fs.IsLeader {
				t.Errorf("%s is not a follower at term %d while %s leads term %d",
					n.id, fs.Term, leader.id, st.Term)
			}
			if fs.LeaderID != leader.id {
				t.Errorf("%s reports leader %q, want %q", n.id, orDash(fs.LeaderID), leader.id)
			}
			if fs.Term != st.Term {
				t.Errorf("%s is at term %d, leader is at term %d", n.id, fs.Term, st.Term)
			}
		}

		// The cluster view the dashboard renders must match.
		if st.ClusterSize != 3 {
			t.Errorf("clusterSize is %d, want 3", st.ClusterSize)
		}
		if st.QuorumSize != 2 {
			t.Errorf("quorumSize is %d, want 2", st.QuorumSize)
		}
		if len(st.Peers) != 2 {
			t.Errorf("leader reports %d peers, want 2", len(st.Peers))
		}
	})

	t.Run("ReplicatesToEveryNode", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)
		idx := c.write(leader, "replicated-key", "replicated-value")
		c.waitForKey(c.nodes, "replicated-key", "replicated-value", convergeBudget)

		// Committing is not the same as applying, and the dashboard shows both.
		// Every node's commitIndex must reach the entry's index.
		c.waitFor(convergeBudget, fmt.Sprintf("commitIndex >= %d everywhere", idx), func() bool {
			for _, n := range c.nodes {
				if n.status().CommitIndex < idx {
					return false
				}
			}
			return true
		})

		for _, n := range c.nodes {
			st := n.status()
			if st.LastApplied < idx {
				t.Errorf("%s: lastApplied=%d, want >= %d\n%s", n.id, st.LastApplied, idx, c.describe())
			}
			if st.LastLogIndex < idx {
				t.Errorf("%s: lastLogIndex=%d, want >= %d", n.id, st.LastLogIndex, idx)
			}
		}
	})

	t.Run("KVOperationsOverHTTP", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)

		code, body := leader.postJSON("/set", map[string]string{"key": "http-key", "value": "http-value"})
		if code != http.StatusOK {
			t.Fatalf("POST /set returned %d: %v", code, body)
		}
		if !jsonBool(t, body, "ok") {
			t.Fatalf("POST /set returned ok=false: %v", body)
		}
		if got := jsonString(t, body, "key"); got != "http-key" {
			t.Errorf("POST /set echoed key %q, want http-key", got)
		}
		if idx := jsonNumber(t, body, "index"); idx < 1 {
			t.Errorf("POST /set returned index %v, want a real log index", idx)
		}

		// The write must be visible on the leader...
		code, body = leader.getJSON("/get?key=http-key")
		if code != http.StatusOK {
			t.Fatalf("GET /get returned %d: %v", code, body)
		}
		if !jsonBool(t, body, "found") || jsonString(t, body, "value") != "http-value" {
			t.Fatalf("GET /get on the leader did not return the value just written: %v", body)
		}
		// ...and, once replicated, on the followers.
		c.waitForKey(c.nodes, "http-key", "http-value", convergeBudget)

		// DELETE goes through Raft too.
		code, body = leader.postJSON("/delete", map[string]string{"key": "http-key"})
		if code != http.StatusOK {
			t.Fatalf("POST /delete returned %d: %v", code, body)
		}
		c.waitFor(convergeBudget, "http-key deleted everywhere", func() bool {
			for _, n := range c.nodes {
				if _, ok := n.kvStore().Get("http-key"); ok {
					return false
				}
			}
			return true
		})
	})

	t.Run("DataStaysConsistentUnderLoad", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)

		const writes = 25
		for i := 0; i < writes; i++ {
			c.write(leader, fmt.Sprintf("load-%02d", i), fmt.Sprintf("v%02d", i))
		}
		// Delete a few so the state machine is not append-only.
		for i := 0; i < writes; i += 5 {
			idx, term, ok := leader.raftNode().StartCommand(fmt.Sprintf("DELETE load-%02d", i))
			if !ok {
				t.Fatalf("%s refused DELETE: not the leader", leader.id)
			}
			if err := leader.raftNode().WaitForApplied(idx, term, applyBudget); err != nil {
				t.Fatalf("DELETE never applied: %v\n%s", err, c.describe())
			}
		}

		want := snapshotOf(leader)
		c.waitFor(convergeBudget, "every node to converge on the leader's state machine", func() bool {
			for _, n := range c.nodes {
				if !equalState(snapshotOf(n), want) {
					return false
				}
			}
			return true
		})

		// Nail down the expected content rather than only "they all agree".
		for i := 0; i < writes; i++ {
			key := fmt.Sprintf("load-%02d", i)
			got, ok := leader.kvStore().Get(key)
			if i%5 == 0 {
				if ok {
					t.Errorf("%s should have been deleted but holds %q", key, got)
				}
				continue
			}
			if !ok || got != fmt.Sprintf("v%02d", i) {
				t.Errorf("%s = %q (present=%v), want v%02d", key, got, ok, i)
			}
		}
	})

	t.Run("DashboardAPIsMatchRaftState", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)

		// /api/node is the dashboard's primary poll. Its raft block must be the
		// node's real status, not a summary assembled elsewhere.
		code, body := leader.getJSON("/api/node")
		if code != http.StatusOK {
			t.Fatalf("/api/node returned %d: %v", code, body)
		}
		st := leader.status()
		if got := jsonString(t, body, "nodeId"); got != leader.id {
			t.Errorf("/api/node nodeId=%q, want %q", got, leader.id)
		}
		raftBlock := jsonObject(t, body, "raft")
		if got := jsonString(t, raftBlock, "nodeId"); got != leader.id {
			t.Errorf("/api/node raft.nodeId=%q, want %q", got, leader.id)
		}
		if !jsonBool(t, raftBlock, "isLeader") {
			t.Errorf("/api/node raft.isLeader=false on the actual leader: %v", raftBlock)
		}
		if got := int32(jsonNumber(t, raftBlock, "term")); got != st.Term {
			t.Errorf("/api/node raft.term=%d, live status says %d", got, st.Term)
		}
		if got := int32(jsonNumber(t, raftBlock, "commitIndex")); got < st.CommitIndex {
			t.Errorf("/api/node raft.commitIndex=%d, live status says %d", got, st.CommitIndex)
		}
		if n := len(jsonArray(t, raftBlock, "peers")); n != 2 {
			t.Errorf("/api/node raft.peers has %d entries, want 2", n)
		}
		health := jsonObject(t, body, "health")
		if got := jsonString(t, health, "status"); got != "healthy" {
			t.Errorf("/api/node health.status=%q on a healthy leader", got)
		}
		// The KV block must report the real store, not a constant.
		kvBlock := jsonObject(t, body, "kv")
		if len(kvBlock) == 0 {
			t.Errorf("/api/node kv block is empty")
		}
		if _, ok := body["storage"]; !ok {
			t.Errorf("/api/node has no storage block")
		}
		if _, ok := body["runtime"]; !ok {
			t.Errorf("/api/node has no runtime block")
		}

		// /health must agree with /api/node.
		code, body = leader.getJSON("/health")
		if code != http.StatusOK {
			t.Fatalf("/health returned %d on a healthy leader: %v", code, body)
		}
		if !jsonBool(t, body, "ok") || !jsonBool(t, body, "isLeader") {
			t.Errorf("/health disagrees with the leader's own state: %v", body)
		}
		if got := jsonString(t, body, "status"); got != "healthy" {
			t.Errorf("/health status=%q, want healthy", got)
		}

		// /api/raft/log must expose real entries at real indexes.
		code, body = leader.getJSON("/api/raft/log?limit=50")
		if code != http.StatusOK {
			t.Fatalf("/api/raft/log returned %d: %v", code, body)
		}
		entries := jsonArray(t, body, "entries")
		if len(entries) == 0 {
			t.Fatalf("/api/raft/log returned no entries after %d writes", 25)
		}
		if got := int32(jsonNumber(t, body, "lastIndex")); got != st.LastLogIndex {
			t.Errorf("/api/raft/log lastIndex=%d, live status says %d", got, st.LastLogIndex)
		}
		last, ok := entries[len(entries)-1].(map[string]any)
		if !ok {
			t.Fatalf("/api/raft/log entry is not an object: %v", entries[len(entries)-1])
		}
		if _, has := last["index"]; !has {
			t.Errorf("/api/raft/log entry has no index: %v", last)
		}
		if _, has := last["term"]; !has {
			t.Errorf("/api/raft/log entry has no term: %v", last)
		}

		// /api/kv/entries must page over the real store. `entries` is a JSON
		// object (Store.Entries returns a map), not an array.
		code, body = leader.getJSON("/api/kv/entries?limit=5&offset=0")
		if code != http.StatusOK {
			t.Fatalf("/api/kv/entries returned %d: %v", code, body)
		}
		if got := int(jsonNumber(t, body, "total")); got != leader.kvStore().Count() {
			t.Errorf("/api/kv/entries total=%d, store holds %d", got, leader.kvStore().Count())
		}
		if got := len(jsonObject(t, body, "entries")); got > 5 {
			t.Errorf("/api/kv/entries ignored limit=5 and returned %d entries", got)
		}
		if !jsonBool(t, body, "servedByLeader") {
			t.Errorf("/api/kv/entries servedByLeader=false on the leader")
		}

		// /api/events must contain the real election that just happened.
		code, body = leader.getJSON("/api/events?limit=500")
		if code != http.StatusOK {
			t.Fatalf("/api/events returned %d: %v", code, body)
		}
		events := jsonArray(t, body, "events")
		if len(events) == 0 {
			t.Fatalf("/api/events is empty; the node emitted nothing for its own election")
		}
		if jsonNumber(t, body, "lastSeq") < 1 {
			t.Errorf("/api/events lastSeq is 0 with %d events present", len(events))
		}
		seen := map[string]bool{}
		for _, raw := range events {
			ev, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if typ, ok := ev["type"].(string); ok {
				seen[typ] = true
			}
		}
		if !seen["election_won"] && !seen["state_change"] {
			t.Errorf("/api/events has no election_won or state_change event; types seen: %v", keysOf(seen))
		}
	})

	t.Run("EventStreamDeliversLiveUpdates", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)

		type sseResult struct {
			payload string
			err     error
		}
		done := make(chan sseResult, 1)
		go func() {
			p, err := readSSE(leader, 8*time.Second)
			done <- sseResult{p, err}
		}()

		// Give the stream a moment to attach, then cause something to happen.
		time.Sleep(1 * time.Second)
		c.write(leader, "sse-key", "sse-value")

		res := <-done
		if res.err != nil {
			t.Fatalf("SSE stream failed: %v", res.err)
		}
		if res.payload == "" {
			t.Fatalf("SSE stream produced nothing in 8s")
		}
		// The stream must carry SSE frames, not a JSON blob.
		if !strings.Contains(res.payload, "data:") {
			t.Fatalf("SSE payload has no data: frames:\n%s", truncate([]byte(res.payload), 600))
		}
	})

	t.Run("MetricsCountersActuallyIncrease", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)
		follower := c.otherThan(leader)

		beforeLeader := leader.scrapeMetrics()
		beforeFollower := follower.scrapeMetrics()

		setsBefore := metricSum(beforeLeader, "kv_operations_total", `operation="SET"`)
		setsBeforeFollower := metricSum(beforeFollower, "kv_operations_total", `operation="SET"`)
		appendsBefore := metricSum(beforeLeader, "raft_append_entries_total")

		const writes = 5
		for i := 0; i < writes; i++ {
			code, body := leader.postJSON("/set",
				map[string]string{"key": fmt.Sprintf("metric-%d", i), "value": "m"})
			if code != http.StatusOK {
				t.Fatalf("POST /set returned %d: %v", code, body)
			}
		}
		c.waitForKey(c.nodes, fmt.Sprintf("metric-%d", writes-1), "m", convergeBudget)

		afterLeader := leader.scrapeMetrics()
		afterFollower := follower.scrapeMetrics()

		// SET is counted where the entry is APPLIED, so it must rise on every
		// node, not just the one that accepted the request.
		if got := metricSum(afterLeader, "kv_operations_total", `operation="SET"`); got < setsBefore+writes {
			t.Errorf("leader kv_operations_total{SET} went %v -> %v after %d writes, want +%d",
				setsBefore, got, writes, writes)
		}
		if got := metricSum(afterFollower, "kv_operations_total", `operation="SET"`); got < setsBeforeFollower+writes {
			t.Errorf("follower kv_operations_total{SET} went %v -> %v after %d replicated writes, want +%d",
				setsBeforeFollower, got, writes, writes)
		}
		// Replication RPCs must be flowing.
		if got := metricSum(afterLeader, "raft_append_entries_total"); got <= appendsBefore {
			t.Errorf("raft_append_entries_total did not move (%v -> %v) while the leader replicated %d entries",
				appendsBefore, got, writes)
		}

		// Gauges must track live state, not sit at their zero value.
		term, ok := metricValue(afterLeader, "raft_current_term")
		if !ok {
			t.Fatalf("raft_current_term is not exposed at all")
		}
		if int32(term) != leader.status().Term {
			// publishMetrics refreshes every 2s, so allow one cycle.
			time.Sleep(3 * time.Second)
			term, _ = metricValue(leader.scrapeMetrics(), "raft_current_term")
			if int32(term) != leader.status().Term {
				t.Errorf("raft_current_term=%v but the node is at term %d", term, leader.status().Term)
			}
		}
		keys, ok := metricValue(leader.scrapeMetrics(), "kv_store_keys")
		if !ok {
			t.Fatalf("kv_store_keys is not exposed at all")
		}
		if int(keys) != leader.kvStore().Count() {
			time.Sleep(3 * time.Second)
			keys, _ = metricValue(leader.scrapeMetrics(), "kv_store_keys")
			if int(keys) != leader.kvStore().Count() {
				t.Errorf("kv_store_keys=%v but the store holds %d", keys, leader.kvStore().Count())
			}
		}
	})

	t.Run("RejectsWritesOnFollowersWithNotLeader", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)
		follower := c.otherThan(leader)

		before := metricSum(follower.scrapeMetrics(), "kv_operations_failed_total", `reason="NOT_LEADER"`)

		code, body := follower.postJSON("/set", map[string]string{"key": "on-follower", "value": "x"})
		if code != http.StatusConflict {
			t.Fatalf("POST /set on follower %s returned %d, want 409: %v", follower.id, code, body)
		}
		if jsonBool(t, body, "ok") {
			t.Errorf("rejected write still reported ok=true: %v", body)
		}
		if got := jsonString(t, body, "code"); got != "NOT_LEADER" {
			t.Errorf("error code is %q, want NOT_LEADER: %v", got, body)
		}
		// The dashboard needs somewhere to redirect the write to.
		if got := jsonString(t, body, "leaderId"); got != leader.id {
			t.Errorf("rejection names leader %q, actual leader is %q", got, leader.id)
		}
		// And the refusal must be visible to Prometheus — this counter existed
		// in the alert rules long before anything incremented it.
		after := metricSum(follower.scrapeMetrics(), "kv_operations_failed_total", `reason="NOT_LEADER"`)
		if after <= before {
			t.Errorf("kv_operations_failed_total{NOT_LEADER} did not move (%v -> %v) after a rejected write",
				before, after)
		}

		// The rejected key must not exist anywhere.
		time.Sleep(2 * time.Second)
		for _, n := range c.nodes {
			if _, ok := n.kvStore().Get("on-follower"); ok {
				t.Errorf("%s stored a key from a write that was refused", n.id)
			}
		}
	})

	t.Run("RejectsInvalidRequests", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)

		cases := []struct {
			name    string
			payload map[string]string
			want    string
		}{
			{"empty key", map[string]string{"key": "", "value": "v"}, "INVALID_KEY"},
			{"key with a space", map[string]string{"key": "a b", "value": "v"}, "INVALID_KEY"},
			{"empty value", map[string]string{"key": "k", "value": ""}, "INVALID_VALUE"},
		}
		for _, tc := range cases {
			code, body := leader.postJSON("/set", tc.payload)
			if code != http.StatusBadRequest {
				t.Errorf("%s: POST /set returned %d, want 400: %v", tc.name, code, body)
				continue
			}
			if got := jsonString(t, body, "code"); got != tc.want {
				t.Errorf("%s: error code %q, want %q", tc.name, got, tc.want)
			}
		}

		// A wrong method must be refused, not silently treated as a read.
		code, body := leader.request(http.MethodDelete, "/set", nil)
		if code != http.StatusMethodNotAllowed {
			t.Errorf("DELETE /set returned %d, want 405: %s", code, truncate(body, 200))
		}
	})

	t.Run("ChaosEndpointsAreInertWithoutTheFlag", func(t *testing.T) {
		c.bind(t)
		// This cluster was built with chaos disabled, which is the binary's
		// default. The endpoints must exist (so the dashboard gets a real
		// answer) and must refuse to do anything.
		leader = c.waitForLeader(electionBudget)
		termBefore := leader.status().Term

		for _, path := range []string{"/chaos/pause", "/chaos/resume", "/chaos/step-down"} {
			code, body := leader.postJSON(path, nil)
			if code != http.StatusForbidden {
				t.Errorf("POST %s returned %d on a node without -enable-chaos, want 403: %v", path, code, body)
				continue
			}
			if got := jsonString(t, body, "code"); got != "CHAOS_DISABLED" {
				t.Errorf("POST %s error code is %q, want CHAOS_DISABLED", path, got)
			}
		}

		code, body := leader.getJSON("/chaos/status")
		if code != http.StatusOK {
			t.Fatalf("/chaos/status returned %d: %v", code, body)
		}
		chaos := jsonObject(t, body, "chaos")
		if jsonBool(t, chaos, "enabled") {
			t.Errorf("/chaos/status reports enabled=true on a node started without the flag")
		}

		// Most importantly: nothing actually happened to the cluster.
		if got := leader.status().Term; got != termBefore {
			t.Errorf("term moved %d -> %d after disabled chaos calls", termBefore, got)
		}
		if l := c.leader(); l == nil || l.id != leader.id {
			t.Errorf("leadership changed after disabled chaos calls\n%s", c.describe())
		}
	})
}

// ---------------------------------------------------------------------------
// Failure and recovery
// ---------------------------------------------------------------------------

// TestFollowerFailureKeepsQuorum stops one of three nodes. A majority remains,
// so writes must keep succeeding — and the dashboard's view of the dead node
// must stop claiming it is fine.
func TestFollowerFailureKeepsQuorum(t *testing.T) {
	c := newTestCluster(t, 3, false)
	leader := c.waitForLeader(electionBudget)

	c.write(leader, "before-failure", "1")
	c.waitForKey(c.nodes, "before-failure", "1", convergeBudget)

	victim := c.otherThan(leader)
	victim.stop()

	// A quorum of 2 survives, so the cluster must still accept writes.
	c.write(leader, "during-failure", "2")
	survivors := []*testNode{leader}
	for _, n := range c.nodes {
		if n.id != leader.id && n.id != victim.id {
			survivors = append(survivors, n)
		}
	}
	c.waitForKey(survivors, "during-failure", "2", convergeBudget)

	// The leader must not keep reporting the dead peer as reachable. This is
	// exactly the "never silently show Healthy when it is not" requirement.
	c.waitFor(convergeBudget, "the leader to mark "+victim.id+" unreachable", func() bool {
		for _, p := range leader.status().Peers {
			if p.Address == victim.raftAddr {
				return !p.Reachable
			}
		}
		return false
	})

	// Leadership must not churn: a single follower loss is not a quorum loss.
	if got := c.leader(); got == nil || got.id != leader.id {
		t.Errorf("leadership changed after losing one follower\n%s", c.describe())
	}

	t.Run("RecoveredNodeCatchesUp", func(t *testing.T) {
		c.bind(t)
		victim.start()

		// It must converge on everything it missed, from its own log plus what
		// the leader replays.
		c.waitForKey(c.nodes, "during-failure", "2", convergeBudget)
		c.waitForKey(c.nodes, "before-failure", "1", convergeBudget)

		leader = c.waitForLeader(electionBudget)
		want := snapshotOf(leader)
		c.waitFor(convergeBudget, victim.id+" to match the leader's state machine", func() bool {
			return equalState(snapshotOf(victim), want)
		})

		// And it must rejoin as a follower of the current leader, not restart a
		// term war.
		c.waitFor(convergeBudget, victim.id+" to follow "+leader.id, func() bool {
			st := victim.status()
			return !st.IsLeader && st.LeaderID == leader.id
		})

		// Its own health endpoint must say it is healthy again.
		code, body := victim.getJSON("/health")
		if code != http.StatusOK {
			t.Errorf("/health on the recovered node returned %d: %v", code, body)
		}
		if got := jsonString(t, body, "status"); got != "healthy" {
			t.Errorf("/health on the recovered node says %q, want healthy", got)
		}
	})
}

// TestLeaderFailureElectsNewLeader kills the leader outright. A new one must be
// elected at a higher term, previously committed data must survive, and writes
// must resume.
func TestLeaderFailureElectsNewLeader(t *testing.T) {
	c := newTestCluster(t, 3, false)
	old := c.waitForLeader(electionBudget)
	oldTerm := old.status().Term

	c.write(old, "committed-before-crash", "durable")
	c.waitForKey(c.nodes, "committed-before-crash", "durable", convergeBudget)

	old.stop()

	fresh := c.waitForLeaderOtherThan(old.id, electionBudget)
	if got := fresh.status().Term; got <= oldTerm {
		t.Errorf("new leader %s is at term %d, want > the old leader's term %d", fresh.id, got, oldTerm)
	}

	// Committed data must have survived the failover.
	if got, ok := fresh.kvStore().Get("committed-before-crash"); !ok || got != "durable" {
		t.Fatalf("%s lost a committed entry after failover: got %q (present=%v)\n%s",
			fresh.id, got, ok, c.describe())
	}

	// And the cluster must accept new writes on the new leader.
	c.write(fresh, "after-failover", "3")
	c.waitForKey(c.running(), "after-failover", "3", convergeBudget)

	t.Run("OldLeaderRejoinsAsFollower", func(t *testing.T) {
		c.bind(t)
		old.start()

		c.waitFor(convergeBudget, old.id+" to accept "+fresh.id+" as leader", func() bool {
			st := old.status()
			return !st.IsLeader && st.LeaderID == fresh.id && st.Term >= fresh.status().Term
		})

		// It must pick up the writes it missed while it was dead.
		c.waitForKey(c.nodes, "after-failover", "3", convergeBudget)

		want := snapshotOf(fresh)
		c.waitFor(convergeBudget, "the restarted node to match the leader", func() bool {
			return equalState(snapshotOf(old), want)
		})

		// Exactly one leader, cluster-wide.
		leaders := 0
		for _, n := range c.nodes {
			if n.status().IsLeader {
				leaders++
			}
		}
		if leaders != 1 {
			t.Errorf("%d nodes claim leadership after recovery\n%s", leaders, c.describe())
		}
	})
}

// ---------------------------------------------------------------------------
// Chaos-driven failures: these need -enable-chaos.
// ---------------------------------------------------------------------------

// TestMinorityPartitionCannotCommit is the safety test. A leader cut off from
// both peers keeps believing it leads, but it has no quorum, so nothing it
// accepts may reach the state machine. The majority side must elect a new
// leader and keep working.
func TestMinorityPartitionCannotCommit(t *testing.T) {
	c := newTestCluster(t, 3, true)
	isolated := c.waitForLeader(electionBudget)

	c.write(isolated, "pre-partition", "ok")
	c.waitForKey(c.nodes, "pre-partition", "ok", convergeBudget)

	majority := make([]*testNode, 0, 2)
	tokens := make([]string, 0, 4)
	for _, n := range c.nodes {
		if n.id == isolated.id {
			continue
		}
		majority = append(majority, n)
		// Outbound RPCs are matched by peer Raft address, inbound ones by the
		// sender's node id (raft/chaos.go). Block both so the isolation is real
		// in each direction.
		tokens = append(tokens, n.raftAddr, n.id)
	}

	code, body := isolated.postJSON("/chaos/partition", map[string]any{"peers": tokens})
	if code != http.StatusOK {
		t.Fatalf("POST /chaos/partition returned %d: %v", code, body)
	}

	// The majority side must elect someone else.
	var fresh *testNode
	c.waitFor(electionBudget, "the majority side to elect a new leader", func() bool {
		for _, n := range majority {
			st := n.status()
			if !st.IsLeader {
				continue
			}
			// The other majority member must agree — two nodes is a quorum.
			for _, peer := range majority {
				if peer.id != n.id && peer.status().LeaderID == n.id {
					fresh = n
					return true
				}
			}
		}
		return false
	})

	if fresh.status().Term <= isolated.status().Term {
		t.Errorf("new leader %s is at term %d, isolated old leader is at %d; the new term must be higher",
			fresh.id, fresh.status().Term, isolated.status().Term)
	}

	// THE SAFETY ASSERTION: a write accepted by the isolated minority leader
	// must never be applied, because it can never reach a quorum.
	idx, term, accepted := isolated.raftNode().StartCommand("SET minority-write should-never-commit")
	if accepted {
		if err := isolated.raftNode().WaitForApplied(idx, term, 8*time.Second); err == nil {
			t.Fatalf("SAFETY VIOLATION: the isolated minority leader applied index %d without a quorum\n%s",
				idx, c.describe())
		}
	}
	for _, n := range c.nodes {
		if _, ok := n.kvStore().Get("minority-write"); ok {
			t.Fatalf("SAFETY VIOLATION: %s holds a key that never reached a quorum\n%s", n.id, c.describe())
		}
	}

	// Meanwhile the majority side must be fully functional.
	c.write(fresh, "majority-write", "committed")
	c.waitForKey(majority, "majority-write", "committed", convergeBudget)

	// The isolated node must not be advertising itself as healthy. It takes a
	// few heartbeat intervals for its peer table to mark both peers
	// unreachable, which is what flips its quorum verdict to "no".
	c.waitFor(convergeBudget, "the isolated leader to stop reporting itself healthy", func() bool {
		_, body := isolated.getJSON("/health")
		status, _ := body["status"].(string)
		return status != "healthy"
	})
	code, body = isolated.getJSON("/health")
	if status := jsonString(t, body, "status"); status == "healthy" {
		t.Errorf("the isolated node reports health %q; a node with no quorum is not healthy: %v", status, body)
	}
	if got := jsonString(t, body, "reason"); got == "" {
		t.Errorf("/health reported a non-healthy status with no reason: %v", body)
	}

	t.Run("HealingConvergesTheCluster", func(t *testing.T) {
		c.bind(t)
		code, body := isolated.postJSON("/chaos/heal", map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("POST /chaos/heal returned %d: %v", code, body)
		}

		// The stale leader must step down once it sees the higher term.
		c.waitFor(convergeBudget, isolated.id+" to step down and follow "+fresh.id, func() bool {
			st := isolated.status()
			return !st.IsLeader && st.LeaderID == fresh.id
		})

		// It must adopt the majority's data...
		c.waitForKey(c.nodes, "majority-write", "committed", convergeBudget)
		// ...and its own uncommitted proposal must be gone, not resurrected.
		if _, ok := isolated.kvStore().Get("minority-write"); ok {
			t.Errorf("SAFETY VIOLATION: the uncommitted minority write survived healing\n%s", c.describe())
		}

		want := snapshotOf(fresh)
		c.waitFor(convergeBudget, "all three nodes to converge after healing", func() bool {
			for _, n := range c.nodes {
				if !equalState(snapshotOf(n), want) {
					return false
				}
			}
			return true
		})
	})
}

// TestChaosControlsDriveTheRealCluster proves the Failure Lab controls are not
// cosmetic: pause really removes a node from consensus, step-down really
// transfers leadership, resume really brings it back.
func TestChaosControlsDriveTheRealCluster(t *testing.T) {
	c := newTestCluster(t, 3, true)
	leader := c.waitForLeader(electionBudget)

	t.Run("StepDownTransfersLeadership", func(t *testing.T) {
		c.bind(t)
		termBefore := leader.status().Term

		code, body := leader.postJSON("/chaos/step-down", nil)
		if code != http.StatusOK {
			t.Fatalf("POST /chaos/step-down returned %d: %v", code, body)
		}

		fresh := c.waitForLeaderOtherThan(leader.id, electionBudget)
		if fresh.status().Term <= termBefore {
			t.Errorf("leadership moved to %s but the term did not advance (%d -> %d)",
				fresh.id, termBefore, fresh.status().Term)
		}
		if leader.status().IsLeader {
			t.Errorf("%s still claims leadership after stepping down", leader.id)
		}
		leader = fresh

		// The new leader must actually be able to commit.
		c.write(leader, "after-step-down", "ok")
		c.waitForKey(c.nodes, "after-step-down", "ok", convergeBudget)
	})

	t.Run("PauseRemovesANodeFromConsensus", func(t *testing.T) {
		c.bind(t)
		leader = c.waitForLeader(electionBudget)
		victim := c.otherThan(leader)

		code, body := victim.postJSON("/chaos/pause", nil)
		if code != http.StatusOK {
			t.Fatalf("POST /chaos/pause returned %d: %v", code, body)
		}
		chaos := jsonObject(t, body, "chaos")
		if !jsonBool(t, chaos, "paused") {
			t.Fatalf("/chaos/pause returned paused=false: %v", body)
		}

		// A paused node must not look alive to a liveness probe.
		code, body = victim.getJSON("/health")
		if code != http.StatusServiceUnavailable {
			t.Errorf("/health on a paused node returned %d, want 503: %v", code, body)
		}
		if jsonBool(t, body, "ok") {
			t.Errorf("/health on a paused node reports ok=true: %v", body)
		}

		// The remaining two still form a quorum, so writes must work.
		leader = c.waitForLeader(electionBudget)
		c.write(leader, "during-pause", "quorum-of-two")

		// The paused node must NOT have the entry: it is not participating.
		time.Sleep(3 * time.Second)
		if _, ok := victim.kvStore().Get("during-pause"); ok {
			t.Errorf("%s applied an entry while paused; the pause is not real", victim.id)
		}

		t.Run("ResumeRejoinsAndCatchesUp", func(t *testing.T) {
			c.bind(t)
			code, body := victim.postJSON("/chaos/resume", nil)
			if code != http.StatusOK {
				t.Fatalf("POST /chaos/resume returned %d: %v", code, body)
			}

			c.waitForKey(c.nodes, "during-pause", "quorum-of-two", convergeBudget)

			code, body = victim.getJSON("/health")
			if code != http.StatusOK {
				t.Errorf("/health on the resumed node returned %d: %v", code, body)
			}
			if got := jsonString(t, body, "status"); got == "unavailable" {
				t.Errorf("/health on the resumed node still says unavailable: %v", body)
			}
		})
	})
}

// ---------------------------------------------------------------------------
// Small helpers used only by the tests above.
// ---------------------------------------------------------------------------

// otherThan returns any running node that is not `n`.
func (c *testCluster) otherThan(n *testNode) *testNode {
	c.t.Helper()
	for _, candidate := range c.running() {
		if candidate.id != n.id {
			return candidate
		}
	}
	c.t.Fatalf("no running node other than %s", n.id)
	return nil
}

// snapshotOf renders a node's state machine as a comparable string.
//
// Store.Entries returns a map, so the pairs are sorted before joining —
// otherwise two identical state machines would compare unequal at random.
func snapshotOf(n *testNode) string {
	if !n.isUp() {
		return "<down>"
	}
	entries, _ := n.kvStore().Entries(0, 0) // limit <= 0 means "everything"
	pairs := make([]string, 0, len(entries))
	for k, v := range entries {
		pairs = append(pairs, fmt.Sprintf("%s=%s", k, v))
	}
	sort.Strings(pairs)
	return strings.Join(pairs, "\n")
}

func equalState(a, b string) bool { return a != "<down>" && a == b }

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
