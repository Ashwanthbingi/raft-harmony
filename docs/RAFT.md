# Consensus and recovery

**Model:** one statically configured group, unique node IDs, stable addresses, independent durable local files, non-Byzantine voters. Deploy exactly one process per voter. Address aliases that identify the same physical voter must never be listed twice. A quorum is `floor(n/2)+1`, including the proposer. A leader can still report its old role during isolation; that alone authorizes neither writes nor strong reads.

- Higher terms clear the prior vote and leader hint. Elections compare `(lastLogTerm,lastLogIndex)`. Retried votes for the same candidate are allowed; other candidates cannot get a second vote. A single node can win its own election.
- `AppendEntries` checks the previous index and term before writing. A mismatched probe is not authority to truncate. Only a conflicting incoming entry can replace an uncommitted suffix; suffix and tail pointer change atomically. Partial acknowledgements and delayed heartbeats cannot roll commit back.
- A strict majority must match an entry from the current term before a leader advances commit. When a new leader inherits an uncommitted tail, it proposes a current-term no-op. The commit index is persisted before queueing apply. Disk failures stop consensus participation and surface as unavailable; restart and investigate rather than resetting the directory.
- `lastApplied` is not a second durable store. On restart an empty state machine restores the durable snapshot, then replays only entries up to the durable commit index. Uncommitted entries remain in the log, not in the KV map. This is safe for this deterministic store; do not attach non-idempotent external side effects to replay.
- A manual snapshot freezes the apply boundary, serializes the KV map and atomically stores the image, index and term while deleting compacted records. bbolt may reuse freed pages instead of shrinking the file. Older followers receive a bounded, single-message InstallSnapshot and then ordinary entries. An already committed newer state is not rolled back; a compatible suffix is retained only if the snapshot-boundary term matches.
- Old DBs with no durable commit index and no snapshot cannot identify which tail entries were committed from disk alone: a new quorum must re-establish the committed prefix. Legacy snapshots lacking a verified commit boundary, unsupported membership entries and inconsistent logs are rejected. Do not delete files to bypass rejection. Back up and investigate offline.
- The strong GET appends a no-op **after receiving the read**, waits for its quorum commit and local application in that leadership term, then reads the state machine under its own lock. This is a log-backed barrier, not a lease or optimized ReadIndex. The read can be ordered at or after the barrier during its call. No synchronized clocks are required. Losing leadership can conservatively return an error for an operation that actually committed.

## RPC regeneration

`rpc/raft.proto` is authoritative. Generated files must not be hand edited. Tested pinned generators, from the repository root with Go's bin directory on PATH:

```sh
go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.11
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.5.1
python -m pip install grpcio-tools==1.76.0
python -m grpc_tools.protoc -I. --go_out=. --go_opt=paths=source_relative --go-grpc_out=. --go-grpc_opt=paths=source_relative rpc/raft.proto
```

Use a virtual environment for the Python compiler. Go plugins must be on PATH; on Windows the default is `$env:USERPROFILE/go/bin`. Wire compatibility is checked by running real vote, append and snapshot calls. Do not change field numbers when evolving the schema.

Audit check: regenerated both Go files into an empty scratch directory from the current schema and compared SHA-256 hashes; both matched the source tree byte-for-byte.
