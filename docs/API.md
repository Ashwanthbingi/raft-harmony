# HTTP API

Each node serves the same API. Configure node addresses; a leader ID is not necessarily an HTTP hostname. JSON application errors have `ok:false`, `code`, `error` (and contextual fields such as `leaderId`, `nodeId`, `index` or `term`). Endpoints are for a trusted local deployment. Use JSON; do not put sensitive values in query strings.

| Method and path | Request | Response / semantics |
|---|---|---|
| GET or HEAD `/health` | none | Local health/status/reason. 503 for unavailable; degraded can be 200. Not a write readiness guarantee. |
| GET `/api/node` | none | `{raft,kv,health,runtime,storage,...}`; status has term, role, leader, absolute log/commit/applied indices, snapshot boundary, peer observations. `storage.persistedEntries` counts only retained entries; an unreadable durable summary returns 503 `STORAGE_UNAVAILABLE`. |
| GET `/api/raft/log` | `?limit=50` | Retained log entries with term/index/command and committed/applied flags; compacted history is absent. |
| GET `/api/kv/entries` | `?limit=50&offset=0` | Local entries, total, page and applied position. No stable cursor across writes. |
| GET `/api/events` or `/api/events/stream` | `?since=SEQ`; stream supports `Last-Event-ID` | Bounded per-node event history or SSE named events with sequence, timestamp and fields. No durable global order. |
| POST or PUT `/set` | `{"key":"color","value":"blue"}` | On success `ok:true,durable:true,index,term,nodeId,key,value,latencyMs`. Nonempty key/value; keys ≤256 bytes and no ASCII space/tab/line breaks. |
| POST or DELETE `/delete` | `{"key":"color"}` | Ordered delete, including when absent. `existed` is a pre-proposal observation, not atomic compare-and-delete. |
| GET `/get` | `?key=color[&consistency=local|linearizable]` | `{found,value,servedBy,lastApplied,linearizable,...}`; missing key is 200 with `found:false`. Local/default may be stale even on a leader. Strong mode requires a live quorum and only succeeds at the leader. |
| GET `/keys`, `/range`, `/prefix` | `limit,offset`; `start,end`; `prefix` | Local paged key names, key/value range `[start,end)`, or prefix matches respectively. Empty end means no upper bound. |
| POST `/batch/get` | `{"keys":["a","b"]}` | Local results, found/missing counts. |
| POST `/batch/set`; POST or DELETE `/batch/delete` | `{"operations":[{"key":"a","value":"b"}]}`; `{"keys":["a"]}` | Per-key acceptance, totals, durability/error. Max 256 items; **not atomic**. Inspect `failed` and `results`, not just HTTP status. |
| GET `/peers` | none | Fixed voter set, peer observations and calculated majority. |
| POST `/add-peer`, `/remove-peer` | none supported | 501 `FIXED_MEMBERSHIP`; reconfiguration is deliberately unavailable. |
| POST `/api/snapshot` | no body | Snapshot index, term, size, remaining entries, duration. 409 on no new state or refusal. |
| GET `/chaos/status`; POST `/chaos/pause`, `/chaos/resume`, `/chaos/step-down` | no body | Actual consensus controls, not process management. Mutations require opt-in. |
| POST `/chaos/partition`, `/chaos/heal` | `{"peers":["node2","node2:9000"]}` | Local inbound node IDs/outbound addresses; empty heal clears all local blocks. |
| GET `/metrics` | none | Prometheus exposition, per-node registry. |

**Failure contract:** 400 malformed/invalid operation; 403 forbidden origin or disabled chaos; 405 unsupported method; 409 known follower (`NOT_LEADER` with leader ID) or snapshot conflict; 503 no leader; 504 commit/apply not confirmed within 10 s. The 1 MiB body cap rejects known oversized bodies with 413; oversized chunked JSON may be reported as invalid input. HTTP cancellation stops waiting; it cannot unpropose an entry. No automatic 307 redirect. Follow a known `NOT_LEADER` refusal once; a timeout or transport error has **unknown write outcome**. No durable client IDs, deduplication or exactly-once guarantee. Repeating SET/DELETE can reorder with another client's change.

## Example

PowerShell (three local HTTP ports; discover the leader rather than assuming node1):

```powershell
$leader = 8001..8003 | Where-Object { (Invoke-RestMethod "http://localhost:$_/api/node").raft.isLeader } | Select-Object -First 1
if (!$leader) { throw 'No observed leader' }
Invoke-RestMethod -Method Post -Uri "http://localhost:$leader/set" -ContentType application/json -Body (@{key='color';value='blue'} | ConvertTo-Json)
Invoke-RestMethod "http://localhost:$leader/get?key=color&consistency=linearizable"
```

Git Bash, set `port` to the port whose `/api/node` reports `isLeader:true`:

```bash
curl -fsS -X POST -H 'Content-Type: application/json' -d '{"key":"color","value":"blue"}' "http://localhost:$port/set"
curl -fsS "http://localhost:$port/get?key=color&consistency=linearizable"
curl -N "http://localhost:$port/api/events/stream"
```
