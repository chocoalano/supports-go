"""Differential oracle for internal/face/scoring.go: runs the Python baseline's own functions on
seeded inputs and writes the answers. Run from the repo root:

    FSA_RUNTIME_ROLE=face ../supports/.venv/bin/python -I scripts/gen_scoring_cases.py ../supports
"""
import json, random, sys

sys.path.insert(0, sys.argv[1])
import numpy as np  # noqa: E402
from app.core.config import Settings  # noqa: E402
from app.core.errors import AppError  # noqa: E402
from app.services.verification import VerificationService  # noqa: E402
from app.schemas.verification import Decision  # noqa: E402

rng = random.Random(20261206)
cases = []
for i in range(400):
    over = {}
    if rng.random() < .5: over["match_threshold"] = round(rng.uniform(0.2, 0.6), 3)
    if rng.random() < .5: over["min_match_ratio"] = round(rng.uniform(0.2, 0.95), 2)
    over["inconclusive_band"] = rng.choice([0.0, 0.02, 0.03, 0.1])
    over["top_k_ratio"] = rng.choice([0.1, 0.3, 0.5, 1.0])
    over["top_k_min_frames"] = rng.choice([1, 3, 5])
    over["min_frames_with_face"] = rng.choice([1, 3, 8])
    over["image_top_k_references"] = rng.choice([1, 3, 5])
    over["min_reference_matches"] = rng.choice([1, 3, 5])
    s = Settings(**over)
    if "match_threshold" in over:  # as ThresholdOverrides.as_update does
        s = s.model_copy(update={"frame_match_threshold": s.match_threshold})
    svc = VerificationService(engine=None, sampler=None, settings=s)
    n = rng.randint(0, 40)
    sims = [round(rng.uniform(-0.2, 0.9), 4) for _ in range(n)]
    nref = rng.randint(1, 6)
    refs = [round(rng.uniform(-0.2, 0.9), 4) for _ in range(nref)]
    with_face = n
    matched = sum(1 for x in sims if x >= s.frame_match_threshold)
    score = svc._aggregate(sims)
    # clip decision via the real method on synthetic frame reports
    from app.schemas.verification import FrameReport
    frames = [FrameReport(frame_index=j, timestamp_seconds=j / 10, face_detected=True, similarity=x,
                          matched=x >= s.frame_match_threshold) for j, x in enumerate(sims)]
    class Sampled: duration_seconds = 1.0; fps = 10.0; total_frames = n
    warnings = []
    _, _, decision, conf = svc._decide(Sampled, frames, warnings)
    iscore = svc._aggregate_references(np.array(refs))
    imatched = int(np.count_nonzero(np.array(refs) >= s.frame_match_threshold))
    iwarn = []
    idecision = svc._decide_image(iscore, imatched, iwarn)
    cases.append({
        "settings": {"match_threshold": s.match_threshold, "frame_match_threshold": s.frame_match_threshold,
                     "min_match_ratio": s.min_match_ratio, "inconclusive_band": s.inconclusive_band,
                     "top_k_ratio": s.top_k_ratio, "top_k_min_frames": s.top_k_min_frames,
                     "min_frames_with_face": s.min_frames_with_face,
                     "image_top_k_references": s.image_top_k_references,
                     "min_reference_matches": s.min_reference_matches},
        "sims": sims, "refs": refs,
        "clip": {"score": score, "decision": decision.value, "confidence": conf, "warnings": warnings},
        "image": {"score": iscore, "matched": imatched, "decision": idecision.value,
                  "confidence": svc._confidence(iscore, idecision), "warnings": iwarn},
    })
json.dump(cases, open("fixtures/face/scoring_cases.json", "w"))
print(len(cases), "cases;", {d: sum(c["clip"]["decision"] == d for c in cases) for d in ("match", "no_match", "inconclusive")})
