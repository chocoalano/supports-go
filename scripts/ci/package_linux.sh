#!/usr/bin/env bash
# Assemble the Linux x86_64 package: the service built against our OpenCV, the helpers, FFmpeg,
# the libraries they load and their licences. Models are not in it (get-models.sh).
#
#   FSA_CT2=<prefix of build_ctranslate2_release.sh> \
#     ./scripts/ci/package_linux.sh <opencv-prefix> <ffmpeg-prefix> <sdks> <out-dir>
#
# bin/native must already hold the helpers (build_helpers_linux.sh). Needs: patchelf
set -euo pipefail

opencv="$1" ffmpeg="$2" sdks="$3" out="$4"
root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
pkg="$out/fsa-linux-x64"
rm -rf "$pkg"
mkdir -p "$pkg"/{bin,lib,native,models,licenses}

# shellcheck disable=SC1091
. scripts/ci/opencv_env.sh "$opencv"
libdir="$(dirname "$PKG_CONFIG_PATH")"
# The binary finds the libraries beside itself, never the build folder's.
unset LD_LIBRARY_PATH
# shellcheck disable=SC2016
export CGO_LDFLAGS='-Wl,--disable-new-dtags -Wl,-rpath,$ORIGIN/../lib'
version=github.com/esas/supports-go/internal/version
go build -tags "$FSA_GO_TAGS" -trimpath \
  -ldflags "-s -w -X $version.Version=$(cat VERSION) -X $version.Commit=$(git rev-parse --short HEAD 2>/dev/null || echo unknown) -X $version.Date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -o "$pkg/bin/fsa" ./cmd/fsa

cp -a "$libdir"/libopencv_*.so* "$pkg/lib/"
# As built they look for each other in the build folder.
# shellcheck disable=SC2016
find "$pkg/lib" -type f -exec patchelf --set-rpath '$ORIGIN' {} +
if ldd "$pkg/bin/fsa" | grep libopencv | grep -vF "$pkg"; then
  echo "the binary would load OpenCV from outside the package" >&2
  exit 1
fi
cp -a bin/native/. "$pkg/native/"
rm -f "$pkg/native/SHA256SUMS"
cp "$ffmpeg/bin/ffmpeg" "$ffmpeg/bin/ffprobe" "$pkg/bin/"

cp packaging/linux/{get-models.sh,install-deps.sh,run-local.sh,BACA-DULU.md,models.sha256} "$pkg/"
cp -R packaging/linux/model-manifests "$pkg/model-manifests"
chmod +x "$pkg"/*.sh

cp -R "$sdks/licenses/." "$pkg/licenses/"
cp "${FSA_CT2:?set FSA_CT2 to the prefix build_ctranslate2_release.sh filled}"/licenses/* "$pkg/licenses/"
cp "$opencv"/licenses/* "$pkg/licenses/"
cp "$ffmpeg/COPYING.LGPLv2.1" "$pkg/licenses/COPYING.ffmpeg-LGPLv2.1"
cp "$ffmpeg/SOURCE.txt" "$pkg/licenses/SOURCE.ffmpeg.txt"
cp third_party/pdfium/LICENSE "$pkg/licenses/LICENSE.pdfium"
cp native/stt/third_party/pocketfft.LICENSE.md "$pkg/licenses/LICENSE.pocketfft.md"
cp /usr/share/doc/nlohmann-json3-dev/copyright "$pkg/licenses/LICENSE.nlohmann-json"
cp third_party/notices/*LICENSE* third_party/notices/*NOTICE* "$pkg/licenses/"
cat > "$pkg/licenses/COMPONENTS.txt" <<'LIST'
Third-party components in this package. This list is not a legal review.

CTranslate2 4.8.2    MIT; built from source without Intel MKL  https://github.com/OpenNMT/CTranslate2
                     with spdlog (MIT) and cpu_features (Apache-2.0)
oneDNN 3.1.1         Apache-2.0; inside libctranslate2  https://github.com/oneapi-src/oneDNN
OpenBLAS (NumPy)     BSD-3-Clause; libgfortran/libquadmath under the GCC runtime terms
Intel SVML (NumPy)   BSD-3-Clause; one log10 routine inside fsa-stt-helper
ONNX Runtime         MIT (1.29.0 for speech-to-text; the copy inside sherpa-onnx for speech output)
sherpa-onnx 2.0.3    Apache-2.0  https://github.com/k2-fsa/sherpa-onnx
PDFium               BSD-3-Clause / Apache-2.0
OpenCV 4.14.0        Apache-2.0  https://github.com/opencv/opencv
FFmpeg 8.1.4         LGPL-2.1-or-later; see SOURCE.ffmpeg.txt
LIST

./scripts/ci/check_no_mkl.sh "$pkg"

(cd "$pkg" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
# A tar file, because a plain artifact upload loses the executable bits and the library links.
tar -czf "$out/fsa-linux-x64.tar.gz" -C "$out" fsa-linux-x64
du -sh "$pkg" "$out/fsa-linux-x64.tar.gz"
