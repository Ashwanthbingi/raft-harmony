package raft

import (
	"distributed-kv-raft/rpc"
	"go.etcd.io/bbolt"
	"path/filepath"
	"testing"
	"time"
)

func safetyNode(t *testing.T, dir string, peers []string) *Raft {
	t.Helper()
	rf, err := NewRaftWithOptions("voter", peers, nil, Options{DataDir: dir, Apply: func(*rpc.LogEntry) {}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rf.Close() })
	return rf
}
func TestVoteSurvivesRestartAndStorageFailure(t *testing.T) {
	dir := t.TempDir()
	node := safetyNode(t, dir, nil)
	vote := func(node *Raft, term int32, id string) bool {
		reply := &rpc.RequestVoteResponse{}
		node.RequestVote(&rpc.RequestVoteRequest{Term: term, CandidateId: id}, reply)
		return reply.VoteGranted
	}
	if !vote(node, 2, "a") {
		t.Fatal("first vote refused")
	}
	node.Close()
	node = safetyNode(t, dir, nil)
	if vote(node, 2, "b") || vote(node, 1, "b") {
		t.Fatal("duplicate or stale vote")
	}
	node.storage.Close()
	if vote(node, 3, "b") || node.Fault() == nil {
		t.Fatal("vote despite failed disk")
	}
	node.StartElection()
	if node.IsLeader() {
		t.Fatal("faulted voter campaigned")
	}
}
func TestEvenQuorumRequiresStrictMajority(t *testing.T) {
	peers := []string{"localhost:1011", "localhost:1012", "localhost:1013"}
	node := safetyNode(t, t.TempDir(), peers)
	node.mu.Lock()
	defer node.mu.Unlock()
	node.state = Leader
	node.currentTerm = 1
	_, _, ok := node.appendCommandLocked("NOOP")
	if !ok {
		t.Fatal("proposal refused")
	}
	node.matchIndex[peers[0]] = 1
	node.updateCommitIndexLocked()
	if node.commitIndex != 0 {
		t.Fatal("two out of four committed")
	}
	node.matchIndex[peers[1]] = 1
	node.updateCommitIndexLocked()
	if node.commitIndex != 1 {
		t.Fatal("three out of four failed")
	}
}
func TestConflictReplacementAndDelayedHeartbeat(t *testing.T) {
	dir := t.TempDir()
	node := safetyNode(t, dir, nil)
	send := func(req *rpc.AppendEntriesRequest) bool {
		req.LeaderId = "other"
		response := &rpc.AppendEntriesResponse{}
		node.AppendEntries(req, response)
		return response.Success
	}
	entries := []*rpc.LogEntry{{Index: 1, Term: 1, Command: "NOOP"}, {Index: 2, Term: 1, Command: "NOOP"}, {Index: 3, Term: 1, Command: "NOOP"}}
	if !send(&rpc.AppendEntriesRequest{Term: 1, Entries: entries, LeaderCommit: 1}) {
		t.Fatal("initial append")
	}
	if send(&rpc.AppendEntriesRequest{Term: 2, PrevLogIndex: 1, PrevLogTerm: 2}) || node.GetLogLength() != 3 {
		t.Fatal("mismatch truncated without a replacement")
	}
	if !send(&rpc.AppendEntriesRequest{Term: 2, PrevLogIndex: 1, PrevLogTerm: 1, Entries: []*rpc.LogEntry{{Index: 2, Term: 2, Command: "SET x new"}}, LeaderCommit: 2}) {
		t.Fatal("replacement refused")
	}
	send(&rpc.AppendEntriesRequest{Term: 2, LeaderCommit: 10})
	if node.GetCommitIndex() != 2 {
		t.Fatal("delayed heartbeat rolled back commit")
	}
	node.Close()
	node = safetyNode(t, dir, nil)
	if node.GetLastApplied() != 2 || node.GetLogLength() != 2 || node.log[1].Command != "SET x new" {
		t.Fatal("replacement lost at restart")
	}
}
func TestRefuseCorruptLogOrReconfiguredQuorum(t *testing.T) {
	dir := t.TempDir()
	node := safetyNode(t, dir, nil)
	node.StartElection()
	index, term, ok := node.StartCommand("NOOP")
	if !ok || node.WaitForApplied(index, term, time.Second) != nil {
		t.Fatal("solo leader failed")
	}
	node.Close()
	if other, err := NewRaftWithOptions("voter", []string{"localhost:1111"}, nil, Options{DataDir: dir}); err == nil {
		other.Close()
		t.Fatal("voter reinterpreted quorum")
	}
	db, err := bbolt.Open(filepath.Join(dir, "raft_voter.db"), 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bbolt.Tx) error { return tx.Bucket([]byte("log_entries")).Delete(entryKey(1)) })
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if other, err := NewRaftWithOptions("voter", nil, nil, Options{DataDir: dir}); err == nil {
		other.Close()
		t.Fatal("hole silently restored")
	}
}

func TestStorageInfoAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	open := func() *Raft {
		node, err := NewRaftWithOptions("voter", nil, nil, Options{DataDir: dir, Apply: func(*rpc.LogEntry) {}, Capture: func() []byte { return []byte("{}") }, Restore: func([]byte) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { node.Close() })
		return node
	}
	node := open()
	node.StartElection()
	propose := func() {
		index, term, ok := node.StartCommand("NOOP")
		if !ok || node.WaitForApplied(index, term, time.Second) != nil {
			t.Fatal("solo proposal not applied")
		}
	}
	propose()
	if _, err := node.CaptureSnapshot(); err != nil {
		t.Fatal(err)
	}
	propose()
	check := func() {
		info, err := node.StorageInfo()
		if err != nil || info.PersistedEntries != 1 || info.PersistedTerm != 1 {
			t.Fatalf("durable stats: %+v, %v", info, err)
		}
	}
	check()
	node.Close()
	if _, err := node.StorageInfo(); err == nil {
		t.Fatal("closed storage reported as available")
	}
	node = open()
	check()
}
