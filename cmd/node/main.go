package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"

	"distributed-kv-raft/kv"
	"distributed-kv-raft/metrics"
	"distributed-kv-raft/raft"
	"distributed-kv-raft/rpc"
)

// logf is the node's logger. api.go uses it too.
func logf(format string, args ...any) {
	log.Printf(format, args...)
}

// envOr resolves a flag default from the environment.
//
// docker-compose already set DATA_DIR on every node service, but nothing read
// it: the binary took its data directory from a flag only, so the variable was
// decorative and all three containers silently used the compiled-in default.
// Flags still win over the environment, which keeps the scripts working.
func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(v)
	if err != nil {
		log.Printf("ignoring %s=%q: not a boolean", key, v)
		return fallback
	}
	return parsed
}

func main() {
	var (
		nodeID   = flag.String("id", envOr("RAFT_NODE_ID", "node1"), "Node ID. Must match the id the dashboard uses for this node.")
		httpAddr = flag.String("http_addr", envOr("RAFT_HTTP_ADDR", "127.0.0.1:8001"), "HTTP address for the client and dashboard API")
		raftAddr = flag.String("raft_addr", envOr("RAFT_ADDR", "127.0.0.1:9001"), "Raft gRPC listen address")
		// A node listening on a wildcard (:9000, as in Docker) cannot describe
		// itself to peers by that address. The peers dial node1:9000, so that is
		// what has to appear in status output, in the leader's peer table and in
		// the AddPeer self-check — otherwise the dashboard cannot match a peer
		// entry back to the node it belongs to.
		advertiseAddr = flag.String("advertise_addr", envOr("RAFT_ADVERTISE_ADDR", ""),
			"Raft address other nodes use to reach this one. Defaults to -raft_addr; set it when -raft_addr is a wildcard such as :9000.")
		peersFlag   = flag.String("peers", envOr("RAFT_PEERS", ""), "Comma-separated Raft addresses of the other nodes")
		dataDir     = flag.String("data_dir", envOr("DATA_DIR", "data"), "Directory for this node's bbolt database")
		enableChaos = flag.Bool("enable-chaos", envBool("ENABLE_CHAOS", false),
			"Enable the /chaos/* failure-injection endpoints. Off by default: these endpoints really do stop consensus participation, so they must never be reachable by accident.")
	)
	flag.Parse()

	// Go stops parsing flags at the first non-flag argument and leaves the rest
	// in flag.Args() without complaint, so a stray argument silently demotes
	// every flag after it to its default. That is exactly what docker-compose
	// did for a long time: its `command:` repeated ./raft-node on top of the
	// image ENTRYPOINT, so argv[1] was a non-flag argument and all three nodes
	// booted with the same id and no peers. Refuse to start instead.
	if extra := flag.Args(); len(extra) > 0 {
		log.Fatalf("unexpected non-flag argument %q; flags after it would be ignored. "+
			"If this came from docker-compose, drop the binary name from `command:` — the image already sets ENTRYPOINT.",
			extra[0])
	}

	advertised := strings.TrimSpace(*advertiseAddr)
	if advertised == "" {
		advertised = *raftAddr
	}

	var peers []string
	for _, p := range strings.Split(*peersFlag, ",") {
		if p = strings.TrimSpace(p); p != "" {
			peers = append(peers, p)
		}
	}

	lis, err := net.Listen("tcp", *raftAddr)
	if err != nil {
		log.Fatalf("failed to listen on raft addr %s: %v", *raftAddr, err)
	}
	httpListener, err := net.Listen("tcp", *httpAddr)
	if err != nil {
		lis.Close()
		log.Fatalf("failed to listen on HTTP address %s: %v", *httpAddr, err)
	}

	m := metrics.NewRaftMetrics(*nodeID)
	store := kv.NewStore()
	store.SetMetrics(m)

	sm := &stateMachine{store: store}

	// The state machine is applied synchronously from the Raft apply loop, so
	// rf.lastApplied only advances once the store actually reflects the entry.
	// That is what makes WaitForApplied (and therefore the write latency the
	// dashboard shows) mean something.
	rf, err := raft.NewRaftWithOptions(*nodeID, peers, nil, raft.Options{
		DataDir:      *dataDir,
		ChaosEnabled: *enableChaos,
		RaftAddr:     advertised,
		HTTPAddr:     *httpAddr,
		Apply:        sm.apply, Restore: store.Restore, Capture: store.Serialize,
	})
	if err != nil {
		log.Fatalf("failed to start raft node %s: %v", *nodeID, err)
	}
	rf.SetMetrics(m)

	if *enableChaos {
		log.Printf("[%s] chaos injection ENABLED (/chaos/* endpoints are live)", *nodeID)
	}

	// ---- gRPC transport for Raft RPCs ----
	grpcServer := grpc.NewServer()
	rpc.RegisterRaftServiceServer(grpcServer, &RaftServer{rf: rf})
	go func() {
		log.Printf("[%s] Raft gRPC listening on %s (advertised to peers as %s)", *nodeID, *raftAddr, advertised)
		if err := grpcServer.Serve(lis); err != nil {
			log.Printf("[%s] raft gRPC server stopped: %v", *nodeID, err)
		}
	}()

	// ---- HTTP API for clients, the dashboard and Prometheus ----
	httpServer := &http.Server{
		Addr:    *httpAddr,
		Handler: newAPI(rf, store, m).routes(),
		// No write timeout: /api/events/stream is a long-lived SSE connection
		// and any deadline here would sever it mid-stream.
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10,
	}
	go func() {
		log.Printf("[%s] HTTP API listening on %s", *nodeID, *httpAddr)
		if err := httpServer.Serve(httpListener); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[%s] http server failed: %v", *nodeID, err)
		}
	}()

	// ---- Graceful shutdown ----
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh
	log.Printf("[%s] shutdown signal received", *nodeID)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("[%s] http shutdown: %v", *nodeID, err)
	}
	grpcServer.GracefulStop()
	rf.Shutdown()
	if err := rf.Close(); err != nil {
		log.Printf("[%s] error closing raft storage: %v", *nodeID, err)
	}
	log.Printf("[%s] stopped cleanly", *nodeID)
}

// stateMachine is the deterministic state machine Raft replicates into.
type stateMachine struct {
	store *kv.Store
}

// apply executes one committed command. Commands are space-delimited:
//
//	SET <key> <value...>
//	DELETE <key>
//	NOOP
//

func (sm *stateMachine) apply(entry *rpc.LogEntry) {
	if entry.Command == "NOOP" {
		return
	}
	parts := strings.SplitN(entry.Command, " ", 3)
	if len(parts) < 2 {
		log.Printf("apply: ignoring malformed command at index %d", entry.Index)
		return
	}

	switch strings.ToUpper(parts[0]) {
	case "SET":
		if len(parts) < 3 {
			log.Printf("apply: SET without a value at index %d", entry.Index)
			return
		}
		sm.store.Set(parts[1], parts[2])

	case "DELETE":
		sm.store.Delete(parts[1])

	default:
		log.Printf("apply: unknown command verb at index %d: %q", entry.Index, parts[0])
	}
}

// publishMetrics refreshes the gauges that describe a *level* rather than an
// event. Counters and histograms are not touched here — they are incremented at
// their real call sites inside the raft and kv packages, which is what makes
// `rate()` queries over them meaningful.
func publishMetrics(m *metrics.RaftMetrics, rf *raft.Raft, store *kv.Store) {
	st := rf.Status()

	m.CurrentTerm.Set(float64(st.Term))
	m.LogSize.Set(float64(st.LastLogIndex))
	m.LastAppliedIndex.Set(float64(st.LastApplied))
	m.CommitIndex.Set(float64(st.CommitIndex))
	m.LastIncludedIndex.Set(float64(st.LastIncludedIndex))

	m.SetRaftState(st.State)
	m.SetIsLeader(st.IsLeader)
	if st.IsLeader {
		m.LeaderID.Set(1)
	} else {
		m.LeaderID.Set(0)
	}

	m.SetKVStoreKeys(store.Count())

	// Replication lag is only observable from the leader; a follower has no
	// matchIndex table, so publishing anything from one would be invented.
	if st.IsLeader {
		for _, p := range st.Peers {
			m.SetReplicationLag(p.Address, float64(p.Lag))
		}
	}
}

// RaftServer adapts the Raft node to the generated gRPC service.
type RaftServer struct {
	rpc.UnimplementedRaftServiceServer
	rf *raft.Raft
}

func (s *RaftServer) RequestVote(ctx context.Context, req *rpc.RequestVoteRequest) (*rpc.RequestVoteResponse, error) {
	return s.rf.HandleRequestVote(req)
}

func (s *RaftServer) AppendEntries(ctx context.Context, req *rpc.AppendEntriesRequest) (*rpc.AppendEntriesResponse, error) {
	return s.rf.HandleAppendEntries(req)
}

func (s *RaftServer) InstallSnapshot(ctx context.Context, req *rpc.InstallSnapshotRequest) (*rpc.InstallSnapshotResponse, error) {
	return s.rf.ReceiveSnapshot(req)
}
