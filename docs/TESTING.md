# Verification

Run from the repo root. To invoke from elsewhere pass the full path to the script; a shell cannot find `scripts/verify.sh` relative to an unrelated home directory. Both scripts anchor subsequent commands at their own repository root. Missing required tools fail the gate; intentionally skipped groups are listed. Bash keeps a new `.verify-logs/run.*` directory per invocation and propagates the command's status, not tee's status. Configuration validation is not a substitute for starting services.

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/verify.ps1 -Race
```

```bash
bash scripts/verify.sh --race
```

Individual gates: `go test ./...`, `go test -race ./...`, `go vet ./...`, `go build ./...`, `npm test`, `npm run typecheck`, `npm run lint`, `npm run build`, `docker compose config -q`. PowerShell can use `npm.cmd` to avoid PowerShell execution policy on npm.ps1. On Windows the race detector needs CGO and a compatible C compiler; it **ran successfully** with MinGW here. `go test -short ./...` skips the actual three-node socket tests. For uncached results add `-count=1`.

`cmd/node/integration_test.go` verifies election, writes/deletes, convergence, dashboard JSON, SSE, increasing Prometheus counters, failure controls and partitions. `cmd/node/recovery_test.go` adds a follower catching up past compaction, simultaneous cold restart, isolated-leader barrier refusal, malformed JSON, denied membership and concurrent write/strong-read pairs. `raft/safety_test.go` tests durable votes, strict even quorums, delayed heartbeats, damaged or incompatible data. `raft/events_test.go` stresses ordered delivery during subscriber churn. `scripts/frontend.test.mjs` is a client contract test using HTTP fixtures, **not** evidence the backend works; live acceptance uses the real nodes.

For deployment verification run [failure acceptance](FAILURE_TESTING.md). After the stack is steady, optional browser verification: install `playwright==1.56.0` in a virtual environment and Google Chrome, then `python scripts/browser_check.py rh-audit-interview`. It creates a unique test key through React, reads it through React, checks dashboard quorum and renders the Grafana replication panel. Run only on a disposable project. CI definition: `.github/workflows/verify.yml`; hosted CI was not run from this checkout.

See [engineering report](ENGINEERING_REPORT.md) for the actual outcomes and failed initial checks. `node_modules` includes a historical Go source dependency, so `go test ./...` may enumerate `node_modules/flatted/golang/pkg/flatted`; that package has no tests and is not part of the Raft server binary.

For the exact final Go toolchain, clean npm-lockfile results, native process crash evidence, earlier complete Compose acceptance and the **blocked final Docker rebuild**, see the [dated results](ENGINEERING_REPORT.md). CI also defines a separate Linux Compose failover/recreation job; local process acceptance is independently runnable without Docker using [the native harness](FAILURE_TESTING.md).

`TestSimultaneousElectionsAndDelayedRPCs` holds the real vote RPCs until all three voters have self-voted, delays RPC handling by 75 ms, then checks that a distinct later term elects a leader and all three apply a write. The targeted race run passed three consecutive iterations.
