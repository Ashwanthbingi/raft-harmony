package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"distributed-kv-raft/kv"
	"distributed-kv-raft/metrics"
	"distributed-kv-raft/raft"
)

// This file is the node's entire HTTP surface.
//
// Design rule for everything below: a response field exists only if the process
// can actually measure the value it reports. Nothing is defaulted to a
// reassuring number. Where the node genuinely cannot know something — whether a
// follower's peers are reachable, what the leader's HTTP address is — the
// response either omits the field or says "unknown", and the dashboard renders
// that honestly rather than guessing.

// writeTimeout bounds how long a client write waits for commit+apply. It must
// comfortably exceed a full election window, otherwise a write issued during a
// leader change reports a spurious failure.
const writeTimeout = 10 * time.Second

type api struct {
	rf    *raft.Raft
	store *kv.Store
	m     *metrics.RaftMetrics
}

func newAPI(rf *raft.Raft, store *kv.Store, m *metrics.RaftMetrics) *api {
	return &api{rf: rf, store: store, m: m}
}

// routes builds an explicit mux. The node deliberately does not use
// http.DefaultServeMux so that tests can stand up several nodes in one process.
func (a *api) routes() *http.ServeMux {
	mux := http.NewServeMux()

	// Prometheus scrape target. Served from this node's private registry — the
	// default registry is empty in this build, which is why /metrics previously
	// exposed nothing but Go runtime series.
	scrape := promhttp.HandlerFor(a.m.Registry(), promhttp.HandlerOpts{})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		publishMetrics(a.m, a.rf, a.store)
		scrape.ServeHTTP(w, r)
	})

	// --- Observability (what the dashboard reads) ---
	mux.Handle("/api/node", withCORS(a.handleNode))
	mux.Handle("/api/raft/log", withCORS(a.handleRaftLog))
	mux.Handle("/api/kv/entries", withCORS(a.handleKVEntries))
	mux.Handle("/api/events", withCORS(a.handleEvents))
	mux.Handle("/api/events/stream", withCORS(a.handleEventStream))
	mux.Handle("/health", withCORS(a.handleHealth))

	// --- Client operations ---
	mux.Handle("/set", withCORS(a.handleSet))
	mux.Handle("/get", withCORS(a.handleGet))
	mux.Handle("/delete", withCORS(a.handleDelete))
	mux.Handle("/keys", withCORS(a.handleKeys))
	mux.Handle("/range", withCORS(a.handleRange))
	mux.Handle("/prefix", withCORS(a.handlePrefix))
	mux.Handle("/batch/get", withCORS(a.handleBatchGet))
	mux.Handle("/batch/set", withCORS(a.handleBatchSet))
	mux.Handle("/batch/delete", withCORS(a.handleBatchDelete))

	// --- Administration ---
	mux.Handle("/peers", withCORS(a.handlePeers))
	mux.Handle("/add-peer", withCORS(fixedMembership))
	mux.Handle("/remove-peer", withCORS(fixedMembership))
	mux.Handle("/api/snapshot", withCORS(a.handleSnapshot))

	// --- Failure injection (only functional with -enable-chaos) ---
	mux.Handle("/chaos/status", withCORS(a.handleChaosStatus))
	mux.Handle("/chaos/pause", withCORS(a.handleChaosPause))
	mux.Handle("/chaos/resume", withCORS(a.handleChaosResume))
	mux.Handle("/chaos/partition", withCORS(a.handleChaosPartition))
	mux.Handle("/chaos/heal", withCORS(a.handleChaosHeal))
	mux.Handle("/chaos/step-down", withCORS(a.handleChaosStepDown))

	return mux
}

// ---------------------------------------------------------------------------
// Plumbing
// ---------------------------------------------------------------------------

func addCORSHeaders(w http.ResponseWriter) {
	w.Header().Add("Vary", "Origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Last-Event-ID")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Type")
}

// withCORS adds CORS headers and short-circuits preflight. The dashboard is
// served from a different origin (Vite dev server, or the Nitro container), so
// every endpoint needs this.
func withCORS(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addCORSHeaders(w)
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || (u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback()) {
				writeErr(w, 403, "ORIGIN_DENIED", "local dashboard origins only", nil)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if r.ContentLength > 1<<20 {
			writeErr(w, 413, "BODY_TOO_LARGE", "request exceeds 1 MiB", nil)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		// The response is already committed; nothing useful to do but log.
		logf("failed to encode response: %v", err)
	}
}

// writeErr returns a machine-readable failure. The dashboard switches on `code`
// so it can distinguish "this node is not the leader" from "this node is down",
// instead of collapsing every failure into a blank panel.
func writeErr(w http.ResponseWriter, status int, code, message string, extra map[string]any) {
	payload := map[string]any{"ok": false, "code": code, "error": message}
	for k, v := range extra {
		payload[k] = v
	}
	writeJSON(w, status, payload)
}

func requireMethod(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	for _, m := range methods {
		if r.Method == m {
			return true
		}
	}
	w.Header().Set("Allow", strings.Join(methods, ", "))
	writeErr(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED",
		fmt.Sprintf("%s is not supported here; use %s", r.Method, strings.Join(methods, " or ")), nil)
	return false
}

func intParam(r *http.Request, name string, def int) int {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}

// validateKey rejects keys the replicated-command encoding cannot round-trip.
// Commands are space-delimited ("SET <key> <value>"), so a key containing
// whitespace would be silently corrupted on apply. Failing loudly is better.
func validateKey(key string) error {
	if len(key) > 256 {
		return fmt.Errorf("key exceeds 256 bytes")
	}
	if key == "" {
		return fmt.Errorf("key is required")
	}
	if strings.ContainsAny(key, " \t\r\n") {
		return fmt.Errorf("key must not contain whitespace (the replicated command format is space-delimited)")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Health
// ---------------------------------------------------------------------------

// healthFrom derives a health verdict from live Raft state. There are four
// outcomes and none of them is "healthy by default".
func healthFrom(st raft.RaftStatus) (status, reason string) {
	switch {
	case st.Chaos.Paused:
		return "unavailable", "node is paused by chaos injection and is not participating in consensus"
	case st.IsLeader && st.Quorum == raft.QuorumNo:
		return "degraded", "this node is leader but cannot reach a quorum of peers"
	case st.IsLeader:
		return "healthy", ""
	case st.State == "Candidate":
		return "degraded", "election in progress; no leader has been elected"
	case st.LeaderID == "":
		return "degraded", "no leader is known to this node"
	case st.MsSinceLeaderContact > st.ElectionTimeoutMinMs:
		return "degraded", "no contact from the leader within the election timeout"
	default:
		return "healthy", ""
	}
}

func (a *api) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet, http.MethodHead) {
		return
	}

	st := a.rf.Status()
	status, reason := healthFrom(st)
	if a.rf.Fault() != nil {
		status, reason = "unavailable", "persistent storage failure; restart after repairing storage"
	}

	code := http.StatusOK
	if status == "unavailable" {
		// A paused node must not look alive to a liveness probe or to the UI.
		code = http.StatusServiceUnavailable
	}

	writeJSON(w, code, map[string]any{
		"ok":          status != "unavailable",
		"status":      status,
		"reason":      reason,
		"nodeId":      st.NodeID,
		"role":        strings.ToLower(st.State),
		"isLeader":    st.IsLeader,
		"leaderId":    st.LeaderID,
		"currentTerm": st.Term,
		"commitIndex": st.CommitIndex,
		"lastApplied": st.LastApplied,
		"logSize":     st.LastLogIndex,
		"quorum":      st.Quorum,
		"storeSize":   a.store.Count(),
		"uptimeSec":   st.UptimeSeconds,
		"timestamp":   time.Now().UTC().Format(time.RFC3339Nano),
	})
}

// ---------------------------------------------------------------------------
// /api/node — the single rich status document the dashboard polls
// ---------------------------------------------------------------------------

// runtimeStats is what the Go runtime can actually report about this process.
//
// Deliberately absent: CPU percentage, disk utilisation and network throughput.
// The standard library cannot measure those portably, and this project's
// dependency set has no system-stats library. Rather than invent plausible
// numbers, the corresponding dashboard gauges were removed.
type runtimeStats struct {
	Goroutines     int     `json:"goroutines"`
	NumCPU         int     `json:"numCpu"`
	GoVersion      string  `json:"goVersion"`
	HeapAllocBytes uint64  `json:"heapAllocBytes"`
	HeapSysBytes   uint64  `json:"heapSysBytes"`
	StackSysBytes  uint64  `json:"stackSysBytes"`
	TotalAlloc     uint64  `json:"totalAllocBytes"`
	NumGC          uint32  `json:"numGc"`
	GCPauseTotalMs float64 `json:"gcPauseTotalMs"`
}

func collectRuntimeStats() runtimeStats {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return runtimeStats{
		Goroutines:     runtime.NumGoroutine(),
		NumCPU:         runtime.NumCPU(),
		GoVersion:      runtime.Version(),
		HeapAllocBytes: ms.HeapAlloc,
		HeapSysBytes:   ms.HeapSys,
		StackSysBytes:  ms.StackSys,
		TotalAlloc:     ms.TotalAlloc,
		NumGC:          ms.NumGC,
		GCPauseTotalMs: float64(ms.PauseTotalNs) / 1e6,
	}
}

func (a *api) handleNode(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	storage, err := a.rf.StorageInfo()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "cannot read durable node status", nil)
		return
	}
	st := a.rf.Status()
	status, reason := healthFrom(st)
	if a.rf.Fault() != nil {
		status, reason = "unavailable", "persistent storage failure; restart after repairing storage"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"nodeId":    st.NodeID,
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"health":    map[string]any{"status": status, "reason": reason},
		"raft":      st,
		"kv":        a.store.Stats(),
		"runtime":   collectRuntimeStats(),
		"storage":   storage,
	})
}

func (a *api) handleRaftLog(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, a.rf.LogView(intParam(r, "limit", 100)))
}

func (a *api) handleKVEntries(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	limit := intParam(r, "limit", 100)
	offset := intParam(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}

	entries, total := a.store.Entries(limit, offset)
	st := a.rf.Status()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"nodeId":  st.NodeID,
		"entries": entries,
		"count":   len(entries),
		"total":   total,
		"offset":  offset,
		"limit":   limit,
		"hasMore": offset+len(entries) < total,
		// Reads are served from this node's local state machine. On a follower
		// that state may lag the leader, and the dashboard says so.
		"servedByLeader": st.IsLeader,
		"lastApplied":    st.LastApplied,
	})
}

// ---------------------------------------------------------------------------
// Events: buffered history plus a live SSE stream
// ---------------------------------------------------------------------------

func (a *api) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	limit := intParam(r, "limit", 200)
	var since uint64
	if raw := r.URL.Query().Get("since"); raw != "" {
		if v, err := strconv.ParseUint(raw, 10, 64); err == nil {
			since = v
		}
	}

	evLog := a.rf.Events()
	events := evLog.Recent(limit, since)
	if events == nil {
		events = []raft.Event{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"nodeId":  a.rf.ID(),
		"events":  events,
		"count":   len(events),
		"lastSeq": evLog.LastSeq(),
	})
}

// handleEventStream is the real-time transport. SSE was chosen over WebSocket
// because it needs no new dependency (the module has no WebSocket library),
// reconnects automatically in the browser, and this feed is strictly one-way.
func (a *api) handleEventStream(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "STREAMING_UNSUPPORTED",
			"this server cannot stream responses", nil)
		return
	}

	// Resume point: the EventSource reconnect header wins, then ?since=.
	var since uint64
	if raw := r.Header.Get("Last-Event-ID"); raw != "" {
		if v, err := strconv.ParseUint(raw, 10, 64); err == nil {
			since = v
		}
	}
	if raw := r.URL.Query().Get("since"); raw != "" && since == 0 {
		if v, err := strconv.ParseUint(raw, 10, 64); err == nil {
			since = v
		}
	}

	eventLog := a.rf.Events()
	subID, ch := eventLog.Subscribe(256)
	defer eventLog.Unsubscribe(subID)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	// Disable proxy buffering, which would otherwise hold events back.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	fmt.Fprintf(w, ": connected to %s\n\n", a.rf.ID())
	flusher.Flush()

	// Replay what the client missed so a reconnect never loses history that is
	// still in the ring buffer.
	if since > eventLog.LastSeq() {
		since = 0
	}
	backlog := eventLog.Recent(0, since)
	var lastSent uint64 = since
	for _, ev := range backlog {
		if err := writeSSEEvent(w, ev); err != nil {
			return
		}
		lastSent = ev.Seq
	}
	flusher.Flush()

	ctx := r.Context()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			// Skip anything already delivered in the backlog replay.
			if ev.Seq <= lastSent {
				continue
			}
			if err := writeSSEEvent(w, ev); err != nil {
				return
			}
			lastSent = ev.Seq
			flusher.Flush()
		case <-keepalive.C:
			// A comment frame keeps intermediaries from dropping an idle stream.
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, ev raft.Event) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, payload)
	return err
}

// ---------------------------------------------------------------------------
// Client operations
// ---------------------------------------------------------------------------

// notLeader writes the canonical redirect-ish failure. It reports the leader's
// node id when this node knows one; it does not report a leader HTTP address,
// because a node only ever learns its peers' Raft addresses. The dashboard owns
// the id→address mapping and resolves it there.
func (a *api) notLeader(w http.ResponseWriter, st raft.RaftStatus, op string) {
	if st.LeaderID == "" {
		writeErr(w, http.StatusServiceUnavailable, "NO_LEADER",
			fmt.Sprintf("cannot %s: no leader is currently elected", op),
			map[string]any{"nodeId": st.NodeID, "state": st.State, "term": st.Term})
		return
	}
	writeErr(w, http.StatusConflict, "NOT_LEADER",
		fmt.Sprintf("cannot %s on %s: this node is a %s; the leader is %s",
			op, st.NodeID, strings.ToLower(st.State), st.LeaderID),
		map[string]any{"nodeId": st.NodeID, "state": st.State, "term": st.Term, "leaderId": st.LeaderID})
}

type writeBody struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func decodeWriteBody(w http.ResponseWriter, r *http.Request) (writeBody, bool) {
	body := writeBody{Key: r.URL.Query().Get("key"), Value: r.URL.Query().Get("value")}
	if r.Body != nil && r.ContentLength != 0 {
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeErr(w, 400, "INVALID_BODY", "expected one JSON object with key and optional value", nil)
			return body, false
		}
	}
	return body, true
}

// propose submits a command and waits for it to be committed AND applied to the
// local state machine. Returning before apply would make the write look faster
// than it is and would let a subsequent read miss its own write.
func (a *api) propose(ctx context.Context, command string) (index int32, term int32, status raft.RaftStatus, err error) {
	idx, t, isLeader := a.rf.StartCommand(command)
	status = a.rf.Status()
	if fault := a.rf.Fault(); fault != nil {
		return idx, t, status, fmt.Errorf("storage unavailable")
	}
	if !isLeader {
		return 0, 0, status, errNotLeader
	}
	if err := a.rf.WaitForAppliedContext(ctx, idx, t, writeTimeout); err != nil {
		return idx, t, status, err
	}
	return idx, t, status, nil
}

var errNotLeader = fmt.Errorf("not leader")

func (a *api) handleSet(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost, http.MethodPut) {
		return
	}

	body, valid := decodeWriteBody(w, r)
	if !valid {
		return
	}
	if err := validateKey(body.Key); err != nil {
		a.m.RecordKVFailure("SET", "INVALID_KEY")
		writeErr(w, http.StatusBadRequest, "INVALID_KEY", err.Error(), nil)
		return
	}
	if body.Value == "" {
		a.m.RecordKVFailure("SET", "INVALID_VALUE")
		writeErr(w, http.StatusBadRequest, "INVALID_VALUE", "value is required", nil)
		return
	}

	start := time.Now()
	idx, term, st, err := a.propose(r.Context(), fmt.Sprintf("SET %s %s", body.Key, body.Value))
	if err == errNotLeader {
		a.m.RecordKVFailure("SET", "NOT_LEADER")
		a.notLeader(w, st, "write")
		return
	}
	if err != nil {
		// The entry may still commit later; saying "failed" would be a lie, so
		// the code is explicit about the uncertainty.
		a.m.RecordKVFailure("SET", "NOT_APPLIED")
		writeErr(w, http.StatusGatewayTimeout, "NOT_APPLIED", err.Error(),
			map[string]any{"index": idx, "term": term, "nodeId": st.NodeID})
		return
	}

	latency := time.Since(start)
	a.store.TrackClientOp("SET", body.Key, body.Value, true, latency, "http")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"nodeId":    st.NodeID,
		"key":       body.Key,
		"value":     body.Value,
		"index":     idx,
		"term":      term,
		"latencyMs": float64(latency.Microseconds()) / 1000.0,
		"durable":   true,
	})
}

func (a *api) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost, http.MethodDelete) {
		return
	}

	body, valid := decodeWriteBody(w, r)
	if !valid {
		return
	}
	if err := validateKey(body.Key); err != nil {
		a.m.RecordKVFailure("DELETE", "INVALID_KEY")
		writeErr(w, http.StatusBadRequest, "INVALID_KEY", err.Error(), nil)
		return
	}

	existed := a.store.Has(body.Key)

	start := time.Now()
	idx, term, st, err := a.propose(r.Context(), fmt.Sprintf("DELETE %s", body.Key))
	if err == errNotLeader {
		a.m.RecordKVFailure("DELETE", "NOT_LEADER")
		a.notLeader(w, st, "delete")
		return
	}
	if err != nil {
		a.m.RecordKVFailure("DELETE", "NOT_APPLIED")
		writeErr(w, http.StatusGatewayTimeout, "NOT_APPLIED", err.Error(),
			map[string]any{"index": idx, "term": term, "nodeId": st.NodeID})
		return
	}

	latency := time.Since(start)
	a.store.TrackClientOp("DELETE", body.Key, "", existed, latency, "http")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"nodeId":    st.NodeID,
		"key":       body.Key,
		"existed":   existed,
		"index":     idx,
		"term":      term,
		"latencyMs": float64(latency.Microseconds()) / 1000.0,
		"durable":   true,
	})
}

func (a *api) handleGet(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	key := r.URL.Query().Get("key")
	if err := validateKey(key); err != nil {
		a.m.RecordKVFailure("GET", "INVALID_KEY")
		writeErr(w, http.StatusBadRequest, "INVALID_KEY", err.Error(), nil)
		return
	}

	start := time.Now()
	mode := r.URL.Query().Get("consistency")
	if mode != "" && mode != "local" && mode != "linearizable" {
		writeErr(w, 400, "INVALID_CONSISTENCY", "use local or linearizable", nil)
		return
	}
	if mode == "linearizable" {
		_, _, status, err := a.propose(r.Context(), "NOOP")
		if err == errNotLeader {
			a.notLeader(w, status, "read")
			return
		}
		if err != nil {
			writeErr(w, 504, "READ_NOT_CONFIRMED", err.Error(), nil)
			return
		}
	}
	val, found := a.store.Get(key)
	latency := time.Since(start)
	a.store.TrackClientOp("GET", key, val, found, latency, "http")

	st := a.rf.Status()

	// 200 with found=false, not 404: "this key does not exist" is a successful
	// answer, and the dashboard needs to tell it apart from "this node is down".
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"nodeId":    st.NodeID,
		"key":       key,
		"value":     val,
		"found":     found,
		"latencyMs": float64(latency.Microseconds()) / 1000.0,
		// Only a completed quorum barrier confirms a read.
		"linearizable": mode == "linearizable",
		"servedBy":     strings.ToLower(st.State),
		"lastApplied":  st.LastApplied,
	})
}

func (a *api) handleKeys(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	limit := intParam(r, "limit", 100)
	if limit <= 0 {
		limit = 100
	}
	offset := intParam(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}

	keys, total := a.store.ListKeysWithLimit(limit, offset)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"nodeId":  a.rf.ID(),
		"keys":    keys,
		"count":   len(keys),
		"total":   total,
		"offset":  offset,
		"limit":   limit,
		"hasMore": offset+len(keys) < total,
	})
}

func (a *api) handleRange(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	start := r.URL.Query().Get("start")
	end := r.URL.Query().Get("end")
	if start == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_RANGE", "start is required", nil)
		return
	}

	results := a.store.GetRange(start, end)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"nodeId": a.rf.ID(),
		"keys":   results,
		"count":  len(results),
		"range":  map[string]string{"start": start, "end": end},
	})
}

func (a *api) handlePrefix(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}

	prefix := r.URL.Query().Get("prefix")
	if prefix == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_PREFIX", "prefix is required", nil)
		return
	}

	results := a.store.GetPrefix(prefix)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"nodeId": a.rf.ID(),
		"keys":   results,
		"count":  len(results),
		"prefix": prefix,
	})
}

func (a *api) handleBatchGet(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var body struct {
		Keys []string `json:"keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_BODY", err.Error(), nil)
		return
	}
	if len(body.Keys) > 256 {
		writeErr(w, 400, "INVALID_BODY", "maximum batch size is 256", nil)
		return
	}
	if len(body.Keys) == 0 {
		writeErr(w, http.StatusBadRequest, "INVALID_BODY", "keys must not be empty", nil)
		return
	}

	results := a.store.GetMultiple(body.Keys)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"nodeId":  a.rf.ID(),
		"results": results,
		"found":   len(results),
		"missing": len(body.Keys) - len(results),
	})
}

func (a *api) handleBatchSet(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	var body struct {
		Operations []writeBody `json:"operations"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_BODY", err.Error(), nil)
		return
	}
	if len(body.Operations) > 256 {
		writeErr(w, 400, "INVALID_BODY", "maximum batch size is 256", nil)
		return
	}
	if len(body.Operations) == 0 {
		writeErr(w, http.StatusBadRequest, "INVALID_BODY", "operations must not be empty", nil)
		return
	}

	st := a.rf.Status()
	if !st.IsLeader {
		a.notLeader(w, st, "batch write")
		return
	}

	start := time.Now()
	results := make(map[string]any, len(body.Operations))
	var lastIdx, lastTerm int32
	accepted := 0

	for _, op := range body.Operations {
		if err := validateKey(op.Key); err != nil {
			results[op.Key] = map[string]any{"accepted": false, "error": err.Error()}
			continue
		}
		idx, term, isLeader := a.rf.StartCommand(fmt.Sprintf("SET %s %s", op.Key, op.Value))
		if !isLeader || term != st.Term {
			results[op.Key] = map[string]any{"accepted": false, "error": "leadership lost mid-batch"}
			continue
		}
		results[op.Key] = map[string]any{"accepted": true, "index": idx, "term": term}
		lastIdx, lastTerm = idx, term
		accepted++
	}

	// One wait for the final index covers the whole batch: Raft applies in
	// order, so if the last entry is applied every earlier one is too.
	durable := false
	var waitErr string
	if accepted > 0 {
		if err := a.rf.WaitForAppliedContext(r.Context(), lastIdx, lastTerm, writeTimeout); err != nil {
			waitErr = err.Error()
		} else {
			durable = true
			a.store.TrackClientOp("SET", fmt.Sprintf("<batch of %d>", accepted), "", true, time.Since(start), "http-batch")
		}
	}

	status := http.StatusOK
	if accepted == 0 || !durable {
		status = http.StatusGatewayTimeout
	}
	writeJSON(w, status, map[string]any{
		"ok":       durable,
		"nodeId":   st.NodeID,
		"results":  results,
		"total":    len(body.Operations),
		"accepted": accepted,
		"failed":   len(body.Operations) - accepted,
		"durable":  durable,
		"error":    waitErr,
	})
}

func (a *api) handleBatchDelete(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost, http.MethodDelete) {
		return
	}

	var body struct {
		Keys []string `json:"keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_BODY", err.Error(), nil)
		return
	}
	if len(body.Keys) > 256 {
		writeErr(w, 400, "INVALID_BODY", "maximum batch size is 256", nil)
		return
	}
	if len(body.Keys) == 0 {
		writeErr(w, http.StatusBadRequest, "INVALID_BODY", "keys must not be empty", nil)
		return
	}

	st := a.rf.Status()
	if !st.IsLeader {
		a.notLeader(w, st, "batch delete")
		return
	}

	start := time.Now()
	results := make(map[string]any, len(body.Keys))
	var lastIdx, lastTerm int32
	accepted := 0

	for _, key := range body.Keys {
		if err := validateKey(key); err != nil {
			results[key] = map[string]any{"accepted": false, "error": err.Error()}
			continue
		}
		idx, term, isLeader := a.rf.StartCommand(fmt.Sprintf("DELETE %s", key))
		if !isLeader || term != st.Term {
			results[key] = map[string]any{"accepted": false, "error": "leadership lost mid-batch"}
			continue
		}
		results[key] = map[string]any{"accepted": true, "index": idx, "term": term}
		lastIdx, lastTerm = idx, term
		accepted++
	}

	durable := false
	var waitErr string
	if accepted > 0 {
		if err := a.rf.WaitForAppliedContext(r.Context(), lastIdx, lastTerm, writeTimeout); err != nil {
			waitErr = err.Error()
		} else {
			durable = true
			a.store.TrackClientOp("DELETE", fmt.Sprintf("<batch of %d>", accepted), "", true, time.Since(start), "http-batch")
		}
	}

	status := http.StatusOK
	if accepted == 0 || !durable {
		status = http.StatusGatewayTimeout
	}
	writeJSON(w, status, map[string]any{
		"ok":       durable,
		"nodeId":   st.NodeID,
		"results":  results,
		"total":    len(body.Keys),
		"accepted": accepted,
		"failed":   len(body.Keys) - accepted,
		"durable":  durable,
		"error":    waitErr,
	})
}

// ---------------------------------------------------------------------------
// Administration
// ---------------------------------------------------------------------------

func (a *api) handlePeers(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	writeJSON(w, http.StatusOK, a.rf.GetMembershipInfo())
}

func fixedMembership(w http.ResponseWriter, r *http.Request) {
	writeErr(w, http.StatusNotImplemented, "FIXED_MEMBERSHIP", "runtime voter changes require a safe reconfiguration protocol", nil)
}

func (a *api) handleSnapshot(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}

	st := a.rf.Status()
	applied := st.LastApplied
	if applied <= st.LastIncludedIndex {
		writeErr(w, http.StatusConflict, "NOTHING_TO_SNAPSHOT",
			fmt.Sprintf("lastApplied is %d and the log is already compacted through %d",
				applied, st.LastIncludedIndex),
			map[string]any{"nodeId": st.NodeID})
		return
	}

	start := time.Now()
	size, err := a.rf.CaptureSnapshot()
	if err != nil {
		writeErr(w, http.StatusConflict, "SNAPSHOT_REFUSED", err.Error(),
			map[string]any{"nodeId": st.NodeID, "lastApplied": applied})
		return
	}

	after := a.rf.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"nodeId":            st.NodeID,
		"lastIncludedIndex": after.LastIncludedIndex,
		"lastIncludedTerm":  after.LastIncludedTerm,
		"sizeBytes":         size,
		"entriesRemaining":  after.InMemoryLogLength,
		"durationMs":        float64(time.Since(start).Microseconds()) / 1000.0,
	})
}

// ---------------------------------------------------------------------------
// Failure injection
// ---------------------------------------------------------------------------

// chaosResult writes the outcome of a chaos operation, mapping the disabled
// sentinel to 403 so the dashboard can grey the controls out instead of
// pretending the action succeeded.
func (a *api) chaosResult(w http.ResponseWriter, action string, err error) {
	if err == raft.ErrChaosDisabled {
		writeErr(w, http.StatusForbidden, "CHAOS_DISABLED", err.Error(),
			map[string]any{"nodeId": a.rf.ID(), "action": action})
		return
	}
	if err != nil {
		writeErr(w, http.StatusConflict, "CHAOS_FAILED", err.Error(),
			map[string]any{"nodeId": a.rf.ID(), "action": action})
		return
	}

	st := a.rf.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "nodeId": st.NodeID, "action": action,
		"chaos": st.Chaos, "state": st.State, "term": st.Term, "leaderId": st.LeaderID,
	})
}

func (a *api) handleChaosStatus(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	st := a.rf.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "nodeId": st.NodeID, "chaos": st.Chaos,
		"state": st.State, "term": st.Term, "leaderId": st.LeaderID,
		"campaignSuppressedUntil": st.CampaignSuppressedUntil,
	})
}

func (a *api) handleChaosPause(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	a.chaosResult(w, "pause", a.rf.ChaosPause())
}

func (a *api) handleChaosResume(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	a.chaosResult(w, "resume", a.rf.ChaosResume())
}

func (a *api) handleChaosPartition(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	peers := chaosPeerParams(r)
	if len(peers) == 0 {
		writeErr(w, http.StatusBadRequest, "INVALID_BODY",
			"peers is required: pass peer Raft addresses to block outbound RPCs and peer node ids to block inbound RPCs", nil)
		return
	}
	a.chaosResult(w, "partition", a.rf.ChaosPartition(peers))
}

func (a *api) handleChaosHeal(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	// No peers means heal everything.
	a.chaosResult(w, "heal", a.rf.ChaosHeal(chaosPeerParams(r)))
}

func (a *api) handleChaosStepDown(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	a.chaosResult(w, "step-down", a.rf.ChaosStepDown())
}

func chaosPeerParams(r *http.Request) []string {
	var body struct {
		Peers []string `json:"peers"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	peers := body.Peers
	if raw := r.URL.Query().Get("peers"); raw != "" {
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				peers = append(peers, p)
			}
		}
	}
	return peers
}
