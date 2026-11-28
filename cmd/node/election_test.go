package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"distributed-kv-raft/raft"
	"distributed-kv-raft/rpc"
	"google.golang.org/grpc"
)

func TestSimultaneousElectionsAndDelayedRPCs(t *testing.T) {
	votesReady := make(chan struct{})
	var release sync.Once
	unblock := func() { release.Do(func() { close(votesReady) }) }
	defer unblock()
	intercept := func(ctx context.Context, request any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if info.FullMethod == rpc.RaftService_RequestVote_FullMethodName {
			select {
			case <-votesReady:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		timer := time.NewTimer(75 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			return handler(ctx, request)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cluster := newTestClusterWithTransport(t, 3, false, intercept)
	var campaigns sync.WaitGroup
	for _, member := range cluster.nodes {
		campaigns.Go(member.raftNode().StartElection)
	}
	campaigns.Wait()
	for _, member := range cluster.nodes {
		status := member.status()
		if status.Term != 1 || status.IsLeader || status.VotedFor != member.id {
			t.Fatalf("expected a first-term split vote, got %s term %d vote %q", status.State, status.Term, status.VotedFor)
		}
	}
	unblock()
	leader := cluster.waitForLeader(electionBudget)
	if leader.status().Term < 2 {
		t.Fatal("split vote produced a leader without a new term")
	}
	cluster.write(leader, "delayed-election", "committed")
	cluster.waitForKey(cluster.nodes, "delayed-election", "committed", convergeBudget)
	winners := make(map[int32]string)
	for _, member := range cluster.nodes {
		for _, event := range member.raftNode().Events().Recent(0, 0) {
			if event.Type != raft.EventElectionWon {
				continue
			}
			if previous, ok := winners[event.Term]; ok && previous != member.id {
				t.Fatalf("two winners in term %d: %s and %s", event.Term, previous, member.id)
			}
			winners[event.Term] = member.id
		}
	}
	if len(winners) == 0 {
		t.Fatal("no election victory observed")
	}
}
