package kv

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// recentOpsCapacity bounds the in-memory feed of recent operations shown by the
// dashboard. It is a real ring buffer over real operations — nothing is
// pre-seeded, so an idle cluster correctly shows an empty feed.
const recentOpsCapacity = 50

// OpRecord is one observed client operation.
type OpRecord struct {
	Op        string    `json:"op"`
	Key       string    `json:"key"`
	Value     string    `json:"value,omitempty"`
	Found     bool      `json:"found"`
	LatencyMs float64   `json:"latencyMs"`
	At        time.Time `json:"at"`
	Source    string    `json:"source"`
}

// Stats is the live state-machine summary served to the dashboard.
type Stats struct {
	Keys       int `json:"keys"`
	TotalBytes int `json:"totalBytes"`

	Gets       uint64 `json:"gets"`
	GetHits    uint64 `json:"getHits"`
	GetMisses  uint64 `json:"getMisses"`
	Sets       uint64 `json:"sets"`
	Deletes    uint64 `json:"deletes"`
	DeleteMiss uint64 `json:"deleteMisses"`

	// Client-observed latency, measured end to end by the HTTP layer. Writes
	// include the full Raft round trip (propose, replicate to a quorum, apply),
	// which is the number that actually matters to a caller.
	AvgReadLatencyMs  float64 `json:"avgReadLatencyMs"`
	AvgWriteLatencyMs float64 `json:"avgWriteLatencyMs"`
	ReadSamples       uint64  `json:"readSamples"`
	WriteSamples      uint64  `json:"writeSamples"`

	RecentOps []OpRecord `json:"recentOps"`
}

type Store struct {
	mu   sync.RWMutex
	data map[string]string

	// Metrics for observability
	metrics interface{} // *metrics.RaftMetrics (avoid circular import)

	// Counters. Every one of these is incremented from the code path that
	// performs the operation; none is derived or estimated.
	gets       uint64
	getHits    uint64
	getMisses  uint64
	sets       uint64
	deletes    uint64
	deleteMiss uint64

	readLatencySum  float64
	readSamples     uint64
	writeLatencySum float64
	writeSamples    uint64

	recentOps []OpRecord
}

func NewStore() *Store {
	return &Store{
		data:      make(map[string]string),
		recentOps: make([]OpRecord, 0, recentOpsCapacity),
	}
}

// SetMetrics attaches a metrics instance to this store.
func (s *Store) SetMetrics(m interface{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metrics = m
}

func (s *Store) Get(key string) (string, bool) {
	start := time.Now()

	s.mu.Lock()
	val, found := s.data[key]
	s.gets++
	if found {
		s.getHits++
	} else {
		s.getMisses++
	}
	m := s.metrics
	s.mu.Unlock()

	if rec, ok := m.(interface{ RecordGetMetrics(float64) }); ok {
		rec.RecordGetMetrics(time.Since(start).Seconds())
	}

	return val, found
}

func (s *Store) Set(key, value string) {
	start := time.Now()

	s.mu.Lock()
	s.data[key] = value
	s.sets++
	keys := len(s.data)
	m := s.metrics
	s.mu.Unlock()

	if rec, ok := m.(interface{ RecordSetMetrics(float64) }); ok {
		rec.RecordSetMetrics(time.Since(start).Seconds())
	}
	if rec, ok := m.(interface{ SetKVStoreKeys(int) }); ok {
		rec.SetKVStoreKeys(keys)
	}
}

// Delete removes a key from the store.
func (s *Store) Delete(key string) bool {
	start := time.Now()

	s.mu.Lock()
	_, existed := s.data[key]
	if existed {
		delete(s.data, key)
		s.deletes++
	} else {
		s.deleteMiss++
	}
	keys := len(s.data)
	m := s.metrics
	s.mu.Unlock()

	if rec, ok := m.(interface{ RecordDeleteMetrics(float64) }); ok {
		rec.RecordDeleteMetrics(time.Since(start).Seconds())
	}
	if rec, ok := m.(interface{ SetKVStoreKeys(int) }); ok {
		rec.SetKVStoreKeys(keys)
	}

	return existed
}

// Has reports whether a key exists without counting as a client read. Used by
// the HTTP layer for pre-checks so the GET counters keep meaning "reads a
// client actually asked for".
func (s *Store) Has(key string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.data[key]
	return ok
}

// TrackClientOp records a client-visible operation and its end-to-end latency.
// Called by the HTTP layer, which is the only place that can see the true cost
// of a request (including the Raft round trip for writes).
func (s *Store) TrackClientOp(op, key, value string, found bool, latency time.Duration, source string) {
	ms := float64(latency.Microseconds()) / 1000.0

	s.mu.Lock()
	defer s.mu.Unlock()

	switch strings.ToUpper(op) {
	case "GET":
		s.readLatencySum += ms
		s.readSamples++
	case "SET", "DELETE":
		s.writeLatencySum += ms
		s.writeSamples++
	}

	rec := OpRecord{
		Op:        strings.ToUpper(op),
		Key:       key,
		Value:     truncate(value, 120),
		Found:     found,
		LatencyMs: ms,
		At:        time.Now().UTC(),
		Source:    source,
	}

	if len(s.recentOps) >= recentOpsCapacity {
		copy(s.recentOps, s.recentOps[1:])
		s.recentOps[len(s.recentOps)-1] = rec
	} else {
		s.recentOps = append(s.recentOps, rec)
	}
}

func truncate(v string, max int) string {
	if len(v) <= max {
		return v
	}
	return v[:max-3] + "..."
}

// Stats returns a snapshot of the live state-machine statistics.
func (s *Store) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()

	totalBytes := 0
	for k, v := range s.data {
		totalBytes += len(k) + len(v)
	}

	st := Stats{
		Keys:         len(s.data),
		TotalBytes:   totalBytes,
		Gets:         s.gets,
		GetHits:      s.getHits,
		GetMisses:    s.getMisses,
		Sets:         s.sets,
		Deletes:      s.deletes,
		DeleteMiss:   s.deleteMiss,
		ReadSamples:  s.readSamples,
		WriteSamples: s.writeSamples,
	}

	if s.readSamples > 0 {
		st.AvgReadLatencyMs = s.readLatencySum / float64(s.readSamples)
	}
	if s.writeSamples > 0 {
		st.AvgWriteLatencyMs = s.writeLatencySum / float64(s.writeSamples)
	}

	// Newest first, so the dashboard can render the feed directly.
	st.RecentOps = make([]OpRecord, 0, len(s.recentOps))
	for i := len(s.recentOps) - 1; i >= 0; i-- {
		st.RecentOps = append(st.RecentOps, s.recentOps[i])
	}

	return st
}

// Entries returns up to limit key/value pairs in sorted key order, plus the
// total number of keys.
func (s *Store) Entries(limit, offset int) (map[string]string, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keys := make([]string, 0, len(s.data))
	for k := range s.data {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	total := len(keys)
	offset = max(offset, 0)
	if offset >= total {
		return map[string]string{}, total
	}
	end := total
	if limit > 0 && limit < total-offset {
		end = offset + limit
	}

	out := make(map[string]string, end-offset)
	for _, k := range keys[offset:end] {
		out[k] = s.data[k]
	}
	return out, total
}

// Serialize converts store state to JSON for snapshots.
func (s *Store) Serialize() []byte {
	s.mu.RLock()
	defer s.mu.RUnlock()
	data, _ := json.Marshal(s.data)
	return data
}

// Restore loads state from snapshot JSON.
func (s *Store) Restore(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var next map[string]string
	if err := json.Unmarshal(data, &next); err != nil {
		return err
	}
	if next == nil {
		return fmt.Errorf("snapshot must be a JSON object")
	}
	s.data = next
	return nil
}

// GetPrefix returns all keys with given prefix.
func (s *Store) GetPrefix(prefix string) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make(map[string]string)
	for k, v := range s.data {
		if strings.HasPrefix(k, prefix) {
			result[k] = v
		}
	}
	return result
}

// GetRange returns all keys in the range [start, end).
func (s *Store) GetRange(start, end string) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make(map[string]string)
	for k, v := range s.data {
		if k >= start && (end == "" || k < end) {
			result[k] = v
		}
	}
	return result
}

// ListKeys returns all keys in sorted order.
func (s *Store) ListKeys() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keys := make([]string, 0, len(s.data))
	for k := range s.data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ListKeysWithLimit returns keys in sorted order with limit and offset.
func (s *Store) ListKeysWithLimit(limit, offset int) ([]string, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	keys := make([]string, 0, len(s.data))
	for k := range s.data {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	total := len(keys)
	offset = max(offset, 0)
	if offset >= total {
		return []string{}, total
	}

	end := offset + min(max(limit, 0), total-offset)

	return keys[offset:end], total
}

// GetMultiple returns values for multiple keys.
func (s *Store) GetMultiple(keys []string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()

	result := make(map[string]string)
	for _, k := range keys {
		s.gets++
		if v, ok := s.data[k]; ok {
			s.getHits++
			result[k] = v
		} else {
			s.getMisses++
		}
	}
	return result
}

// SetMultiple sets multiple key-value pairs.
func (s *Store) SetMultiple(kvPairs map[string]string) map[string]bool {
	s.mu.Lock()
	results := make(map[string]bool)
	for k, v := range kvPairs {
		s.data[k] = v
		s.sets++
		results[k] = true
	}
	keys := len(s.data)
	m := s.metrics
	s.mu.Unlock()

	if rec, ok := m.(interface{ SetKVStoreKeys(int) }); ok {
		rec.SetKVStoreKeys(keys)
	}
	return results
}

// DeleteMultiple deletes multiple keys and returns how many were removed.
func (s *Store) DeleteMultiple(keys []string) int {
	s.mu.Lock()
	count := 0
	for _, k := range keys {
		if _, ok := s.data[k]; ok {
			delete(s.data, k)
			s.deletes++
			count++
		} else {
			s.deleteMiss++
		}
	}
	remaining := len(s.data)
	m := s.metrics
	s.mu.Unlock()

	if rec, ok := m.(interface{ SetKVStoreKeys(int) }); ok {
		rec.SetKVStoreKeys(remaining)
	}
	return count
}

// Count returns total number of keys in store.
func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.data)
}
