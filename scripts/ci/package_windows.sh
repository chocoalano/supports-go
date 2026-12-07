#!/usr/bin/env bash
# Put the DLLs, helper scripts and licences beside a built fsa.exe. Models are not included: the
# PC downloads them from their publisher (get-models.ps1).
#
#   . scripts/ci/opencv_env.sh <prefix> && ./scripts/ci/package_windows.sh <package-dir> <prefix>
set -euo pipefail

out="${1:?package directory}"
prefix="${2:?OpenCV install prefix}"
root="$(cd "$(dirname "$0")/../.." && pwd)"
[ -s "$out/fsa.exe" ] || { echo "$out/fsa.exe is missing" >&2; exit 2; }

cp "$FSA_OPENCV_BIN"/*.dll "$out/"
# The compiler runtime the binaries were linked against; Windows system DLLs are not copied.
for _ in 1 2; do
  for file in "$out"/*.exe "$out"/*.dll; do ldd "$file"; done |
    awk '$3 ~ /^\/ucrt64\// {print $3}' | sort -u | while read -r dll; do cp -n "$dll" "$out/" || true; done
done

cp "$root"/packaging/windows/* "$out/"
cp "$root/VERSION" "$out/"
mkdir -p "$out/licenses"
cp "$prefix"/licenses/* "$out/licenses/"
for dir in /ucrt64/share/licenses/gcc-libs /ucrt64/share/licenses/libwinpthread /ucrt64/share/licenses/winpthreads; do
  [ -d "$dir" ] && cp -r "$dir" "$out/licenses/"
done
(cd "$out" && find . -type f ! -name SHA256SUMS -print0 | sort -z | xargs -0 sha256sum > SHA256SUMS)
ls -l "$out"
