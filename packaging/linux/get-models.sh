#!/usr/bin/env bash
# Download the models into ./models (beside this script), each checked against models.sha256.
# Files already there and correct are not downloaded again.
#
#   ./get-models.sh [face] [ocr] [speech]      (default: all three)
#
# Needs: curl, tar, bzip2. The face models' training-data terms are not verified, and the voice
# model is under OpenRAIL-M, which has use restrictions: both need a legal decision.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
models="${FSA_MODELS_DIR:-$here/models}"
sums="$here/models.sha256"
manifests="$here/model-manifests"
mkdir -p "$models"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

zoo=https://media.githubusercontent.com/media/opencv/opencv_zoo/48b10fa505aeb51fbd127fc60a5c660040e823b7/models
tessdata=https://raw.githubusercontent.com/tesseract-ocr/tessdata_fast/4.1.0
whisper=https://huggingface.co/Systran/faster-whisper-small/resolve/536b0662742c02347bc0e980a01041f333bce120
vad=https://raw.githubusercontent.com/SYSTRAN/faster-whisper/v1.2.1/faster_whisper/assets/silero_vad_v6.onnx
voices=https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/sherpa-onnx-supertonic-3-tts-int8-2026-05-11.tar.bz2
voices_sha=82fa96f91c4ef8abaae3a14a3f4153facf88bed821d1f7331cec2700f432c427
voice_license=https://huggingface.co/Supertone/supertonic-3/resolve/3cadd1ee6394adea1bd021217a0e650ede09a323/LICENSE

verified() { # <path under models>
  [ -f "$models/$1" ] && (cd "$models" && grep "  $1\$" "$sums" | sha256sum -c --status -)
}

get() { # <path under models> <url>
  verified "$1" && return 0
  echo "downloading $1"
  mkdir -p "$(dirname "$models/$1")"
  curl -fsSL --retry 3 -o "$models/$1.part" "$2"
  mv "$models/$1.part" "$models/$1"
  verified "$1" || { echo "checksum mismatch: $1" >&2; rm -f "$models/$1"; exit 1; }
}

face() {
  get face/face_detection_yunet_2023mar.onnx "$zoo/face_detection_yunet/face_detection_yunet_2023mar.onnx"
  get face/face_recognition_sface_2021dec.onnx "$zoo/face_recognition_sface/face_recognition_sface_2021dec.onnx"
}

ocr() {
  for language in eng ind osd; do
    get "ocr/tessdata/$language.traineddata" "$tessdata/$language.traineddata"
  done
}

speech() {
  for file in config.json model.bin tokenizer.json vocabulary.txt; do
    get "stt/small/$file" "$whisper/$file"
  done
  get stt/small/silero_vad_v6.onnx "$vad"
  cp "$manifests/stt/small/model_manifest.json" "$manifests/stt/small/SHA256SUMS" "$models/stt/small/"

  local onnx="duration_predictor.int8.onnx text_encoder.int8.onnx vector_estimator.int8.onnx vocoder.int8.onnx"
  local missing=0 file
  for file in $onnx tts.json unicode_indexer.bin voice.bin LICENSE.sample-code-MIT; do
    verified "tts/supertonic-3/$file" || missing=1
  done
  if [ "$missing" = 1 ]; then
    echo "downloading the voice model"
    curl -fsSL --retry 3 -o "$work/voices.tar.bz2" "$voices"
    echo "$voices_sha  $work/voices.tar.bz2" | sha256sum -c --status -
    tar -xjf "$work/voices.tar.bz2" -C "$work"
    local from="$work/sherpa-onnx-supertonic-3-tts-int8-2026-05-11"
    mkdir -p "$models/tts/supertonic-3"
    for file in $onnx tts.json unicode_indexer.bin voice.bin; do cp "$from/$file" "$models/tts/supertonic-3/$file"; done
    cp "$from/LICENSE" "$models/tts/supertonic-3/LICENSE.sample-code-MIT"
  fi
  get tts/supertonic-3/LICENSE.model-OpenRAIL-M "$voice_license"
  for file in $onnx tts.json unicode_indexer.bin voice.bin LICENSE.sample-code-MIT; do
    verified "tts/supertonic-3/$file" || { echo "checksum mismatch: tts/supertonic-3/$file" >&2; exit 1; }
  done
  cp "$manifests/tts/SHA256SUMS" "$models/tts/SHA256SUMS"
}

[ "$#" -gt 0 ] || set -- face ocr speech
for set_name in "$@"; do
  case "$set_name" in
  face | ocr | speech) "$set_name" ;;
  *) echo "unknown model set: $set_name (face, ocr, speech)" >&2; exit 2 ;;
  esac
done
echo "models are in $models"
