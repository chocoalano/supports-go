#!/usr/bin/env python3
"""Black-box differential test: POST the same /face/verify-image request to the Python baseline and
the Go service and compare the responses. Float fields compare within --tol; everything else exact.
Usage: diff_face_image.py LFW_DIR PY_URL GO_URL KEY [--trials N] [--tol 1e-4] [--out report.json]"""
import argparse, json, os, random, subprocess, sys

def call(url, key, refs, cap):
    cmd = ["curl", "-s", "-m", "120", "-w", "\n%{http_code}", "-H", f"X-API-Key: {key}", url + "/api/v1/face/verify-image"]
    for r in refs: cmd += ["-F", f"images=@{r}"]
    cmd += ["-F", f"image=@{cap}", "-F", "include_capture=false"]
    out = subprocess.run(cmd, capture_output=True, text=True).stdout
    body, code = out.rsplit("\n", 1)
    return int(code), json.loads(body)

def diff(a, b, tol, path=""):
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b)):
            if k == "processing_ms": continue  # wall-clock timing, never equal
            if k not in a or k not in b: yield f"{path}/{k}: key only in {'go' if k in b else 'py'}"
            else: yield from diff(a[k], b[k], tol, f"{path}/{k}")
    elif isinstance(a, list) and isinstance(b, list):
        if len(a) != len(b): yield f"{path}: len {len(a)} != {len(b)}"
        else:
            for i, (x, y) in enumerate(zip(a, b)): yield from diff(x, y, tol, f"{path}[{i}]")
    elif {type(a), type(b)} == {int, float}: yield f"{path}: py {a!r} != go {b!r} (number type)"
    elif isinstance(a, float) or isinstance(b, float):
        t = max(tol, 0.0101) if path.endswith("_percent") else tol  # a percent is a score rounded at 2dp
        if not (isinstance(a, (int, float)) and isinstance(b, (int, float))) or abs(a - b) > t: yield f"{path}: {a} != {b}"
    elif a != b: yield f"{path}: {a!r} != {b!r}"

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("lfw"); ap.add_argument("py"); ap.add_argument("go"); ap.add_argument("key")
    ap.add_argument("--trials", type=int, default=40); ap.add_argument("--tol", type=float, default=1e-4)
    ap.add_argument("--seed", type=int, default=7); ap.add_argument("--out")
    a = ap.parse_args()
    rnd = random.Random(a.seed)
    people = {p: sorted(os.listdir(os.path.join(a.lfw, p))) for p in sorted(os.listdir(a.lfw))}
    rich = [p for p, f in people.items() if len(f) >= 7]
    results, bad = [], 0
    for t in range(a.trials):
        p = rnd.choice(rich); files = rnd.sample(people[p], 6)
        genuine = t % 2 == 0
        cap_p = p if genuine else rnd.choice([q for q in people if q != p])
        cap = os.path.join(a.lfw, cap_p, files[5] if genuine else rnd.choice(people[cap_p]))
        refs = [os.path.join(a.lfw, p, f) for f in files[:5]]
        (pc, pb), (gc, gb) = call(a.py, a.key, refs, cap), call(a.go, a.key, refs, cap)
        d = ([] if pc == gc else [f"status {pc} != {gc}"]) + list(diff(pb, gb, a.tol))
        bad += bool(d)
        results.append({"trial": t, "person": p, "genuine": genuine, "py_status": pc, "go_status": gc,
                        "decision": pb.get("decision"), "score_py": pb.get("score"), "score_go": gb.get("score"), "diffs": d})
        print(f"[{t:03d}] {'GEN' if genuine else 'IMP'} {p:28s} py={pb.get('decision')}/{pb.get('score')} go={gb.get('decision')}/{gb.get('score')} {'OK' if not d else 'DIFF ' + '; '.join(d[:3])}")
    print(f"\n{a.trials - bad}/{a.trials} identical within tol={a.tol}")
    if a.out: json.dump({"tol": a.tol, "trials": results, "mismatches": bad}, open(a.out, "w"), indent=1)
    sys.exit(1 if bad else 0)
main()
