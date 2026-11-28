package raft

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"distributed-kv-raft/rpc"
	"go.etcd.io/bbolt"
)

// PersistentStorage provides durable storage for Raft state using BoltDB
type PersistentStorage struct {
	mu      sync.RWMutex
	db      *bbolt.DB
	dbPath  string
	nodeID  string
	buckets persistenceBuckets
}

// persistenceBuckets defines the bucket names in BoltDB
type persistenceBuckets struct {
	raftState string // Stores current term and votedFor
	logData   string // Stores log entries
	metadata  string // Stores metadata like lastIndex
}

// NewPersistentStorage creates a new persistent storage instance
func NewPersistentStorage(nodeID string, dbPath string) (*PersistentStorage, error) {
	// bbolt will not create missing parent directories, and the default path is
	// "data/raft_<id>.db", so a fresh checkout would otherwise fail to start.
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create data directory %s: %w", dir, err)
		}
	}

	db, err := bbolt.Open(dbPath, 0600, &bbolt.Options{Timeout: 5 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	ps := &PersistentStorage{
		db:     db,
		dbPath: dbPath,
		nodeID: nodeID,
		buckets: persistenceBuckets{
			raftState: "raft_state",
			logData:   "log_entries",
			metadata:  "metadata",
		},
	}

	// Initialize buckets
	if err := ps.initializeBuckets(); err != nil {
		db.Close()
		return nil, err
	}

	return ps, nil
}

// Path returns the on-disk location of the bbolt database.
func (ps *PersistentStorage) Path() string { return ps.dbPath }

// SizeBytes returns the current size of the database file. This is the only
// real "disk usage" figure this process can report without new dependencies.
func (ps *PersistentStorage) SizeBytes() int64 {
	info, err := os.Stat(ps.dbPath)
	if err != nil {
		return -1
	}
	return info.Size()
}

// initializeBuckets creates necessary buckets if they don't exist
func (ps *PersistentStorage) initializeBuckets() error {
	return ps.db.Update(func(tx *bbolt.Tx) error {
		for _, bucketName := range []string{ps.buckets.raftState, ps.buckets.logData, ps.buckets.metadata} {
			if _, err := tx.CreateBucketIfNotExists([]byte(bucketName)); err != nil {
				return err
			}
		}
		return nil
	})
}

// RaftState represents the persistent Raft state
type RaftState struct {
	CurrentTerm int32  `json:"current_term"`
	VotedFor    string `json:"voted_for"`
}

// SaveRaftState persists the current term and voted for information
func (ps *PersistentStorage) SaveRaftState(currentTerm int32, votedFor string) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	state := RaftState{
		CurrentTerm: currentTerm,
		VotedFor:    votedFor,
	}

	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("failed to marshal raft state: %w", err)
	}

	return ps.db.Update(func(tx *bbolt.Tx) error {
		b := tx.Bucket([]byte(ps.buckets.raftState))
		if err := b.Put([]byte("state"), data); err != nil {
			return err
		}
		log.Printf("[%s] Saved raft state: term=%d, votedFor=%s", ps.nodeID, currentTerm, votedFor)
		return nil
	})
}

// LoadRaftState loads the persisted Raft state
func (ps *PersistentStorage) LoadRaftState() (currentTerm int32, votedFor string, err error) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	var state RaftState

	err = ps.db.View(func(tx *bbolt.Tx) error {
		b := tx.Bucket([]byte(ps.buckets.raftState))
		data := b.Get([]byte("state"))

		if data == nil {
			// First start - no state saved
			log.Printf("[%s] No raft state found - first start", ps.nodeID)
			return nil
		}

		if err := json.Unmarshal(data, &state); err != nil {
			return fmt.Errorf("failed to unmarshal raft state: %w", err)
		}

		return nil
	})

	if err != nil {
		return 0, "", err
	}

	return state.CurrentTerm, state.VotedFor, nil
}

func readIndex(meta *bbolt.Bucket, name string, fallback int32) (int32, error) {
	raw := meta.Get([]byte(name))
	if raw == nil {
		return fallback, nil
	}
	value, err := strconv.ParseInt(string(raw), 10, 32)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("invalid %s metadata", name)
	}
	return int32(value), nil
}
func putIndex(meta *bbolt.Bucket, name string, value int32) error {
	return meta.Put([]byte(name), []byte(strconv.FormatInt(int64(value), 10)))
}
func entryKey(index int32) []byte { return []byte(fmt.Sprintf("entry_%d", index)) }

// replaceSuffix atomically rewrites conflicting entries and the absolute tail pointer.
func (ps *PersistentStorage) replaceSuffix(entries []*rpc.LogEntry) error {
	return ps.db.Update(func(tx *bbolt.Tx) error {
		logs := tx.Bucket([]byte(ps.buckets.logData))
		meta := tx.Bucket([]byte(ps.buckets.metadata))
		next, err := readIndex(meta, "next_index", 1)
		if err != nil {
			return err
		}
		first := entries[0].Index
		if first < 1 || first > next {
			return fmt.Errorf("invalid suffix start %d (next %d)", first, next)
		}
		for offset, entry := range entries {
			if entry == nil || entry.Index != first+int32(offset) {
				return fmt.Errorf("invalid suffix entry at %d", offset)
			}
			data, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			if err = logs.Put(entryKey(entry.Index), data); err != nil {
				return err
			}
		}
		tail := first + int32(len(entries))
		for index := tail; index < next; index++ {
			if err := logs.Delete(entryKey(index)); err != nil {
				return err
			}
		}
		return putIndex(meta, "next_index", tail)
	})
}
func (ps *PersistentStorage) saveCommit(index int32) error {
	return ps.db.Update(func(tx *bbolt.Tx) error {
		return putIndex(tx.Bucket([]byte(ps.buckets.metadata)), "commit_index", index)
	})
}
func (ps *PersistentStorage) loadLog(base int32) (entries []*rpc.LogEntry, commit int32, err error) {
	err = ps.db.View(func(tx *bbolt.Tx) error {
		meta := tx.Bucket([]byte(ps.buckets.metadata))
		logs := tx.Bucket([]byte(ps.buckets.logData))
		next, err := readIndex(meta, "next_index", 1)
		if err != nil {
			return err
		}
		if base > 0 && meta.Get([]byte("commit_index")) == nil {
			return fmt.Errorf("legacy snapshot lacks a verified commit boundary; recover from a backup, not an automatic migration")
		}
		commit, err = readIndex(meta, "commit_index", base)
		if err != nil {
			return err
		}
		if base < 0 || next <= base || commit < base || commit >= next {
			return fmt.Errorf("inconsistent snapshot %d, commit %d, next %d", base, commit, next)
		}
		for index := base + 1; index < next; index++ {
			var entry rpc.LogEntry
			if err := json.Unmarshal(logs.Get(entryKey(index)), &entry); err != nil {
				return fmt.Errorf("entry %d: %w", index, err)
			}
			if entry.Index != index {
				return fmt.Errorf("entry at %d claims index %d", index, entry.Index)
			}
			entries = append(entries, &entry)
		}
		return nil
	})
	return
}
func (ps *PersistentStorage) bindConfiguration(config []byte, base int32) error {
	return ps.db.Update(func(tx *bbolt.Tx) error {
		meta := tx.Bucket([]byte(ps.buckets.metadata))
		if prev := meta.Get([]byte("static_members")); prev != nil && !bytes.Equal(prev, config) {
			return fmt.Errorf("fixed peer configuration differs from database; refusing to reinterpret quorum")
		}
		if err := putIndex(meta, "compacted_index", base); err != nil {
			return err
		}
		return meta.Put([]byte("static_members"), config)
	})
}

// Close closes the database connection
func (ps *PersistentStorage) Close() error {
	ps.mu.Lock()
	defer ps.mu.Unlock()

	if ps.db != nil {
		return ps.db.Close()
	}
	return nil
}

// stats reads the retained suffix length without walking the log on every dashboard poll.
func (ps *PersistentStorage) stats() (info StorageInfo, err error) {
	info.Path, info.SizeBytes = ps.Path(), ps.SizeBytes()
	err = ps.db.View(func(tx *bbolt.Tx) error {
		meta := tx.Bucket([]byte(ps.buckets.metadata))
		next, err := readIndex(meta, "next_index", 1)
		if err != nil {
			return err
		}
		base, err := readIndex(meta, "compacted_index", 0)
		if err != nil {
			return err
		}
		if base >= next {
			return fmt.Errorf("invalid retained log bounds")
		}
		info.PersistedEntries = next - 1 - base
		var state RaftState
		if raw := tx.Bucket([]byte(ps.buckets.raftState)).Get([]byte("state")); raw != nil {
			if err := json.Unmarshal(raw, &state); err != nil {
				return err
			}
		}
		info.PersistedTerm, info.PersistedVotedFor = state.CurrentTerm, state.VotedFor
		return nil
	})
	return
}

// Snapshot represents a Raft snapshot
type Snapshot struct {
	LastIncludedIndex int32  `json:"last_included_index"` // last log index included in snapshot
	LastIncludedTerm  int32  `json:"last_included_term"`  // term of last_included_index
	Data              []byte `json:"data"`                // serialized state machine data
}

// saveSnapshot commits the image, its boundary, and both log pointers together.
func (ps *PersistentStorage) saveSnapshot(snapshot Snapshot, previousBase, last, commit int32, keepSuffix bool) error {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return ps.db.Update(func(tx *bbolt.Tx) error {
		meta := tx.Bucket([]byte(ps.buckets.metadata))
		logs := tx.Bucket([]byte(ps.buckets.logData))
		end := min(last, snapshot.LastIncludedIndex)
		if !keepSuffix {
			end = last
			last = snapshot.LastIncludedIndex
		}
		for index := previousBase + 1; index <= end; index++ {
			if err := logs.Delete(entryKey(index)); err != nil {
				return err
			}
		}
		if err := putIndex(meta, "compacted_index", snapshot.LastIncludedIndex); err != nil {
			return err
		}
		if err := meta.Put([]byte("snapshot"), data); err != nil {
			return err
		}
		if err := putIndex(meta, "next_index", max(last, snapshot.LastIncludedIndex)+1); err != nil {
			return err
		}
		return putIndex(meta, "commit_index", max(commit, snapshot.LastIncludedIndex))
	})
}

// LoadSnapshot loads the latest snapshot from disk
func (ps *PersistentStorage) LoadSnapshot() (*Snapshot, error) {
	ps.mu.RLock()
	defer ps.mu.RUnlock()

	var snapshot *Snapshot

	err := ps.db.View(func(tx *bbolt.Tx) error {
		meta := tx.Bucket([]byte(ps.buckets.metadata))
		snapshotData := meta.Get([]byte("snapshot"))

		if snapshotData == nil {
			// No snapshot yet
			log.Printf("[%s] No snapshot found - first start", ps.nodeID)
			return nil
		}

		snapshot = &Snapshot{}
		if err := json.Unmarshal(snapshotData, snapshot); err != nil {
			return fmt.Errorf("failed to unmarshal snapshot: %w", err)
		}

		return nil
	})

	return snapshot, err
}
