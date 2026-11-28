package raft

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"distributed-kv-raft/rpc"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// State represents the current state of a Raft node.
type State int

const (
	Follower State = iota
	Candidate
	Leader
)

func (s State) String() string {
	switch s {
	case Follower:
		return "Follower"
	case Candidate:
		return "Candidate"
	case Leader:
		return "Leader"
	default:
		return "Unknown"
	}
}

// MetricsRecorder is the set of instrumentation hooks the Raft package calls.
// *metrics.RaftMetrics implements it. Declaring it here (rather than importing
// the metrics package) keeps the dependency one-directional.
type MetricsRecorder interface {
	RecordElectionStarted()
	RecordElectionDuration(seconds float64)
	RecordTermChange()
	RecordLeaderChange()
	SetRaftState(state string)
	SetIsLeader(isLeader bool)
	RecordAppendEntries(peerID string, ok bool, seconds float64)
	RecordRequestVote(peerID string, ok bool, seconds float64)
	RecordInstallSnapshot(peerID string)
	RecordEntriesReplicated(peerID string, count int)
	SetReplicationLag(peerID string, lag float64)
	RecordSnapshotGenerated(sizeBytes int, seconds float64)
	RecordSnapshotInstalled()
	RecordLogEntriesTruncated(count int)
}

// peerStats holds the real, observed replication state for one peer. Every
// field here is written from an actual RPC result — nothing is estimated.
type peerStats struct {
	appendSent        uint64
	appendFailed      uint64
	votesRequested    uint64
	votesGranted      uint64
	entriesReplicated uint64
	lastContact       time.Time
	lastRTT           time.Duration
	reachable         bool
	everContacted     bool
}

// Options configures a Raft node. The zero value is what NewRaft uses.
type Options struct {
	// DataDir is where the bbolt database lives. Defaults to "data".
	DataDir string
	// ChaosEnabled turns on the failure-injection endpoints. Off by default.
	ChaosEnabled bool
	// EventBuffer is how many events to retain in memory. Defaults to 512.
	EventBuffer int
	// RaftAddr / HTTPAddr are recorded purely so the node can describe itself
	// to the dashboard; they are not used for any consensus decision.
	RaftAddr string
	HTTPAddr string
	// Apply, when set, is invoked synchronously for each committed entry and
	// lastApplied only advances once it returns. That makes lastApplied mean
	// "visible in the state machine", which is what WaitForApplied promises to
	// a client that just issued a write. When Apply is nil the entry is sent on
	// applyCh instead and the same guarantee holds only as far as the channel
	// handoff.
	Apply   func(*rpc.LogEntry)
	Restore func([]byte) error
	Capture func() []byte
}

// Raft implements a single node in the Raft cluster.
type Raft struct {
	mu       sync.Mutex
	applyMu  sync.Mutex
	restore  func([]byte) error
	capture  func() []byte
	fault    error
	inFlight map[string]bool

	id    string
	peers []string

	// Persistent state on all servers
	currentTerm int32
	votedFor    string
	log         []*rpc.LogEntry

	// Volatile state on all servers
	commitIndex int32
	lastApplied int32

	// Volatile state on leaders
	nextIndex  map[string]int32
	matchIndex map[string]int32

	// State
	state    State
	leaderId string

	// Timers
	lastHeartbeat time.Time
	// stepDownUntil suppresses campaigning after a deliberate step-down.
	stepDownUntil time.Time

	// Apply pipeline. Committed entries are queued under rf.mu and delivered to
	// the state machine by runApplyLoop, so Raft never blocks on the state
	// machine while holding its lock. applyCursor tracks what has been *queued*;
	// lastApplied tracks what the state machine has actually absorbed. Keeping
	// them separate is what lets WaitForApplied be truthful.
	applyCh     chan *rpc.LogEntry
	applyFn     func(*rpc.LogEntry)
	applyQueue  []*rpc.LogEntry
	applyCursor int32
	applySignal chan struct{}

	// Connection pool
	muConns sync.Mutex
	conns   map[string]*grpc.ClientConn

	// Persistent storage
	storage *PersistentStorage

	// Snapshot metadata (for log compaction)
	lastIncludedIndex int32
	lastIncludedTerm  int32

	// Observability
	metrics          MetricsRecorder
	events           *EventLog
	chaos            *ChaosController
	peerStats        map[string]*peerStats
	startTime        time.Time
	raftAddr         string
	httpAddr         string
	electionsStarted uint64
	electionsWon     uint64
	leaderChanges    uint64
	termChanges      uint64
	lastLeaderChange time.Time
	electionStart    time.Time

	// Lifecycle
	stopCh      chan struct{}
	workers     sync.WaitGroup
	stopOnce    sync.Once
	replicateCh chan struct{}
}

// NewRaft creates a new Raft node with default options.
func NewRaft(id string, peers []string, applyCh chan *rpc.LogEntry) *Raft {
	rf, err := NewRaftWithOptions(id, peers, applyCh, Options{})
	if err != nil {
		log.Fatalf("Failed to create raft node: %v", err)
	}
	return rf
}

// NewRaftWithOptions creates a new Raft node and returns an error instead of
// exiting, so tests can spin clusters up and down in-process.
func NewRaftWithOptions(id string, peers []string, applyCh chan *rpc.LogEntry, opts Options) (*Raft, error) {
	if ok, _ := regexp.MatchString(`^[A-Za-z0-9_-]{1,64}$`, id); !ok {
		return nil, fmt.Errorf("invalid node id %q", id)
	}
	peers = append([]string(nil), peers...)
	sort.Strings(peers)
	seen := map[string]bool{opts.RaftAddr: true}
	for _, peer := range peers {
		host, port, err := net.SplitHostPort(peer)
		number, numErr := strconv.Atoi(port)
		if err != nil || host == "" || numErr != nil || number < 1 || number > 65535 || seen[peer] {
			return nil, fmt.Errorf("invalid, self, or duplicate peer %q", peer)
		}
		seen[peer] = true
	}
	dataDir := opts.DataDir
	if dataDir == "" {
		dataDir = "data"
	}
	dbPath := filepath.Join(dataDir, fmt.Sprintf("raft_%s.db", id))

	storage, err := NewPersistentStorage(id, dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize persistent storage: %w", err)
	}

	currentTerm, votedFor, err := storage.LoadRaftState()
	if err != nil {
		storage.Close()
		return nil, fmt.Errorf("failed to load raft state: %w", err)
	}

	snapshot, err := storage.LoadSnapshot()
	if err != nil {
		storage.Close()
		return nil, err
	}
	var lastIncludedIndex, lastIncludedTerm int32
	if snapshot != nil {
		lastIncludedIndex, lastIncludedTerm = snapshot.LastIncludedIndex, snapshot.LastIncludedTerm
		if lastIncludedIndex < 1 || lastIncludedTerm < 1 || lastIncludedTerm > currentTerm || opts.Restore == nil {
			storage.Close()
			return nil, fmt.Errorf("invalid or unsupported snapshot")
		}
	}
	logEntries, commit, err := storage.loadLog(lastIncludedIndex)
	if err != nil {
		storage.Close()
		return nil, err
	}
	previous := lastIncludedTerm
	for _, entry := range logEntries {
		if entry.Term < 1 || entry.Term < previous || entry.Term > currentTerm || strings.HasPrefix(entry.Command, "MEMBERSHIP ") {
			storage.Close()
			return nil, fmt.Errorf("unsupported configuration or invalid term at index %d", entry.Index)
		}
		previous = entry.Term
	}
	if currentTerm < 0 {
		storage.Close()
		return nil, fmt.Errorf("negative term")
	}
	if snapshot != nil {
		if err := opts.Restore(snapshot.Data); err != nil {
			storage.Close()
			return nil, fmt.Errorf("restore snapshot: %w", err)
		}
	}
	config, _ := json.Marshal(append([]string{id}, peers...))
	if err = storage.bindConfiguration(config, lastIncludedIndex); err != nil {
		storage.Close()
		return nil, err
	}
	logLength := lastIncludedIndex + int32(len(logEntries))
	rf := &Raft{
		id:         id,
		peers:      peers,
		state:      Follower,
		votedFor:   votedFor,
		log:        logEntries,
		nextIndex:  make(map[string]int32),
		matchIndex: make(map[string]int32),
		applyCh:    applyCh,
		applyFn:    opts.Apply, restore: opts.Restore, capture: opts.Capture, inFlight: make(map[string]bool),
		applyCursor:       lastIncludedIndex,
		applySignal:       make(chan struct{}, 1),
		currentTerm:       currentTerm,
		commitIndex:       commit,
		lastApplied:       lastIncludedIndex,
		lastHeartbeat:     time.Now(),
		conns:             make(map[string]*grpc.ClientConn),
		storage:           storage,
		lastIncludedIndex: lastIncludedIndex,
		lastIncludedTerm:  lastIncludedTerm,
		events:            NewEventLog(id, opts.EventBuffer),
		chaos:             NewChaosController(opts.ChaosEnabled),
		peerStats:         make(map[string]*peerStats),
		startTime:         time.Now(),
		raftAddr:          opts.RaftAddr,
		httpAddr:          opts.HTTPAddr,
		stopCh:            make(chan struct{}),
		replicateCh:       make(chan struct{}, 1),
	}

	for _, peer := range peers {
		rf.nextIndex[peer] = int32(len(rf.log)) + lastIncludedIndex + 1
		rf.matchIndex[peer] = 0
		rf.peerStats[peer] = &peerStats{}
	}

	rf.emitLocked(EventNodeStarted, SeverityInfo,
		fmt.Sprintf("Node %s started as Follower in term %d", id, currentTerm),
		map[string]any{
			"logLength":         logLength,
			"votedFor":          votedFor,
			"lastIncludedIndex": lastIncludedIndex,
			"peers":             peers,
			"chaosEnabled":      opts.ChaosEnabled,
		})

	log.Printf("[%s] Raft node initialized: term=%d, logLength=%d, votedFor=%s, snapshot.lastIncludedIndex=%d",
		id, currentTerm, logLength, votedFor, lastIncludedIndex)

	if opts.Apply != nil {
		for rf.lastApplied < commit {
			rf.lastApplied++
			opts.Apply(rf.log[rf.lastApplied-lastIncludedIndex-1])
		}
		rf.applyCursor = commit
	} else {
		rf.queueApplyLocked()
	}
	rf.workers.Go(rf.runApplyLoop)
	rf.workers.Go(rf.runElectionTimer)
	return rf, nil
}

// logf prints structured logs prefixed with the node id.
func (rf *Raft) logf(format string, args ...any) {
	log.Printf("["+rf.id+"] "+format, args...)
}

// ---------------------------------------------------------------------------
// State transitions. These are the single place where state, term and leader
// change, which is what makes the metrics and the event stream trustworthy.
// ---------------------------------------------------------------------------

// setStateLocked transitions to a new state. Caller must hold rf.mu.
func (rf *Raft) setStateLocked(s State, why string) {
	if rf.state == s {
		return
	}
	old := rf.state
	rf.state = s

	if rf.metrics != nil {
		rf.metrics.SetRaftState(s.String())
		rf.metrics.SetIsLeader(s == Leader)
	}

	severity := SeverityInfo
	if s == Leader {
		severity = SeveritySuccess
	} else if s == Candidate {
		severity = SeverityWarn
	}

	rf.emitLocked(EventStateChange, severity,
		fmt.Sprintf("%s → %s (%s)", old, s, why),
		map[string]any{"from": old.String(), "to": s.String(), "reason": why})
}

// setLeaderLocked records the currently known leader. Caller must hold rf.mu.
func (rf *Raft) setLeaderLocked(leaderID, why string) {
	if rf.leaderId == leaderID {
		return
	}
	old := rf.leaderId
	rf.leaderId = leaderID
	rf.leaderChanges++
	rf.lastLeaderChange = time.Now()

	if rf.metrics != nil {
		rf.metrics.RecordLeaderChange()
	}

	msg := fmt.Sprintf("Leader changed: %s → %s", displayLeader(old), displayLeader(leaderID))
	rf.emitLocked(EventLeaderChange, SeverityWarn, msg+" ("+why+")",
		map[string]any{"from": old, "to": leaderID, "reason": why})
}

func displayLeader(id string) string {
	if id == "" {
		return "none"
	}
	return id
}

// advanceTermLocked moves to a strictly higher term. Caller must hold rf.mu.
// Returns true if the term actually changed.
func (rf *Raft) advanceTermLocked(newTerm int32, why string) bool {
	if newTerm <= rf.currentTerm {
		return false
	}
	old := rf.currentTerm
	rf.currentTerm = newTerm
	rf.votedFor = ""
	rf.termChanges++

	if rf.metrics != nil {
		rf.metrics.RecordTermChange()
	}

	rf.emitLocked(EventTermChange, SeverityInfo,
		fmt.Sprintf("Term %d → %d (%s)", old, newTerm, why),
		map[string]any{"from": old, "to": newTerm, "reason": why})
	return true
}

// becomeFollowerLocked demotes to follower on seeing a higher term.
// Caller must hold rf.mu.
func (rf *Raft) becomeFollowerLocked(term int32, why string) {
	if rf.advanceTermLocked(term, why) {
		rf.setLeaderLocked("", why)
	}
	rf.setStateLocked(Follower, why)
	if err := rf.storage.SaveRaftState(rf.currentTerm, rf.votedFor); err != nil {
		rf.failLocked(err)
	}
}

// ---------------------------------------------------------------------------
// Accessors used by the HTTP/observability layer
// ---------------------------------------------------------------------------

// GetState returns current state, term and known leader.
func (rf *Raft) GetState() (State, int32, string) {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.state, rf.currentTerm, rf.leaderId
}

// ID returns this node's identifier.
func (rf *Raft) ID() string { return rf.id }

// RaftAddr returns the gRPC address this node was started with (reporting only).
func (rf *Raft) RaftAddr() string { return rf.raftAddr }

// HTTPAddr returns the HTTP address this node was started with (reporting only).
func (rf *Raft) HTTPAddr() string { return rf.httpAddr }

// PeerAddresses returns the configured peer Raft addresses.
func (rf *Raft) PeerAddresses() []string {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	out := make([]string, len(rf.peers))
	copy(out, rf.peers)
	return out
}

// GetVotedFor returns the candidate this node voted for in the current term.
func (rf *Raft) GetVotedFor() string {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.votedFor
}

// GetLeaderID returns the leader this node currently believes in ("" if none).
func (rf *Raft) GetLeaderID() string {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.leaderId
}

// GetCurrentTerm returns the current Raft term.
func (rf *Raft) GetCurrentTerm() int32 {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.currentTerm
}

// GetLastApplied returns the index of the last applied entry.
func (rf *Raft) GetLastApplied() int32 {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.lastApplied
}

// GetCommitIndex returns the current commit index.
func (rf *Raft) GetCommitIndex() int32 {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.commitIndex
}

// GetLastIncludedIndex returns the last index included in a snapshot.
func (rf *Raft) GetLastIncludedIndex() int32 {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.lastIncludedIndex
}

// IsLeader returns true if this node is the current leader.
func (rf *Raft) IsLeader() bool {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.state == Leader
}

// Uptime returns how long this node has been running.
func (rf *Raft) Uptime() time.Duration { return time.Since(rf.startTime) }

// WaitForApplied blocks until the entry at index has been applied to the state
// machine, the node stops leading the given term, or the deadline passes.
//
// This is what makes a client write observably durable: without it, /set would
// return before the entry was replicated and the "write latency" shown on the
// dashboard would measure nothing but local append speed.
func (rf *Raft) WaitForApplied(index int32, term int32, timeout time.Duration) error {
	return rf.WaitForAppliedContext(context.Background(), index, term, timeout)
}
func (rf *Raft) WaitForAppliedContext(ctx context.Context, index, term int32, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()

	for {
		rf.mu.Lock()
		applied := rf.lastApplied
		curTerm := rf.currentTerm
		isLeader := rf.state == Leader
		rf.mu.Unlock()

		if applied >= index && curTerm == term && isLeader {
			return nil
		}
		if curTerm != term || !isLeader {
			return fmt.Errorf("leadership lost before index %d was applied (term %d → %d)", index, term, curTerm)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for index %d to be applied (lastApplied=%d)", index, applied)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-rf.stopCh:
			return fmt.Errorf("node is shutting down")
		case <-ticker.C:
		}
	}
}

// SetMetrics attaches a metrics recorder to this Raft node.
func (rf *Raft) SetMetrics(m interface{}) {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rec, ok := m.(MetricsRecorder); ok {
		rf.metrics = rec
		rec.SetRaftState(rf.state.String())
		rec.SetIsLeader(rf.state == Leader)
	} else if m != nil {
		rf.logf("SetMetrics: supplied value does not implement raft.MetricsRecorder; metrics will not be recorded")
	}
}

// Close closes the persistent storage.
func (rf *Raft) Close() error {
	rf.Shutdown()
	if rf.storage != nil {
		return rf.storage.Close()
	}
	return nil
}

// Shutdown stops background goroutines and closes pooled connections. Safe to
// call more than once.
func (rf *Raft) Shutdown() {
	rf.stopOnce.Do(func() {
		rf.mu.Lock()
		close(rf.stopCh)
		rf.setStateLocked(Follower, "shutdown")
		rf.mu.Unlock()
		rf.muConns.Lock()
		for _, c := range rf.conns {
			c.Close()
		}
		rf.conns = make(map[string]*grpc.ClientConn)
		rf.muConns.Unlock()
		rf.workers.Wait()
	})
}

func (rf *Raft) stopped() bool {
	select {
	case <-rf.stopCh:
		return true
	default:
		return false
	}
}

// ---------------------------------------------------------------------------
// Transport helpers
// ---------------------------------------------------------------------------

// HandleRequestVote exposes vote handling to the transport layer. It returns an
// error when chaos injection is dropping traffic from this peer, so the caller
// observes a genuine RPC failure rather than a polite rejection.
func (rf *Raft) HandleRequestVote(args *rpc.RequestVoteRequest) (*rpc.RequestVoteResponse, error) {
	if rf.dropInbound(args.CandidateId) {
		return nil, fmt.Errorf("node %s is unreachable", rf.id)
	}
	reply := &rpc.RequestVoteResponse{}
	rf.RequestVote(args, reply)
	return reply, nil
}

// HandleAppendEntries exposes log replication to the transport layer.
func (rf *Raft) HandleAppendEntries(args *rpc.AppendEntriesRequest) (*rpc.AppendEntriesResponse, error) {
	if rf.dropInbound(args.LeaderId) {
		return nil, fmt.Errorf("node %s is unreachable", rf.id)
	}
	reply := &rpc.AppendEntriesResponse{}
	rf.AppendEntries(args, reply)
	return reply, nil
}

// getConn returns a cached connection or dials a new one.
func (rf *Raft) getConn(peerAddr string) (*grpc.ClientConn, error) {
	rf.muConns.Lock()
	if conn, ok := rf.conns[peerAddr]; ok {
		rf.muConns.Unlock()
		return conn, nil
	}
	rf.muConns.Unlock()

	conn, err := grpc.NewClient(peerAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}

	rf.muConns.Lock()
	defer rf.muConns.Unlock()

	if rf.stopped() {
		conn.Close()
		return nil, fmt.Errorf("node stopped")
	}
	if existing, ok := rf.conns[peerAddr]; ok {
		conn.Close()
		return existing, nil
	}
	rf.conns[peerAddr] = conn
	return conn, nil
}

// statsFor returns (creating if needed) the stats record for a peer.
// Caller must hold rf.mu.
func (rf *Raft) statsFor(peer string) *peerStats {
	ps, ok := rf.peerStats[peer]
	if !ok {
		ps = &peerStats{}
		rf.peerStats[peer] = ps
	}
	return ps
}

// ---------------------------------------------------------------------------
// Snapshots
// ---------------------------------------------------------------------------

func (rf *Raft) failLocked(err error) {
	rf.fault = err
	rf.logf("consensus stopped: %v", err)
	rf.setStateLocked(Follower, "storage failure")
	rf.setLeaderLocked("", "storage failure")
}
func (rf *Raft) Fault() error { rf.mu.Lock(); defer rf.mu.Unlock(); return rf.fault }
func (rf *Raft) advanceCommitLocked(index int32) bool {
	if index <= rf.commitIndex {
		return true
	}
	if err := rf.storage.saveCommit(index); err != nil {
		rf.failLocked(err)
		return false
	}
	rf.commitIndex = index
	return true
}
