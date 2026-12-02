#!/usr/bin/env bash
# Compare two exact srt-engine release binaries using one Linux host and one driver.
set -euo pipefail
if [[ $# -ne 3 ]]; then
  echo "Usage: bash tests/compare-load.sh BASE_BINARY CANDIDATE_BINARY NEW_REPORT_DIR" >&2
  exit 2
fi
base=$(realpath -- "$1")
candidate=$(realpath -- "$2")
root=$(git rev-parse --show-toplevel)
[[ -x $base && -x $candidate ]]
mkdir -- "$3"
out=$(realpath -- "$3")
{
  uname -a
  lscpu
  cat /proc/meminfo
  pkg-config --modversion srt
  sha256sum "$base" "$candidate"
} > "$out/host.txt"

run_binary() {
  local version=$1 bin=$2
  SRT_BENCH_BIN="$bin" SRT_BENCH_OUT="$out/$version.jsonl" \
    cargo test --release --manifest-path "$root/engine/Cargo.toml" --test qualification_load \
      compare_bin -- --ignored --nocapture 2>&1 | tee "$out/$version.log"
}

if [[ ${SRT_BENCH_ORDER:-base-first} == candidate-first ]]; then
  run_binary candidate "$candidate"
  run_binary base "$base"
else
  run_binary base "$base"
  run_binary candidate "$candidate"
fi
