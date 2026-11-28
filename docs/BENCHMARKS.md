# Measured benchmark

26 November 2026, Windows/amd64, Go 1.26.5, AMD Ryzen 7 5800HS, default GOMAXPROCS 16. One in-process voter; serial caller, private temporary bbolt file, synchronous durability; no HTTP/gRPC/client concurrency. The measured operation proposes a SET record, persists log and commit, waits for application to an empty callback. This isolates Raft's durable path, **not end-to-end KV service throughput**. Percentiles use nearest rank and include the polling waiter.

```sh
go test ./raft -run '^$' -bench BenchmarkSoloDurableWrite -benchtime=100x -count=1
```

| Count | Mean | Rate | Median | p95 | p99 |
|---:|---:|---:|---:|---:|---:|
| 100 | 5.634 ms | 177.5 ops/s | 5.429 ms | 7.181 ms | 7.882 ms |

One short run, not a capacity estimate. No measured three-voter HTTP throughput, read latency distribution, snapshot throughput or controlled recovery benchmark in this audit. Measure those independently with explicit storage, value sizes, network RTT and client concurrency before making performance claims.
