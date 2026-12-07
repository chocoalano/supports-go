#!/usr/bin/env bash
# Build the Face-capable binary and run it on :18002 for differential tests (rate limit via $RL, default off).
set -eu
export PKG_CONFIG_PATH=/opt/homebrew/opt/opencv@4/lib/pkgconfig PATH="$PATH:/opt/homebrew/bin"
cd "$(dirname "$0")/.."
OUT="${OUT:-/tmp/fsa-cv}"; go build -tags opencv -o "$OUT" ./cmd/fsa
pkill -f "$OUT" 2>/dev/null || true; sleep 1
FSA_RATE_LIMIT_PER_MINUTE="${RL:-0}" FSA_RUNTIME_ROLE=face FSA_LISTEN_ADDR=127.0.0.1:${PORT:-18002} FSA_API_KEYS="${KEYS:-testkey}" FSA_CHALLENGE_SECRET=x \
 FSA_FACE_MODEL_DIR="$PWD/models/face" FSA_FACE_MODEL_LICENSE_ACK="yunet-2023mar+sface-2021dec:training-data-terms-unverified-i-accept-the-risk" \
 nohup "$OUT" > "${LOG:-/tmp/fsa-cv.log}" 2>&1 &
for i in $(seq 40); do curl -s -m 1 localhost:${PORT:-18002}/api/v1/health >/dev/null && exit 0; sleep 0.5; done; echo "did not start"; exit 1
