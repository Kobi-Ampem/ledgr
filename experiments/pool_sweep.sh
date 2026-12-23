#!/usr/bin/env bash
# Experiment 5: connection pool size against throughput and latency, through the real HTTP
# API, on a fresh durable Postgres (fsync on) per run. Usage:
#   experiments/pool_sweep.sh "2 4 8 16 32 64" <users> <requests> <workers>
# Prints one JSON line per pool size; raw output is kept in experiments/out/.
set -euo pipefail
sizes=${1:-"2 4 8 16 32 64"}; users=${2:-1000}; requests=${3:-20000}; workers=${4:-50}
cd "$(dirname "$0")/.."
go build -o bin/ ./cmd/...
pgbin=$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -V | tail -1)
pgbin=${PGBIN:-$pgbin}
dir=$(mktemp -d /tmp/ledgr-sweep.XXXX)
trap '"$pgbin"/pg_ctl -D "$dir/data" -m fast -w stop >/dev/null 2>&1 || true; rm -rf "$dir"' EXIT
for size in $sizes; do
  rm -rf "$dir/data"
  "$pgbin"/initdb -D "$dir/data" -U postgres --auth=trust -E UTF8 --no-instructions >/dev/null
  "$pgbin"/pg_ctl -D "$dir/data" -o "-k $dir -c listen_addresses= -c shared_buffers=128MB -c max_connections=200" \
    -l "$dir/log" -w start >/dev/null
  export LEDGR_DSN="host=$dir user=postgres dbname=postgres"
  bin/ledgr migrate >/dev/null
  key=$(bin/ledgr create-client -name load | sed -n 's/.*shown once: //p')
  bin/ledgr serve -addr 127.0.0.1:18181 -pool "$size" -rate 1000000 -burst 1000000 2>"$dir/serve.log" &
  pid=$!
  until curl -sf 127.0.0.1:18181/healthz >/dev/null; do sleep 0.1; done
  result=$(bin/loadgen -url http://127.0.0.1:18181 -key "$key" -users "$users" -requests "$requests" \
    -workers "$workers" -json)
  ok=$(bin/ledgr reconcile >/dev/null && echo true || echo false)
  echo "{\"pool\":$size,\"users\":$users,\"workers\":$workers,\"reconciled\":$ok,\"result\":$result}"
  kill $pid; wait $pid 2>/dev/null || true
  "$pgbin"/pg_ctl -D "$dir/data" -m fast -w stop >/dev/null
done
