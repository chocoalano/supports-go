#!/usr/bin/env bash
# Build the CTranslate2 the speech-to-text helper links on Linux x86_64 and on Windows x86_64
# (MSYS2 UCRT64), from source and without Intel MKL. The published wheel the Python service
# installs links MKL, which is not open source.
#
#   ./scripts/ci/build_ctranslate2_release.sh <prefix>
#
# The options are the ones that wheel is built with, less MKL and CUDA: oneDNN (Apache-2.0) does
# the int8 matrix products, as it already does for the wheel on processors that are not Intel's.
#
# Needs: git cmake g++ curl (and ninja on Windows)
set -euo pipefail

prefix="${1:?usage: build_ctranslate2_release.sh <prefix>}"
mkdir -p "$prefix"
prefix="$(cd "$prefix" && pwd)"
pins="$(cd "$(dirname "$0")" && pwd)/linux_sdks.sha256"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

version=4.8.2
commit=d44d2d069eb88c7b7804da864c10c201501cb4a9
onednn_version=3.1.1
jobs="${JOBS:-$(nproc)}"

generator=() onednn_flags="" ct2_flags="-msse4.1" ct2_link=""
case "$(uname -s)" in
MINGW* | MSYS*)
  # GCC on Windows keeps the stack aligned to 16 bytes only (GCC bug 54412): an aligned AVX load
  # or store of a spilled value then faults. The assembler is told to use the unaligned forms.
  # -include cstdint: these sources predate the newer GCC of MSYS2, whose headers no longer bring
  # the fixed-width integer types in by themselves.
  generator=(-G Ninja)
  onednn_flags="-Wa,-muse-unaligned-vector-move -include cstdint"
  ct2_flags="$ct2_flags -Wa,-muse-unaligned-vector-move -include cstdint"
  # oneDNN is a static library that calls OpenMP. CMake names libgomp before it, where the Windows
  # linker finds nothing yet to take from it; -fopenmp makes GCC add it again after everything.
  ct2_link="-fopenmp"
  prefix="$(cygpath -m "$prefix")"
  work="$(cygpath -m "$work")"
  built="bin/libctranslate2.dll"
  ;;
*) built="lib/libctranslate2.so.$version" ;;
esac

curl -fsSL --retry 3 -o "$work/onednn.tar.gz" \
  "https://github.com/oneapi-src/oneDNN/archive/refs/tags/v$onednn_version.tar.gz"
(cd "$work" && grep "  onednn.tar.gz\$" "$pins" | sha256sum -c -)
# --force-local: to tar, a Windows path's drive letter (D:/...) would otherwise name another host.
tar --force-local -xzf "$work/onednn.tar.gz" -C "$work"
cmake "${generator[@]}" -S "$work/oneDNN-$onednn_version" -B "$work/onednn-build" \
  -DCMAKE_CXX_FLAGS="$onednn_flags" -DCMAKE_POLICY_VERSION_MINIMUM=3.5 \
  -DCMAKE_BUILD_TYPE=Release -DONEDNN_LIBRARY_TYPE=STATIC -DONEDNN_BUILD_EXAMPLES=OFF \
  -DONEDNN_BUILD_TESTS=OFF -DONEDNN_ENABLE_WORKLOAD=INFERENCE \
  -DONEDNN_ENABLE_PRIMITIVE="CONVOLUTION;REORDER" -DONEDNN_BUILD_GRAPH=OFF \
  -DCMAKE_INSTALL_PREFIX="$work/onednn" -DCMAKE_INSTALL_LIBDIR=lib
cmake --build "$work/onednn-build" -j "$jobs"
cmake --install "$work/onednn-build"

git clone --depth 1 --branch "v$version" https://github.com/OpenNMT/CTranslate2.git "$work/src"
got="$(git -C "$work/src" rev-parse HEAD)"
[ "$got" = "$commit" ] || { echo "source is $got, expected $commit" >&2; exit 2; }
# Only what this configuration compiles, each at the commit the tag records.
git -C "$work/src" submodule update --init --depth 1 third_party/spdlog third_party/cpu_features

rm -rf "${prefix:?}"/{include,lib,bin,licenses}
cmake "${generator[@]}" -S "$work/src" -B "$work/build" \
  -DCMAKE_SHARED_LINKER_FLAGS="$ct2_link" \
  -DCMAKE_BUILD_TYPE=Release -DCMAKE_CXX_FLAGS="$ct2_flags" -DBUILD_CLI=OFF -DBUILD_SHARED_LIBS=ON \
  -DWITH_MKL=OFF -DWITH_DNNL=ON -DOPENMP_RUNTIME=COMP -DCMAKE_POLICY_VERSION_MINIMUM=3.5 \
  -DCMAKE_PREFIX_PATH="$work/onednn" -DCMAKE_INSTALL_PREFIX="$prefix" -DCMAKE_INSTALL_LIBDIR=lib
cmake --build "$work/build" -j "$jobs"
cmake --install "$work/build"
[ -s "$prefix/$built" ] || { echo "no $built was built" >&2; exit 2; }
"$(dirname "$0")/check_no_mkl.sh" "$prefix"

mkdir -p "$prefix/licenses"
cp "$work/src/LICENSE" "$prefix/licenses/LICENSE.ctranslate2"
cp "$work/src/third_party/spdlog/LICENSE" "$prefix/licenses/LICENSE.spdlog"
cp "$work/src/third_party/cpu_features/LICENSE" "$prefix/licenses/LICENSE.cpu_features"
cp "$work/oneDNN-$onednn_version/LICENSE" "$prefix/licenses/LICENSE.onednn"
cp "$work/oneDNN-$onednn_version/THIRD-PARTY-PROGRAMS" "$prefix/licenses/NOTICES.onednn.txt"
echo "CTranslate2 $version without MKL in $prefix"
