package raft

// Membership is static: showing replication observations must not mutate the voter set.
func (rf *Raft) GetMembershipInfo() map[string]any {
	status := rf.Status()
	return map[string]any{"node_id": rf.id, "peers": status.Peers, "confirmed_count": len(status.Peers), "majority": status.QuorumSize, "quorum": status.Quorum, "mode": "static"}
}
