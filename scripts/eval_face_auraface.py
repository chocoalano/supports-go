#!/usr/bin/env python3
"""AuraFace-v1 against SFace on LFW, with the baseline's frozen protocol.

    eval_face_auraface.py embed    --lfw DIR --aura FILE --out DIR
    eval_face_auraface.py evaluate --pairs FILE --out DIR
    eval_face_auraface.py bench    --model sface|auraface --aura FILE --lfw DIR

Detection (YuNet) and alignment are the service's own, and both recognisers are given the very same
aligned crop. The pair protocol, the trials with five references, the decision rule and the way
thresholds are chosen all come from ../supports/scripts/evaluate_face_lfw.py, unchanged.

Needs the baseline's virtual environment. Nothing of this is shipped.
"""
from __future__ import annotations

import argparse
import importlib.util
import json
import platform
import resource
import sys
import time
from pathlib import Path

import cv2
import numpy as np

REPO = Path(__file__).resolve().parent.parent
BASELINE = REPO.parent / "supports"
spec = importlib.util.spec_from_file_location("lfw", BASELINE / "scripts" / "evaluate_face_lfw.py")
lfw = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lfw)  # also puts the baseline's own packages on sys.path

PROVIDERS = ("opencv_sface", "auraface")
SEED = 20261120  # the baseline's


def aura_blob(aligned: np.ndarray) -> np.ndarray:
    """ArcFace-family preprocessing: RGB, (pixel - 127.5) / 127.5, 112x112."""
    return cv2.dnn.blobFromImage(aligned, 1 / 127.5, (112, 112), (127.5, 127.5, 127.5), swapRB=True)


def unit(vector: np.ndarray) -> np.ndarray:
    vector = np.asarray(vector, dtype=np.float32).reshape(-1)
    return vector / np.linalg.norm(vector)


def engine_for(threads: int):
    return lfw.build_engine(argparse.Namespace(
        provider="opencv_sface", accept_license_risk=True, model_dir=str(REPO / "models" / "face"), threads=threads))


class Tap:
    """The SFace recogniser, keeping each aligned crop it is given."""

    def __init__(self, real):
        self.real, self.seen = real, []

    def alignCrop(self, *args):
        return self.real.alignCrop(*args)

    def feature(self, aligned):
        out = self.real.feature(aligned)
        self.seen.append((aligned.copy(), unit(out)))
        return out


def cmd_embed(args) -> None:
    import onnxruntime

    root, out = Path(args.lfw), Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    names = sorted(f"{d.name}/{f.stem}" for d in (root / "lfw").iterdir() if d.is_dir() for f in d.glob("*.jpg"))
    engine = engine_for(0)
    tap = Tap(engine._recognizer)
    engine._recognizer = tap
    session = onnxruntime.InferenceSession(args.aura, providers=["CPUExecutionProvider"])
    input_name = session.get_inputs()[0].name

    matrices = {"opencv_sface": np.zeros((len(names), 128), np.float32), "auraface": np.zeros((len(names), 512), np.float32)}
    ok = np.zeros(len(names), dtype=bool)
    started = time.perf_counter()
    for index, name in enumerate(names):
        image = cv2.imread(str(root / "lfw" / f"{name}.jpg"))
        tap.seen.clear()
        face = lfw.embed_one(engine, image)[0]
        if face is not None:
            wanted = unit(face.embedding)
            crop, sface = max(tap.seen, key=lambda item: float(item[1] @ wanted))
            matrices["opencv_sface"][index] = sface
            matrices["auraface"][index] = unit(session.run(None, {input_name: aura_blob(crop)})[0])
            ok[index] = True
        if (index + 1) % 1000 == 0 or index + 1 == len(names):
            print(f"{index + 1}/{len(names)} found {int(ok.sum())} {time.perf_counter() - started:.0f}s", flush=True)
    for provider in PROVIDERS:
        np.savez_compressed(out / f"emb_{provider}.npz", names=np.array(names), emb=matrices[provider], ok=ok,
                            ms=np.zeros(len(names), np.float32))


def frr_at_far(cache, targets=(1e-3, 1e-4, 1e-5)) -> dict:
    """Over every cross-identity pair of pictures: how many genuine pairs are lost at each false-accept rate."""
    matrix = cache["emb"][cache["ok"]]
    ids = np.unique([lfw.identity_of(n) for n in cache["names"][cache["ok"]]], return_inverse=True)[1]
    count = len(ids)
    edges = np.linspace(-1.0, 1.0, lfw.HIST_BINS + 1)
    imp = np.zeros(lfw.HIST_BINS, np.int64)
    gen = np.zeros(lfw.HIST_BINS, np.int64)
    for start in range(0, count, 1500):
        scores = np.clip(matrix[start:start + 1500] @ matrix.T, -1, 1)
        upper = np.arange(count)[None, :] > np.arange(start, min(start + 1500, count))[:, None]
        same = ids[start:start + 1500][:, None] == ids[None, :]
        imp += np.histogram(scores[upper & ~same], bins=edges)[0]
        gen += np.histogram(scores[upper & same], bins=edges)[0]
    above = np.cumsum(imp[::-1])[::-1] / imp.sum()
    result = {"impostor_pairs": int(imp.sum()), "genuine_pairs": int(gen.sum())}
    for target in targets:
        cut = int(np.flatnonzero(above <= target)[0])
        result[f"far_{target:g}"] = {"threshold": round(float(edges[cut]), 3), "frr": float(gen[:cut].sum() / gen.sum())}
    return result


def cmd_evaluate(args) -> None:
    from app.core.config import Settings

    out = Path(args.out)
    folds = lfw.read_pairs(Path(args.pairs))
    defaults = Settings(_env_file=None)
    top_k, min_matches = defaults.image_top_k_references, defaults.min_reference_matches
    result = {"top_k_references": top_k, "min_reference_matches": min_matches, "seed": SEED}
    for provider in PROVIDERS:
        cache = lfw.load_cache(out, provider)
        trials = lfw.build_trials(cache, SEED)
        scores = lfw.scores_of(trials["rows"], top_k)
        levels = lfw.select_levels(trials, scores, top_k)
        threshold, band = levels["match_threshold"], levels["band"]
        pairs = lfw.pair_protocol(cache, folds)
        result[provider] = {
            "pictures": int(cache["ok"].size),
            "no_face": int((~cache["ok"]).sum()),
            "pairs": {k: pairs[k] for k in ("pairs", "fta_pairs", "accuracy_mean", "accuracy_sem", "eer",
                                            "genuine_mean", "impostor_mean")},
            "all_photo_pairs": frr_at_far(cache),
            "levels": levels,
            "rule_check_disagreements": lfw.check_against_service(trials, top_k, threshold, threshold, band, min_matches),
            "five_references": {g: lfw.report_at(trials, scores, g, threshold, threshold, band, min_matches)
                                for g in ("dev", "test")},
        }
        if provider == "auraface":
            # What the service would do if the model were swapped and the numbers left as they are.
            result[provider]["with_sface_thresholds"] = lfw.report_at(trials, scores, "test", 0.35, 0.35, 0.02, min_matches)
    (out / "auraface_vs_sface.json").write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps(result, indent=2))


def cmd_bench(args) -> None:
    """Time and peak memory of one recogniser in this process, as OpenCV runs it for the service."""
    cv2.setNumThreads(1)
    sample = sorted((Path(args.lfw) / "lfw").rglob("*.jpg"))[0]
    crop = cv2.resize(cv2.imread(str(sample)), (112, 112))
    before = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
    if args.model == "sface":
        recognizer = cv2.FaceRecognizerSF.create(str(REPO / "models" / "face" / "face_recognition_sface_2021dec.onnx"), "")
        run = lambda: recognizer.feature(crop)
    else:
        net = cv2.dnn.readNetFromONNX(args.aura)

        def run():
            net.setInput(aura_blob(crop))
            return net.forward()

    first = unit(run())
    times = []
    for _ in range(args.rounds):
        start = time.perf_counter()
        run()
        times.append((time.perf_counter() - start) * 1000)
    peak = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss
    unit_bytes = 1 if platform.system() == "Darwin" else 1024
    result = {"model": args.model, "dims": int(first.size), "ms_p50": round(float(np.median(times)), 1),
              "model_rss_mib": round((peak - before) * unit_bytes / 2**20)}
    if args.model == "auraface":
        import onnxruntime

        session = onnxruntime.InferenceSession(args.aura, providers=["CPUExecutionProvider"])
        other = unit(session.run(None, {session.get_inputs()[0].name: aura_blob(crop)})[0])
        result["opencv_vs_onnxruntime_cosine"] = round(float(first @ other), 6)
    print(json.dumps(result))


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    sub = parser.add_subparsers(dest="command", required=True)
    for name, func, options in (
        ("embed", cmd_embed, ("lfw", "aura", "out")),
        ("evaluate", cmd_evaluate, ("pairs", "out")),
        ("bench", cmd_bench, ("model", "aura", "lfw")),
    ):
        command = sub.add_parser(name)
        for option in options:
            command.add_argument(f"--{option}", required=True)
        if name == "bench":
            command.add_argument("--rounds", type=int, default=30)
        command.set_defaults(func=func)
    args = parser.parse_args()
    args.func(args)


if __name__ == "__main__":
    main()
