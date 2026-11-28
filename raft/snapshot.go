package raft

import (
	"context"
	"distributed-kv-raft/rpc"
	"encoding/json"
	"fmt"
	"time"
)

// Images are unary messages. Never compact into an image we cannot transfer.
const maxSnapshotBytes = 3 << 20

func (rf *Raft) CaptureSnapshot() (int, error) {
	rf.applyMu.Lock()
	defer rf.applyMu.Unlock()
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.fault != nil {
		return 0, rf.fault
	}
	if rf.capture == nil || rf.lastApplied <= rf.lastIncludedIndex {
		return 0, fmt.Errorf("no new applied state")
	}
	start := time.Now()
	data := rf.capture()
	if len(data) > maxSnapshotBytes {
		return 0, fmt.Errorf("snapshot exceeds unary transfer limit")
	}
	offset := rf.lastApplied - rf.lastIncludedIndex
	snapshot := Snapshot{rf.lastApplied, rf.log[offset-1].Term, data}
	if err := rf.storage.saveSnapshot(snapshot, rf.lastIncludedIndex, rf.lastIncludedIndex+int32(len(rf.log)), rf.commitIndex, true); err != nil {
		rf.failLocked(err)
		return 0, err
	}
	rf.lastIncludedIndex, rf.lastIncludedTerm = snapshot.LastIncludedIndex, snapshot.LastIncludedTerm
	rf.log = append([]*rpc.LogEntry(nil), rf.log[offset:]...)
	if rf.metrics != nil {
		rf.metrics.RecordSnapshotGenerated(len(data), time.Since(start).Seconds())
		rf.metrics.RecordLogEntriesTruncated(int(offset))
	}
	rf.emitLocked(EventSnapshotCreated, SeveritySuccess, fmt.Sprintf("Snapshot at index %d", rf.lastApplied), nil)
	return len(data), nil
}

func (rf *Raft) transferSnapshot(peer string, term int32) {
	if rf.dropOutbound(peer) {
		return
	}
	snapshot, err := rf.storage.LoadSnapshot()
	if err != nil || snapshot == nil {
		return
	}
	conn, err := rf.getConn(peer)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()
	reply, err := rpc.NewRaftServiceClient(conn).InstallSnapshot(ctx, &rpc.InstallSnapshotRequest{Term: term, LeaderId: rf.id, LastIncludedIndex: snapshot.LastIncludedIndex, LastIncludedTerm: snapshot.LastIncludedTerm, Data: snapshot.Data, Done: true})
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.stopped() || rf.fault != nil {
		return
	}
	if rf.metrics != nil {
		rf.metrics.RecordInstallSnapshot(peer)
	}
	if err != nil {
		return
	}
	if reply.Term > rf.currentTerm {
		rf.becomeFollowerLocked(reply.Term, "snapshot reply")
		return
	}
	if rf.state == Leader && rf.currentTerm == term {
		rf.matchIndex[peer] = max(rf.matchIndex[peer], snapshot.LastIncludedIndex)
		rf.nextIndex[peer] = rf.matchIndex[peer] + 1
		select {
		case rf.replicateCh <- struct{}{}:
		default:
		}
	}
}
func (rf *Raft) ReceiveSnapshot(req *rpc.InstallSnapshotRequest) (*rpc.InstallSnapshotResponse, error) {
	if rf.dropInbound(req.LeaderId) {
		return nil, fmt.Errorf("node isolated")
	}
	rf.applyMu.Lock()
	defer rf.applyMu.Unlock()
	rf.mu.Lock()
	defer rf.mu.Unlock()
	if rf.stopped() || rf.fault != nil {
		return nil, fmt.Errorf("consensus unavailable")
	}
	if req.Term > rf.currentTerm {
		rf.becomeFollowerLocked(req.Term, "snapshot RPC")
	}
	if rf.fault != nil {
		return nil, rf.fault
	}
	reply := &rpc.InstallSnapshotResponse{Term: rf.currentTerm}
	if req.Term < rf.currentTerm {
		return reply, nil
	}
	if req.LeaderId == "" || req.Offset != 0 || !req.Done || len(req.Data) > maxSnapshotBytes || req.LastIncludedIndex < 1 || req.LastIncludedTerm < 1 || req.LastIncludedTerm > req.Term {
		return nil, fmt.Errorf("invalid snapshot envelope")
	}
	rf.setStateLocked(Follower, "snapshot RPC")
	rf.setLeaderLocked(req.LeaderId, "snapshot RPC")
	rf.lastHeartbeat = time.Now()
	if req.LastIncludedIndex <= rf.commitIndex {
		return reply, nil
	}
	var image map[string]string
	if rf.restore == nil || json.Unmarshal(req.Data, &image) != nil || image == nil {
		return nil, fmt.Errorf("invalid KV snapshot")
	}
	offset := req.LastIncludedIndex - rf.lastIncludedIndex
	keep := offset <= int32(len(rf.log)) && rf.log[offset-1].Term == req.LastIncludedTerm
	snapshot := Snapshot{req.LastIncludedIndex, req.LastIncludedTerm, req.Data}
	if err := rf.storage.saveSnapshot(snapshot, rf.lastIncludedIndex, rf.lastIncludedIndex+int32(len(rf.log)), req.LastIncludedIndex, keep); err != nil {
		rf.failLocked(err)
		return nil, err
	}
	if err := rf.restore(req.Data); err != nil {
		rf.failLocked(err)
		return nil, err
	}
	if keep {
		rf.log = append([]*rpc.LogEntry(nil), rf.log[offset:]...)
	} else {
		rf.log = nil
	}
	rf.lastIncludedTerm = req.LastIncludedTerm
	rf.lastIncludedIndex = req.LastIncludedIndex
	rf.lastApplied = req.LastIncludedIndex
	rf.applyCursor = rf.lastApplied
	rf.commitIndex = rf.lastApplied
	rf.applyQueue = nil
	if rf.metrics != nil {
		rf.metrics.RecordSnapshotInstalled()
	}
	rf.emitLocked(EventSnapshotInstalled, SeveritySuccess, fmt.Sprintf("Installed snapshot at %d", rf.lastApplied), nil)
	return reply, nil
}
