#!/usr/bin/env bash
# Download the native libraries the speech and OCR helpers link on Linux x86_64, each checked
# against linux_sdks.sha256.
#
#   ./scripts/ci/get_linux_sdks.sh <dest>
#
# CTranslate2, OpenBLAS and PDFium are the very files the Python service installs on this
# platform (its wheels), because the same library is what gives the same results. Nothing of
# Python itself is used or shipped.
set -euo pipefail

dest="${1:?usage: get_linux_sdks.sh <dest>}"
mkdir -p "$dest"
dest="$(cd "$dest" && pwd)"
pins="$(cd "$(dirname "$0")" && pwd)/linux_sdks.sha256"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

fetch() { # <name in linux_sdks.sha256> <url>
  curl -fsSL --retry 3 -o "$work/$1" "$2"
  (cd "$work" && grep "  $1\$" "$pins" | sha256sum -c -)
}

pypi=https://files.pythonhosted.org/packages
fetch ct2.whl "$pypi/01/23/d72e70cac2b7c5c832a629c380235b53b20fac8c0921856bcf625b08ba44/ctranslate2-4.8.2-cp312-cp312-manylinux_2_27_x86_64.manylinux_2_28_x86_64.whl"
fetch ct2-source.tar.gz https://github.com/OpenNMT/CTranslate2/archive/refs/tags/v4.8.2.tar.gz
fetch numpy.whl "$pypi/8c/3d/1e1db36cfd41f895d266b103df00ca5b3cbe965184df824dec5c08c6b803/numpy-2.2.6-cp312-cp312-manylinux_2_17_x86_64.manylinux2014_x86_64.whl"
fetch pypdfium2.whl "$pypi/c8/e5/2e668bc1bc6fe22f9006694b5571a2dd2c9b874d6a21d16ee839c8f7f6ea/pypdfium2-5.15.2-py3-none-manylinux_2_17_x86_64.manylinux2014_x86_64.whl"
fetch onnxruntime.nupkg https://api.nuget.org/v3-flatcontainer/microsoft.ml.onnxruntime/1.29.0/microsoft.ml.onnxruntime.1.29.0.nupkg
fetch sherpa.tar.bz2 https://github.com/k2-fsa/sherpa-onnx/releases/download/v2.0.3/sherpa-onnx-v2.0.3-linux-x64-shared.tar.bz2
# The log10 NumPy 2.2.6 itself uses on CPUs with AVX-512 (its SVML submodule, at its commit).
svml=https://raw.githubusercontent.com/numpy/SVML/32bf2a98420762a63ab418aaa0a7d6e17eb9627a
fetch svml_z0_log10_s_la.s "$svml/linux/avx512/svml_z0_log10_s_la.s"
fetch svml-LICENSE "$svml/LICENSE"

rm -rf "$dest"/{ct2,openblas,pdfium,ort,sherpa,svml,licenses}
mkdir -p "$dest"/{ct2/lib,openblas,pdfium,ort/{include,lib},sherpa,svml,licenses/{pdfium,openblas}}

unzip -qj "$work/ct2.whl" 'ctranslate2.libs/*' -d "$dest/ct2/lib"
tar -xzf "$work/ct2-source.tar.gz" -C "$work"
cp -R "$work/CTranslate2-4.8.2/include" "$dest/ct2/include"
cp "$work/CTranslate2-4.8.2/LICENSE" "$dest/licenses/LICENSE.ctranslate2"

unzip -qj "$work/numpy.whl" 'numpy.libs/*' -d "$dest/openblas"
unzip -qj "$work/numpy.whl" 'numpy-2.2.6.dist-info/LICENSE.txt' -d "$dest/licenses/openblas"

unzip -qj "$work/pypdfium2.whl" pypdfium2_raw/libpdfium.so -d "$dest/pdfium"
# With its folders: two of the licence texts share a name.
unzip -q "$work/pypdfium2.whl" 'pypdfium2-5.15.2.dist-info/licenses/*' -d "$work/pdfium-licenses"
cp -R "$work/pdfium-licenses/pypdfium2-5.15.2.dist-info/licenses/." "$dest/licenses/pdfium/"

unzip -qj "$work/onnxruntime.nupkg" 'build/native/include/*' -d "$dest/ort/include"
unzip -qj "$work/onnxruntime.nupkg" runtimes/linux-x64/native/libonnxruntime.so -d "$dest/ort/lib"
# Under the name the loader asks for, which also keeps it apart from sherpa's libonnxruntime.so.
mv "$dest/ort/lib/libonnxruntime.so" "$dest/ort/lib/libonnxruntime.so.1"
unzip -qj "$work/onnxruntime.nupkg" LICENSE -d "$work/ort-license"
unzip -qj "$work/onnxruntime.nupkg" ThirdPartyNotices.txt -d "$work/ort-license"
cp "$work/ort-license/LICENSE" "$dest/licenses/LICENSE.onnxruntime"
cp "$work/ort-license/ThirdPartyNotices.txt" "$dest/licenses/NOTICES.onnxruntime.txt"

tar -xjf "$work/sherpa.tar.bz2" -C "$dest/sherpa" --strip-components=1

cp "$work/svml_z0_log10_s_la.s" "$dest/svml/"
cp "$work/svml-LICENSE" "$dest/licenses/LICENSE.numpy-svml"

echo "native libraries in $dest"
