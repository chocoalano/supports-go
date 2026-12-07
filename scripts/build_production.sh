#!/usr/bin/env bash
set -euo pipefail

# A production artifact is role-aware. Face and OCR builds are never silently
# produced without the native OpenCV tag (OCR needs it to straighten pages); the
# resulting manifest is kept next to the binary for packaging and release evidence.
# The result is NOT self-contained: see system_libraries_required and
# external_programs_required in runtime-manifest.json.
role="${1:-face}"
out="${2:-bin/fsa-${role}}"
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
native_dir="${FSA_NATIVE_PACKAGE_DIR:-}"
runtime_dir="${out}.runtime"

tags=""
if [[ "$role" == "face" || "$role" == "ocr" || "$role" == "all" ]]; then
  : "${PKG_CONFIG_PATH:=/opt/homebrew/opt/opencv@4/lib/pkgconfig}"
  export PKG_CONFIG_PATH
  pkg-config --exists opencv4 || { echo "$role build requires OpenCV 4 development files (opencv4.pc)" >&2; exit 2; }
  tags="-tags opencv"
fi
if [[ "$role" == "face" || "$role" == "all" ]]; then
  [[ -s models/face/face_detection_yunet_2023mar.onnx ]] || { echo "missing YuNet model" >&2; exit 2; }
  [[ -s models/face/face_recognition_sface_2021dec.onnx ]] || { echo "missing SFace model" >&2; exit 2; }
fi

if [[ "$role" == "speech" || "$role" == "all" ]]; then
  [[ -n "$native_dir" && -x "$native_dir/fsa-stt-helper" ]] || {
    echo "speech production build requires FSA_NATIVE_PACKAGE_DIR/fsa-stt-helper" >&2
    exit 2
  }
  stt_model="${FSA_STT_MODEL:-small}"
  [[ -d "models/stt/$stt_model" && -s "models/stt/$stt_model/model.bin" && -s "models/stt/$stt_model/silero_vad_v6.onnx" && -s "models/stt/$stt_model/model_manifest.json" ]] || {
    echo "speech production build requires a verified STT model and Silero VAD asset" >&2
    exit 2
  }
  [[ -x "$native_dir/fsa-tts-helper" ]] || {
    echo "speech production build requires FSA_NATIVE_PACKAGE_DIR/fsa-tts-helper" >&2
    exit 2
  }
  # Only the Supertonic voices are packaged; the Piper voices carry unresolved licence terms.
  [[ -s models/tts/supertonic-3/LICENSE.model-OpenRAIL-M ]] &&
    (cd models/tts && grep ' supertonic-3/' SHA256SUMS | shasum -a 256 -c - >/dev/null) || {
    echo "speech production build requires models/tts/supertonic-3, its licence, matching SHA256SUMS" >&2
    exit 2
  }
fi

if [[ "$role" == "ocr" || "$role" == "all" ]]; then
  [[ -n "$native_dir" && -x "$native_dir/fsa-pdfium-worker" ]] || {
    echo "OCR production build requires FSA_NATIVE_PACKAGE_DIR/fsa-pdfium-worker" >&2
    exit 2
  }
  shasum -a 256 -c models/ocr/tessdata/SHA256SUMS >/dev/null || { # its paths are from the repository root
    echo "OCR production build requires models/ocr/tessdata matching its SHA256SUMS" >&2
    exit 2
  }
fi

mkdir -p "$(dirname "$out")"
# shellcheck disable=SC2086
go build $tags -trimpath -ldflags "-s -w -X github.com/esas/supports-go/internal/version.Version=$(cat VERSION) -X github.com/esas/supports-go/internal/version.Commit=$(git rev-parse --short HEAD 2>/dev/null || echo unknown) -X github.com/esas/supports-go/internal/version.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" -o "$out" ./cmd/fsa
"$out" --build-manifest > "$out.manifest.json"
shasum -a 256 "$out" > "$out.sha256"
mkdir -p "$runtime_dir/native" "$runtime_dir/models"
# Packaging is intentionally rerunnable into an existing staging directory.
# Codesigning/copying native artifacts can leave files read-only, so make only
# this explicitly-scoped artifact tree writable before replacing its contents.
find "$runtime_dir/native" "$runtime_dir/models" -type d -exec chmod u+rwx {} + 2>/dev/null || true
find "$runtime_dir/native" "$runtime_dir/models" -type f -exec chmod u+w {} + 2>/dev/null || true
if [[ "$role" == "face" || "$role" == "all" ]]; then
  mkdir -p "$runtime_dir/models/face"
  cp -R models/face/. "$runtime_dir/models/face/"
fi
if [[ -n "$native_dir" ]]; then
  if [[ "$role" == "speech" || "$role" == "all" ]]; then
    cp -f "$native_dir"/fsa-stt-helper "$runtime_dir/native/"
    cp -f "$native_dir"/libctranslate2*.dylib "$runtime_dir/native/"
    cp -f "$native_dir"/libonnxruntime*.dylib "$runtime_dir/native/"
    mkdir -p "$runtime_dir/models/stt"
    cp -R "models/stt/${FSA_STT_MODEL:-small}"/. "$runtime_dir/models/stt/"
    cp -f "$native_dir"/fsa-tts-helper "$native_dir"/libsherpa-onnx-c-api.dylib "$runtime_dir/native/"
    mkdir -p "$runtime_dir/models/tts/supertonic-3"
    cp -f models/tts/supertonic-3/* "$runtime_dir/models/tts/supertonic-3/"
    grep ' supertonic-3/' models/tts/SHA256SUMS > "$runtime_dir/models/tts/SHA256SUMS"
  fi
  if [[ "$role" == "ocr" || "$role" == "all" ]]; then
    cp -f "$native_dir"/fsa-pdfium-worker "$runtime_dir/native/"
    cp -f "$native_dir"/libpdfium*.dylib "$runtime_dir/native/"
    cp -f third_party/pdfium/LICENSE "$runtime_dir/native/LICENSE.pdfium"
    mkdir -p "$runtime_dir/models/ocr/tessdata"
    cp -f models/ocr/tessdata/* "$runtime_dir/models/ocr/tessdata/"
  fi
fi
(cd "$runtime_dir" && find native models -type f -print0 | sort -z | xargs -0 shasum -a 256) > "$runtime_dir/SHA256SUMS"
cp -f "$out.manifest.json" "$runtime_dir/"
opencv_version="${FSA_OPENCV_VERSION:-unknown}"
if [[ "$role" == "face" || "$role" == "ocr" || "$role" == "all" ]]; then
  opencv_version="${FSA_OPENCV_VERSION:-$(pkg-config --modversion opencv4 2>/dev/null || echo unknown)}"
fi
face_model_asset="null"
stt_model_asset="null"
ocr_model_asset="null"
tts_model_asset="null"
system_libraries=()
external_programs=()
if [[ -n "$tags" ]]; then
  system_libraries+=('"opencv4": "shared libraries of the version above; not bundled"')
fi
if [[ "$role" == "ocr" || "$role" == "all" ]]; then
  ocr_model_asset='"models/ocr/tessdata/SHA256SUMS"'
  external_programs+=('"tesseract": "5.x (OCR role; not bundled; verified with 5.5.5)"')
fi
if [[ "$role" == "speech" || "$role" == "all" ]]; then
  external_programs+=('"ffmpeg_ffprobe": "8.1 line, 8.1.4 or later (speech role; not bundled)"')
fi
join() { local IFS=,; echo "$*"; }
if [[ "$role" == "face" || "$role" == "all" ]]; then
  face_model_asset='"models/face/model_manifest.json"'
fi
if [[ "$role" == "speech" || "$role" == "all" ]]; then
  stt_model_asset='"models/stt/SHA256SUMS"'
  tts_model_asset='"models/tts/SHA256SUMS"'
fi
cat > "$runtime_dir/runtime-manifest.json" <<EOF
{
  "role": "$role",
  "binary": "$(basename "$out")",
  "native_package": "$(basename "$runtime_dir")/native",
  "native_library_versions": {
    "opencv": "$opencv_version",
    "ctranslate2": "${FSA_CT2_VERSION:-4.8.2}",
    "onnxruntime": "${FSA_ONNXRUNTIME_VERSION:-unknown}",
    "pdfium": "${FSA_PDFIUM_VERSION:-unknown}"
  },
  "system_libraries_required": {$(join ${system_libraries[@]+"${system_libraries[@]}"})},
  "external_programs_required": {$(join ${external_programs[@]+"${external_programs[@]}"})},
  "model_assets": {
    "face": $face_model_asset,
    "stt": $stt_model_asset,
    "tts": $tts_model_asset,
    "ocr": $ocr_model_asset
  },
  "python_runtime_required": false,
  "build_manifest": "$(basename "$out").manifest.json",
  "binary_sha256": "$(cut -d' ' -f1 "$out.sha256")"
}
EOF
echo "built $out"
