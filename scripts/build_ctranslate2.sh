#!/usr/bin/env bash
# Build the CTranslate2 the STT helper links, from the pinned upstream commit, with the CPU
# backends the baseline's macOS arm64 wheel uses (Accelerate + ruy). No Python involved.
#
#   ./scripts/build_ctranslate2.sh [prefix]
#   CTRANSLATE2_ROOT=<prefix>/install ONNXRUNTIME_PREFIX=... ./scripts/build_native_helpers.sh stt
#
# Certified on darwin/arm64 only; other platforms need their own backend flags.
set -euo pipefail

version=4.8.2
commit=d44d2d069eb88c7b7804da864c10c201501cb4a9
prefix="${1:-$HOME/.cache/esas-fsa-build/ctranslate2-$version}"

[[ "$(uname -s)-$(uname -m)" == "Darwin-arm64" ]] || { echo "only darwin/arm64 is set up" >&2; exit 2; }
command -v cmake >/dev/null || { echo "cmake is required" >&2; exit 2; }

if [[ ! -d "$prefix/src/.git" ]]; then
  git clone --depth 1 --branch "v$version" https://github.com/OpenNMT/CTranslate2.git "$prefix/src"
fi
got="$(git -C "$prefix/src" rev-parse HEAD)"
[[ "$got" == "$commit" ]] || { echo "source is $got, expected $commit" >&2; exit 2; }
# --force: leaves every submodule at the commit the tag records, not at a branch head.
git -C "$prefix/src" submodule update --init --recursive --force --depth 1

cmake -S "$prefix/src" -B "$prefix/build" \
  -DCMAKE_BUILD_TYPE=Release -DBUILD_CLI=OFF -DBUILD_SHARED_LIBS=ON \
  -DWITH_MKL=OFF -DWITH_DNNL=OFF -DWITH_ACCELERATE=ON -DWITH_RUY=ON -DOPENMP_RUNTIME=NONE \
  -DCMAKE_POLICY_VERSION_MINIMUM=3.5 -DCMAKE_INSTALL_PREFIX="$prefix/install"
cmake --build "$prefix/build" -j "${JOBS:-6}"
cmake --install "$prefix/build"
git -C "$prefix/src" submodule status --recursive > "$prefix/install/SOURCES.txt"
echo "CTranslate2 $version ($commit)" >> "$prefix/install/SOURCES.txt"
echo "installed to $prefix/install"
