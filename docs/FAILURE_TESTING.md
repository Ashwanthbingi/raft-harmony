# Failure testing

The harness in `cmd/node/cluster_test.go` runs real gRPC services on ephemeral loopback ports, real HTTP, private registries and a temporary DB per node. Its stop operation closes servers and reopens the same data directory, not a physical power-cut. The Docker acceptance run additionally stops and recreates actual containers, preserving named volumes.

| Scenario | Test/evidence | Expected result |
|---|---|---|
| One follower or leader fails and restarts | `TestFollowerFailureKeepsQuorum`, `TestLeaderFailureElectsNewLeader`; Compose acceptance | Two can commit; a restarted voter converges |
| Isolated old leader | `TestMinorityPartitionCannotCommit`, `TestReadBarrierAndAdmission` | Minority cannot commit; old leader cannot confirm a strong read; divergent uncommitted write disappears after healing |
| Pause, return, step-down | `TestChaosControlsDriveTheRealCluster` | Health reflects pause; other voters elect and commit; resumed node catches up |
| Lag across compaction | `TestColdRestartAndSnapshotCatchup` | Follower must receive snapshot over gRPC, then apply suffix |
| All nodes stop and rejoin | same Go test, plus `scripts/acceptance.py` | Data visible after cold restart/recreation without overwriting the key |
| Failed storage or damaged metadata | `TestVoteSurvivesRestartAndStorageFailure`, `TestRefuseCorruptLogOrReconfiguredQuorum` | Failed write must not grant a vote, corrupt prefix refuses startup |
| Delayed heartbeat, suffix conflict, even quorum | `TestConflictReplacementAndDelayedHeartbeat`, `TestEvenQuorumRequiresStrictMajority` | No commit rollback, no committed-prefix truncation, no commit with exactly half |
| Simultaneous campaigns with delayed gRPC | `TestSimultaneousElectionsAndDelayedRPCs` | Hold votes until all nodes self-vote, then release them with 75 ms per-RPC delay. No term-one winner; elect in a later term and replicate to all three. |
| General packet delay/reordering, power failure, host loss, disk full at each fsync | Not exhaustively tested | No formal or physical-failure guarantee claimed |

```sh
go test -race -count=1 ./raft ./cmd/node
```

For a **fresh disposable local project only**, with the demo ports free:

```sh
docker compose -p rh-audit-interview -f docker-compose.yml -f docker-compose-monitoring.yml up -d --build --wait
python scripts/acceptance.py rh-audit-interview
```

This writes a uniquely named key, stops the identified leader, writes through the replacement, restarts the old leader, takes **only that project** down without `-v`, recreates containers and verifies data plus monitoring. It refuses non-audit names and checks port ownership. Never point it at valuable application data. Shut down with the same Compose project and files, without deleting volumes.

## Native process-crash acceptance (no Docker)

PowerShell: `go build -o "$env:TEMP/raft-audit-node.exe" ./cmd/node` then `python scripts/native_acceptance.py "$env:TEMP/raft-audit-node.exe"`. Use an unused output filename. Git Bash: `out=$(mktemp -d) && go build -o "$out/raft-audit-node.exe" ./cmd/node && python scripts/native_acceptance.py "$out/raft-audit-node.exe"`. On Linux the `.exe` suffix is optional. The harness launches only its own processes on ephemeral loopback ports, uses a fresh data directory per voter, abruptly terminates its elected leader, commits with a majority, reopens all three DBs and issues a quorum read. It prints the private scratch directory and leaves its logs and DBs for inspection; it never targets the regular development database. Optionally add `--dashboard <absolute-path-to-.output/server/index.mjs>` for a **node-server** production build with Chrome and Python Playwright installed. This path exercises the actual browser and backend, not Prometheus or Grafana.
