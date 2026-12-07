#!/usr/bin/env bash
# Start one role on this machine only (127.0.0.1), for trying the package out. Not a production
# configuration.
#
#   ./run-local.sh face|speech|ocr [--accept-model-license-risk]
#
# --accept-model-license-risk records that you accept running face models whose training-data
# terms are not verified. It does not license them. Without it face requests are refused.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
models="${FSA_MODELS_DIR:-$here/models}"
role="${1:-}"
case "$role" in
face) port=8001 ;;
speech) port=8002 ;;
ocr) port=8003 ;;
*) echo "usage: $0 face|speech|ocr [--accept-model-license-risk]" >&2; exit 2 ;;
esac

secret() { od -An -N32 -tx1 /dev/urandom | tr -d ' \n'; }

if [ -z "${FSA_API_KEYS:-}" ]; then
  key="$(secret)" # a new one each start; nothing is written to disk
  export FSA_API_KEYS="trial:$key"
  echo "API key : $key"
fi
export FSA_LISTEN_ADDR="${FSA_LISTEN_ADDR:-127.0.0.1:$port}"
export FSA_CORS_ORIGINS="http://$FSA_LISTEN_ADDR"

case "$role" in
face)
  export FSA_FACE_MODEL_DIR="$models/face"
  export FSA_CHALLENGE_SECRET="${FSA_CHALLENGE_SECRET:-$(secret)}"
  if [ "${2:-}" = "--accept-model-license-risk" ]; then
    export FSA_FACE_MODEL_LICENSE_ACK='yunet-2023mar+sface-2021dec:training-data-terms-unverified-i-accept-the-risk'
  else
    echo "face requests will be refused: run again with --accept-model-license-risk to allow them" >&2
  fi
  ;;
speech)
  export FSA_STT_ENABLED=true FSA_STT_MODEL=small FSA_STT_MODEL_ROOT="$models/stt"
  export FSA_STT_HELPER_BINARY="$here/native/fsa-stt-helper"
  export FSA_STT_DEFAULT_LANGUAGE="${FSA_STT_DEFAULT_LANGUAGE-id}" FSA_STT_ALLOWED_LANGUAGES="${FSA_STT_ALLOWED_LANGUAGES-id,en}"
  export FSA_TTS_ENABLED=true FSA_TTS_PROVIDER=offline
  export FSA_TTS_OFFLINE_COMMAND="$here/native/fsa-tts-helper" FSA_TTS_OFFLINE_MODEL_DIR="$models/tts"
  export FSA_FFMPEG_BINARY="$here/bin/ffmpeg" FSA_FFPROBE_BINARY="$here/bin/ffprobe"
  ;;
ocr)
  export FSA_OCR_ENABLED=true FSA_OCR_TESSDATA_DIR="$models/ocr/tessdata"
  export FSA_OCR_DEFAULT_LANGUAGES=ind,eng FSA_OCR_ALLOWED_LANGUAGES=ind,eng
  export FSA_OCR_PDF_WORKER_COMMAND="$here/native/fsa-pdfium-worker"
  ;;
esac

echo "serving : http://$FSA_LISTEN_ADDR  ($role)"
exec "$here/bin/fsa" --role "$role"
