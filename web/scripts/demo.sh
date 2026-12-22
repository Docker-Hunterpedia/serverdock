#!/bin/sh
# `npm run demo`: the panel with sample data at http://localhost:5190. No Docker, no sign-in, nothing real is read or changed.
set -eu
cd "$(dirname "$0")/.."
PORT=${DEMO_API_PORT:-8099}
DEMO_API_PORT=$PORT node scripts/demo-api.mjs &
API=$!
trap 'kill "$API" 2>/dev/null || true' EXIT INT TERM
VITE_DEV_API="http://127.0.0.1:$PORT" npx vite dev --host 127.0.0.1 --port "${DEMO_PORT:-5190}" --strictPort
