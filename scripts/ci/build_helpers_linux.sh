#!/usr/bin/env bash
# The Linux x86_64 counterpart of scripts/build_native_helpers.sh: the speech-to-text and
# text-to-speech helpers and the PDF worker, with the libraries each needs beside it.
#
#   FSA_SDKS=<folder of get_linux_sdks.sh> FSA_CT2=<prefix of build_ctranslate2_release.sh> \
#     ./scripts/ci/build_helpers_linux.sh [stt|pdfium|tts|all] [output-dir]
#
# FSA_CT2 is needed only for stt. Needs: g++ nlohmann-json3-dev zlib1g-dev
set -euo pipefail

kind="${1:-all}"
out="${2:-bin/native}"
root="$(cd "$(dirname "$0")/../.." && pwd)"
sdks="${FSA_SDKS:?set FSA_SDKS to the folder get_linux_sdks.sh filled}"
cxx="${CXX:-g++}"
mkdir -p "$out"

# Ubuntu's compiler adds _FORTIFY_SOURCE itself.
flags=(-std=c++17 -O2 -Wall -Wextra -fstack-protector-strong -Wformat -Wformat-security
  -Werror=format-security -fPIE -pie -Wl,-z,relro,-z,now -Wl,-z,noexecstack)
# DT_RPATH, not RUNPATH: it also finds what the libraries themselves need, in the same folder.
# shellcheck disable=SC2016
beside=(-Wl,--disable-new-dtags -Wl,-rpath,'$ORIGIN' -Wl,-rpath-link,"$out")

stt() {
  local ct2="${FSA_CT2:?set FSA_CT2 to the prefix build_ctranslate2_release.sh filled}"
  # Under the name the loader asks for.
  cp -fL "$ct2/lib/libctranslate2.so.4" "$out/libctranslate2.so.4"
  cp -f "$sdks"/openblas/* "$sdks/ort/lib/libonnxruntime.so.1" "$out/"
  "$cxx" "${flags[@]}" -DFSA_CT2_VERSION=\"4.8.2\" -DFSA_NUMPY_OPENBLAS -DFSA_NUMPY_SVML \
    -I"$ct2/include" -I"$sdks/ort/include" -I"$root/native/stt" \
    "$root/native/stt/main.cpp" "$sdks/svml/svml_z0_log10_s_la.s" -o "$out/fsa-stt-helper" "${beside[@]}" \
    -Wl,--no-as-needed "$out/libctranslate2.so.4" "$out/libonnxruntime.so.1" \
    "$out"/libscipy_openblas64_-*.so -lz -lpthread
}

pdfium() {
  cp -f "$sdks/pdfium/libpdfium.so" "$out/"
  "$cxx" "${flags[@]}" -I"$root/third_party/pdfium/include" \
    "$root/native/pdfium/main.cpp" -o "$out/fsa-pdfium-worker" "${beside[@]}" "$out/libpdfium.so" -lpthread
}

tts() {
  cp -f "$sdks/sherpa/lib/libsherpa-onnx-c-api.so" "$sdks/sherpa/lib/libonnxruntime.so" "$out/"
  "$cxx" "${flags[@]}" -I"$sdks/sherpa/include" \
    "$root/native/tts/main.cpp" -o "$out/fsa-tts-helper" "${beside[@]}" "$out/libsherpa-onnx-c-api.so" -lpthread
}

case "$kind" in
stt | pdfium | tts) "$kind" ;;
all) pdfium; tts; stt ;;
*) echo "usage: $0 [stt|pdfium|tts|all] [output-dir]" >&2; exit 2 ;;
esac

(cd "$out" && rm -f SHA256SUMS && sha256sum -- * > SHA256SUMS)
echo "built native $kind helpers in $out"
