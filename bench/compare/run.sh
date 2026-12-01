#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."
scratch="$HOME/src/tmp/tollgate-competitor-bench"
mkdir -p "$scratch"
work=$(mktemp -d "$scratch/run.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
export TMPDIR="$work/build" GOCACHE="$work/cache" COMPARE_BIN="$work/bin"
export XDG_CACHE_HOME="$scratch/cache" HF_HOME="$scratch/hf" TIKTOKEN_CACHE_DIR="$scratch/tiktoken"
export GOPROXY=off GOTOOLCHAIN=local
mkdir -p "$TMPDIR" "$COMPARE_BIN"
go build -o "$COMPARE_BIN/" ./cmd/tollgate ./cmd/fakeprovider ./bench/compare/loadgen
python3 -B bench/compare/runner.py "$@"
