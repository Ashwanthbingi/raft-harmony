#!/usr/bin/env bash
#
# Validates the Docker configuration before deployment.
#
# The previous version could never report success:
#   * `docker-compose config -f FILE` puts -f after the subcommand, where it is
#     not a valid flag; the first check always failed and the script exited 1
#   * `docker build --dry-run` is not a Docker or buildx flag, so both arms of
#     each Dockerfile check always failed and the "validated" message was
#     unreachable
#   * docker-compose-monitoring.yml and Dockerfile.frontend were never checked
#   * the port check omitted 8080 (frontend), 9090 and 3001 (monitoring)
#
set -uo pipefail

cd "$(dirname "$0")/.."

GREEN='\033[0;32m'; RED='\033[0;31m'; YELLOW='\033[1;33m'; NC='\033[0m'
failures=0

pass() { echo -e "${GREEN}PASS${NC} $1"; }
warn() { echo -e "${YELLOW}WARN${NC} $1"; }
fail() { echo -e "${RED}FAIL${NC} $1"; failures=$((failures + 1)); }

echo "=== Raft KV Store Docker validation ==="
echo

# --- Docker present -------------------------------------------------------
if ! command -v docker >/dev/null 2>&1; then
  fail "docker is not installed or not on PATH"
  exit 1
fi
pass "docker present ($(docker --version))"

# Compose v2 is a docker subcommand; v1 is a separate binary. Support both.
if docker compose version >/dev/null 2>&1; then
  COMPOSE=(docker compose)
elif command -v docker-compose >/dev/null 2>&1; then
  COMPOSE=(docker-compose)
else
  fail "neither 'docker compose' nor 'docker-compose' is available"
  exit 1
fi
pass "compose present (${COMPOSE[*]})"
echo

# --- Compose files parse and resolve --------------------------------------
# -f belongs before the subcommand. `config -q` parses, interpolates and
# validates without printing the merged document.
check_compose() {
  local label="$1"; shift
  local diagnostic
  if diagnostic=$("${COMPOSE[@]}" "$@" config -q 2>&1); then
    pass "$label parses"
  else
    fail "$label does not parse"
    printf '      %s\n' "$diagnostic"
  fi
}

check_compose "docker-compose.yml"                    -f docker-compose.yml
check_compose "docker-compose.dev.yml"                -f docker-compose.dev.yml
# The monitoring file is an overlay: it references the node services and the
# raft-network defined in the base file, so it only resolves in combination.
check_compose "monitoring overlay (base + monitoring)" -f docker-compose.yml -f docker-compose-monitoring.yml
echo

# --- Dockerfiles exist and reference a buildable package ------------------
for f in Dockerfile Dockerfile.dev Dockerfile.frontend; do
  if [[ -f "$f" ]]; then
    pass "$f present"
  else
    fail "$f missing"
  fi
done

# cmd/node contains api.go as well as main.go, so building the single file
# fails with "undefined: newAPI". Catch a regression to that form.
#
# Two earlier mistakes in this check:
#   * it matched comment lines, and Dockerfile's own comment explains the trap
#     by quoting the bad command - so it failed against a correct Dockerfile
#   * it required a literal "go build"/"go run", which never matches
#     Dockerfile.dev's exec form: ENTRYPOINT ["go", "run", "./cmd/node"]
# Matching the path itself on any non-comment line covers both forms; no
# legitimate Dockerfile line names that file.
if grep -vhE '^[[:space:]]*#' Dockerfile Dockerfile.dev 2>/dev/null |
   grep -qF 'cmd/node/main.go'; then
  fail "a Dockerfile builds cmd/node/main.go; build the package (./cmd/node) instead"
else
  pass "Dockerfiles build the ./cmd/node package, not a single file"
fi

# The image sets ENTRYPOINT, so a compose `command:` must not repeat the
# binary: Go stops parsing flags at the first non-flag argument.
if grep -qE '^\s*-\s*\./raft-node\s*$' docker-compose.yml docker-compose.dev.yml 2>/dev/null; then
  fail "a compose command: repeats ./raft-node on top of the image ENTRYPOINT; every flag after it is ignored"
else
  pass "compose command: lists contain flags only"
fi
echo

# --- Host ports free ------------------------------------------------------
# 8001-8003 node HTTP, 9001-9003 node Raft, 8080 dashboard,
# 9090 Prometheus, 3001 Grafana.
#
# Pick a probe once. Git Bash on Windows has neither lsof nor ss, which made
# this whole section emit a single WARN and skip every port. Windows netstat is
# reachable from Git Bash and prints "LISTENING" (Linux netstat prints "LISTEN",
# so it is only trusted on Windows shells).
PORT_PROBE=none
if command -v lsof >/dev/null 2>&1; then
  PORT_PROBE=lsof
elif command -v ss >/dev/null 2>&1; then
  PORT_PROBE=ss
elif command -v netstat >/dev/null 2>&1 &&
     [[ "${OSTYPE:-}" == msys* || "${OSTYPE:-}" == cygwin* || "${OSTYPE:-}" == win32* ]]; then
  PORT_PROBE=netstat
fi

port_in_use() {
  case "$PORT_PROBE" in
    lsof) lsof -i ":$1" -sTCP:LISTEN -t >/dev/null 2>&1 ;;
    ss)   ss -ltn "sport = :$1" 2>/dev/null | grep -q LISTEN ;;
    # "  TCP    0.0.0.0:8001    0.0.0.0:0    LISTENING    1234"
    netstat) netstat -ano 2>/dev/null |
               grep -qE "[:.]$1[[:space:]]+[^[:space:]]+[[:space:]]+LISTENING" ;;
    *) return 2 ;;
  esac
}

if [[ "$PORT_PROBE" == none ]]; then
  warn "cannot check host ports (no lsof, ss or Windows netstat) - if 'compose up' fails to bind, free 8001-8003, 9001-9003, 8080, 9090, 3001"
else
  for port in 8001 8002 8003 9001 9002 9003 8080 9090 3001; do
    if port_in_use "$port"; then
      warn "port $port is in use (possibly by the running stack); configuration is still valid"
    else
      pass "port $port free"
    fi
  done
fi
echo

# --- Referenced mount sources exist ---------------------------------------
for f in prometheus.yml prometheus-rules.yml grafana-datasources.yml \
         grafana-dashboards/dashboards.yml grafana-dashboards/raft-replication.json; do
  if [[ -f "$f" ]]; then
    pass "$f present"
  else
    fail "$f is mounted by a compose file but does not exist"
  fi
done
echo

if (( failures > 0 )); then
  echo -e "${RED}${failures} check(s) failed.${NC}"
  exit 1
fi
echo -e "${GREEN}All checks passed.${NC}"
