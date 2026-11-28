#!/usr/bin/env bash
set -eu -o pipefail
cd "$(dirname "$0")/.."
for port in 8001 8002 8003 9001 9002 9003; do
  if (echo > /dev/tcp/127.0.0.1/$port) 2>/dev/null; then echo "Port $port is occupied; no processes were stopped." >&2; exit 1; fi
done
go build -o ./raft-node-local ./cmd/node
mkdir -p .verify-logs
logdir=$(mktemp -d .verify-logs/manual.XXXXXXXX)
pids=()
cleanup() { for pid in "${pids[@]}"; do if jobs -pr | grep -Fxq "$pid"; then kill "$pid" 2>/dev/null || true; fi; done; wait || true; }
trap cleanup EXIT
trap 'exit 130' INT TERM
for num in 1 2 3; do
  peers=(); for peer in 1 2 3; do [[ "$peer" == "$num" ]] || peers+=("127.0.0.1:900$peer"); done
  ./raft-node-local -id="node$num" -http_addr="127.0.0.1:800$num" -raft_addr="127.0.0.1:900$num" -peers="$(IFS=,; echo "${peers[*]}")" -data_dir="data/node$num" -enable-chaos="${ENABLE_CHAOS:-false}" >"$logdir/node$num.log" 2>&1 &
  pids+=("$!")
done
echo "Cluster starting; logs: $logdir. Press Ctrl+C to stop."
wait -n
exit 1
