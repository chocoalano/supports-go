#!/usr/bin/env bash
set -euo pipefail

# Reproducible native helper build. This script never consults Python, pip, or a
# virtual environment. The caller supplies the already-reviewed native SDKs.
#
# STT:
#   CTRANSLATE2_ROOT=/path/to/ctranslate2-4.8.2 \
#   ONNXRUNTIME_PREFIX=/opt/homebrew/opt/onnxruntime \
#   ./scripts/build_native_helpers.sh stt bin/native
#
# PDFium (headers: third_party/pdfium/include; PDFIUM_HEADERS overrides):
#   PDFIUM_LIB=/path/to/libpdfium.dylib \
#   ./scripts/build_native_helpers.sh pdfium bin/native
#
# TTS (sherpa-onnx v2.0.3+, Apache-2.0, GPL-free):
#   SHERPA_ONNX_PREFIX=/path/to/sherpa-onnx-v2.0.3-osx-arm64-shared \
#   ./scripts/build_native_helpers.sh tts bin/native

kind="${1:-}"
out_dir="${2:-bin/native}"
root="$(cd "$(dirname "$0")/.." && pwd)"
mkdir -p "$out_dir"
# Stack canaries, checked libc calls and no attacker-controlled format strings in every helper.
harden=(-fstack-protector-strong -D_FORTIFY_SOURCE=2 -Wformat -Wformat-security -Werror=format-security -fPIE)

case "$kind" in
stt)
  : "${CTRANSLATE2_ROOT:?set CTRANSLATE2_ROOT to a CTranslate2 install prefix (scripts/build_ctranslate2.sh)}"
  : "${ONNXRUNTIME_PREFIX:?set ONNXRUNTIME_PREFIX to the reviewed ONNX Runtime prefix}"
  cxx="${CXX:-c++}"
  ct2_version="${FSA_CT2_VERSION:-4.8.2}"
  ct2_lib="${CTRANSLATE2_LIB:-$CTRANSLATE2_ROOT/lib/libctranslate2.$ct2_version.dylib}"
  [[ -s "$ct2_lib" ]] || { echo "missing CTranslate2 library: $ct2_lib" >&2; exit 2; }
  [[ -s "$ONNXRUNTIME_PREFIX/lib/libonnxruntime.dylib" ]] || { echo "missing ONNX Runtime library" >&2; exit 2; }
  "$cxx" -std=c++17 -O2 -Wall -Wextra -Wpedantic "${harden[@]}" \
    -DFSA_CT2_VERSION=\"$ct2_version\" \
    -I"$CTRANSLATE2_ROOT/include" -I"$ONNXRUNTIME_PREFIX/include" -I"$ONNXRUNTIME_PREFIX/include/onnxruntime" -I"$root/native/stt" \
    -I"${HOMEBREW_PREFIX:-/opt/homebrew}/include" \
    "$root/native/stt/main.cpp" -L"$(dirname "$ct2_lib")" -L"$ONNXRUNTIME_PREFIX/lib" \
    "$ct2_lib" "$ONNXRUNTIME_PREFIX/lib/libonnxruntime.dylib" -lz -framework Accelerate \
    -Wl,-rpath,@loader_path -Wl,-rpath,"$ONNXRUNTIME_PREFIX/lib" \
    -o "$out_dir/fsa-stt-helper"
  # Shipped under the name the helper asks the loader for (the library's install name,
  # e.g. libctranslate2.4.dylib), not the name of the file it was linked from.
  ct2_name="$(basename "$(otool -D "$ct2_lib" | tail -1)")"
  rm -f "$out_dir"/libctranslate2*.dylib
  cp -f "$ct2_lib" "$out_dir/$ct2_name"
  cp -f "$ONNXRUNTIME_PREFIX/lib/libonnxruntime.dylib" "$out_dir/libonnxruntime.dylib"
  chmod u+w "$out_dir/libonnxruntime.dylib"
  if command -v codesign >/dev/null 2>&1; then
    codesign --force --sign - "$out_dir/fsa-stt-helper" "$out_dir/$ct2_name" "$out_dir/libonnxruntime.dylib" >/dev/null
  fi
  ;;
pdfium)
  : "${PDFIUM_LIB:?set PDFIUM_LIB to the reviewed libpdfium shared library (the version third_party/pdfium names)}"
  headers="${PDFIUM_HEADERS:-$root/third_party/pdfium/include}"
  cxx="${CXX:-c++}"
  [[ -s "$PDFIUM_LIB" ]] || { echo "missing PDFium library: $PDFIUM_LIB" >&2; exit 2; }
  # Copied first and linked from the copy, so that the source may be the file already in out_dir.
  if [[ ! "$PDFIUM_LIB" -ef "$out_dir/libpdfium.dylib" ]]; then
    cp -f "$PDFIUM_LIB" "$out_dir/libpdfium.dylib"
  fi
  chmod u+w "$out_dir/libpdfium.dylib"
  if command -v install_name_tool >/dev/null 2>&1; then
    install_name_tool -id @rpath/libpdfium.dylib "$out_dir/libpdfium.dylib"
  fi
  "$cxx" -std=c++17 -O2 -Wall -Wextra -Wpedantic "${harden[@]}" \
    -I"$headers" -I"${HOMEBREW_PREFIX:-/opt/homebrew}/include" \
    "$root/native/pdfium/main.cpp" "$out_dir/libpdfium.dylib" -Wl,-rpath,@loader_path \
    -o "$out_dir/fsa-pdfium-worker"
  if command -v codesign >/dev/null 2>&1; then
    codesign --force --sign - "$out_dir/libpdfium.dylib" "$out_dir/fsa-pdfium-worker" >/dev/null
  fi
  ;;
tts)
  : "${SHERPA_ONNX_PREFIX:?set SHERPA_ONNX_PREFIX to the reviewed sherpa-onnx v2.x shared SDK prefix}"
  cxx="${CXX:-c++}"
  sherpa_c_lib="$SHERPA_ONNX_PREFIX/lib/libsherpa-onnx-c-api.dylib"
  sherpa_ort_lib="$SHERPA_ONNX_PREFIX/lib/libonnxruntime.dylib"
  [[ -s "$sherpa_c_lib" ]] || { echo "missing sherpa-onnx C API library: $sherpa_c_lib" >&2; exit 2; }
  [[ -s "$sherpa_ort_lib" ]] || { echo "missing sherpa-onnx ONNX Runtime library: $sherpa_ort_lib" >&2; exit 2; }
  "$cxx" -std=c++17 -O2 -Wall -Wextra -Wpedantic "${harden[@]}" \
    -I"$SHERPA_ONNX_PREFIX/include" -I"${HOMEBREW_PREFIX:-/opt/homebrew}/include" \
    "$root/native/tts/main.cpp" \
    "$sherpa_c_lib" \
    -Wl,-rpath,@loader_path \
    -o "$out_dir/fsa-tts-helper"
  cp -f "$sherpa_c_lib" "$out_dir/libsherpa-onnx-c-api.dylib"
  cp -f "$sherpa_ort_lib" "$out_dir/libonnxruntime-sherpa.dylib"
  chmod u+w "$out_dir/libsherpa-onnx-c-api.dylib" "$out_dir/libonnxruntime-sherpa.dylib"
  if command -v install_name_tool >/dev/null 2>&1; then
    install_name_tool -id @rpath/libonnxruntime-sherpa.dylib "$out_dir/libonnxruntime-sherpa.dylib"
    install_name_tool -change @rpath/libonnxruntime.dylib @rpath/libonnxruntime-sherpa.dylib "$out_dir/libsherpa-onnx-c-api.dylib"
  fi
  if command -v codesign >/dev/null 2>&1; then
    codesign --force --sign - "$out_dir/fsa-tts-helper" "$out_dir/libsherpa-onnx-c-api.dylib" "$out_dir/libonnxruntime-sherpa.dylib" >/dev/null
  fi
  ;;
*)
  echo "usage: $0 stt|pdfium|tts [output-dir]" >&2
  exit 2
  ;;
esac

rm -f "$out_dir/SHA256SUMS"
shasum -a 256 "$out_dir"/* > "$out_dir/SHA256SUMS"
echo "built native $kind helpers in $out_dir"
