# Raft Harmony — distributed key-value store

Three Go voters replicate a string KV state machine over gRPC. The durable engine is **bbolt, not RocksDB**. A React/TanStack dashboard reads each node's HTTP API and SSE feed. This is a fixed-membership, trusted-local-network demonstration, not a public database service.

## Start with Docker Desktop or Docker Engine

From this repository, in PowerShell or Git Bash:

```sh
docker compose -f docker-compose.yml -f docker-compose-monitoring.yml up -d --build --wait
docker compose -f docker-compose.yml -f docker-compose-monitoring.yml ps
```

Dashboard: `http://localhost:8080/dashboard`; client APIs: `http://localhost:8001` through `:8003`; Prometheus: `http://localhost:9090`; Grafana: `http://localhost:3001`. The monitoring overlay is optional. Chaos endpoints are disabled unless explicitly enabled. A running HTTP server is not proof of quorum.

```sh
docker compose -f docker-compose.yml -f docker-compose-monitoring.yml down
```

This retains all five named volumes. Do not mix manual nodes with Compose on the same HTTP ports. Existing users: see the database/ownership upgrade cautions before mounting a previous volume.

## Engineering guide

- [Development and Windows troubleshooting](docs/DEVELOPMENT.md) · [API and consistency](docs/API.md)
- [Architecture and implementation inventory](docs/ARCHITECTURE.md) · [Raft invariants](docs/RAFT.md)
- [Dashboard integration](docs/INTEGRATION_REPORT.md) · [Metrics and Grafana](docs/OBSERVABILITY.md)
- [Verification](docs/TESTING.md) · [Failure testing](docs/FAILURE_TESTING.md) · [Benchmark results](docs/BENCHMARKS.md)
- [Security and storage boundaries](docs/SECURITY.md) · [Engineering audit and evidence](docs/ENGINEERING_REPORT.md)

The task summaries, root-level guides and OpenAPI file predate this implementation. They are historical references, **not** the supported deployment procedure or authoritative API contract.
