# Source this to build against the OpenCV of build_opencv.sh:  . scripts/ci/opencv_env.sh <prefix>
# Sets FSA_GO_TAGS and the cgo flags.
_prefix="${1:?usage: . opencv_env.sh <install-prefix>}"

case "$(uname -s)" in
MINGW* | MSYS*)
  # The bindings' own Windows flags name one fixed folder and modules we do not build.
  _libdir="$(dirname "$(find "$_prefix" -name 'libopencv_core*.dll.a' | head -n 1)")"
  _libs=""
  for _f in "$_libdir"/libopencv_*.dll.a; do
    _name="${_f##*/lib}"
    _libs="$_libs -l${_name%.dll.a}"
  done
  export FSA_GO_TAGS="opencv customenv"
  export CGO_ENABLED=1
  export CGO_CPPFLAGS="-I$(cygpath -m "$_prefix/include")"
  export CGO_CXXFLAGS="--std=c++11 -DNDEBUG -O2"
  export CGO_LDFLAGS="-L$(cygpath -m "$_libdir")$_libs"
  export FSA_OPENCV_BIN="$(cygpath -u "$(dirname "$_libdir")/bin")"
  export PATH="$FSA_OPENCV_BIN:$PATH"
  ;;
*)
  _pc="$(dirname "$(find "$_prefix" -name opencv4.pc | head -n 1)")"
  export FSA_GO_TAGS="opencv"
  export PKG_CONFIG_PATH="$_pc"
  export LD_LIBRARY_PATH="$(dirname "$_pc")${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
  ;;
esac
