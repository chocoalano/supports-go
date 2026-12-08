#!/usr/bin/env bash
# Put the DLLs, the native programs, the user's scripts and the licences beside a built fsa.exe.
# Models are not included: the PC downloads them from their publishers (get-models.ps1).
#
#   . scripts/ci/opencv_env.sh <opencv-prefix>
#   FSA_FFMPEG=<prefix> FSA_SDKS=<sdks> FSA_CT2=<prefix> FSA_TESSERACT=<prefix> \
#     ./scripts/ci/package_windows.sh <package-dir> <opencv-prefix>
#
# <package-dir>/native must already hold the helpers (build_helpers_windows.sh).
set -euo pipefail

out="${1:?package directory}"
prefix="${2:?OpenCV install prefix}"
ffmpeg="${FSA_FFMPEG:?set FSA_FFMPEG to the prefix build_ffmpeg.sh filled}"
sdks="${FSA_SDKS:?set FSA_SDKS to the folder get_windows_sdks.sh filled}"
ct2="${FSA_CT2:?set FSA_CT2 to the prefix build_ctranslate2_release.sh filled}"
tesseract="${FSA_TESSERACT:?set FSA_TESSERACT to the prefix build_tesseract_windows.sh filled}"
root="$(cd "$(dirname "$0")/../.." && pwd)"
[ -s "$out/fsa.exe" ] || { echo "$out/fsa.exe is missing" >&2; exit 2; }
for helper in stt/fsa-stt-helper tts/fsa-tts-helper pdfium/fsa-pdfium-worker; do
  [ -s "$out/native/$helper.exe" ] || { echo "$out/native/$helper.exe is missing" >&2; exit 2; }
done

# The runtime DLLs of the compiler and of the MSYS2 libraries a folder's programs load. Windows'
# own DLLs are not copied.
runtime() { # <folder>
  for _ in 1 2; do
    # An "if", not "&&": a folder without a DLL yet leaves the pattern as it is, and a failing test
    # as the loop's last command would end the script without a word.
    for file in "$1"/*.exe "$1"/*.dll; do if [ -e "$file" ]; then ldd "$file"; fi; done |
      awk '$3 ~ /^\/ucrt64\// {print $3}' | sort -u | while read -r dll; do cp -n "$dll" "$1/" || true; done
  done
}

cp "$FSA_OPENCV_BIN"/*.dll "$out/"
runtime "$out"

mkdir -p "$out/ffmpeg" "$out/tesseract"
cp "$ffmpeg/bin/ffmpeg.exe" "$ffmpeg/bin/ffprobe.exe" "$out/ffmpeg/"
find "$ffmpeg/bin" -name '*.dll' -exec cp {} "$out/ffmpeg/" \;
runtime "$out/ffmpeg"
cp "$tesseract/bin/tesseract.exe" "$out/tesseract/"
runtime "$out/tesseract"

cp "$root"/packaging/windows/* "$out/"
cp "$root/VERSION" "$root/packaging/linux/models.sha256" "$out/"
cp -R "$root/packaging/linux/model-manifests" "$out/model-manifests"

mkdir -p "$out/licenses"
cp "$prefix"/licenses/* "$out/licenses/"
cp -R "$sdks/licenses/." "$out/licenses/"
cp "$ct2"/licenses/* "$out/licenses/"
cp "$tesseract"/licenses/* "$out/licenses/"
cp "$ffmpeg/COPYING.LGPLv2.1" "$out/licenses/COPYING.ffmpeg-LGPLv2.1"
cp "$ffmpeg/SOURCE.txt" "$out/licenses/SOURCE.ffmpeg.txt"
cp "$root/third_party/pdfium/LICENSE" "$out/licenses/LICENSE.pdfium"
cp "$root/native/stt/third_party/pocketfft.LICENSE.md" "$out/licenses/LICENSE.pocketfft.md"
cp "$root"/third_party/notices/*LICENSE* "$root"/third_party/notices/*NOTICE* "$out/licenses/"
# MSYS2 packages GCC's runtime libraries one by one, each with its licence folder.
packages=(libgcc libstdc++ libgomp libwinpthread zlib libpng lame nlohmann-json)
for name in "${packages[@]}"; do
  dir="/ucrt64/share/licenses/$name"
  if [ -d "$dir" ]; then cp -r "$dir" "$out/licenses/"; else echo "no licence folder for $name" >&2; fi
done
{
  echo "Libraries taken unmodified from MSYS2 (UCRT64). Their sources: https://packages.msys2.org"
  for name in "${packages[@]}"; do pacman -Q "mingw-w64-ucrt-x86_64-$name" 2>/dev/null || true; done
} > "$out/licenses/MSYS2-PACKAGES.txt"
cat > "$out/licenses/COMPONENTS.txt" <<'LIST'
Third-party components in this package. This list is not a legal review.

OpenCV 4.14.0        Apache-2.0; its FFmpeg DLL is LGPL  https://github.com/opencv/opencv
CTranslate2 4.8.2    MIT; built from source without Intel MKL  https://github.com/OpenNMT/CTranslate2
                     with spdlog (MIT) and cpu_features (Apache-2.0)
oneDNN 3.1.1         Apache-2.0; inside libctranslate2  https://github.com/oneapi-src/oneDNN
OpenBLAS (NumPy)     BSD-3-Clause; GCC runtime parts under the GCC runtime terms
ONNX Runtime         MIT (1.29.0 for speech-to-text; the copy shipped with sherpa-onnx for speech output)
sherpa-onnx 2.0.3    Apache-2.0  https://github.com/k2-fsa/sherpa-onnx
PDFium               BSD-3-Clause / Apache-2.0
Tesseract 5.3.4      Apache-2.0  https://github.com/tesseract-ocr/tesseract
Leptonica 1.82.0     BSD-2-Clause  https://github.com/DanBloomberg/leptonica
FFmpeg 8.1.4         LGPL-2.1-or-later; see SOURCE.ffmpeg.txt
LAME                 LGPL-2.0-or-later; see MSYS2-PACKAGES.txt
zlib, libpng         zlib licence, libpng licence
GCC runtime          GPL-3.0 with the GCC Runtime Library Exception
pocketfft            BSD-3-Clause; inside fsa-stt-helper
nlohmann/json        MIT; inside the native helpers

Not included: the Microsoft Visual C++ Redistributable, which speech-to-text needs on the PC.
LIST

"$root/scripts/ci/check_no_mkl.sh" "$out"

(cd "$out" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
ls -l "$out" "$out"/native/*
du -sh "$out"
