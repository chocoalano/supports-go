#!/usr/bin/env bash
# On Linux, with the helpers built into bin/native and the models in ./models:
#   1. the speech service against faster-whisper on this host,
#   2. every Go test with the native engines, the log-mel features held to this host's NumPy.
#
#   ./scripts/ci/test_linux_native.sh <opencv-prefix> <ffmpeg-prefix> <sdks> <package-dir>
#
# Python is the reference here, never part of what is shipped.
set -uo pipefail

opencv="$1" ffmpeg="$2" sdks="$3" pkg="$(cd "$4" && pwd)"
root="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$root"
work="$(mktemp -d)"
failed=0

# The versions the Python service runs.
python3 -m venv "$work/venv"
"$work/venv/bin/pip" install --quiet numpy==2.2.6 ctranslate2==4.8.2 faster-whisper==1.2.1 onnxruntime==1.29.0 \
  av==17.1.0 tokenizers==0.23.2 || exit 1
export PATH="$(cd "$ffmpeg/bin" && pwd):$PATH"

url=http://127.0.0.1:18202
env FSA_API_KEYS=ci:ci-test-key FSA_LISTEN_ADDR=127.0.0.1:18202 FSA_MODELS_DIR="$root/models" \
  FSA_STT_DEFAULT_LANGUAGE= FSA_STT_ALLOWED_LANGUAGES= "$pkg/run-local.sh" speech >"$work/speech.log" 2>&1 &
server=$!
for _ in $(seq 1 240); do
  curl -fsS "$url/api/v1/speech/ready" >/dev/null 2>&1 && break
  sleep 0.5
done
curl -fsS -o "$work/english.mp3" -H 'X-API-Key: ci-test-key' -H 'Content-Type: application/json' \
  -d '{"text":"Good morning. The meeting starts at nine.","voice":"en_female"}' "$url/api/v1/speech/synthesize" ||
  { echo "::error title=speech service::$(tail -n 5 "$work/speech.log" | tr '\n' ' ')"; failed=1; }
"$work/venv/bin/python" scripts/ci/diff_stt_linux.py "$url" ci-test-key "$root/models/stt/small" || failed=1
kill "$server" 2>/dev/null
wait "$server" 2>/dev/null

blas_dir="$(cd "$sdks/openblas" && pwd)"
blas="$(ls "$blas_dir"/libscipy_openblas64_-*.so)"
link="-DFSA_NUMPY_OPENBLAS $blas -Wl,--disable-new-dtags -Wl,-rpath,$blas_dir"
cpu="$(lscpu | sed -n 's/^Model name: *//p')"
if grep -qw avx512f /proc/cpuinfo; then
  # Both ways NumPy computes: this is the one run that can check the CPUs without AVX-512 too.
  NPY_DISABLE_CPU_FEATURES=AVX512F "$work/venv/bin/python" scripts/gen_stt_feature_golden.py "$work/golden-libm" || failed=1
  if FSA_FEATURES_GOLDEN_DIR="$work/golden-libm" FSA_FEATURES_BUILD_FLAGS="$link" \
    go test -count=1 -run TestSTTFeaturesMatchPythonBaseline ./internal/speech >"$work/libm.log" 2>&1; then
    echo "::notice title=STT features without AVX-512::identical to NumPy with AVX-512 switched off ($cpu)"
  else
    echo "::error title=STT features without AVX-512::$(grep -m6 features_parity "$work/libm.log" | cut -c1-200 | awk '{printf "%s%%0A", $0}')"
    failed=1
  fi
fi
echo "::notice title=CPU of this run::$cpu, AVX-512: $(grep -qw avx512f /proc/cpuinfo && echo yes || echo no)"

"$work/venv/bin/python" scripts/gen_stt_feature_golden.py "$work/golden" || failed=1
export FSA_FEATURES_GOLDEN_DIR="$work/golden"
export FSA_FEATURES_BUILD_FLAGS="$link -DFSA_NUMPY_SVML $(cd "$sdks/svml" && pwd)/svml_z0_log10_s_la.s -Wl,-z,noexecstack"
export FSA_STT_HELPER_E2E="$root/bin/native/fsa-stt-helper"
export FSA_STT_MODEL_E2E="$root/models/stt/small"
export FSA_STT_VAD_MODEL_E2E="$root/models/stt/small/silero_vad_v6.onnx"
export FSA_STT_AUDIO_E2E="$work/english.mp3"
export FSA_TTS_OFFLINE_HELPER_E2E="$root/bin/native/fsa-tts-helper"
export FSA_TTS_OFFLINE_MODEL_DIR_E2E="$root/models/tts"

# shellcheck disable=SC1091
. scripts/ci/opencv_env.sh "$opencv"
go vet -tags "$FSA_GO_TAGS" ./... || failed=1
go test -tags "$FSA_GO_TAGS" -count=1 -json ./... >"$work/tests.json" || failed=1

python3 -I - "$work/tests.json" <<'PY' || failed=1
import collections, json, sys

output, results, broken = collections.defaultdict(list), {}, []
for line in open(sys.argv[1], encoding="utf-8", errors="replace"):
    try:
        event = json.loads(line)
    except ValueError:
        broken.append(line.rstrip())  # build errors are not JSON
        continue
    key = (event.get("Package", event.get("ImportPath", "?")).split("supports-go/")[-1], event.get("Test"))
    if event["Action"] in ("output", "build-output"):
        output[key].append(event.get("Output", "").rstrip())
    elif event["Action"] in ("pass", "fail", "skip", "build-fail"):
        results[key] = event["Action"]

tests = {k: v for k, v in results.items() if k[1]}
count = collections.Counter(tests.values())
skipped = sorted({k[1].split("/")[0] for k, v in tests.items() if v == "skip"})


def escape(lines):
    return "%0A".join(line.replace("%", "%25") for line in lines)


print(f"::notice title=Linux native tests::{count['pass']} passed, {count['fail']} failed, {count['skip']} skipped."
      f" Skipped: {', '.join(skipped)}")
report = broken[:15]
for key, result in results.items():
    if result in ("fail", "build-fail") and (key[1] or not any(k[0] == key[0] and k[1] for k, v in tests.items() if v == "fail")):
        report.append(f"== {result} {key[0]} {key[1] or ''}")
        report += [line[:300] for line in output[key] if not line.startswith("===")][:14]
if report:
    print("\n".join(report))
    print(f"::error title=Linux native tests::{escape(report[:150])}")
PY
exit "$failed"
