#!/usr/bin/env bash
# The MKL gate refuses a library carrying MKL, and is not set off by a licence text naming it.
set -uo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failed=0

expect() { # <exit status> <case> <dir>
  "$here/check_no_mkl.sh" "$3" >/dev/null 2>&1
  local got=$?
  [ "$got" = "$1" ] || { echo "FAIL: $2: exit $got, expected $1"; failed=1; }
}

mkdir -p "$work/clean/licenses" "$work/dirty/lib"
printf '\x7fELF\x00This CTranslate2 binary was not compiled with Intel MKL\x00' >"$work/clean/libclean.so"
printf 'Notice: some builds use oneMKL, the Intel Math Kernel Library.\n' >"$work/clean/licenses/NOTICES.txt"
printf '\x7fELF\x00mkl_serv_allocate\x00' >"$work/dirty/lib/libdirty.so"

expect 0 "licence text that names MKL" "$work/clean"
expect 1 "library carrying MKL" "$work/dirty"
expect 2 "missing folder" "$work/none"
[ "$failed" = 0 ] && echo "ok check_no_mkl"
exit "$failed"
