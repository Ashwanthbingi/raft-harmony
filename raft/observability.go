package raft

import (
	"strings"
	"time"
)

// This file is the single source of truth for everything the dashboard shows
// about a Raft node. Every field is read straight out of live Raft state — none
// of it is estimated, defaulted to a pleasant value, or synthesised for display.
// Where a value genuinely cannot be known from this node's vantage point, the
// field says so explicitly (see Quorum below) rather than guessing.

// QuorumState is a deliberate tri-state. A follower cannot observe peer
// reachability — it sends no RPCs — so reporting "yes" from a follower would be
// a guess. "unknown" is the honest answer in that case.
const (
	QuorumYes     = "yes"
	QuorumNo      = "no"
	QuorumUnknown = "unknown"
)

// PeerStatus is the observed replication state for one peer.
type PeerStatus struct {
	Address             string  `json:"address"`
	NextIndex           int32   `json:"nextIndex"`
	MatchIndex          int32   `json:"matchIndex"`
	Lag                 int32   `json:"lag"`
	Reachable           bool    `json:"reachable"`
	EverContacted       bool    `json:"everContacted"`
	LastContactMsAgo    int64   `json:"lastContactMsAgo"`
	LastRTTMs           float64 `json:"lastRttMs"`
	AppendEntriesSent   uint64  `json:"appendEntriesSent"`
	AppendEntriesFailed uint64  `json:"appendEntriesFailed"`
	EntriesReplicated   uint64  `json:"entriesReplicated"`
	VotesRequested      uint64  `json:"votesRequested"`
	VotesGranted        uint64  `json:"votesGranted"`
	Blocked             bool    `json:"blocked"`
}

// ChaosStatus reports the failure-injection configuration of this node.
type ChaosStatus struct {
	Enabled      bool     `json:"enabled"`
	Paused       bool     `json:"paused"`
	BlockedPeers []string `json:"blockedPeers"`
}

// RaftStatus is the full, live Raft state of one node.
type RaftStatus struct {
	NodeID   string `json:"nodeId"`
	RaftAddr string `json:"raftAddr"`
	HTTPAddr string `json:"httpAddr"`

	State    string `json:"state"`
	IsLeader bool   `json:"isLeader"`
	Term     int32  `json:"term"`
	VotedFor string `json:"votedFor"`
	LeaderID string `json:"leaderId"`

	CommitIndex       int32 `json:"commitIndex"`
	LastApplied       int32 `json:"lastApplied"`
	LastLogIndex      int32 `json:"lastLogIndex"`
	LastLogTerm       int32 `json:"lastLogTerm"`
	InMemoryLogLength int   `json:"inMemoryLogLength"`
	LastIncludedIndex int32 `json:"lastIncludedIndex"`
	LastIncludedTerm  int32 `json:"lastIncludedTerm"`
	PendingApply      int   `json:"pendingApply"`

	ElectionsStarted        uint64 `json:"electionsStarted"`
	ElectionsWon            uint64 `json:"electionsWon"`
	LeaderChanges           uint64 `json:"leaderChanges"`
	TermChanges             uint64 `json:"termChanges"`
	MsSinceLeaderChange     int64  `json:"msSinceLeaderChange"`
	MsSinceLeaderContact    int64  `json:"msSinceLeaderContact"`
	ElectionTimeoutMinMs    int64  `json:"electionTimeoutMinMs"`
	ElectionTimeoutMaxMs    int64  `json:"electionTimeoutMaxMs"`
	HeartbeatIntervalMs     int64  `json:"heartbeatIntervalMs"`
	CampaignSuppressedUntil string `json:"campaignSuppressedUntil,omitempty"`

	ClusterSize int          `json:"clusterSize"`
	QuorumSize  int          `json:"quorumSize"`
	Quorum      string       `json:"quorum"`
	Peers       []PeerStatus `json:"peers"`

	UptimeSeconds  float64     `json:"uptimeSeconds"`
	EventsLastSeq  uint64      `json:"eventsLastSeq"`
	EventListeners int         `json:"eventListeners"`
	Chaos          ChaosStatus `json:"chaos"`
}

// Status snapshots the node's live Raft state.
func (rf *Raft) Status() RaftStatus {
	rf.mu.Lock()
	defer rf.mu.Unlock()

	lastLogIndex, lastLogTerm := rf.lastLogInfoLocked()
	clusterSize := len(rf.peers) + 1
	quorumSize := clusterSize/2 + 1

	peers := make([]PeerStatus, 0, len(rf.peers))
	reachableCount := 0
	for _, addr := range rf.peers {
		ps := rf.statsFor(addr)

		lastContact := int64(-1)
		if !ps.lastContact.IsZero() {
			lastContact = time.Since(ps.lastContact).Milliseconds()
		}

		// A peer with no successful contact within a few heartbeats is down,
		// regardless of what the last RPC reported.
		reachable := ps.reachable
		if reachable && !ps.lastContact.IsZero() && time.Since(ps.lastContact) > peerUnreachableAfter {
			reachable = false
		}
		if reachable {
			reachableCount++
		}

		peers = append(peers, PeerStatus{
			Address:             addr,
			NextIndex:           rf.nextIndex[addr],
			MatchIndex:          rf.matchIndex[addr],
			Lag:                 lastLogIndex - rf.matchIndex[addr],
			Reachable:           reachable,
			EverContacted:       ps.everContacted,
			LastContactMsAgo:    lastContact,
			LastRTTMs:           float64(ps.lastRTT.Microseconds()) / 1000.0,
			AppendEntriesSent:   ps.appendSent,
			AppendEntriesFailed: ps.appendFailed,
			EntriesReplicated:   ps.entriesReplicated,
			VotesRequested:      ps.votesRequested,
			VotesGranted:        ps.votesGranted,
			Blocked:             rf.chaos != nil && rf.chaos.Blocked(addr),
		})
	}

	msSinceContact := time.Since(rf.lastHeartbeat).Milliseconds()

	// Quorum determination, honestly scoped to what this node can observe.
	quorum := QuorumUnknown
	switch {
	case rf.chaos != nil && rf.chaos.Paused():
		quorum = QuorumNo
	case clusterSize == 1:
		quorum = QuorumYes
	case rf.state == Leader:
		if reachableCount+1 >= quorumSize {
			quorum = QuorumYes
		} else {
			quorum = QuorumNo
		}
	}

	var suppressed string
	if time.Now().Before(rf.stepDownUntil) {
		suppressed = rf.stepDownUntil.UTC().Format(time.RFC3339Nano)
	}

	var chaosStatus ChaosStatus
	if rf.chaos != nil {
		chaosStatus = ChaosStatus{
			Enabled:      rf.chaos.Enabled(),
			Paused:       rf.chaos.Paused(),
			BlockedPeers: rf.chaos.BlockedTokens(),
		}
	}
	if chaosStatus.BlockedPeers == nil {
		chaosStatus.BlockedPeers = []string{}
	}

	var lastSeq uint64
	var listeners int
	if rf.events != nil {
		lastSeq = rf.events.LastSeq()
		listeners = rf.events.SubscriberCount()
	}

	msSinceLeaderChange := int64(-1)
	if !rf.lastLeaderChange.IsZero() {
		msSinceLeaderChange = time.Since(rf.lastLeaderChange).Milliseconds()
	}

	return RaftStatus{
		NodeID:   rf.id,
		RaftAddr: rf.raftAddr,
		HTTPAddr: rf.httpAddr,

		State:    rf.state.String(),
		IsLeader: rf.state == Leader,
		Term:     rf.currentTerm,
		VotedFor: rf.votedFor,
		LeaderID: rf.leaderId,

		CommitIndex:       rf.commitIndex,
		LastApplied:       rf.lastApplied,
		LastLogIndex:      lastLogIndex,
		LastLogTerm:       lastLogTerm,
		InMemoryLogLength: len(rf.log),
		LastIncludedIndex: rf.lastIncludedIndex,
		LastIncludedTerm:  rf.lastIncludedTerm,
		PendingApply:      len(rf.applyQueue),

		ElectionsStarted:        rf.electionsStarted,
		ElectionsWon:            rf.electionsWon,
		LeaderChanges:           rf.leaderChanges,
		TermChanges:             rf.termChanges,
		MsSinceLeaderChange:     msSinceLeaderChange,
		MsSinceLeaderContact:    msSinceContact,
		ElectionTimeoutMinMs:    electionTimeoutMin.Milliseconds(),
		ElectionTimeoutMaxMs:    electionTimeoutMax.Milliseconds(),
		HeartbeatIntervalMs:     heartbeatInterval.Milliseconds(),
		CampaignSuppressedUntil: suppressed,

		ClusterSize: clusterSize,
		QuorumSize:  quorumSize,
		Quorum:      quorum,
		Peers:       peers,

		UptimeSeconds:  time.Since(rf.startTime).Seconds(),
		EventsLastSeq:  lastSeq,
		EventListeners: listeners,
		Chaos:          chaosStatus,
	}
}

// LogEntryView is one log entry, decoded for display.
type LogEntryView struct {
	Index     int32  `json:"index"`
	Term      int32  `json:"term"`
	Command   string `json:"command"`
	Op        string `json:"op"`
	Key       string `json:"key"`
	Value     string `json:"value"`
	Committed bool   `json:"committed"`
	Applied   bool   `json:"applied"`
}

// LogPage is a window onto the replicated log.
type LogPage struct {
	NodeID            string         `json:"nodeId"`
	Entries           []LogEntryView `json:"entries"`
	FirstIndex        int32          `json:"firstIndex"`
	LastIndex         int32          `json:"lastIndex"`
	CommitIndex       int32          `json:"commitIndex"`
	LastApplied       int32          `json:"lastApplied"`
	LastIncludedIndex int32          `json:"lastIncludedIndex"`
	TotalInMemory     int            `json:"totalInMemory"`
	Truncated         bool           `json:"truncated"`
}

// LogView returns the tail of the in-memory log. Entries below
// lastIncludedIndex have been compacted and are genuinely unavailable — the
// Truncated flag says so instead of padding the response with placeholders.
func (rf *Raft) LogView(limit int) LogPage {
	if limit <= 0 {
		limit = 100
	}

	rf.mu.Lock()
	defer rf.mu.Unlock()

	entries := rf.log
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}

	views := make([]LogEntryView, 0, len(entries))
	for _, e := range entries {
		op, key, value := decodeCommand(e.Command)
		views = append(views, LogEntryView{
			Index:     e.Index,
			Term:      e.Term,
			Command:   e.Command,
			Op:        op,
			Key:       key,
			Value:     value,
			Committed: e.Index <= rf.commitIndex,
			Applied:   e.Index <= rf.lastApplied,
		})
	}

	first := rf.lastIncludedIndex + 1
	if len(views) > 0 {
		first = views[0].Index
	}

	return LogPage{
		NodeID:            rf.id,
		Entries:           views,
		FirstIndex:        first,
		LastIndex:         rf.lastIncludedIndex + int32(len(rf.log)),
		CommitIndex:       rf.commitIndex,
		LastApplied:       rf.lastApplied,
		LastIncludedIndex: rf.lastIncludedIndex,
		TotalInMemory:     len(rf.log),
		Truncated:         rf.lastIncludedIndex > 0,
	}
}

// StorageInfo describes the node's durable state. SizeBytes is the real size of
// the bbolt file on disk — the only disk figure this process can measure
// without pulling in a system-stats dependency.
type StorageInfo struct {
	Path              string `json:"path"`
	SizeBytes         int64  `json:"sizeBytes"`
	PersistedEntries  int32  `json:"persistedEntries"`
	PersistedTerm     int32  `json:"persistedTerm"`
	PersistedVotedFor string `json:"persistedVotedFor"`
}

// StorageInfo returns the durable-state summary for this node.
func (rf *Raft) StorageInfo() (StorageInfo, error) {
	return rf.storage.stats()
}

// decodeCommand splits a replicated command into its parts for display.
// Commands are produced by cmd/node: "SET k v", "DELETE k",
// "MEMBERSHIP id addr action".
func decodeCommand(cmd string) (op, key, value string) {
	parts := strings.SplitN(cmd, " ", 3)
	if len(parts) == 0 {
		return "", "", ""
	}
	op = parts[0]
	if len(parts) > 1 {
		key = parts[1]
	}
	if len(parts) > 2 {
		value = parts[2]
	}
	return op, key, value
}
