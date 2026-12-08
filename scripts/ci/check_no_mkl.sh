#!/usr/bin/env bash
# Fail when any file under <dir> carries Intel MKL. This project ships only free software that
# may be used without conditions beyond its open source licence; oneMKL is not that.
#
#   ./scripts/ci/check_no_mkl.sh <dir>
#
# The markers are in the MKL code itself. CTranslate2's own messages that merely mention MKL do
# not match them. The licences folder is text about other people's builds, and does name MKL.
set -uo pipefail

dir="${1:?usage: check_no_mkl.sh <dir>}"
[ -d "$dir" ] || { echo "no such folder: $dir" >&2; exit 2; }

found="$(grep -rlaE --exclude-dir=licenses 'Math Kernel Library|mkl_serv|MKL_VERBOSE|oneMKL' -- "$dir")"
status=$?
[ "$status" -le 1 ] || { echo "could not read all of $dir" >&2; exit 2; }
if [ -n "$found" ]; then
  echo "Intel MKL found in:" >&2
  echo "$found" >&2
  exit 1
fi
echo "no Intel MKL in $dir"
