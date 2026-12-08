#!/usr/bin/env bash
# Build the ffmpeg and ffprobe the speech role runs on Linux and on Windows (MSYS2 UCRT64), from
# the pinned release: it needs the 8.1 line (8.1.4 or later), which Ubuntu 24.04 does not carry.
# LGPL configuration, no network protocols, hardened, linked only to libmp3lame and zlib.
#
#   ./scripts/ci/build_ffmpeg.sh <install-prefix>
#
# Needs: build-essential nasm pkg-config libmp3lame-dev zlib1g-dev
# On Windows: make nasm diffutils pkgconf, and the lame and zlib packages of UCRT64.
set -euo pipefail

version=8.1.4
prefix="${1:?usage: build_ffmpeg.sh <install-prefix>}"
mkdir -p "$prefix"
prefix="$(cd "$prefix" && pwd)"
pins="$(cd "$(dirname "$0")" && pwd)/linux_sdks.sha256"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

curl -fsSL --retry 3 -o "$work/ffmpeg-$version.tar.xz" "https://ffmpeg.org/releases/ffmpeg-$version.tar.xz"
(cd "$work" && grep "  ffmpeg-$version.tar.xz\$" "$pins" | sha256sum -c -)
tar -xJf "$work/ffmpeg-$version.tar.xz" -C "$work"

cd "$work/ffmpeg-$version"
case "$(uname -s)" in
# Windows' own threads; address layout randomisation and a no-execute stack come from the linker.
MINGW* | MSYS*) platform=(--enable-w32threads --extra-ldflags=-Wl,--dynamicbase,--nxcompat,--high-entropy-va) ;;
*) platform=(--toolchain=hardened --enable-pthreads) ;;
esac
./configure --prefix="$prefix" "${platform[@]}" \
  --disable-autodetect --enable-zlib --enable-libmp3lame \
  --disable-network --disable-doc --disable-ffplay --disable-debug
make -j"$(nproc)"
make install
cp COPYING.LGPLv2.1 "$prefix/COPYING.LGPLv2.1"
echo "FFmpeg $version, unmodified, from https://ffmpeg.org/releases/ffmpeg-$version.tar.xz; built by scripts/ci/build_ffmpeg.sh" > "$prefix/SOURCE.txt"
"$prefix/bin/ffmpeg" -version | head -n 1
