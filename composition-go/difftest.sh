#!/usr/bin/env bash
# Requires the Go twin to answer every call exactly as the Rattle engine does: difftest.sh <inputs-dir>
# Every *.jsonl file in the folder is a list of calls. Exits non-zero if the results of any file differ.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
reference=${RATTLE_ENGINE:-$here/../composition-rattle/engine/bazel-bin/cli/cli.o3}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# The Go twin runs with capped memory, so that a runaway call can't exhaust the machine.
if ! systemd-run --user --scope -q true; then
    echo "difftest.sh needs systemd-run --user to cap the memory of the Go twin" >&2
    exit 2
fi
(cd "$here" && go build -o "$work/compose" ./cmd/compose)
status=0
for calls in "$1"/*.jsonl; do
    name=$(basename "$calls" .jsonl)
    "$reference" "$calls" "$work/$name.rattle"
    code=0
    systemd-run --user --scope -q -p MemoryMax=${MEMORY_MAX:-4G} -p MemorySwapMax=0 timeout ${TIME_MAX:-300} "$work/compose" "$calls" "$work/$name.go" || code=$?
    if [ "$code" -ne 0 ]; then
        echo "FAILED    $name: the Go twin exited with status $code"
        status=1
        continue
    fi
    if cmp -s "$work/$name.rattle" "$work/$name.go"; then
        echo "same      $name ($(wc -l < "$calls") calls)"
    else
        line=$(cmp "$work/$name.rattle" "$work/$name.go" | grep -oE 'line [0-9]+' | cut -d' ' -f2 || true)
        echo "DIFFERENT $name, first at line ${line:-?}"
        status=1
    fi
done
exit $status
