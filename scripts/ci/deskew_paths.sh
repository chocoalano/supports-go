#!/usr/bin/env bash
# For when the page-straightening test differs on a runner: say which CPU it is, and run the test
# again with OpenCV's code paths switched off one by one, so the one that differs is named.
#
#   ./scripts/ci/deskew_paths.sh <opencv-prefix>
set -u
prefix="${1:?usage: deskew_paths.sh <opencv-prefix>}"
case "$(uname -s)" in
MINGW* | MSYS*) cpu="$(powershell -NoProfile -Command '(Get-CimInstance Win32_Processor).Name' | tr -d '\r')" ;;
*) cpu="$(lscpu | sed -n 's/^Model name: *//p')" ;;
esac
# shellcheck disable=SC1091
. scripts/ci/opencv_env.sh "$prefix"

report="CPU: $cpu."
for path in default OPENCV_IPP=disabled OPENCV_CPU_DISABLE=AVX512_SKX OPENCV_CPU_DISABLE=AVX512_SKX,AVX2,FMA3; do
  setting=()
  [ "$path" = default ] || setting=("$path")
  if env ${setting[@]+"${setting[@]}"} go test -tags "$FSA_GO_TAGS" -count=1 -run TestDeskewMatches ./internal/ocr >/dev/null 2>&1; then
    result=same
  else
    result=differs
  fi
  report="$report $path: $result."
done
echo "::notice title=straightening by code path::$report"
