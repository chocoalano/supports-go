"""Differential oracle for internal/liveness/analyzer.go: the baseline's metrics_from_face and
LivenessAnalyzer on seeded five-keypoint sequences (what the OpenCV provider produces).

    FSA_RUNTIME_ROLE=face ../supports/.venv/bin/python -I scripts/gen_liveness_cases.py ../supports
"""
import json, random, sys
sys.path.insert(0, sys.argv[1])
import numpy as np  # noqa: E402
from app.core.config import Settings  # noqa: E402
from app.services.face_engine import DetectedFace  # noqa: E402
from app.services.liveness import LivenessAnalyzer, metrics_from_face  # noqa: E402
from app.services.video import SampledFrame  # noqa: E402
import dataclasses  # noqa: E402

rng = random.Random(7)
fields = [f.name for f in dataclasses.fields(SampledFrame)]
cases = []
for _ in range(300):
    n = rng.choice([3, 8, 12, 24, 40])
    mode = rng.choice(["still", "turn", "nod", "mixed", "degenerate"])
    pts, metrics = [], []
    amp = rng.choice([1.0, 1.6, 2.4])
    for i in range(n):
        t = i / max(1, n - 1)
        yaw = amp * {"still": 0, "turn": 12 * np.sin(t * 6.28), "nod": 0, "mixed": 9 * np.sin(t * 6.28), "degenerate": 0}[mode]
        pit = amp * {"still": 0, "turn": 0, "nod": 10 * np.sin(t * 6.28), "mixed": 6 * np.cos(t * 6.28), "degenerate": 0}[mode]
        jitter = lambda: rng.uniform(-0.4, 0.4)  # noqa: E731
        le = (40 + jitter(), 50 + jitter()); re = (80 + jitter(), 50 + jitter())
        if mode == "degenerate" and rng.random() < .5:
            re = (40.0001, 50.0)  # collapsed eye line
        nose = (60 + yaw + jitter(), 70 + pit + jitter())
        mouth_l, mouth_r = (48 + jitter(), 92 + jitter()), (72 + jitter(), 92 + jitter())
        kp = np.array([le, re, nose, mouth_l, mouth_r], dtype=np.float32)
        pts.append(kp.tolist())
        face = DetectedFace(embedding=np.zeros(128, np.float32), bbox=(0, 0, 100, 100), det_score=.9, keypoints=kp)
        kwargs = {"index": i, "timestamp_seconds": round(i / 10, 3)}
        frame = SampledFrame(**{**{f: None for f in fields}, **{k: v for k, v in kwargs.items() if k in fields}})
        m = metrics_from_face(face, frame)
        metrics.append(m)
    kept = [m for m in metrics if m is not None]
    settings = Settings(liveness_min_frames_with_face=rng.choice([3, 8]))
    actions = rng.sample(["turn_left", "turn_right", "look_up", "look_down", "open_mouth", "blink"], rng.choice([1, 2, 3]))
    out = LivenessAnalyzer(settings).analyze(kept, actions, frames_sampled=n, challenge_id="cid")
    cases.append({
        "keypoints": pts, "actions": actions, "min_frames": settings.liveness_min_frames_with_face,
        "yaw_delta": settings.liveness_yaw_delta, "pitch_delta": settings.liveness_pitch_delta,
        "metrics_present": [m is not None for m in metrics],
        "expected": dataclasses.asdict(out),
    })
json.dump(cases, open("fixtures/face/liveness_cases.json", "w"))
print(len(cases), "cases; live:", sum(c["expected"]["live"] for c in cases))
