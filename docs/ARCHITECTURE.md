# Architecture

`browser → per-node HTTP → proposal on elected leader → gRPC AppendEntries → bbolt on quorum → ordered apply → KV map → HTTP acknowledgement`

One process owns a private bbolt file, a mutex-protected Raft instance, an in-memory `map[string]string`, two network listeners, a metrics registry and an event ring. There is no external RocksDB service and no shared filesystem between voters. Docker publishes HTTP on loopback; the three internal gRPC endpoints are `node{1,2,3}:9000`. The browser uses host-published HTTP addresses, not Docker DNS. Prometheus instead scrapes service DNS on port 8000. Grafana queries Prometheus over the project network.

`cmd/node/main.go` parses flags/environment, binds both ports before campaigning, assembles the state machine, and starts HTTP/gRPC. Startup validates durable metadata, restores the checkpoint and applies the committed suffix before serving. SIGTERM/interrupt closes servers, joins consensus workers and closes bbolt. Exit/re-election is not a client-visible transaction.

`raft/election.go` persists the term and vote before campaigning or granting a vote. Timeouts are randomized (3–6 s, checked periodically); heartbeats run at 1 s and proposals wake replication immediately. `raft/log.go` bounds replication to one outstanding round per peer. A successful matching prefix advances `matchIndex`; `nextIndex` backs off on a mismatch. Leaders commit a current-term entry on a strict majority. Follower commit is bounded by the prefix proven by that RPC and never decreases. One ordered applier updates `lastApplied` after the store callback. The write waiter also checks leadership and term, not just index reuse.

`raft/persistence.go` stores term/vote, absolute log positions, commit boundary, snapshot and peer configuration. `raft/snapshot.go` serializes capture/install with apply; an image and its boundary are persisted in a single write transaction. Read-only GET is local by default; the opt-in consistency barrier takes the same quorum path as a write. See [Raft](RAFT.md) and [API](API.md).

## Implementation inventory

| Feature | Implementation location | Status | Evidence |
|---|---|---|---|
| Static elections / log matching / majority apply | raft/election.go, raft/log.go | Implemented and tested | Election, even-voter, conflict-replacement and minority tests |
| Durable term/vote, commit and suffix | raft/persistence.go | Implemented and tested | Restart, double-vote, damaged log and unavailable DB tests |
| KV storage, ordered apply and local reads | kv/store.go, cmd/node/api.go | Implemented and tested | Store and live HTTP tests |
| Strong single-key read (per-read log barrier) | cmd/node/api.go | Implemented and tested | Positive, isolated-leader and concurrent client tests |
| Manual checkpoint, compaction, remote install, restart | raft/snapshot.go, rpc/raft.proto | Implemented and tested | Offline voter installs image then suffix; all voters cold restart |
| React probes, log, feed and operations | src/hooks, src/components, src/routes | Implemented and tested | Integration suite and browser checks; coverage by surface in integration report |
| Metrics, scrape and visualization | metrics, prometheus.yml, grafana-dashboards | Implemented and tested | Counters move, targets scraped, provisioned dashboard returned |
| Pause, partition, heal and step-down | raft/chaos.go, cmd/node/api.go | Implemented and tested | Quorum, isolation, healing and disabled-control tests |
| Automatic snapshots / streaming snapshots | raft/snapshot.go | Missing | Explicit checkpoint; 3 MiB unary limit |
| Exactly-once client sessions | client protocol | Missing | No durable request ID or retry cache |
| Runtime membership | HTTP /add-peer and /remove-peer | Missing | Intentionally 501; no joint consensus |
| RocksDB | none | Not applicable | bbolt is the implemented durability layer |
| Physical power-loss and multi-host validation | deployment | Missing | Actual process crashes and logical partitions were tested; physical failure guarantees are not established |
| Multi-Raft, TLA+, cross-shard transactions | none | Missing | Deferred, not represented as working features |
