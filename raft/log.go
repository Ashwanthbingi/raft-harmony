package raft

import (
	"context"
	"fmt"
	"strings"
	"time"

	"distributed-kv-raft/rpc"
)

// rpcTimeout bounds every outbound consensus RPC.
//
// It must be shorter than electionTimeoutMin, otherwise a dead peer keeps an
// RPC goroutine (and the peer's "reachable" flag) alive past the point where
// the rest of the cluster has already moved on, and the dashboard would show a
// crashed node as merely slow.
const rpcTimeout = 2 * time.Second

// peerUnreachableAfter is how long a peer may go without a successful RPC
// before it is reported as unreachable.
const peerUnreachableAfter = 3 * heartbeatInterval

// runHeartbeatLoop replicates to all peers for as long as this node leads
// `term`. Binding the loop to a term means a node that regains leadership later
// never ends up with two loops running.
func (rf *Raft) runHeartbeatLoop(term int32) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()

	for {
		rf.mu.Lock()
		if rf.state != Leader || rf.currentTerm != term {
			rf.mu.Unlock()
			rf.logf("Heartbeat loop for term %d exiting", term)
			return
		}
		rf.mu.Unlock()

		for _, peer := range rf.peers {
			rf.mu.Lock()
			if !rf.stopped() && !rf.inFlight[peer] {
				rf.inFlight[peer] = true
				address := peer
				rf.workers.Go(func() {
					defer func() { rf.mu.Lock(); delete(rf.inFlight, address); rf.mu.Unlock() }()
					rf.replicateToPeer(address, term)
				})
			}
			rf.mu.Unlock()
		}

		// Wake on the tick, on a client write (so writes replicate immediately
		// instead of waiting up to a full heartbeat interval), or on shutdown.
		select {
		case <-ticker.C:
		case <-rf.replicateCh:
		case <-rf.stopCh:
			return
		}
	}
}

// replicateToPeer performs one AppendEntries round against a single peer.
func (rf *Raft) replicateToPeer(peerAddr string, term int32) {
	rf.mu.Lock()
	if rf.state != Leader || rf.currentTerm != term {
		rf.mu.Unlock()
		return
	}

	nextIdx := rf.nextIndex[peerAddr]
	lastIncludedIdx := rf.lastIncludedIndex

	if nextIdx <= lastIncludedIdx {
		rf.mu.Unlock()
		rf.transferSnapshot(peerAddr, term)
		return
	}
	prevLogIndex := nextIdx - 1
	prevLogTerm := int32(0)
	if prevLogIndex == lastIncludedIdx {
		prevLogTerm = rf.lastIncludedTerm
	} else if prevLogIndex > lastIncludedIdx {
		relIdx := prevLogIndex - lastIncludedIdx - 1
		if relIdx >= 0 && relIdx < int32(len(rf.log)) {
			prevLogTerm = rf.log[relIdx].Term
		}
	}

	entries := make([]*rpc.LogEntry, 0)
	if nextIdx <= lastIncludedIdx+int32(len(rf.log)) {
		relStartIdx := nextIdx - lastIncludedIdx - 1
		if relStartIdx >= 0 && relStartIdx < int32(len(rf.log)) {
			size := 0
			for _, entry := range rf.log[relStartIdx:] {
				size += len(entry.Command) + 64
				if len(entries) > 0 && size > 2<<20 {
					break
				}
				entries = append(entries, entry)
			}
		}
	}

	args := &rpc.AppendEntriesRequest{
		Term:         rf.currentTerm,
		LeaderId:     rf.id,
		PrevLogIndex: prevLogIndex,
		PrevLogTerm:  prevLogTerm,
		Entries:      entries,
		LeaderCommit: rf.commitIndex,
	}
	rf.mu.Unlock()

	reply := &rpc.AppendEntriesResponse{}
	started := time.Now()
	ok := rf.sendAppendEntries(peerAddr, args, reply)
	elapsed := time.Since(started)

	rf.mu.Lock()
	ps := rf.statsFor(peerAddr)
	ps.appendSent++
	if !ok {
		ps.appendFailed++
	}
	if rf.metrics != nil {
		rf.metrics.RecordAppendEntries(peerAddr, ok, elapsed.Seconds())
	}
	rf.mu.Unlock()

	if !ok {
		rf.markPeerUnreachable(peerAddr, fmt.Errorf("AppendEntries RPC failed"))
		return
	}
	rf.markPeerReachable(peerAddr, elapsed)

	rf.mu.Lock()
	defer rf.mu.Unlock()

	if rf.fault != nil || rf.stopped() {
		return
	}
	if reply.Term > rf.currentTerm {
		rf.becomeFollowerLocked(reply.Term,
			fmt.Sprintf("higher term %d in AppendEntries reply from %s", reply.Term, peerAddr))
		rf.setLeaderLocked("", "stepped down after seeing a higher term")
		return
	}

	if rf.state != Leader || rf.currentTerm != term {
		return
	}

	if reply.Success {
		match := args.PrevLogIndex + int32(len(args.Entries))
		if match > rf.matchIndex[peerAddr] {
			newlyReplicated := int(match - rf.matchIndex[peerAddr])
			if len(args.Entries) > 0 {
				rf.logf("Replication success to %s: matchIndex=%d (+%d entries)", peerAddr, match, newlyReplicated)
				ps.entriesReplicated += uint64(newlyReplicated)
				if rf.metrics != nil {
					rf.metrics.RecordEntriesReplicated(peerAddr, newlyReplicated)
				}
				rf.emitLocked(EventReplication, SeverityInfo,
					fmt.Sprintf("Replicated %d entr%s to %s (matchIndex=%d)",
						newlyReplicated, plural(newlyReplicated), peerAddr, match),
					map[string]any{"peer": peerAddr, "entries": newlyReplicated, "matchIndex": match})
			}
			rf.matchIndex[peerAddr] = match
		}
		rf.nextIndex[peerAddr] = match + 1

		if rf.metrics != nil {
			leaderLast := rf.lastIncludedIndex + int32(len(rf.log))
			rf.metrics.SetReplicationLag(peerAddr, float64(leaderLast-rf.matchIndex[peerAddr]))
		}

		rf.updateCommitIndexLocked()
		return
	}

	// Log mismatch: walk nextIndex back so the next round retries earlier.
	if rf.nextIndex[peerAddr] > 1 {
		rf.nextIndex[peerAddr]--
	}
	rf.emitLocked(EventReplicationFailed, SeverityWarn,
		fmt.Sprintf("Log mismatch at %s; retrying from index %d", peerAddr, rf.nextIndex[peerAddr]),
		map[string]any{"peer": peerAddr, "nextIndex": rf.nextIndex[peerAddr]})
}

func plural(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}

// markPeerReachable records a successful RPC against a peer.
func (rf *Raft) markPeerReachable(peerAddr string, rtt time.Duration) {
	rf.mu.Lock()
	ps := rf.statsFor(peerAddr)
	wasDown := ps.everContacted && !ps.reachable
	first := !ps.everContacted
	ps.reachable = true
	ps.everContacted = true
	ps.lastContact = time.Now()
	ps.lastRTT = rtt

	if wasDown || first {
		rf.emitLocked(EventPeerUp, SeveritySuccess,
			fmt.Sprintf("Peer %s reachable (rtt %dms)", peerAddr, rtt.Milliseconds()),
			map[string]any{"peer": peerAddr, "rttMs": rtt.Milliseconds()})
	}
	rf.mu.Unlock()

}

// markPeerUnreachable records a failed RPC against a peer.
func (rf *Raft) markPeerUnreachable(peerAddr string, cause error) {
	rf.mu.Lock()
	defer rf.mu.Unlock()

	ps := rf.statsFor(peerAddr)
	wasUp := ps.reachable || !ps.everContacted
	ps.reachable = false
	ps.everContacted = true

	if wasUp {
		rf.emitLocked(EventPeerDown, SeverityError,
			fmt.Sprintf("Peer %s unreachable: %v", peerAddr, cause),
			map[string]any{"peer": peerAddr, "error": cause.Error()})
	}
}

// sendAppendEntries implements the RPC client call.
func (rf *Raft) sendAppendEntries(peerAddr string, args *rpc.AppendEntriesRequest, reply *rpc.AppendEntriesResponse) bool {
	if rf.dropOutbound(peerAddr) {
		return false
	}

	conn, err := rf.getConn(peerAddr)
	if err != nil {
		return false
	}
	// Connection is pooled; do not close.

	client := rpc.NewRaftServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()

	resp, err := client.AppendEntries(ctx, args)
	if err != nil {
		rf.logf("AppendEntries RPC failed to %s: %v", peerAddr, err)
		return false
	}

	reply.Term = resp.Term
	reply.Success = resp.Success
	return true
}

// AppendEntries is the inbound replication handler.
func (rf *Raft) AppendEntries(args *rpc.AppendEntriesRequest, reply *rpc.AppendEntriesResponse) {
	rf.mu.Lock()
	defer rf.mu.Unlock()

	if rf.stopped() || rf.fault != nil || args.LeaderId == "" {
		return
	}
	if args.Term > rf.currentTerm {
		rf.becomeFollowerLocked(args.Term,
			fmt.Sprintf("higher term %d in AppendEntries from %s", args.Term, args.LeaderId))
	}

	reply.Term = rf.currentTerm
	reply.Success = false

	if rf.fault != nil || args.Term < rf.currentTerm || args.PrevLogIndex < rf.lastIncludedIndex {
		return
	}

	// A candidate that hears from a legitimate leader of the same term reverts.
	if rf.state == Candidate {
		rf.setStateLocked(Follower, fmt.Sprintf("leader %s established for term %d", args.LeaderId, args.Term))
	}

	rf.lastHeartbeat = time.Now()
	rf.setLeaderLocked(args.LeaderId, "AppendEntries received")

	// Log consistency check.
	if args.PrevLogIndex > 0 {
		if args.PrevLogIndex == rf.lastIncludedIndex {
			if args.PrevLogTerm != rf.lastIncludedTerm {
				return
			}
		} else if args.PrevLogIndex > rf.lastIncludedIndex {
			relIdx := args.PrevLogIndex - rf.lastIncludedIndex - 1
			if relIdx < 0 || relIdx >= int32(len(rf.log)) {
				return
			}
			if rf.log[relIdx].Term != args.PrevLogTerm {
				return
			}
		} else {
			// prevLogIndex precedes our snapshot; we cannot verify it.
			return
		}
	}

	for offset, entry := range args.Entries {
		if entry == nil || entry.Index != args.PrevLogIndex+1+int32(offset) || entry.Term < 1 || entry.Term > args.Term || strings.HasPrefix(entry.Command, "MEMBERSHIP ") {
			return
		}
	}
	appended := 0
	for offset, entry := range args.Entries {
		relative := entry.Index - rf.lastIncludedIndex - 1
		if relative < int32(len(rf.log)) && rf.log[relative].Term == entry.Term {
			continue
		}
		if entry.Index <= rf.commitIndex {
			return
		}
		if err := rf.storage.replaceSuffix(args.Entries[offset:]); err != nil {
			rf.failLocked(err)
			return
		}
		removed := len(rf.log) - int(relative)
		if removed > 0 && rf.metrics != nil {
			rf.metrics.RecordLogEntriesTruncated(removed)
		}
		rf.log = append(rf.log[:relative], args.Entries[offset:]...)
		appended = len(args.Entries) - offset
		break
	}
	if appended > 0 {
		rf.emitLocked(EventReplication, SeverityInfo,
			fmt.Sprintf("Accepted %d entr%s from leader %s", appended, plural(appended), args.LeaderId),
			map[string]any{"entries": appended, "leader": args.LeaderId, "prevLogIndex": args.PrevLogIndex})
	}

	if args.LeaderCommit > rf.commitIndex {
		lastNewIndex := args.PrevLogIndex + int32(len(args.Entries))
		previous := rf.commitIndex
		if !rf.advanceCommitLocked(min(args.LeaderCommit, lastNewIndex)) {
			return
		}
		if rf.commitIndex > previous {
			rf.emitLocked(EventCommit, SeverityInfo,
				fmt.Sprintf("Commit index advanced %d → %d", previous, rf.commitIndex),
				map[string]any{"from": previous, "to": rf.commitIndex})
		}
		rf.queueApplyLocked()
	}

	reply.Success = true
}

// updateCommitIndexLocked advances commitIndex to the highest index replicated
// on a majority, provided that entry belongs to the current term.
// Caller must hold rf.mu.
func (rf *Raft) updateCommitIndexLocked() {
	matchIndexes := make([]int32, 0, len(rf.peers)+1)
	leaderMatchIndex := rf.lastIncludedIndex + int32(len(rf.log))
	matchIndexes = append(matchIndexes, leaderMatchIndex)
	for _, peer := range rf.peers {
		matchIndexes = append(matchIndexes, rf.matchIndex[peer])
	}

	for i := 0; i < len(matchIndexes); i++ {
		for j := i + 1; j < len(matchIndexes); j++ {
			if matchIndexes[i] > matchIndexes[j] {
				matchIndexes[i], matchIndexes[j] = matchIndexes[j], matchIndexes[i]
			}
		}
	}

	// In ascending order, n/2 would allow exactly half of an even cluster to commit.
	n := len(matchIndexes)
	majorityIndex := matchIndexes[(n-1)/2]

	if majorityIndex <= rf.commitIndex {
		return
	}

	var entryTerm int32
	if majorityIndex == rf.lastIncludedIndex {
		entryTerm = rf.lastIncludedTerm
	} else if majorityIndex > rf.lastIncludedIndex {
		relIdx := majorityIndex - rf.lastIncludedIndex - 1
		if relIdx >= 0 && relIdx < int32(len(rf.log)) {
			entryTerm = rf.log[relIdx].Term
		}
	}

	// Raft safety rule: a leader only commits entries from its own term.
	if entryTerm != rf.currentTerm {
		return
	}

	previous := rf.commitIndex
	if !rf.advanceCommitLocked(majorityIndex) {
		return
	}
	rf.logf("CommitIndex updated to %d (quorum of %d)", rf.commitIndex, n/2+1)
	rf.emitLocked(EventCommit, SeveritySuccess,
		fmt.Sprintf("Committed up to index %d on a quorum of %d/%d nodes", rf.commitIndex, n/2+1, n),
		map[string]any{"from": previous, "to": rf.commitIndex, "quorum": n/2 + 1, "cluster": n})

	rf.queueApplyLocked()
}

// queueApplyLocked moves newly committed entries onto the apply queue and wakes
// the applier. It deliberately does NOT write to rf.applyCh: doing that while
// holding rf.mu would deadlock the moment the state machine touched Raft.
//
// It advances applyCursor, not lastApplied. lastApplied is bumped by
// runApplyLoop only after the state machine has absorbed the entry, so a client
// that waits on lastApplied can safely read its own write afterwards.
// Caller must hold rf.mu.
func (rf *Raft) queueApplyLocked() {
	for rf.applyCursor < rf.commitIndex {
		rf.applyCursor++

		relIdx := rf.applyCursor - rf.lastIncludedIndex - 1
		if relIdx < 0 || relIdx >= int32(len(rf.log)) {
			// Already folded into a snapshot: there is nothing to hand to the
			// state machine, but the index is still applied by definition.
			if rf.applyCursor > rf.lastApplied {
				rf.lastApplied = rf.applyCursor
			}
			continue
		}
		rf.applyQueue = append(rf.applyQueue, rf.log[relIdx])
	}

	if len(rf.applyQueue) == 0 {
		return
	}
	select {
	case rf.applySignal <- struct{}{}:
	default:
	}
}

// runApplyLoop delivers committed entries to the state machine.
func (rf *Raft) runApplyLoop() {
	for {
		select {
		case <-rf.stopCh:
			return
		case <-rf.applySignal:
		}

		for {
			rf.mu.Lock()
			if len(rf.applyQueue) == 0 {
				rf.mu.Unlock()
				break
			}
			batch := rf.applyQueue
			rf.applyQueue = nil
			rf.mu.Unlock()

			for _, entry := range batch {
				rf.applyMu.Lock()
				rf.mu.Lock()
				skip := entry.Index <= rf.lastApplied || rf.stopped() || rf.fault != nil
				rf.mu.Unlock()
				if skip {
					rf.applyMu.Unlock()
					continue
				}

				if rf.applyFn != nil {
					// Synchronous: when this returns the state machine has the
					// change, so advancing lastApplied below is honest.
					rf.applyFn(entry)
				} else if rf.applyCh != nil {
					select {
					case rf.applyCh <- entry:
					case <-rf.stopCh:
						rf.applyMu.Unlock()
						return
					}
				}

				rf.mu.Lock()
				if entry.Index > rf.lastApplied {
					rf.lastApplied = entry.Index
				}
				rf.emitLocked(EventApply, SeverityInfo,
					fmt.Sprintf("Applied index %d to the state machine: %s", entry.Index, summariseCommand(entry.Command)),
					map[string]any{"index": entry.Index, "term": entry.Term})
				rf.mu.Unlock()
				rf.applyMu.Unlock()
			}
		}
	}
}

// ShouldGenerateSnapshot reports whether the in-memory log has grown enough to
// justify compaction.
func (rf *Raft) ShouldGenerateSnapshot() bool {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return len(rf.log) > snapshotThreshold
}

const snapshotThreshold = 10

// GetLogLength returns the index of the last log entry (snapshot + memory).
func (rf *Raft) GetLogLength() int32 {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.lastIncludedIndex + int32(len(rf.log))
}

// MinPeerMatchIndex returns the lowest matchIndex across peers. It is used to
// keep snapshot compaction from discarding entries a follower still needs.
func (rf *Raft) MinPeerMatchIndex() int32 {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.minPeerMatchIndexLocked()
}

func (rf *Raft) minPeerMatchIndexLocked() int32 {
	if len(rf.peers) == 0 {
		return rf.lastApplied
	}
	min := int32(-1)
	for _, peer := range rf.peers {
		m := rf.matchIndex[peer]
		if min < 0 || m < min {
			min = m
		}
	}
	if min < 0 {
		return 0
	}
	return min
}

// StartCommand proposes a new command. Returns (index, term, isLeader).
func (rf *Raft) StartCommand(command string) (int32, int32, bool) {
	rf.mu.Lock()
	defer rf.mu.Unlock()
	return rf.appendCommandLocked(command)
}
func (rf *Raft) appendCommandLocked(command string) (int32, int32, bool) {
	if rf.state != Leader || rf.fault != nil || rf.stopped() || strings.HasPrefix(command, "MEMBERSHIP ") {
		return -1, -1, false
	}
	absIndex := rf.lastIncludedIndex + int32(len(rf.log)) + 1
	term := rf.currentTerm
	entry := &rpc.LogEntry{Index: absIndex, Term: term, Command: command}
	if err := rf.storage.replaceSuffix([]*rpc.LogEntry{entry}); err != nil {
		rf.failLocked(err)
		return -1, -1, false
	}
	rf.log = append(rf.log, entry)
	rf.emitLocked(EventClientWrite, SeverityInfo,
		fmt.Sprintf("Accepted client command at index %d: %s", absIndex, summariseCommand(command)),
		map[string]any{"index": absIndex, "term": term})

	// Single-node cluster: the entry is committed as soon as it is durable.
	if len(rf.peers) == 0 {
		rf.updateCommitIndexLocked()
		if rf.fault != nil {
			return -1, -1, false
		}
	}

	// Kick replication now rather than waiting up to a full heartbeat interval.
	select {
	case rf.replicateCh <- struct{}{}:
	default:
	}

	return absIndex, term, true
}

// summariseCommand shortens a command for display in the event stream.
func summariseCommand(cmd string) string {
	return strings.SplitN(cmd, " ", 2)[0]
}
