#!/usr/bin/env bash
# Build the OpenCV the face and OCR roles link, from the pinned upstream release. Used by CI on
# Linux and on Windows (MSYS2 UCRT64): the packaged distributions are on OpenCV 5, which the
# bindings and the behaviour checks are not.
#
#   ./scripts/ci/build_opencv.sh <install-prefix>
set -euo pipefail

version=4.14.0
sha256=ee8fb9b30eb60850431b4656447080e3737b56e45719c92b67f245950609f86e
prefix="${1:?usage: build_opencv.sh <install-prefix>}"
work="$(mktemp -d)"

curl -fsSL --retry 3 -o "$work/opencv.tar.gz" "https://github.com/opencv/opencv/archive/refs/tags/$version.tar.gz"
echo "$sha256  $work/opencv.tar.gz" | sha256sum -c -
tar -xzf "$work/opencv.tar.gz" -C "$work"

platform=()
case "$(uname -s)" in
MINGW* | MSYS*)
  platform=(-DWITH_MSMF=OFF -DWITH_DSHOW=OFF -DWITH_OBSENSOR=OFF)
  prefix="$(cygpath -m "$prefix")"
  ;;
*) platform=(-DWITH_V4L=OFF -DWITH_GSTREAMER=OFF -DWITH_GTK=OFF) ;;
esac

# Image codecs are built in, so that the same versions are used on every platform.
cmake -S "$work/opencv-$version" -B "$work/build" -G Ninja \
  -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX="$prefix" -DBUILD_SHARED_LIBS=ON \
  -DBUILD_LIST=core,imgproc,imgcodecs,videoio,highgui,video,objdetect,dnn,calib3d,features2d,flann,photo \
  -DBUILD_TESTS=OFF -DBUILD_PERF_TESTS=OFF -DBUILD_EXAMPLES=OFF -DBUILD_DOCS=OFF -DBUILD_opencv_apps=OFF \
  -DBUILD_JAVA=OFF -DBUILD_opencv_python2=OFF -DBUILD_opencv_python3=OFF \
  -DBUILD_ZLIB=ON -DBUILD_PNG=ON -DBUILD_JPEG=ON -DBUILD_WEBP=ON -DBUILD_TIFF=ON -DBUILD_OPENJPEG=ON \
  -DWITH_OPENEXR=OFF -DWITH_QT=OFF -DWITH_FFMPEG=ON -DOPENCV_GENERATE_PKGCONFIG=ON \
  "${platform[@]}" | tee "$work/configure.log"

# Video liveness decodes uploads through FFmpeg: a build without it would only fail at run time.
grep -E 'FFMPEG: +YES' "$work/configure.log" >/dev/null || { echo "OpenCV was configured without FFmpeg" >&2; exit 2; }

cmake --build "$work/build"
cmake --install "$work/build"
mkdir -p "$prefix/licenses"
cp "$work/opencv-$version/LICENSE" "$prefix/licenses/LICENSE.opencv"
find "$work" -ipath '*ffmpeg*' \( -iname 'license*' -o -iname '*lgpl*' \) -type f -exec cp {} "$prefix/licenses/" \; || true
rm -rf "$work"
