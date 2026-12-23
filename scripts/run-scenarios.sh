#!/usr/bin/env bash
# Drive the mock advisor through each scenario locally (no kind needed) and
# print the resulting state. Useful for poking the scoring engine by hand.
set -euo pipefail
cd "$(dirname "$0")/.."

PORT="${PORT:-8090}"
go build -o bin/mock-advisor ./cmd/mock-advisor
./bin/mock-advisor --addr=":$PORT" --config=config/scenarios/default.yaml &
PID=$!
trap 'kill $PID 2>/dev/null || true' EXIT
sleep 1

hit() { curl -s -X POST "http://localhost:$PORT$1"; echo; }

hit /admin/scenario/healthy
curl -s http://localhost:$PORT/admin/state; echo
hit /admin/scenario/zone-degraded
curl -s http://localhost:$PORT/admin/state; echo
hit /admin/scenario/spot-stockout
curl -s http://localhost:$PORT/admin/state; echo
hit /admin/scenario/flapping
curl -s http://localhost:$PORT/admin/state; echo
