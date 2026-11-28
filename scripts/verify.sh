#!/usr/bin/env bash
#
# One-command verification for the whole stack.
#
# Runs Go, frontend and Compose configuration checks; saves output in a fresh log directory.
# It deliberately does NOT stop at the first failure. The point is to produce a
# complete list of what is broken in a single run rather than a drip-feed of one
# error at a time.
#
#   scripts/verify.sh                     # everything
#   scripts/verify.sh --skip-integration  # fast pass: build, vet, unit tests, frontend
#   scripts/verify.sh --skip-frontend     # backend only
#   scripts/verify.sh --race              # integration tests under the race detector
#
# Exit code is 0 only if every step that ran passed.

set -uo pipefail

cd "$(dirname "$0")/.." || exit 1
ROOT="$PWD"

RUN_FRONTEND=1
RUN_INTEGRATION=1
RUN_DOCKER=1
RACE=""
GO_TEST_TIMEOUT="25m"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --skip-frontend)    RUN_FRONTEND=0 ;;
    --skip-integration) RUN_INTEGRATION=0 ;;
    --skip-docker)      RUN_DOCKER=0 ;;
    --race)             RACE="-race" ;;
    --timeout)          [[ $# -ge 2 ]] || { echo "--timeout requires a duration" >&2; exit 2; }; GO_TEST_TIMEOUT="$2"; shift ;;
    -h|--help)
      sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
      exit 0 ;;
    *)
      echo "unknown option: $1" >&2
      exit 2 ;;
  esac
  shift
done

GREEN='\033[0;32m'; RED='\033[0;31m'; YELLOW='\033[1;33m'; BLUE='\033[0;34m'; NC='\033[0m'

declare -a STEP_NAMES=()
declare -a STEP_RESULTS=()
declare -a STEP_LOGS=()
failures=0

# Every step's output is also written to a file. The integration tests print a
# full cluster-state dump per failed assertion and run for minutes, so the
# interesting part scrolls out of the terminal buffer; the summary points
# straight at the log instead.
#
# Require a private, writable log directory before running the gates.
mkdir -p "$ROOT/.verify-logs" || exit 1
LOG_DIR=$(mktemp -d "$ROOT/.verify-logs/run.XXXXXXXX") || exit 1
slugify() {
  printf '%s' "$1" | tr '[:upper:]' '[:lower:]' | sed 's/[^a-z0-9]\{1,\}/-/g; s/^-//; s/-$//'
}

# run <name> <command...>
run() {
  local name="$1"; shift
  local log="" rc=0
  [[ -n "$LOG_DIR" ]] && log="$LOG_DIR/$(slugify "$name").log"

  echo
  echo -e "${BLUE}=== ${name} ===${NC}"
  echo -e "${BLUE}\$ $*${NC}"

  if [[ -n "$log" ]]; then
    # rc comes from PIPESTATUS[0], the command itself, so a failing tee cannot
    # be misread as a failing step.
    "$@" 2>&1 | tee "$log"
    rc=${PIPESTATUS[0]}
  else
    "$@" 2>&1
    rc=$?
  fi

  STEP_NAMES+=("$name"); STEP_LOGS+=("$log")
  if (( rc == 0 )); then
    STEP_RESULTS+=("PASS")
    echo -e "${GREEN}--- ${name}: PASS ---${NC}"
  else
    STEP_RESULTS+=("FAIL (exit $rc)")
    failures=$((failures + 1))
    echo -e "${RED}--- ${name}: FAIL (exit $rc) ---${NC}"
    [[ -n "$log" ]] && echo -e "${RED}    full output: ${log}${NC}"
  fi
}

skip() {
  STEP_NAMES+=("$1"); STEP_RESULTS+=("SKIPPED — $2"); STEP_LOGS+=("")
  echo -e "${YELLOW}SKIP ${1}: ${2}${NC}"
}

echo "Raft KV store verification"
echo "repository: $ROOT"
date

# ---------------------------------------------------------------------------
# Go: build, vet, unit tests, integration tests
# ---------------------------------------------------------------------------
if ! command -v go >/dev/null 2>&1; then
  failures=$((failures+1))
  skip "go build"             "go is not installed or not on PATH"
  skip "go vet"               "go is not installed or not on PATH"
  skip "go test (unit)"       "go is not installed or not on PATH"
  skip "go test (integration)" "go is not installed or not on PATH"
else
  echo "go: $(go version)"

  # Build the package, not cmd/node/main.go: cmd/node also contains api.go and
  # the integration test harness, and the single-file form fails to compile.
  run "go build" go build ./...

  # vet catches the mistakes that cost the most time here: printf verb
  # mismatches in the many status log lines, and lost lock copies.
  run "go vet" go vet ./...

  # -short skips everything that starts a cluster, leaving the pure unit tests.
  run "go test (unit)" go test -short ./...

  if [[ $RUN_INTEGRATION -eq 1 ]]; then
    # These start real three-node clusters in-process and wait on real election
    # timeouts (3-6s each), so the timeout is generous by necessity.
    run "go test (integration)" go test $RACE -v -timeout "$GO_TEST_TIMEOUT" ./...
  else
    skip "go test (integration)" "--skip-integration"
  fi
fi

# ---------------------------------------------------------------------------
# Frontend: type check and production build
# ---------------------------------------------------------------------------
if [[ $RUN_FRONTEND -eq 0 ]]; then
  skip "frontend typecheck" "--skip-frontend"
  skip "frontend build"     "--skip-frontend"
elif ! command -v npm >/dev/null 2>&1; then
  failures=$((failures+1))
  skip "frontend typecheck" "npm is not installed or not on PATH"
  skip "frontend build"     "npm is not installed or not on PATH"
else
  echo
  echo "npm: $(npm --version)"
  if [[ ! -d node_modules ]]; then
    run "npm ci" npm ci --legacy-peer-deps
  fi
  # tsc is invoked through node directly rather than through the .bin shim,
  # which does not execute from a Windows-mounted working tree.
  run "frontend typecheck" node node_modules/typescript/bin/tsc --noEmit -p tsconfig.json
  run "frontend tests" npm test
  run "frontend lint" npm run lint
  run "frontend build" npm run build
fi

# ---------------------------------------------------------------------------
# Docker configuration
# ---------------------------------------------------------------------------
if [[ $RUN_DOCKER -eq 0 ]]; then
  skip "docker config" "--skip-docker"
elif ! command -v docker >/dev/null 2>&1; then
  failures=$((failures+1))
  skip "docker config" "docker is not installed or not on PATH"
else
  run "docker config" bash scripts/validate-docker.sh
fi

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
echo
echo "================= SUMMARY ================="
for i in "${!STEP_NAMES[@]}"; do
  result="${STEP_RESULTS[$i]}"
  case "$result" in
    PASS)     printf "  ${GREEN}%-8s${NC} %s\n" "PASS" "${STEP_NAMES[$i]}" ;;
    SKIPPED*) printf "  ${YELLOW}%-8s${NC} %s (%s)\n" "SKIP" "${STEP_NAMES[$i]}" "${result#SKIPPED — }" ;;
    *)        printf "  ${RED}%-8s${NC} %s — %s\n" "FAIL" "${STEP_NAMES[$i]}" "$result" ;;
  esac
done
echo "==========================================="

if (( failures > 0 )); then
  echo -e "${RED}${failures} step(s) failed.${NC}"

  # Reprint the failing assertions at the bottom. `go test -v` logs thousands of
  # PASS lines, and the summary table alone does not say which assertion broke.
  for i in "${!STEP_NAMES[@]}"; do
    case "${STEP_RESULTS[$i]}" in PASS|SKIPPED*) continue ;; esac
    log="${STEP_LOGS[$i]}"
    [[ -f "$log" ]] || continue
    echo
    echo -e "${RED}### ${STEP_NAMES[$i]} — failing lines ###${NC}"
    # --- FAIL markers, panics, and the assertion text Go indents beneath them.
    # Captured first rather than piped into head: head closing the pipe early
    # would SIGPIPE grep, and pipefail would read that as "no matches found".
    excerpt=$(grep -nE '^[[:space:]]*(---[[:space:]]*FAIL|FAIL|panic:|.*_test\.go:[0-9]+:)' "$log" || true)
    if [[ -n "$excerpt" ]]; then
      printf '%s\n' "$excerpt" | head -n 60
    else
      tail -n 40 "$log"
    fi
    echo -e "${YELLOW}    full output: ${log}${NC}"
  done

  echo
  echo "Paste the failing lines above (or the log file) back and it can be fixed directly."
  exit 1
fi

echo -e "${GREEN}Everything that could run, passed.${NC}"
echo -e "logs: ${LOG_DIR}"
echo
echo "Next, run the stack for real:"
echo "  docker compose up --build                 # cluster + dashboard on :8080"
echo "  scripts/start_cluster.sh                  # or run the three nodes locally"
