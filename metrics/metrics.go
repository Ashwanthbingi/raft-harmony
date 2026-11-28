package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// RaftMetrics holds all Prometheus metrics for Raft consensus.
//
// Every metric declared here MUST have at least one call site that moves it.
// If you add a metric, add the Record*/Set* helper below it and wire that
// helper into the code path that actually produces the value. A metric that is
// registered but never incremented is worse than no metric at all: Prometheus
// will happily serve a permanent zero and dashboards will look healthy.
type RaftMetrics struct {
	// registry is this node's private registry. Using a per-node registry
	// (instead of prometheus.DefaultRegisterer) lets multiple Raft nodes run
	// inside a single process — which the integration tests do — without
	// tripping duplicate-registration panics.
	registry *prometheus.Registry

	// State metrics
	CurrentTerm prometheus.Gauge
	LeaderID    prometheus.Gauge
	RaftState   prometheus.GaugeVec

	// Log metrics
	LogSize              prometheus.Gauge
	LastAppliedIndex     prometheus.Gauge
	CommitIndex          prometheus.Gauge
	LastIncludedIndex    prometheus.Gauge
	ReplicationLag       prometheus.GaugeVec
	LogEntriesReplicated prometheus.CounterVec

	// Election metrics
	ElectionsTotal   prometheus.Counter
	ElectionDuration prometheus.Histogram
	TermChanges      prometheus.Counter
	LeaderChanges    prometheus.Counter

	// RPC metrics
	AppendEntriesTotal   prometheus.CounterVec
	AppendEntriesLatency prometheus.HistogramVec
	AppendEntriesFailed  prometheus.CounterVec
	RequestVoteTotal     prometheus.CounterVec
	RequestVoteLatency   prometheus.HistogramVec
	RequestVoteFailed    prometheus.CounterVec
	InstallSnapshotTotal prometheus.CounterVec

	// Snapshot metrics
	SnapshotGenerated   prometheus.Counter
	SnapshotSize        prometheus.Histogram
	SnapshotDuration    prometheus.Histogram
	SnapshotInstalled   prometheus.Counter
	LogEntriesTruncated prometheus.Counter

	// KV Store metrics
	KVStoreKeys        prometheus.Gauge
	KVOperationsTotal  prometheus.CounterVec
	KVOperationsFailed prometheus.CounterVec
	KVLatency          prometheus.HistogramVec
}

// NewRaftMetrics creates and registers all Raft metrics on a private registry.
func NewRaftMetrics(nodeID string) *RaftMetrics {
	m := &RaftMetrics{
		registry: prometheus.NewRegistry(),

		// State metrics
		CurrentTerm: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "raft_current_term",
			Help:        "Current term of the Raft node",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		LeaderID: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "raft_leader_id",
			Help:        "1 if this node is the current leader, 0 otherwise",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		RaftState: *prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name:        "raft_state",
				Help:        "Current state of the Raft node (1 for the active state, 0 for the others)",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"state"},
		),

		// Log metrics
		LogSize: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "raft_log_size",
			Help:        "Total log size (snapshot + in-memory entries)",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		LastAppliedIndex: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "raft_last_applied_index",
			Help:        "Index of the last applied log entry",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		CommitIndex: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "raft_commit_index",
			Help:        "Index of the commit index",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		LastIncludedIndex: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "raft_last_included_index",
			Help:        "Index of the last entry included in snapshot",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		ReplicationLag: *prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name:        "raft_replication_lag",
				Help:        "Replication lag for each follower (entries behind the leader)",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"peer_id"},
		),

		LogEntriesReplicated: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "raft_log_entries_replicated_total",
				Help:        "Total log entries successfully replicated to peers",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"peer_id"},
		),

		// Election metrics
		ElectionsTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "raft_elections_total",
			Help:        "Total number of elections started by this node",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		ElectionDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:        "raft_election_duration_seconds",
			Help:        "Time from starting an election to winning it, in seconds",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
			Buckets:     []float64{.01, .05, .1, .5, 1, 2, 5},
		}),

		TermChanges: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "raft_term_changes_total",
			Help:        "Total number of term changes observed by this node",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		LeaderChanges: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "raft_leader_changes_total",
			Help:        "Total number of leader changes observed by this node",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		// RPC metrics
		AppendEntriesTotal: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "raft_append_entries_total",
				Help:        "Total AppendEntries RPC calls issued by this node",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"peer_id"},
		),

		AppendEntriesLatency: *prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:        "raft_append_entries_latency_seconds",
				Help:        "AppendEntries RPC latency in seconds",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
				Buckets:     []float64{.001, .01, .05, .1, .5, 1},
			},
			[]string{"peer_id"},
		),

		AppendEntriesFailed: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "raft_append_entries_failed_total",
				Help:        "Total failed AppendEntries RPC calls",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"peer_id"},
		),

		RequestVoteTotal: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "raft_request_vote_total",
				Help:        "Total RequestVote RPC calls issued by this node",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"peer_id"},
		),

		RequestVoteLatency: *prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:        "raft_request_vote_latency_seconds",
				Help:        "RequestVote RPC latency in seconds",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
				Buckets:     []float64{.001, .01, .05, .1, .5, 1},
			},
			[]string{"peer_id"},
		),

		RequestVoteFailed: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "raft_request_vote_failed_total",
				Help:        "Total failed RequestVote RPC calls",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"peer_id"},
		),

		InstallSnapshotTotal: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "raft_install_snapshot_total",
				Help:        "Total InstallSnapshot RPC calls issued by this node",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"peer_id"},
		),

		// Snapshot metrics
		SnapshotGenerated: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "raft_snapshots_generated_total",
			Help:        "Total snapshots generated",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		SnapshotSize: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:        "raft_snapshot_size_bytes",
			Help:        "Snapshot size in bytes",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
			Buckets: []float64{
				1024,             // 1 KB
				10 * 1024,        // 10 KB
				100 * 1024,       // 100 KB
				1024 * 1024,      // 1 MB
				10 * 1024 * 1024, // 10 MB
			},
		}),

		SnapshotDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:        "raft_snapshot_duration_seconds",
			Help:        "Snapshot generation duration in seconds",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
			Buckets:     []float64{.01, .05, .1, .5, 1, 5},
		}),

		SnapshotInstalled: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "raft_snapshots_installed_total",
			Help:        "Total snapshots installed",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		LogEntriesTruncated: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "raft_log_entries_truncated_total",
			Help:        "Total log entries discarded by snapshot compaction",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		// KV Store metrics
		KVStoreKeys: prometheus.NewGauge(prometheus.GaugeOpts{
			Name:        "kv_store_keys",
			Help:        "Number of keys currently held by the state machine",
			ConstLabels: prometheus.Labels{"node_id": nodeID},
		}),

		KVOperationsTotal: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "kv_operations_total",
				Help:        "Total KV store operations that completed successfully",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"operation"},
		),

		// prometheus-rules.yml has always alerted on
		// rate(kv_operations_failed_total[5m]) > 0, but no such metric was ever
		// registered, so the alert could not fire no matter how many requests
		// the cluster refused. The counter now exists and is incremented at the
		// point each request is actually rejected.
		KVOperationsFailed: *prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Name:        "kv_operations_failed_total",
				Help:        "KV store operations rejected or failed, by reason",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
			},
			[]string{"operation", "reason"},
		),

		KVLatency: *prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Name:        "kv_operation_latency_seconds",
				Help:        "KV store operation latency in seconds",
				ConstLabels: prometheus.Labels{"node_id": nodeID},
				Buckets:     []float64{.0001, .001, .01, .05, .1, .5},
			},
			[]string{"operation"},
		),
	}

	m.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.CurrentTerm,
		m.LeaderID,
		&m.RaftState,
		m.LogSize,
		m.LastAppliedIndex,
		m.CommitIndex,
		m.LastIncludedIndex,
		&m.ReplicationLag,
		&m.LogEntriesReplicated,
		m.ElectionsTotal,
		m.ElectionDuration,
		m.TermChanges,
		m.LeaderChanges,
		&m.AppendEntriesTotal,
		&m.AppendEntriesLatency,
		&m.AppendEntriesFailed,
		&m.RequestVoteTotal,
		&m.RequestVoteLatency,
		&m.RequestVoteFailed,
		&m.InstallSnapshotTotal,
		m.SnapshotGenerated,
		m.SnapshotSize,
		m.SnapshotDuration,
		m.SnapshotInstalled,
		m.LogEntriesTruncated,
		m.KVStoreKeys,
		&m.KVOperationsTotal,
		&m.KVOperationsFailed,
		&m.KVLatency,
	)

	// Initialise the state gauge so `raft_state` exists from boot rather than
	// appearing only after the first transition.
	m.SetRaftState("Follower")

	return m
}

// Registry exposes this node's registry so the HTTP layer can serve exactly
// these metrics on /metrics.
func (m *RaftMetrics) Registry() *prometheus.Registry { return m.registry }

// ---------------------------------------------------------------------------
// Instrumentation helpers. Each one is called from the code path that actually
// performs the corresponding work — see raft/election.go, raft/log.go,
// raft/raft.go and kv/store.go.
// ---------------------------------------------------------------------------

// RecordGetMetrics records a GET against the state machine.
func (m *RaftMetrics) RecordGetMetrics(latency float64) {
	m.KVOperationsTotal.WithLabelValues("GET").Inc()
	m.KVLatency.WithLabelValues("GET").Observe(latency)
}

// RecordSetMetrics records a SET applied to the state machine.
func (m *RaftMetrics) RecordSetMetrics(latency float64) {
	m.KVOperationsTotal.WithLabelValues("SET").Inc()
	m.KVLatency.WithLabelValues("SET").Observe(latency)
}

// RecordDeleteMetrics records a DELETE applied to the state machine.
func (m *RaftMetrics) RecordDeleteMetrics(latency float64) {
	m.KVOperationsTotal.WithLabelValues("DELETE").Inc()
	m.KVLatency.WithLabelValues("DELETE").Observe(latency)
}

// SetKVStoreKeys publishes the current key count.
func (m *RaftMetrics) SetKVStoreKeys(n int) { m.KVStoreKeys.Set(float64(n)) }

// RecordKVFailure records a client operation the node refused or could not
// complete. `reason` is the same machine-readable code the HTTP API returns to
// the dashboard (NOT_LEADER, NO_QUORUM, APPLY_TIMEOUT, ...), so a spike in the
// alert can be traced straight to the error the user saw.
func (m *RaftMetrics) RecordKVFailure(operation, reason string) {
	m.KVOperationsFailed.WithLabelValues(operation, reason).Inc()
}

// RecordElectionStarted is called every time this node becomes a candidate.
func (m *RaftMetrics) RecordElectionStarted() { m.ElectionsTotal.Inc() }

// RecordElectionDuration observes how long it took to win an election.
func (m *RaftMetrics) RecordElectionDuration(seconds float64) {
	m.ElectionDuration.Observe(seconds)
}

// RecordTermChange is called whenever currentTerm advances.
func (m *RaftMetrics) RecordTermChange() { m.TermChanges.Inc() }

// RecordLeaderChange is called whenever this node observes a different leader.
func (m *RaftMetrics) RecordLeaderChange() { m.LeaderChanges.Inc() }

// SetRaftState marks exactly one of the three states as active.
func (m *RaftMetrics) SetRaftState(state string) {
	for _, s := range []string{"Follower", "Candidate", "Leader"} {
		if s == state {
			m.RaftState.WithLabelValues(s).Set(1)
		} else {
			m.RaftState.WithLabelValues(s).Set(0)
		}
	}
}

// SetIsLeader publishes whether this node currently leads.
func (m *RaftMetrics) SetIsLeader(isLeader bool) {
	if isLeader {
		m.LeaderID.Set(1)
		return
	}
	m.LeaderID.Set(0)
}

// RecordAppendEntries records one outbound AppendEntries RPC and its outcome.
func (m *RaftMetrics) RecordAppendEntries(peerID string, ok bool, seconds float64) {
	m.AppendEntriesTotal.WithLabelValues(peerID).Inc()
	m.AppendEntriesLatency.WithLabelValues(peerID).Observe(seconds)
	if !ok {
		m.AppendEntriesFailed.WithLabelValues(peerID).Inc()
	}
}

// RecordRequestVote records one outbound RequestVote RPC and its outcome.
func (m *RaftMetrics) RecordRequestVote(peerID string, ok bool, seconds float64) {
	m.RequestVoteTotal.WithLabelValues(peerID).Inc()
	m.RequestVoteLatency.WithLabelValues(peerID).Observe(seconds)
	if !ok {
		m.RequestVoteFailed.WithLabelValues(peerID).Inc()
	}
}

// RecordInstallSnapshot records one outbound InstallSnapshot RPC.
func (m *RaftMetrics) RecordInstallSnapshot(peerID string) {
	m.InstallSnapshotTotal.WithLabelValues(peerID).Inc()
}

// RecordEntriesReplicated records entries acknowledged by a follower.
func (m *RaftMetrics) RecordEntriesReplicated(peerID string, count int) {
	if count <= 0 {
		return
	}
	m.LogEntriesReplicated.WithLabelValues(peerID).Add(float64(count))
}

// SetReplicationLag publishes how many entries a follower is behind.
func (m *RaftMetrics) SetReplicationLag(peerID string, lag float64) {
	m.ReplicationLag.WithLabelValues(peerID).Set(lag)
}

// RecordSnapshotGenerated records a locally produced snapshot.
func (m *RaftMetrics) RecordSnapshotGenerated(sizeBytes int, seconds float64) {
	m.SnapshotGenerated.Inc()
	m.SnapshotSize.Observe(float64(sizeBytes))
	m.SnapshotDuration.Observe(seconds)
}

// RecordSnapshotInstalled records a snapshot received from the leader.
func (m *RaftMetrics) RecordSnapshotInstalled() { m.SnapshotInstalled.Inc() }

// RecordLogEntriesTruncated records entries discarded by compaction.
func (m *RaftMetrics) RecordLogEntriesTruncated(count int) {
	if count <= 0 {
		return
	}
	m.LogEntriesTruncated.Add(float64(count))
}
