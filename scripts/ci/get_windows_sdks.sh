#!/usr/bin/env bash
# The Windows x86_64 counterpart of get_linux_sdks.sh: the native libraries the speech and OCR
# helpers link, each checked against windows_sdks.sha256. Same versions as on Linux. Run in MSYS2.
#
#   ./scripts/ci/get_windows_sdks.sh <dest>
set -euo pipefail

dest="${1:?usage: get_windows_sdks.sh <dest>}"
mkdir -p "$dest"
dest="$(cd "$dest" && pwd)"
pins="$(cd "$(dirname "$0")" && pwd)/windows_sdks.sha256"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fetch() { # <name in windows_sdks.sha256> <url>
  curl -fsSL --retry 3 -o "$work/$1" "$2"
  (cd "$work" && grep "  $1\$" "$pins" | sha256sum -c -)
}

pypi=https://files.pythonhosted.org/packages
fetch numpy.whl "$pypi/36/fa/8c9210162ca1b88529ab76b41ba02d433fd54fecaf6feb70ef9f124683f1/numpy-2.2.6-cp312-cp312-win_amd64.whl"
fetch pypdfium2.whl "$pypi/fe/7f/8aa446529fa14523e5c18f89e823afc95526689f76a75efe68a82a10d850/pypdfium2-5.15.2-py3-none-win_amd64.whl"
fetch onnxruntime.nupkg https://api.nuget.org/v3-flatcontainer/microsoft.ml.onnxruntime/1.29.0/microsoft.ml.onnxruntime.1.29.0.nupkg
# MT: the C runtime is inside, so these DLLs need no Visual C++ redistributable.
fetch sherpa.tar.bz2 https://github.com/k2-fsa/sherpa-onnx/releases/download/v2.0.3/sherpa-onnx-v2.0.3-win-x64-shared-MT-Release.tar.bz2
fetch sherpa-LICENSE https://raw.githubusercontent.com/k2-fsa/sherpa-onnx/v2.0.3/LICENSE

rm -rf "$dest"/{openblas,pdfium,ort,sherpa,licenses}
mkdir -p "$dest"/{openblas,pdfium,ort/{include,lib},sherpa,licenses/{pdfium,openblas}}

unzip -qj "$work/numpy.whl" 'numpy.libs/libscipy_openblas64_*.dll' -d "$dest/openblas"
unzip -qj "$work/numpy.whl" 'numpy-2.2.6.dist-info/LICENSE.txt' -d "$dest/licenses/openblas"

unzip -qj "$work/pypdfium2.whl" pypdfium2_raw/pdfium.dll -d "$dest/pdfium"
unzip -q "$work/pypdfium2.whl" 'pypdfium2-5.15.2.dist-info/licenses/*' -d "$work/pdfium-licenses"
cp -R "$work/pdfium-licenses/pypdfium2-5.15.2.dist-info/licenses/." "$dest/licenses/pdfium/"

unzip -qj "$work/onnxruntime.nupkg" 'build/native/include/*' -d "$dest/ort/include"
unzip -qj "$work/onnxruntime.nupkg" runtimes/win-x64/native/onnxruntime.dll -d "$dest/ort/lib"
unzip -qj "$work/onnxruntime.nupkg" LICENSE ThirdPartyNotices.txt -d "$work/ort-license"
cp "$work/ort-license/LICENSE" "$dest/licenses/LICENSE.onnxruntime"
cp "$work/ort-license/ThirdPartyNotices.txt" "$dest/licenses/NOTICES.onnxruntime.txt"

tar -xjf "$work/sherpa.tar.bz2" -C "$dest/sherpa" --strip-components=1
cp "$work/sherpa-LICENSE" "$dest/licenses/LICENSE.sherpa-onnx"

echo "native libraries in $dest"
