package raft

import (
	"sync"
	"time"
)

// EventType classifies a cluster event. These are the only event types the
// dashboard knows about; every one of them is emitted from a real code path in
// this package (or from cmd/node for state-machine events).
type EventType string

const (
	EventStateChange       EventType = "state_change"
	EventTermChange        EventType = "term_change"
	EventLeaderChange      EventType = "leader_change"
	EventElectionStarted   EventType = "election_started"
	EventElectionWon       EventType = "election_won"
	EventVoteGranted       EventType = "vote_granted"
	EventVoteReceived      EventType = "vote_received"
	EventReplication       EventType = "replication"
	EventReplicationFailed EventType = "replication_failed"
	EventCommit            EventType = "commit"
	EventApply             EventType = "apply"
	EventPeerUp            EventType = "peer_up"
	EventPeerDown          EventType = "peer_down"
	EventSnapshotCreated   EventType = "snapshot_created"
	EventSnapshotInstalled EventType = "snapshot_installed"
	EventMembership        EventType = "membership_change"
	EventClientWrite       EventType = "client_write"
	EventChaos             EventType = "chaos"
	EventNodeStarted       EventType = "node_started"
)

// Severity levels used by the dashboard for colouring.
const (
	SeverityInfo    = "info"
	SeveritySuccess = "success"
	SeverityWarn    = "warn"
	SeverityError   = "error"
)

// Event is a single observed occurrence inside a Raft node. Events are never
// synthesised for display purposes — each one corresponds to something the node
// actually did.
type Event struct {
	Seq       uint64         `json:"seq"`
	Timestamp time.Time      `json:"timestamp"`
	NodeID    string         `json:"nodeId"`
	Type      EventType      `json:"type"`
	Severity  string         `json:"severity"`
	Message   string         `json:"message"`
	Term      int32          `json:"term"`
	Fields    map[string]any `json:"fields,omitempty"`
}

// EventLog is a bounded in-memory ring buffer of events plus a fan-out to live
// subscribers (used by the SSE endpoint). It has its own mutex and never calls
// back into Raft, so it is safe to Emit while holding rf.mu.
type EventLog struct {
	mu       sync.RWMutex
	nodeID   string
	capacity int
	buf      []Event
	seq      uint64

	nextSub int
	subs    map[int]chan Event
}

// NewEventLog creates an event log retaining up to capacity events.
func NewEventLog(nodeID string, capacity int) *EventLog {
	if capacity <= 0 {
		capacity = 512
	}
	return &EventLog{
		nodeID:   nodeID,
		capacity: capacity,
		buf:      make([]Event, 0, capacity),
		subs:     make(map[int]chan Event),
	}
}

// Emit appends an event and fans it out to live subscribers. It never blocks:
// a subscriber whose buffer is full simply misses the event (the dashboard
// re-syncs from /api/events on reconnect).
func (el *EventLog) Emit(t EventType, severity string, term int32, message string, fields map[string]any) Event {
	if el == nil {
		return Event{}
	}

	el.mu.Lock()
	el.seq++
	ev := Event{
		Seq:       el.seq,
		Timestamp: time.Now().UTC(),
		NodeID:    el.nodeID,
		Type:      t,
		Severity:  severity,
		Message:   message,
		Term:      term,
		Fields:    fields,
	}

	if len(el.buf) >= el.capacity {
		copy(el.buf, el.buf[1:])
		el.buf[len(el.buf)-1] = ev
	} else {
		el.buf = append(el.buf, ev)
	}

	// Send while holding the same lock used by Unsubscribe to close channels.
	// Nonblocking delivery preserves sequence order without waiting for a browser.
	for _, ch := range el.subs {
		select {
		case ch <- ev:
		default:
			// Subscriber is not keeping up; drop rather than stall Raft.
		}
	}

	el.mu.Unlock()
	return ev
}

// Recent returns up to limit events with Seq > sinceSeq, oldest first.
func (el *EventLog) Recent(limit int, sinceSeq uint64) []Event {
	if el == nil {
		return nil
	}
	el.mu.RLock()
	defer el.mu.RUnlock()

	out := make([]Event, 0, len(el.buf))
	for _, ev := range el.buf {
		if ev.Seq > sinceSeq {
			out = append(out, ev)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// LastSeq returns the sequence number of the most recent event.
func (el *EventLog) LastSeq() uint64 {
	if el == nil {
		return 0
	}
	el.mu.RLock()
	defer el.mu.RUnlock()
	return el.seq
}

// Subscribe registers a live listener. The caller must call Unsubscribe with
// the returned id when done.
func (el *EventLog) Subscribe(buffer int) (int, <-chan Event) {
	if buffer <= 0 {
		buffer = 64
	}
	el.mu.Lock()
	defer el.mu.Unlock()

	el.nextSub++
	id := el.nextSub
	ch := make(chan Event, buffer)
	el.subs[id] = ch
	return id, ch
}

// Unsubscribe removes a live listener and closes its channel.
func (el *EventLog) Unsubscribe(id int) {
	el.mu.Lock()
	defer el.mu.Unlock()

	if ch, ok := el.subs[id]; ok {
		delete(el.subs, id)
		close(ch)
	}
}

// SubscriberCount reports how many live listeners are attached.
func (el *EventLog) SubscriberCount() int {
	el.mu.RLock()
	defer el.mu.RUnlock()
	return len(el.subs)
}

// Events exposes this node's event log.
func (rf *Raft) Events() *EventLog { return rf.events }

// emitLocked records an event. Safe to call while holding rf.mu.
func (rf *Raft) emitLocked(t EventType, severity string, message string, fields map[string]any) {
	if rf.events == nil {
		return
	}
	rf.events.Emit(t, severity, rf.currentTerm, message, fields)
}
