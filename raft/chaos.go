package raft

import (
	"fmt"
	"sync"
	"time"
)

// ChaosController implements opt-in failure injection.
//
// It is DISABLED by default and only becomes active when the node is started
// with -enable-chaos. When disabled every mutating method returns
// ErrChaosDisabled and no Raft code path is affected.
//
// The injected faults are real, not simulated at the UI layer:
//   - Pause makes the node stop participating in consensus entirely. Inbound
//     RPCs are rejected at the transport layer and no outbound RPCs are sent,
//     which is indistinguishable from a crashed process to its peers.
//   - Partition drops traffic to/from specific peers, so a minority side really
//     does lose quorum and really is unable to commit.
//   - StepDown demotes a leader and holds it back from campaigning long enough
//     for a different node to genuinely win the next election.
type ChaosController struct {
	mu      sync.RWMutex
	enabled bool
	paused  bool
	blocked map[string]bool
}

// ErrChaosDisabled is returned when chaos endpoints are used on a node that was
// not started with -enable-chaos.
var ErrChaosDisabled = fmt.Errorf("chaos injection is disabled on this node (start it with -enable-chaos)")

// NewChaosController creates a controller. enabled comes from the CLI flag.
func NewChaosController(enabled bool) *ChaosController {
	return &ChaosController{
		enabled: enabled,
		blocked: make(map[string]bool),
	}
}

// Enabled reports whether chaos injection is permitted on this node.
func (c *ChaosController) Enabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enabled
}

// Paused reports whether the node is currently simulating a crash.
func (c *ChaosController) Paused() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enabled && c.paused
}

// Blocked reports whether traffic to/from the given token (a peer address or a
// node id) is currently dropped.
func (c *ChaosController) Blocked(token string) bool {
	if token == "" {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.enabled {
		return false
	}
	return c.blocked[token]
}

// BlockedTokens returns the current partition set.
func (c *ChaosController) BlockedTokens() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.blocked))
	for k := range c.blocked {
		out = append(out, k)
	}
	return out
}

func (c *ChaosController) setPaused(p bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled {
		return ErrChaosDisabled
	}
	c.paused = p
	return nil
}

func (c *ChaosController) block(tokens []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled {
		return ErrChaosDisabled
	}
	for _, t := range tokens {
		if t != "" {
			c.blocked[t] = true
		}
	}
	return nil
}

func (c *ChaosController) unblock(tokens []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled {
		return ErrChaosDisabled
	}
	if len(tokens) == 0 {
		c.blocked = make(map[string]bool)
		return nil
	}
	for _, t := range tokens {
		delete(c.blocked, t)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Raft-level chaos operations
// ---------------------------------------------------------------------------

// Chaos exposes the controller (used by the HTTP layer to report status).
func (rf *Raft) Chaos() *ChaosController { return rf.chaos }

// ChaosPause makes this node stop participating in consensus.
func (rf *Raft) ChaosPause() error {
	if err := rf.chaos.setPaused(true); err != nil {
		return err
	}
	rf.mu.Lock()
	// A paused node must not keep claiming leadership.
	if rf.state == Leader {
		rf.setStateLocked(Follower, "paused by chaos injection")
	}
	rf.emitLocked(EventChaos, SeverityWarn, "Node paused by chaos injection (simulating process failure)", nil)
	rf.mu.Unlock()
	return nil
}

// ChaosResume brings a paused node back into the cluster.
func (rf *Raft) ChaosResume() error {
	if err := rf.chaos.setPaused(false); err != nil {
		return err
	}
	rf.mu.Lock()
	// Give the node a fresh election window instead of campaigning instantly.
	rf.lastHeartbeat = time.Now()
	rf.emitLocked(EventChaos, SeverityInfo, "Node resumed; rejoining the cluster", nil)
	rf.mu.Unlock()
	return nil
}

// ChaosPartition severs the link between this node and the given tokens. A
// token may be a peer's Raft address (blocks outbound RPCs) or a peer's node id
// (blocks inbound RPCs), so passing both makes the partition bidirectional from
// a single call.
func (rf *Raft) ChaosPartition(tokens []string) error {
	if err := rf.chaos.block(tokens); err != nil {
		return err
	}
	rf.mu.Lock()
	rf.emitLocked(EventChaos, SeverityWarn,
		fmt.Sprintf("Network partition injected against %v", tokens),
		map[string]any{"peers": tokens})
	rf.mu.Unlock()
	return nil
}

// ChaosHeal removes partitions. Passing no tokens heals every partition.
func (rf *Raft) ChaosHeal(tokens []string) error {
	if err := rf.chaos.unblock(tokens); err != nil {
		return err
	}
	rf.mu.Lock()
	rf.emitLocked(EventChaos, SeverityInfo, "Network partition healed", map[string]any{"peers": tokens})
	rf.mu.Unlock()
	return nil
}

// ChaosStepDown demotes this node from leader and prevents it from campaigning
// for long enough that another node wins the next election.
func (rf *Raft) ChaosStepDown() error {
	if !rf.chaos.Enabled() {
		return ErrChaosDisabled
	}

	rf.mu.Lock()
	defer rf.mu.Unlock()

	if rf.state != Leader {
		return fmt.Errorf("node %s is not the leader (state=%s)", rf.id, rf.state)
	}

	rf.setStateLocked(Follower, "stepped down via chaos injection")
	rf.setLeaderLocked("", "leader stepped down")
	// Hold off campaigning for two full election windows so a peer wins.
	rf.stepDownUntil = time.Now().Add(2 * electionTimeoutMax)
	rf.lastHeartbeat = time.Now()
	rf.emitLocked(EventChaos, SeverityWarn, "Leader stepped down on request", nil)
	return nil
}

// campaignSuppressedLocked reports whether this node must not start an election
// right now. Callers must hold rf.mu.
func (rf *Raft) campaignSuppressedLocked() bool {
	return time.Now().Before(rf.stepDownUntil)
}

// dropOutbound reports whether an RPC to peer should be dropped.
func (rf *Raft) dropOutbound(peer string) bool {
	if rf.chaos == nil {
		return false
	}
	return rf.chaos.Paused() || rf.chaos.Blocked(peer)
}

// dropInbound reports whether an RPC received from the given node id should be
// rejected.
func (rf *Raft) dropInbound(from string) bool {
	if rf.chaos == nil {
		return false
	}
	return rf.chaos.Paused() || rf.chaos.Blocked(from)
}

// RejectsTraffic reports whether the node is currently refusing consensus
// traffic. Used by /health so the dashboard never shows a paused node as OK.
func (rf *Raft) RejectsTraffic() bool {
	return rf.chaos != nil && rf.chaos.Paused()
}
