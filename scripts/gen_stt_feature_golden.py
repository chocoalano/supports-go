#!/usr/bin/env python3
"""Golden log-mel features from the Python baseline, for internal/speech/features_parity_test.go.

Run with the baseline's interpreter: ../supports/.venv/bin/python scripts/gen_stt_feature_golden.py
An output folder may be named, to make another platform's goldens without replacing the stored ones.
The audio is synthetic (tones + seeded noise), so nothing here is a recording of anybody.
"""
import sys
from pathlib import Path

import numpy as np
from faster_whisper.feature_extractor import FeatureExtractor

out = Path(__file__).resolve().parent.parent / "internal" / "speech" / "testdata" / "features"
if len(sys.argv) > 1:
    out = Path(sys.argv[1])
out.mkdir(parents=True, exist_ok=True)
rng = np.random.RandomState(20261207)
t = np.arange(int(16000 * 1.3) + 37) / 16000.0
speechlike = 0.3 * np.sin(2 * np.pi * (220 + 400 * t) * t) + 0.1 * np.sin(2 * np.pi * 1730 * t)
speechlike += 0.02 * rng.standard_normal(t.size)
cases = {
    # name -> samples. "short" is under the reflect padding (L = N + 160 <= 200).
    "speechlike": speechlike,
    "short": speechlike[:23],
}
for name, samples in cases.items():
    audio = (np.round(np.clip(samples, -1, 1) * 32767).astype(np.int16).astype(np.float32)) / 32768.0
    audio.tofile(out / f"{name}.audio.f32")
    features = FeatureExtractor()(audio)
    features.astype(np.float32).tofile(out / f"{name}.mel.f32")
    print(name, audio.size, "samples ->", features.shape, "numpy", np.__version__)


def lcg_audio(n: int) -> np.ndarray:
    """Integer-only signal, so the Go test regenerates it exactly instead of storing megabytes."""
    x, out = 20261207, np.empty(n, dtype=np.float32)
    for i in range(n):
        x = (x * 1103515245 + 12345) % (1 << 31)
        loud = 1 if (i // 8000) % 3 else 4  # a level change every half second
        tri = abs((i % 160) - 80) * 120 - 4800
        out[i] = (((x >> 16) - 16384) // (loud * 2) + tri) / 32768.0
    return out


import hashlib

digests = []
for seconds in (3, 31, 95):  # under, over and well over one 30 s window
    features = FeatureExtractor()(lcg_audio(16000 * seconds + 7)).astype(np.float32)
    digests.append(f"{seconds} {hashlib.sha256(features.tobytes()).hexdigest()}")
    print("lcg", seconds, "s ->", features.shape)
(out / "lcg.sha256").write_text("\n".join(digests) + "\n")
