#!/usr/bin/env bash
# The Windows x86_64 counterpart of build_helpers_linux.sh (MSYS2 UCRT64). Each helper gets a
# folder of its own with the libraries it loads: the two speech helpers use different builds of
# onnxruntime.dll under that one name.
#
#   FSA_SDKS=<folder of get_windows_sdks.sh> FSA_CT2=<prefix of build_ctranslate2_release.sh> \
#     ./scripts/ci/build_helpers_windows.sh <output-dir>
#
# Needs: g++ windres, and the nlohmann-json and zlib packages of UCRT64.
set -euo pipefail

out="${1:?usage: build_helpers_windows.sh <output-dir>}"
root="$(cd "$(dirname "$0")/../.." && pwd)"
sdks="${FSA_SDKS:?set FSA_SDKS to the folder get_windows_sdks.sh filled}"
ct2="${FSA_CT2:?set FSA_CT2 to the prefix build_ctranslate2_release.sh filled}"
mkdir -p "$out"/{stt,tts,pdfium}
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# Paths and arguments are UTF-8 to every helper (native/windows/utf8.manifest).
windres -I "$root/native/windows" "$root/native/windows/utf8.rc" -O coff -o "$work/utf8.o"
flags=(-std=c++17 -O2 -Wall -Wextra -D_USE_MATH_DEFINES -fstack-protector-strong -D_FORTIFY_SOURCE=2
  -Wformat -Wformat-security -Werror=format-security -Wa,-muse-unaligned-vector-move
  -Wl,--dynamicbase,--nxcompat,--high-entropy-va)

# The runtime DLLs of the compiler and of the MSYS2 libraries a folder's programs load. Windows'
# own DLLs are not copied.
runtime() { # <folder>
  for _ in 1 2; do
    for file in "$1"/*.exe "$1"/*.dll; do ldd "$file"; done |
      awk '$3 ~ /^\/ucrt64\// {print $3}' | sort -u | while read -r dll; do cp -n "$dll" "$1/" || true; done
  done
  for file in "$1"/*.exe; do
    if ldd "$file" | grep 'not found'; then echo "$file would not start: a DLL it loads is missing" >&2; exit 1; fi
  done
}

cp "$sdks"/pdfium/pdfium.dll "$out/pdfium/"
g++ "${flags[@]}" -I"$root/third_party/pdfium/include" \
  "$root/native/pdfium/main.cpp" "$work/utf8.o" "$out/pdfium/pdfium.dll" -o "$out/pdfium/fsa-pdfium-worker.exe"
runtime "$out/pdfium"

cp "$sdks"/sherpa/lib/sherpa-onnx-c-api.dll "$sdks"/sherpa/lib/onnxruntime*.dll "$out/tts/"
g++ "${flags[@]}" -I"$sdks/sherpa/include" \
  "$root/native/tts/main.cpp" "$work/utf8.o" "$out/tts/sherpa-onnx-c-api.dll" -o "$out/tts/fsa-tts-helper.exe"
runtime "$out/tts"

cp "$ct2"/bin/libctranslate2.dll "$sdks"/ort/lib/onnxruntime.dll "$out/stt/"
# NumPy's wheel renames the file (a hash is added) but not the name inside the DLL, which is the
# one the linker writes into the helper.
cp "$sdks"/openblas/libscipy_openblas64_-*.dll "$out/stt/libscipy_openblas64_.dll"
g++ "${flags[@]}" -DFSA_CT2_VERSION=\"4.8.2\" -DFSA_NUMPY_OPENBLAS -include "$root/native/windows/ort_sal.h" \
  -I"$ct2/include" -I"$sdks/ort/include" -I"$root/native/stt" \
  "$root/native/stt/main.cpp" "$work/utf8.o" -o "$out/stt/fsa-stt-helper.exe" \
  "$ct2/lib/libctranslate2.dll.a" "$out/stt/onnxruntime.dll" "$out/stt/libscipy_openblas64_.dll" -lz
runtime "$out/stt"

echo "built the native helpers in $out"
