"""Writes <name>.f32 next to each fixture: what the Python baseline's decoder (PyAV, resampled to
mono s16 16 kHz, then float32) produced. Run with the baseline's venv from the repo root:

    ../supports/.venv/bin/python -I fixtures/audio/generate_reference.py ../supports

The Go side must decode the same file to the same samples (internal/speech/decode_test.go)."""
import pathlib, sys

sys.path.insert(0, sys.argv[1])
from app.services.speech.audio import decode_audio  # noqa: E402

for f in sorted(pathlib.Path(__file__).parent.glob("tone*")):
    if f.suffix in {".wav", ".mp3", ".webm"}:
        samples = decode_audio(f, max_seconds=60).audio.samples
        f.with_suffix(f.suffix + ".f32").write_bytes(samples.astype("<f4").tobytes())
        print(f.name, len(samples))
