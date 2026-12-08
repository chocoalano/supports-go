#!/usr/bin/env bash
# Build the tesseract.exe the OCR role runs on Windows (MSYS2 UCRT64): the versions Ubuntu 24.04
# ships, which the Linux package uses. Built here rather than taken from MSYS2 so that it reads
# PNG only and carries no network or archive library.
#
#   ./scripts/ci/build_tesseract_windows.sh <install-prefix>
#
# Needs: cmake ninja g++ curl, and the libpng and zlib packages of UCRT64.
set -euo pipefail

prefix="${1:?usage: build_tesseract_windows.sh <install-prefix>}"
mkdir -p "$prefix"
prefix="$(cygpath -m "$(cd "$prefix" && pwd)")"
pins="$(cd "$(dirname "$0")" && pwd)/windows_sdks.sha256"
work="$(cygpath -m "$(mktemp -d)")"
trap 'rm -rf "$work"' EXIT

fetch() { # <name in windows_sdks.sha256> <url>
  curl -fsSL --retry 3 -o "$work/$1" "$2"
  (cd "$work" && grep "  $1\$" "$pins" | sha256sum -c -)
}
fetch leptonica.tar.gz https://github.com/DanBloomberg/leptonica/archive/refs/tags/1.82.0.tar.gz
fetch tesseract.tar.gz https://github.com/tesseract-ocr/tesseract/archive/refs/tags/5.3.4.tar.gz
# --force-local: to tar, a Windows path's drive letter (D:/...) would otherwise name another host.
tar --force-local -xzf "$work/leptonica.tar.gz" -C "$work"
tar --force-local -xzf "$work/tesseract.tar.gz" -C "$work"

# See build_ctranslate2_release.sh for the assembler flag and cstdint. gnu17: these C sources
# were written before C23, which the newer GCC assumes.
common=(-G Ninja -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF -DSW_BUILD=OFF
  -DCMAKE_POLICY_VERSION_MINIMUM=3.5 -DCMAKE_INSTALL_LIBDIR=lib
  "-DCMAKE_C_FLAGS=-std=gnu17 -Wa,-muse-unaligned-vector-move"
  "-DCMAKE_CXX_FLAGS=-Wa,-muse-unaligned-vector-move -include cstdint")

rm -rf "${prefix:?}"/{bin,include,lib,licenses}
cmake "${common[@]}" -S "$work/leptonica-1.82.0" -B "$work/leptonica-build" -DBUILD_PROG=OFF \
  -DCMAKE_DISABLE_FIND_PACKAGE_GIF=ON -DCMAKE_DISABLE_FIND_PACKAGE_JPEG=ON \
  -DCMAKE_DISABLE_FIND_PACKAGE_TIFF=ON -DCMAKE_DISABLE_FIND_PACKAGE_PkgConfig=ON \
  -DCMAKE_INSTALL_PREFIX="$work/leptonica"
cmake --build "$work/leptonica-build"
cmake --install "$work/leptonica-build"

cmake "${common[@]}" -S "$work/tesseract-5.3.4" -B "$work/tesseract-build" \
  -DCMAKE_PREFIX_PATH="$work/leptonica" -DCMAKE_INSTALL_PREFIX="$prefix" \
  -DBUILD_TRAINING_TOOLS=OFF -DOPENMP_BUILD=OFF -DGRAPHICS_DISABLED=ON -DINSTALL_CONFIGS=OFF \
  -DDISABLE_TIFF=ON -DDISABLE_ARCHIVE=ON -DDISABLE_CURL=ON
cmake --build "$work/tesseract-build"
cmake --install "$work/tesseract-build"
[ -s "$prefix/bin/tesseract.exe" ] || { echo "no tesseract.exe was built" >&2; exit 2; }

mkdir -p "$prefix/licenses"
cp "$work/tesseract-5.3.4/LICENSE" "$prefix/licenses/LICENSE.tesseract"
cp "$work/leptonica-1.82.0/leptonica-license.txt" "$prefix/licenses/LICENSE.leptonica"
"$prefix/bin/tesseract.exe" --version
