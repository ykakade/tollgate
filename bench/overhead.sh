#!/usr/bin/env bash
# Run the gateway overhead benchmark: the same mix of Anthropic requests,
# sent direct to the fake provider and through a gateway. The fake provider
# waits a fixed time before the first token and between tokens, so the
# upstream is the same in each run. See docs/benchmark.md.
#
# Prerequisites: Linux, Go, curl. taskset only if you set the CPU sets.
#
# By default, the script starts Tollgate with bench/tollgate.yaml and
# writes the results to testdata/bench and the chart to
# docs/assets/bench.svg. Set BENCH_TARGET to the base URL of a gateway that
# you started yourself to measure that gateway instead. The environment
# variables below change the run.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=${BENCH_WORK:-$ROOT/bench/.work}
TARGET_URL=${BENCH_TARGET:-}
if [[ -n $TARGET_URL ]]; then
  TARGET_NAME=${BENCH_TARGET_NAME:-gateway}
  RESULTS=${BENCH_RESULTS:-$WORK/results-$TARGET_NAME}
  CHART=${BENCH_CHART:-$RESULTS/bench.svg}
else
  TARGET_NAME=tollgate
  RESULTS=${BENCH_RESULTS:-$ROOT/testdata/bench}
  CHART=${BENCH_CHART:-$ROOT/docs/assets/bench.svg}
fi
TARGET_KEY=${BENCH_TARGET_KEY:-bench}
TARGET_PID=${BENCH_TARGET_PID:-0}
# Extra request headers for the target, separated by ";", for example
# "x-portkey-provider: anthropic;x-portkey-custom-host: http://127.0.0.1:18090".
TARGET_HEADERS=${BENCH_TARGET_HEADERS:-}
REDIS_URL=${BENCH_REDIS_URL:-}
DURATION=${BENCH_DURATION:-20s}
WARMUP=${BENCH_WARMUP:-3s}
FIRST_TOKEN_DELAY=${BENCH_FIRST_TOKEN_DELAY:-300ms}
TOKEN_INTERVAL=${BENCH_TOKEN_INTERVAL:-20ms}
MIX=${BENCH_MIX:-stream-small:4,stream-large:4,small:1,large:1}
LARGE_BODY_BYTES=${BENCH_LARGE_BODY_BYTES:-102400}
MODEL=${BENCH_MODEL:-claude-sonnet-5-5}
# Each scenario is cN (N requests in flight) or rN (N requests each second
# on a fixed schedule, with at most BENCH_MAX_IN_FLIGHT in flight).
SCENARIOS=${BENCH_SCENARIOS:-c16 c128 r200 r1000}
MAX_IN_FLIGHT=${BENCH_MAX_IN_FLIGHT:-1024}
# The CPU sets are empty by default, so nothing is pinned. Set all three to
# keep the gateway, the fake provider and the load generator off each
# other's CPUs.
PROXY_CPUS=${PROXY_CPUS:-}
UPSTREAM_CPUS=${UPSTREAM_CPUS:-}
LOADGEN_CPUS=${LOADGEN_CPUS:-}
UPSTREAM_PORT=${UPSTREAM_PORT:-18090}
TOLLGATE_PORT=${TOLLGATE_PORT:-18080}
TOLLGATE_ADMIN_PORT=${TOLLGATE_ADMIN_PORT:-18081}

TOLLGATE_KEY=tg_JBAzFoB29ggAwxCDEP0DXi7QnuACrtfJS7lIarAm7Rt
UPSTREAM_TEXT="fake provider, first token after $FIRST_TOKEN_DELAY, then one token each $TOKEN_INTERVAL"
OUT=$RESULTS/results.jsonl

say() { printf '==> %s\n' "$*" >&2; }
fail() { printf 'bench: %s\n' "$*" >&2; exit 1; }

[[ $(uname -s) == Linux ]] || fail "The benchmark reads /proc, so it runs only on Linux."
for cmd in go curl; do
  command -v "$cmd" >/dev/null || fail "Install $cmd and run the script again."
done
if [[ -n $PROXY_CPUS$UPSTREAM_CPUS$LOADGEN_CPUS ]]; then
  command -v taskset >/dev/null || fail "Install taskset (util-linux) to use the CPU sets."
fi

# pin runs a command on a CPU set, or with no CPU set if it is empty. It
# replaces the shell, so call it in the background or in a subshell.
pin() {
  local cpus=$1
  shift
  if [[ -n $cpus ]]; then
    exec taskset -c "$cpus" "$@"
  fi
  exec "$@"
}

PIDS=()
cleanup() {
  for pid in "${PIDS[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
}
trap cleanup EXIT

stop_pid() {
  local pid=$1
  kill -TERM "$pid" 2>/dev/null || true
  for _ in $(seq 100); do
    kill -0 "$pid" 2>/dev/null || return 0
    sleep 0.1
  done
  kill -KILL "$pid" 2>/dev/null || true
}

BODY="{\"model\":\"$MODEL\",\"max_tokens\":16,\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"

# wait_ok waits until a request to the base URL gets status 200. The
# arguments after the key are extra curl arguments.
wait_ok() {
  local name=$1 url=$2 key=$3
  shift 3
  for _ in $(seq 120); do
    if curl -fsS -o /dev/null -X POST "$url/v1/messages" -H 'content-type: application/json' \
      -H "x-api-key: $key" -H 'anthropic-version: 2023-06-01' "$@" -d "$BODY" 2>/dev/null; then
      return 0
    fi
    sleep 0.5
  done
  fail "$name at $url did not answer with status 200 in 60 s. Read the logs in $WORK/logs."
}

mkdir -p "$WORK/bin" "$WORK/logs" "$RESULTS" "$(dirname "$CHART")"

say "Build tollgate, fakeprovider and loadgen"
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -o "$WORK/bin/" ./cmd/tollgate ./cmd/fakeprovider ./bench/loadgen)

say "Write the machine details to $RESULTS/machine.txt"
{
  echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "tollgate commit: $(git -C "$ROOT" rev-parse --short HEAD)$(git -C "$ROOT" diff --quiet HEAD -- cmd internal web bench go.mod go.sum pricing.go pricing.yaml || echo ' (with local changes)')"
  echo "cpu: $(lscpu | sed -n 's/^Model name: *//p')"
  echo "cores: $(lscpu -p=core | grep -v '^#' | sort -u | wc -l) physical, $(nproc --all) logical"
  echo "memory: $(free -g | awk '/^Mem:/ {print $2 " GiB"}')"
  echo "kernel: $(uname -sr)"
  echo "os: $(. /etc/os-release && echo "$PRETTY_NAME")"
  echo "cpu governor: $(cat /sys/devices/system/cpu/cpu0/cpufreq/scaling_governor 2>/dev/null || echo unknown)"
  echo "load average at start: $(cut -d' ' -f1-3 /proc/loadavg)"
  echo "go: $(go version | cut -d' ' -f3-)"
  echo "target: $TARGET_NAME${TARGET_URL:+ at $TARGET_URL}"
  if [[ -z $TARGET_URL ]]; then
    echo "tollgate store: memory${REDIS_URL:+, and redis for tollgate-redis}"
  fi
  echo "upstream: $UPSTREAM_TEXT"
  echo "mix: $MIX, large body $LARGE_BODY_BYTES bytes of extra system prompt"
  echo "scenarios: $SCENARIOS, at most $MAX_IN_FLIGHT in flight in the rN scenarios"
  echo "proxy cpus: ${PROXY_CPUS:-not pinned}"
  echo "upstream cpus: ${UPSTREAM_CPUS:-not pinned}"
  echo "loadgen cpus: ${LOADGEN_CPUS:-not pinned}"
  echo "duration: $DURATION measured after $WARMUP warmup, for each scenario and target"
} >"$RESULTS/machine.txt"
cat "$RESULTS/machine.txt" >&2
: >"$OUT"

say "Start the fake provider on port $UPSTREAM_PORT"
pin "$UPSTREAM_CPUS" "$WORK/bin/fakeprovider" -listen "127.0.0.1:$UPSTREAM_PORT" \
  -first-token-delay "$FIRST_TOKEN_DELAY" -token-interval "$TOKEN_INTERVAL" >/dev/null 2>&1 &
PIDS+=($!)
wait_ok "fake provider" "http://127.0.0.1:$UPSTREAM_PORT" mock

# start_tollgate starts Tollgate with the store of $1 and sets URL, KEY
# and PID.
start_tollgate() {
  local name=$1 dir=$WORK/$1
  rm -rf "$dir" && mkdir -p "$dir"
  sed -e "s/@UPSTREAM_PORT@/$UPSTREAM_PORT/g" -e "s/@TOLLGATE_PORT@/$TOLLGATE_PORT/g" \
    -e "s/@TOLLGATE_ADMIN_PORT@/$TOLLGATE_ADMIN_PORT/g" "$ROOT/bench/tollgate.yaml" >"$dir/tollgate.yaml"
  if [[ $name == tollgate-redis ]]; then
    printf '\nstore:\n  kind: redis\n  redis_url: env:BENCH_REDIS_URL\n' >>"$dir/tollgate.yaml"
  fi
  cp "$ROOT/bench/pricing.yaml" "$dir/pricing.yaml"
  (cd "$dir" && export BENCH_REDIS_URL=$REDIS_URL && pin "$PROXY_CPUS" "$WORK/bin/tollgate" serve -config "$dir/tollgate.yaml") \
    >"$WORK/logs/$name.log" 2>&1 &
  PID=$!
  PIDS+=("$PID")
  URL=http://127.0.0.1:$TOLLGATE_PORT KEY=$TOLLGATE_KEY
  wait_ok "$name" "$URL" "$KEY"
}

# run_scenarios sends each scenario to the base URL $2 as the target $1.
run_scenarios() {
  local target=$1 url=$2 key=$3 pid=$4 hflags=() h
  if [[ $target == "$TARGET_NAME" && -n $TARGET_HEADERS ]]; then
    IFS=';' read -ra hs <<<"$TARGET_HEADERS"
    for h in "${hs[@]}"; do hflags+=(-header "$h"); done
  fi
  for s in $SCENARIOS; do
    local n=${s:1} flags
    case $s in
      c*) flags=(-c "$n") ;;
      r*) flags=(-rate "$n" -c "$MAX_IN_FLIGHT") ;;
      *) fail "Unknown scenario $s. Use cN or rN, for example c16 or r200." ;;
    esac
    (pin "$LOADGEN_CPUS" "$WORK/bin/loadgen" run -target "$target" -scenario "mix-$s" -url "$url" -key "$key" \
      -api anthropic -model "$MODEL" -mix "$MIX" -body-bytes "$LARGE_BODY_BYTES" "${flags[@]}" \
      "${hflags[@]}" -upstream "$UPSTREAM_TEXT" -warmup "$WARMUP" -duration "$DURATION" -pid "$pid" -out "$OUT")
  done
}

say "Benchmark direct"
run_scenarios direct "http://127.0.0.1:$UPSTREAM_PORT" mock 0

if [[ -n $TARGET_URL ]]; then
  say "Benchmark $TARGET_NAME at $TARGET_URL"
  curl_headers=()
  if [[ -n $TARGET_HEADERS ]]; then
    IFS=';' read -ra hs <<<"$TARGET_HEADERS"
    for h in "${hs[@]}"; do curl_headers+=(-H "$h"); done
  fi
  wait_ok "$TARGET_NAME" "$TARGET_URL" "$TARGET_KEY" "${curl_headers[@]}"
  if [[ $TARGET_PID != 0 ]]; then
    "$WORK/bin/loadgen" mem -target "$TARGET_NAME" -pid "$TARGET_PID" -out "$OUT"
  fi
  run_scenarios "$TARGET_NAME" "$TARGET_URL" "$TARGET_KEY" "$TARGET_PID"
else
  targets=(tollgate)
  [[ -n $REDIS_URL ]] && targets+=(tollgate-redis)
  for target in "${targets[@]}"; do
    say "Benchmark $target"
    start_tollgate "$target"
    "$WORK/bin/loadgen" mem -target "$target" -pid "$PID" -out "$OUT"
    run_scenarios "$target" "$URL" "$KEY" "$PID"
    stop_pid "$PID"
  done
fi

"$WORK/bin/loadgen" report -in "$OUT" >"$RESULTS/report.md"
source=$OUT
[[ $source == "$ROOT/"* ]] && source=${source#"$ROOT/"}
"$WORK/bin/loadgen" chart -in "$OUT" -out "$CHART" -target "$TARGET_NAME" -source "$source"
say "Done. The results are in $OUT, the tables in $RESULTS/report.md, and the chart in $CHART."
