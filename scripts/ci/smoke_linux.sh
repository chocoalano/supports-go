#!/usr/bin/env bash
# Install the package on a bare Ubuntu 24.04 the way its notes say, start the three roles as an
# unprivileged user, and use each for real: a spoken sentence is transcribed back, a document is
# read, a picture without a face is refused. Run as root inside a clean container:
#
#   smoke_linux.sh <fsa-linux-x64.tar.gz> [folder of already downloaded models]
set -euo pipefail

archive="$1" cache="${2:-}"
key=ci-smoke-key

mkdir -p /opt/fsa
tar -xzf "$archive" -C /opt/fsa --strip-components=1
cd /opt/fsa
sha256sum -c SHA256SUMS --quiet
./install-deps.sh >/tmp/apt.log 2>&1 || { tail -n 20 /tmp/apt.log; exit 1; }
if command -v python3 >/dev/null; then echo "note: this image already has python3"; fi

# Every program, with all it pulls in. (A library asked about alone is not told where to look.)
for program in bin/fsa bin/ffmpeg bin/ffprobe native/fsa-*; do
  if ldd "$program" | grep 'not found'; then echo "missing library for $program" >&2; exit 1; fi
done

[ -z "$cache" ] || cp -R "$cache/." models/
./get-models.sh
chmod -R a+rX /opt/fsa

fail() {
  echo "FAIL: $*" >&2
  for log in /tmp/face.log /tmp/speech.log /tmp/ocr.log; do
    [ -f "$log" ] && { echo "--- $log"; tail -n 8 "$log"; }
  done >&2
  exit 1
}

start() { # <role> [flags]
  env FSA_API_KEYS="ci:$key" setpriv --reuid=nobody --regid=nogroup --clear-groups \
    ./run-local.sh "$@" >"/tmp/$1.log" 2>&1 &
}

wait_ok() { # <url>
  for _ in $(seq 1 240); do
    curl -fsS -o /tmp/ready.json "$1" 2>/dev/null && return 0
    sleep 0.5
  done
  fail "not ready: $1 $(curl -s "$1")"
}

call() { # <expected status> <output file> <curl arguments...>
  local want="$1" file="$2" got
  shift 2
  got="$(curl -s -m 300 -o "$file" -w '%{http_code}' -H "X-API-Key: $key" "$@")" || fail "no answer: $*"
  [ "$got" = "$want" ] || fail "status $got, expected $want: $* -> $(head -c 600 "$file")"
}

start face --accept-model-license-risk
start speech
start ocr
wait_ok http://127.0.0.1:8001/api/v1/health
wait_ok http://127.0.0.1:8002/api/v1/speech/ready
wait_ok http://127.0.0.1:8003/api/v1/ocr/ready

# Face: a plain grey picture. The models must load, look, and find nobody.
bin/ffmpeg -loglevel error -f lavfi -i color=gray:s=640x480 -frames:v 1 /tmp/blank.jpg
form=(-F 'image=@/tmp/blank.jpg;type=image/jpeg')
for _ in 1 2 3 4 5; do form+=(-F 'images=@/tmp/blank.jpg;type=image/jpeg'); done
call 422 /tmp/face.json "${form[@]}" http://127.0.0.1:8001/api/v1/face/verify-image
grep -q no_face_detected /tmp/face.json || fail "face: $(cat /tmp/face.json)"

# Speech: say a sentence, then transcribe what was said.
start_s=$SECONDS
call 200 /tmp/hello.mp3 -H 'Content-Type: application/json' \
  -d '{"text":"Selamat pagi. Hari ini kita mulai rapat pukul sembilan.","voice":"id_female"}' \
  http://127.0.0.1:8002/api/v1/speech/synthesize
tts_s=$((SECONDS - start_s))
[ "$(stat -c %s /tmp/hello.mp3)" -gt 10000 ] || fail "synthesis is only $(stat -c %s /tmp/hello.mp3) bytes"
start_s=$SECONDS
call 200 /tmp/stt.json -F 'audio=@/tmp/hello.mp3;type=audio/mpeg' -F language=id \
  http://127.0.0.1:8002/api/v1/speech/transcribe
stt_s=$((SECONDS - start_s))
grep -qi 'selamat pagi' /tmp/stt.json || fail "transcript: $(cat /tmp/stt.json)"
grep -qi 'rapat' /tmp/stt.json || fail "transcript: $(cat /tmp/stt.json)"

# OCR: one page with text, taken from the PDF itself and then read from its picture.
pdf=/tmp/invoice.pdf
content='BT /F1 36 Tf 40 120 Td (INVOICE 48213) Tj 0 -60 Td (TOTAL 975000) Tj ET'
objects=('<< /Type /Catalog /Pages 2 0 R >>' '<< /Type /Pages /Kids [3 0 R] /Count 1 >>'
  '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 400 200] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>'
  "<< /Length ${#content} >>
stream
$content
endstream"
  '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>')
printf '%%PDF-1.7\n' >"$pdf"
offsets=()
for i in "${!objects[@]}"; do
  offsets+=("$(stat -c %s "$pdf")")
  printf '%d 0 obj\n%s\nendobj\n' $((i + 1)) "${objects[$i]}" >>"$pdf"
done
xref="$(stat -c %s "$pdf")"
printf 'xref\n0 6\n0000000000 65535 f \n' >>"$pdf"
for offset in "${offsets[@]}"; do printf '%010d 00000 n \n' "$offset" >>"$pdf"; done
printf 'trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%s\n%%%%EOF\n' "$xref" >>"$pdf"
for mode in native ocr; do
  call 200 "/tmp/ocr-$mode.json" -F "file=@$pdf;type=application/pdf" -F "mode=$mode" -F languages=eng \
    http://127.0.0.1:8003/api/v1/ocr/extract
  grep -q 'INVOICE 48213' "/tmp/ocr-$mode.json" || fail "ocr $mode: $(head -c 600 "/tmp/ocr-$mode.json")"
  grep -q '975000' "/tmp/ocr-$mode.json" || fail "ocr $mode: $(head -c 600 "/tmp/ocr-$mode.json")"
done

# The most memory each long-running program of the package has held, for sizing the server.
memory=""
for status in /proc/[0-9]*/status; do
  pid="${status%/status}"
  name="$(tr '\0' ' ' <"$pid/cmdline" 2>/dev/null | grep -oE '^/opt/fsa/[^ ]+( --role [a-z]+)?' || true)"
  [ -n "$name" ] || continue
  peak="$(awk '/VmHWM/ {printf "%d", $2/1024}' "$status" 2>/dev/null || true)"
  memory="$memory ${name#/opt/fsa/}=${peak}MB;"
done
echo "::notice title=Linux package smoke::passed on a bare ubuntu:24.04 (synthesis ${tts_s}s, transcription ${stt_s}s). Peak memory:$memory"
