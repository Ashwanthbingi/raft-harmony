package raft

import (
	"distributed-kv-raft/rpc"
	"sort"
	"testing"
	"time"
)

func BenchmarkSoloDurableWrite(b *testing.B) {
	node, err := NewRaftWithOptions("bench", nil, nil, Options{DataDir: b.TempDir(), Apply: func(*rpc.LogEntry) {}})
	if err != nil {
		b.Fatal(err)
	}
	defer node.Close()
	node.StartElection()
	samples := make([]time.Duration, b.N)
	b.ResetTimer()
	for number := range samples {
		start := time.Now()
		idx, term, ok := node.StartCommand("SET key value")
		if !ok {
			b.Fatal("not leader")
		}
		if err := node.WaitForApplied(idx, term, time.Second); err != nil {
			b.Fatal(err)
		}
		samples[number] = time.Since(start)
	}
	b.StopTimer()
	sort.Slice(samples, func(left, right int) bool { return samples[left] < samples[right] })
	for _, p := range []struct {
		percent int
		label   string
	}{{50, "p50-us"}, {95, "p95-us"}, {99, "p99-us"}} {
		b.ReportMetric(float64(samples[(len(samples)*p.percent+99)/100-1].Microseconds()), p.label)
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "ops/s")
}
