#!/usr/bin/env bash
# Why does the speech-to-text helper of a Windows package not start? Run in MSYS2 after a failed
# smoke test: the helper's own exit status with only Windows on PATH (a missing DLL shows), then
# its backtrace under gdb. What it finds is left as annotations on the run.
#
#   ./scripts/ci/diagnose_stt_windows.sh <package-dir>
set -u

package="$(cd "$1" && pwd)"
say() { # <title> <file>
  printf '::notice title=%s::%s\n' "$1" "$(tail -n 45 "$2" | tr -d '\r' | sed 's/%/%25/g' | awk '{printf "%s%%0A", $0}')"
}
work="$(mktemp -d)"
pacman -S --noconfirm --needed mingw-w64-ucrt-x86_64-gdb >/dev/null 2>&1
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "$(cygpath -w "$package/get-models.ps1")" speech >/dev/null
model="$(cygpath -m "$package/models/stt/small")"
args=(--model-dir "$model" --vad-model "$model/silero_vad_v6.onnx" --compute-type int8)
helper="$package/native/stt/fsa-stt-helper.exe"

env -i SYSTEMROOT="$(cygpath -w /c/Windows)" PATH=/c/Windows/System32 "$helper" "${args[@]}" </dev/null >"$work/run.txt" 2>&1
echo "exit status $?" >>"$work/run.txt"
{ ls "$package/native/stt"; ldd "$helper" | grep -viE '/c/windows/'; } >>"$work/run.txt"
say "stt helper run" "$work/run.txt"

gdb -batch -ex run -ex bt -ex 'info sharedlibrary' --args "$helper" "${args[@]}" </dev/null >"$work/gdb.txt" 2>&1
grep -vE '^\[(New|Thread)|^ *0x[0-9a-f]+ +0x[0-9a-f]+ +Yes.*[Ww][Ii][Nn][Dd][Oo][Ww][Ss]' "$work/gdb.txt" >"$work/gdb.short"
say "stt helper under gdb" "$work/gdb.short"
