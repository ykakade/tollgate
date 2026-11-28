#!/usr/bin/env bash
# Run the proxy benchmark: Tollgate and the LiteLLM proxy in front of the same
# local mock upstream, with no API keys and no API spend. See BENCHMARKS.md.
#
# Prerequisites: Linux, Go, uv, taskset, curl. The script installs LiteLLM
# into its work directory from the locked file bench/litellm/requirements.txt.
#
# The environment variables below change the run. The defaults are the
# values of the published results.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
WORK=${BENCH_WORK:-$ROOT/bench/.work}
RESULTS=${BENCH_RESULTS:-$ROOT/bench/results}
DURATION=${BENCH_DURATION:-15s}
WARMUP=${BENCH_WARMUP:-3s}
LOAD_CONCURRENCY=${BENCH_CONCURRENCY:-64}
LARGE_BODY_BYTES=${BENCH_LARGE_BODY_BYTES:-102400}
TARGETS=${BENCH_TARGETS:-direct tollgate litellm litellm-4w}
LITELLM_WORKERS=${LITELLM_WORKERS:-4}
# Each proxy gets the same CPUs. The defaults are 4 physical cores of an
# Intel 12th-gen CPU without their hyper-threads. The upstream and the load
# generator use other CPUs, so they do not take CPU time from the proxy.
PROXY_CPUS=${PROXY_CPUS:-0,2,4,6}
UPSTREAM_CPUS=${UPSTREAM_CPUS:-8-13}
LOADGEN_CPUS=${LOADGEN_CPUS:-14-19}
UPSTREAM_PORT=${UPSTREAM_PORT:-18090}
TOLLGATE_PORT=${TOLLGATE_PORT:-18080}
TOLLGATE_ADMIN_PORT=${TOLLGATE_ADMIN_PORT:-18081}
LITELLM_PORT=${LITELLM_PORT:-14000}

TOLLGATE_KEY=tg_JBAzFoB29ggAwxCDEP0DXi7QnuACrtfJS7lIarAm7Rt
LITELLM_KEY=sk-bench
OUT=$RESULTS/results.jsonl

# The scenarios: name, API, model, stream, requests in flight, extra body bytes.
SCENARIOS=(
  "anthropic-c1 anthropic claude-sonnet-5-5 false 1 0"
  "anthropic-stream-c1 anthropic claude-sonnet-5-5 true 1 0"
  "anthropic-100k-c1 anthropic claude-sonnet-5-5 false 1 $LARGE_BODY_BYTES"
  "openai-c1 openai gpt-bench false 1 0"
  "anthropic-c$LOAD_CONCURRENCY anthropic claude-sonnet-5-5 false $LOAD_CONCURRENCY 0"
  "anthropic-stream-c$LOAD_CONCURRENCY anthropic claude-sonnet-5-5 true $LOAD_CONCURRENCY 0"
  "openai-c$LOAD_CONCURRENCY openai gpt-bench false $LOAD_CONCURRENCY 0"
)

say() { printf '==> %s\n' "$*" >&2; }
fail() { printf 'bench: %s\n' "$*" >&2; exit 1; }

[[ $(uname -s) == Linux ]] || fail "The benchmark reads /proc, so it runs only on Linux."
for cmd in go uv taskset curl; do
  command -v "$cmd" >/dev/null || fail "Install $cmd and run the script again."
done

PIDS=()
cleanup() {
  for pid in "${PIDS[@]}"; do
    kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
}
trap cleanup EXIT

# stop_pid stops one process tree that this script started.
stop_pid() {
  local pid=$1
  pkill -TERM -P "$pid" 2>/dev/null || true
  kill -TERM "$pid" 2>/dev/null || true
  for _ in $(seq 100); do
    kill -0 "$pid" 2>/dev/null || return 0
    sleep 0.1
  done
  pkill -KILL -P "$pid" 2>/dev/null || true
  kill -KILL "$pid" 2>/dev/null || true
}

# wait_ok waits until a POST request to the URL gets status 200.
wait_ok() {
  local name=$1 url=$2 body=$3
  shift 3
  for _ in $(seq 240); do
    if curl -fsS -o /dev/null -X POST "$url" -H 'content-type: application/json' "$@" -d "$body" 2>/dev/null; then
      return 0
    fi
    sleep 0.5
  done
  fail "$name did not answer in 120 s. Read the logs in $WORK/logs."
}

render() {
  sed -e "s/@UPSTREAM_PORT@/$UPSTREAM_PORT/g" -e "s/@TOLLGATE_PORT@/$TOLLGATE_PORT/g" \
    -e "s/@TOLLGATE_ADMIN_PORT@/$TOLLGATE_ADMIN_PORT/g" "$1" >"$2"
}

mkdir -p "$WORK/bin" "$WORK/logs" "$RESULTS"

say "Build tollgate, fakeprovider and loadgen"
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -o "$WORK/bin/" ./cmd/tollgate ./cmd/fakeprovider ./bench/loadgen)

VENV=$WORK/litellm-venv
if [[ " $TARGETS " == *" litellm"* ]]; then
  say "Install LiteLLM from bench/litellm/requirements.txt"
  [[ -x $VENV/bin/python ]] || uv venv -q --python 3.13 "$VENV"
  uv pip sync -q --python "$VENV/bin/python" --require-hashes "$ROOT/bench/litellm/requirements.txt"
fi

say "Write the machine details to $RESULTS/machine.txt"
{
  echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "tollgate commit: $(git -C "$ROOT" rev-parse --short HEAD)$(git -C "$ROOT" diff --quiet HEAD -- cmd internal web bench go.mod go.sum pricing.go pricing.yaml ':!bench/results' || echo ' (with local changes)')"
  echo "cpu: $(lscpu | sed -n 's/^Model name: *//p')"
  echo "logical cpus: $(nproc --all)"
  echo "memory: $(free -g | awk '/^Mem:/ {print $2 " GiB"}')"
  echo "kernel: $(uname -sr)"
  echo "os: $(. /etc/os-release && echo "$PRETTY_NAME")"
  echo "cpu governor: $(cat /sys/devices/system/cpu/cpu0/cpufreq/scaling_governor 2>/dev/null || echo unknown)"
  echo "load average at start: $(cut -d' ' -f1-3 /proc/loadavg)"
  echo "go: $(go version | cut -d' ' -f3-)"
  if [[ -x $VENV/bin/python ]]; then
    echo "python: $("$VENV/bin/python" -c 'import platform; print(platform.python_version())')"
    echo "litellm: $("$VENV/bin/python" -c 'import importlib.metadata as m; print(m.version("litellm"))')"
    echo "uvicorn: $("$VENV/bin/python" -c 'import importlib.metadata as m; print(m.version("uvicorn"))')"
    echo "uvloop: $("$VENV/bin/python" -c 'import importlib.metadata as m; print(m.version("uvloop"))')"
  fi
  echo "proxy cpus: $PROXY_CPUS"
  echo "upstream cpus: $UPSTREAM_CPUS"
  echo "loadgen cpus: $LOADGEN_CPUS"
  echo "litellm workers (litellm-4w): $LITELLM_WORKERS"
  echo "duration: $DURATION measured after $WARMUP warmup, for each scenario"
} >"$RESULTS/machine.txt"
cat "$RESULTS/machine.txt" >&2
: >"$OUT"

say "Start the mock upstream on port $UPSTREAM_PORT"
taskset -c "$UPSTREAM_CPUS" "$WORK/bin/fakeprovider" -listen "127.0.0.1:$UPSTREAM_PORT" >/dev/null 2>&1 &
UPSTREAM_PID=$!
PIDS+=("$UPSTREAM_PID")
ANTHROPIC_BODY='{"model":"claude-sonnet-5-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}'
OPENAI_BODY='{"model":"gpt-bench","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}'
wait_ok upstream "http://127.0.0.1:$UPSTREAM_PORT/v1/messages" "$ANTHROPIC_BODY"

# start_target starts the proxy of a target and sets URL, KEY and PID.
start_target() {
  local target=$1
  PID=0
  case $target in
    direct)
      URL=http://127.0.0.1:$UPSTREAM_PORT KEY=mock
      return 0
      ;;
    tollgate)
      local dir=$WORK/tollgate
      rm -rf "$dir" && mkdir -p "$dir"
      render "$ROOT/bench/tollgate.yaml" "$dir/tollgate.yaml"
      cp "$ROOT/bench/pricing.yaml" "$dir/pricing.yaml"
      taskset -c "$PROXY_CPUS" "$WORK/bin/tollgate" serve -config "$dir/tollgate.yaml" >"$WORK/logs/tollgate.log" 2>&1 &
      PID=$!
      URL=http://127.0.0.1:$TOLLGATE_PORT KEY=$TOLLGATE_KEY
      ;;
    litellm | litellm-4w)
      local workers=1
      [[ $target == litellm-4w ]] && workers=$LITELLM_WORKERS
      local dir=$WORK/litellm
      rm -rf "$dir" && mkdir -p "$dir"
      render "$ROOT/bench/litellm/config.yaml" "$dir/config.yaml"
      # LITELLM_LOCAL_MODEL_COST_MAP stops a download of the price map at start.
      (cd "$dir" && LITELLM_MODE=PRODUCTION LITELLM_LOG=ERROR LITELLM_LOCAL_MODEL_COST_MAP=True \
        exec taskset -c "$PROXY_CPUS" "$VENV/bin/litellm" --config "$dir/config.yaml" \
        --host 127.0.0.1 --port "$LITELLM_PORT" --num_workers "$workers") >"$WORK/logs/$target.log" 2>&1 &
      PID=$!
      URL=http://127.0.0.1:$LITELLM_PORT KEY=$LITELLM_KEY
      ;;
    *) fail "Unknown target $target. Use direct, tollgate, litellm or litellm-4w." ;;
  esac
  PIDS+=("$PID")
  wait_ok "$target" "$URL/v1/messages" "$ANTHROPIC_BODY" -H "x-api-key: $KEY" -H 'anthropic-version: 2023-06-01'
  wait_ok "$target" "$URL/v1/chat/completions" "$OPENAI_BODY" -H "authorization: Bearer $KEY"
  # Let all workers finish their start, then send a request to each of them.
  sleep 5
  for _ in $(seq 16); do
    curl -fsS -o /dev/null -X POST "$URL/v1/messages" -H 'content-type: application/json' \
      -H "x-api-key: $KEY" -H 'anthropic-version: 2023-06-01' -d "$ANTHROPIC_BODY"
  done
  sleep 2
  "$WORK/bin/loadgen" mem -target "$target" -pid "$PID" -out "$OUT"
}

for target in $TARGETS; do
  say "Benchmark $target"
  start_target "$target"
  for s in "${SCENARIOS[@]}"; do
    read -r name api model stream c body <<<"$s"
    taskset -c "$LOADGEN_CPUS" "$WORK/bin/loadgen" run -target "$target" -scenario "$name" \
      -url "$URL" -key "$KEY" -api "$api" -model "$model" -stream="$stream" -c "$c" \
      -body-bytes "$body" -warmup "$WARMUP" -duration "$DURATION" -pid "$PID" -out "$OUT"
  done
  if [[ $PID != 0 ]]; then
    stop_pid "$PID"
  fi
done

"$WORK/bin/loadgen" report -in "$OUT" >"$RESULTS/report.md"
say "Done. The results are in $OUT, and the tables are in $RESULTS/report.md."
