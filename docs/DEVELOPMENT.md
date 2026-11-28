# Development and operation

Use one mode: **Compose** for a complete demo, or **native nodes** plus the dashboard dev server. Monitoring runs on the Compose network, not against a manually launched cluster. Go 1.26.11 or newer (see `go.mod`); Node 22.18+ or 24 and npm for native frontend, Docker Desktop/Linux containers and Compose v2+ for deployment. Start Docker Desktop first.

## PowerShell

```powershell
Set-Location C:\Users\Aswan\raft-harmony
$stack = @('-f','docker-compose.yml','-f','docker-compose-monitoring.yml')
docker compose @stack config -q
docker compose @stack up -d --build --wait
docker compose @stack ps
docker compose @stack logs --tail=50 node1 frontend
Invoke-RestMethod http://localhost:8001/api/node
Invoke-RestMethod http://localhost:3001/api/health
docker compose @stack restart node2
docker compose @stack down
```

Dashboard `/dashboard` and `/operations` on localhost:8080; Grafana localhost:3001 (`admin/admin` demo default), Prometheus localhost:9090. Node HTTP ports 8001–8003, internal gRPC 9000 **not published**. Use the same `-p` and `-f` arguments for every operation. `down` preserves named volumes; `stop` retains containers too. For a fresh isolated demo choose an unused project name (e.g. `-p rh-audit-interview`) **and** ensure the host ports are free. Never use an existing volume as scratch space. Set `$env:ENABLE_CHAOS='true'` or `$env:GRAFANA_PASSWORD='...'` before `up` when desired; Grafana's initial password only initializes a new database.

## Git Bash

```bash
cd /c/Users/Aswan/raft-harmony
stack=(-f docker-compose.yml -f docker-compose-monitoring.yml)
docker compose "${stack[@]}" up -d --build --wait
docker compose "${stack[@]}" logs --tail=50 node1
curl -fsS http://localhost:8001/health
docker compose "${stack[@]}" down
```

## Native development

```powershell
powershell -ExecutionPolicy Bypass -File scripts/start_cluster.ps1
# Separate terminal, from the same directory:
npm.cmd ci --legacy-peer-deps
npm.cmd run dev -- --port 3000
```

Git Bash: `bash scripts/start_cluster.sh`; in another terminal `npm ci --legacy-peer-deps && npm run dev -- --port 3000`. Stop with Enter (PowerShell) or Ctrl+C (Bash). Only the launcher's own children are stopped. Opt in to chaos with `-EnableChaos` or `ENABLE_CHAOS=true bash scripts/start_cluster.sh`. Use a clean checkout for `npm ci`: this historical repository tracks parts of `node_modules`; npm reinstalls it. Do not overwrite a developer's locally changed dependencies. The separate `docker-compose.dev.yml` source-mounted stack uses its own data volumes and occupies the same HTTP ports.

**One-voter experiment** (use a new directory, not a three-voter DB): `go run ./cmd/node -id=solo -http_addr=127.0.0.1:8101 -raft_addr=127.0.0.1:9101 -data_dir=data/solo`. Build the package, not `main.go`: `newAPI` lives in its sibling `api.go`. Flags override `RAFT_NODE_ID`, `RAFT_HTTP_ADDR`, `RAFT_ADDR`, `RAFT_ADVERTISE_ADDR`, `RAFT_PEERS`, `DATA_DIR`, `ENABLE_CHAOS`. Advertise a routable address when listening on a wildcard.

## Port and volume troubleshooting

```powershell
Get-NetTCPConnection -State Listen -LocalPort 9001 | Select-Object LocalAddress,OwningProcess,@{n='Name';e={(Get-Process -Id $_.OwningProcess).Name}}
Get-Process -Id 23244,2472 -ErrorAction SilentlyContinue
docker ps -a --format '{{.Names}} {{.Ports}} {{.Status}}'
docker inspect raft-frontend --format '{{json .Config.Labels}}'
docker compose ls -a
docker volume ls
```

Git Bash: `netstat -ano | grep ':9001'` on Windows, or `ss -ltnp` on Linux. Both old PIDs and the 9001 listener were absent at inspection; their historical identities cannot be recovered from current state. The stopped `raft-frontend` container had project label `ashwanthbingi-legendary-couscous`, not this checkout. No legacy container or volume was removed. Fixed container names have been removed; project isolation does not isolate published host ports.

New node images run as UID/GID **10001**. Fresh named data volumes inherit that ownership. Older root-owned 0600 bbolt files must be backed up offline, identified by Compose project/service/mount, and made writable to UID 10001 by the operator. Do not recursively change ownership across volumes; migrate only the verified node directory and its own DB. Do not start two writers, copy a live DB file, or change a database's voter set. For incompatible old snapshots, keep the original data and recover from a verified backup. See [Raft](RAFT.md).

If Docker starts reporting `metadata_v2.db: read-only file system` or HTTP 500 from the engine, stop deployment attempts. Inspect both Windows free space and Docker Desktop's disk image location/limits. Back up valuable volumes using your recovery process; restore a writable engine with the owner before retrying. `docker compose config -q` can still pass when no container can be created. Do not reset Docker Desktop, delete its VM disk, prune volumes, or run `down -v` to make a demo pass. The native mode does not depend on Docker Desktop. npm and `package-lock.json` are the supported frontend install path; the historical Bun lock was not regenerated or tested.
