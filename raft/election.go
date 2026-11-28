package raft

import (
	"context"
	"fmt"
	"math/rand"

	"time"

	"distributed-kv-raft/rpc"
)

const (
	electionTimeoutMin = 3000 * time.Millisecond
	electionTimeoutMax = 6000 * time.Millisecond
	heartbeatInterval  = 1000 * time.Millisecond
)

// lastLogInfoLocked returns the index and term of the last log entry, falling
// back to the snapshot metadata when the in-memory log has been compacted away.
// Caller must hold rf.mu.
func (rf *Raft) lastLogInfoLocked() (int32, int32) {
	if len(rf.log) > 0 {
		last := rf.log[len(rf.log)-1]
		return last.Index, last.Term
	}
	return rf.lastIncludedIndex, rf.lastIncludedTerm
}

// StartElection begins the election process.
func (rf *Raft) StartElection() {
	rf.startElectionAfter(0)
}
func (rf *Raft) startElectionAfter(timeout time.Duration) {
	rf.mu.Lock()

	// A paused (chaos-killed) node must not campaign, and a node that has just
	// stepped down deliberately stays quiet long enough for a peer to win.
	if rf.fault != nil || rf.stopped() || rf.state == Leader || time.Since(rf.lastHeartbeat) < timeout || rf.dropInboundAll() || rf.campaignSuppressedLocked() {
		rf.mu.Unlock()
		return
	}

	rf.setStateLocked(Candidate, "election timeout")
	rf.currentTerm++
	rf.votedFor = rf.id
	rf.termChanges++
	rf.electionsStarted++
	rf.electionStart = time.Now()
	term := rf.currentTerm

	if rf.metrics != nil {
		rf.metrics.RecordTermChange()
		rf.metrics.RecordElectionStarted()
	}

	// Persist state
	if err := rf.storage.SaveRaftState(rf.currentTerm, rf.votedFor); err != nil {
		rf.failLocked(err)
		rf.mu.Unlock()
		return
	}

	lastLogIndex, lastLogTerm := rf.lastLogInfoLocked()
	votesNeeded := (len(rf.peers)+1)/2 + 1

	rf.emitLocked(EventElectionStarted, SeverityWarn,
		fmt.Sprintf("Election started for term %d (need %d of %d votes)", term, votesNeeded, len(rf.peers)+1),
		map[string]any{"term": term, "votesNeeded": votesNeeded, "lastLogIndex": lastLogIndex})

	rf.lastHeartbeat = time.Now()
	rf.setLeaderLocked("", "election")
	if votesNeeded == 1 {
		rf.becomeLeaderLocked()
		rf.mu.Unlock()
		return
	}
	rf.mu.Unlock()

	votes := 1
	rf.logf("Starting election for term %d. Need %d votes.", term, votesNeeded)

	for _, peer := range rf.peers {
		peerAddr := peer
		rf.mu.Lock()
		if rf.stopped() {
			rf.mu.Unlock()
			return
		}
		rf.workers.Go(func() {
			args := &rpc.RequestVoteRequest{
				Term:         term,
				CandidateId:  rf.id,
				LastLogIndex: lastLogIndex,
				LastLogTerm:  lastLogTerm,
			}

			started := time.Now()
			reply, err := rf.sendRequestVote(peerAddr, args)
			elapsed := time.Since(started)

			rf.mu.Lock()
			ps := rf.statsFor(peerAddr)
			ps.votesRequested++
			if rf.metrics != nil {
				rf.metrics.RecordRequestVote(peerAddr, err == nil, elapsed.Seconds())
			}
			rf.mu.Unlock()

			if err != nil {
				rf.logf("RequestVote to %s failed: %v", peerAddr, err)
				rf.markPeerUnreachable(peerAddr, err)
				return
			}
			rf.markPeerReachable(peerAddr, elapsed)

			rf.mu.Lock()
			defer rf.mu.Unlock()

			if rf.stopped() || rf.fault != nil {
				return
			}
			if reply.Term > rf.currentTerm {
				rf.becomeFollowerLocked(reply.Term, fmt.Sprintf("higher term %d seen in vote reply from %s", reply.Term, peerAddr))
				return
			}
			if rf.state != Candidate || rf.currentTerm != term {
				return
			}
			if !reply.VoteGranted {
				return
			}

			ps.votesGranted++
			votes++
			count := votes

			rf.logf("Vote received from %s. Total: %d/%d", peerAddr, count, len(rf.peers)+1)
			rf.emitLocked(EventVoteReceived, SeverityInfo,
				fmt.Sprintf("Vote granted by %s (%d/%d)", peerAddr, count, votesNeeded),
				map[string]any{"peer": peerAddr, "votes": count, "votesNeeded": votesNeeded})

			if count >= votesNeeded {
				rf.becomeLeaderLocked()
			}
		})
		rf.mu.Unlock()
	}
}

// becomeLeaderLocked transitions to Leader state. Caller must hold rf.mu.
func (rf *Raft) becomeLeaderLocked() {
	if rf.state != Candidate {
		return
	}

	rf.setStateLocked(Leader, fmt.Sprintf("won election for term %d", rf.currentTerm))
	rf.setLeaderLocked(rf.id, "won election")
	rf.electionsWon++

	if rf.metrics != nil && !rf.electionStart.IsZero() {
		rf.metrics.RecordElectionDuration(time.Since(rf.electionStart).Seconds())
	}

	rf.logf("Became Leader for term %d", rf.currentTerm)
	rf.emitLocked(EventElectionWon, SeveritySuccess,
		fmt.Sprintf("Won election for term %d", rf.currentTerm),
		map[string]any{"term": rf.currentTerm})

	// Reinitialize volatile leader state. nextIndex is an absolute index, so it
	// must account for entries already folded into a snapshot.
	next := rf.lastIncludedIndex + int32(len(rf.log)) + 1
	for _, peer := range rf.peers {
		rf.nextIndex[peer] = next
		rf.matchIndex[peer] = 0
	}

	// Start the heartbeat loop for this term. The loop exits as soon as this
	// node stops being the leader of this term, so repeated leadership never
	// leaves duplicate goroutines behind.
	if next-1 > rf.commitIndex {
		if _, _, ok := rf.appendCommandLocked("NOOP"); !ok {
			return
		}
	}
	term := rf.currentTerm
	rf.workers.Go(func() { rf.runHeartbeatLoop(term) })
}

// sendRequestVote implements the RPC client call.
func (rf *Raft) sendRequestVote(peerAddr string, args *rpc.RequestVoteRequest) (*rpc.RequestVoteResponse, error) {
	if rf.dropOutbound(peerAddr) {
		return nil, fmt.Errorf("link to %s is severed (chaos injection)", peerAddr)
	}

	rf.logf("Sending RequestVote to %s for term %d", peerAddr, args.Term)

	conn, err := rf.getConn(peerAddr)
	if err != nil {
		return nil, err
	}
	// Connection is pooled; do not close.

	client := rpc.NewRaftServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()

	return client.RequestVote(ctx, args)
}

// RequestVote is the inbound vote handler.
func (rf *Raft) RequestVote(args *rpc.RequestVoteRequest, reply *rpc.RequestVoteResponse) {
	rf.logf("RequestVote RECEIVED from=%s term=%d", args.CandidateId, args.Term)
	rf.mu.Lock()
	defer rf.mu.Unlock()

	if rf.stopped() || rf.fault != nil || args.CandidateId == "" {
		return
	}
	if args.Term > rf.currentTerm {
		rf.becomeFollowerLocked(args.Term, fmt.Sprintf("higher term %d in RequestVote from %s", args.Term, args.CandidateId))
	}

	reply.Term = rf.currentTerm
	reply.VoteGranted = false

	if rf.fault != nil || args.Term < rf.currentTerm {
		return
	}

	if (rf.votedFor == "" || rf.votedFor == args.CandidateId) && rf.isLogUpToDate(args.LastLogIndex, args.LastLogTerm) {
		rf.votedFor = args.CandidateId
		reply.VoteGranted = true
		rf.setStateLocked(Follower, "granted vote")
		rf.lastHeartbeat = time.Now()

		if err := rf.storage.SaveRaftState(rf.currentTerm, rf.votedFor); err != nil {
			reply.VoteGranted = false
			rf.failLocked(err)
			return
		}

		rf.emitLocked(EventVoteGranted, SeverityInfo,
			fmt.Sprintf("Granted vote to %s for term %d", args.CandidateId, args.Term),
			map[string]any{"candidate": args.CandidateId, "term": args.Term})
	}
}

// isLogUpToDate implements the Raft up-to-date comparison. Caller holds rf.mu.
func (rf *Raft) isLogUpToDate(cIndex, cTerm int32) bool {
	lastIndex, lastTerm := rf.lastLogInfoLocked()
	if cTerm != lastTerm {
		return cTerm > lastTerm
	}
	return cIndex >= lastIndex
}

// runElectionTimer is the main loop that decides when to start an election.
func (rf *Raft) runElectionTimer() {
	rf.logf("Election timer started")
	for {
		timeout := electionTimeoutMin + time.Duration(rand.Int63n(int64(electionTimeoutMax-electionTimeoutMin)))

		select {
		case <-rf.stopCh:
			rf.logf("Election timer stopped")
			return
		case <-time.After(timeout):
		}

		rf.startElectionAfter(timeout)
	}
}

// dropInboundAll reports whether the node is fully isolated by chaos injection.
func (rf *Raft) dropInboundAll() bool {
	return rf.chaos != nil && rf.chaos.Paused()
}
