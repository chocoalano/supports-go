#!/usr/bin/env bash
# Run the Python baseline (canonical oracle) from a clean cwd so the repo's own .env is not picked up.
# Env: PYREPO (default ../supports), PORT (18001), RL (rate limit/min, default 0), ROLE (face), KEYS (testkey), SECRET (x)
set -eu
HERE="$(cd "$(dirname "$0")/.." && pwd)"
PYREPO="${PYREPO:-$HERE/../supports}"; PORT="${PORT:-18001}"; RUN="${RUNDIR:-/tmp/fsa-pyrun}"; mkdir -p "$RUN"
pkill -f "uvicorn.*--port $PORT" 2>/dev/null || true; sleep 1
cd "$RUN"
FSA_RATE_LIMIT_PER_MINUTE="${RL:-0}" FSA_RUNTIME_ROLE="${ROLE:-face}" FSA_API_KEYS="${KEYS:-testkey}" FSA_CHALLENGE_SECRET="${SECRET:-x}" \
 FSA_FACE_MODEL_DIR="$HERE/models/face" FSA_FACE_MODEL_LICENSE_ACK="yunet-2023mar+sface-2021dec:training-data-terms-unverified-i-accept-the-risk" \
 ${EXTRA_ENV:-} nohup "$PYREPO/.venv/bin/python" -m uvicorn --app-dir "$PYREPO" app.main:app --host 127.0.0.1 --port "$PORT" > "$RUN/py-$PORT.log" 2>&1 &
for i in $(seq 60); do curl -s -m 1 localhost:$PORT/api/v1/health >/dev/null && exit 0; sleep 0.5; done; echo "python baseline did not start"; exit 1
