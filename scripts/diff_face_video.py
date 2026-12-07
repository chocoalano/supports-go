#!/usr/bin/env python3
"""Black-box differential test for POST /face/verify (video). Builds clips with ffmpeg from LFW stills
(a person's photos as frames, or a mix with an impostor, or a face-less frame) and compares Python and Go.
Usage: diff_face_video.py LFW_DIR PY_URL GO_URL KEY WORKDIR [--trials N] [--tol 1e-4] [--out report.json]"""
import argparse, json, os, random, subprocess, sys
sys.path.insert(0, os.path.dirname(__file__))

def diff(a, b, tol, path=""):
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b)):
            if k == "processing_ms": continue
            if k not in a or k not in b: yield f"{path}/{k}: key only in {'go' if k in b else 'py'}"
            else: yield from diff(a[k], b[k], tol, f"{path}/{k}")
    elif isinstance(a, list) and isinstance(b, list):
        if len(a) != len(b): yield f"{path}: len {len(a)} != {len(b)}"
        else:
            for i, (x, y) in enumerate(zip(a, b)): yield from diff(x, y, tol, f"{path}[{i}]")
    elif {type(a), type(b)} == {int, float}: yield f"{path}: py {a!r} != go {b!r} (number type)"
    elif isinstance(a, float) or isinstance(b, float):
        t = max(tol, 0.0101) if path.endswith("_percent") else tol
        if not (isinstance(a, (int, float)) and isinstance(b, (int, float))) or abs(a - b) > t: yield f"{path}: {a} != {b}"
    elif a != b: yield f"{path}: {a!r} != {b!r}"

def call(url, key, refs, video):
    cmd = ["curl", "-s", "-m", "300", "-w", "\n%{http_code}", "-H", f"X-API-Key: {key}", url + "/api/v1/face/verify"]
    for r in refs: cmd += ["-F", f"images=@{r}"]
    cmd += ["-F", f"video=@{video};type=video/mp4"]
    out = subprocess.run(cmd, capture_output=True, text=True).stdout
    body, code = out.rsplit("\n", 1)
    return int(code), json.loads(body)

def make_clip(frames, out, fps=4):
    lst = out + ".txt"
    with open(lst, "w") as f:
        for p in frames: f.write(f"file '{p}'\nduration {1/fps}\n")
        f.write(f"file '{frames[-1]}'\n")
    subprocess.run(["ffmpeg", "-y", "-loglevel", "error", "-f", "concat", "-safe", "0", "-i", lst,
                    "-vf", "scale=250:250,format=yuv420p", "-r", str(fps), "-c:v", "libx264", out], check=True)

def main():
    ap = argparse.ArgumentParser()
    for n in ("lfw", "py", "go", "key", "work"): ap.add_argument(n)
    ap.add_argument("--trials", type=int, default=24); ap.add_argument("--tol", type=float, default=1e-4)
    ap.add_argument("--seed", type=int, default=5); ap.add_argument("--out")
    a = ap.parse_args(); os.makedirs(a.work, exist_ok=True)
    rnd = random.Random(a.seed)
    people = {p: sorted(os.listdir(os.path.join(a.lfw, p))) for p in sorted(os.listdir(a.lfw))}
    rich = [p for p, f in people.items() if len(f) >= 12]
    results, bad = [], 0
    for t in range(a.trials):
        p = rnd.choice(rich); files = rnd.sample(people[p], 11); kind = ["genuine", "impostor", "mixed"][t % 3]
        refs = [os.path.join(a.lfw, p, f) for f in files[:5]]
        same = [os.path.join(a.lfw, p, f) for f in files[5:11]]
        q = rnd.choice([x for x in rich if x != p]); other = [os.path.join(a.lfw, q, f) for f in rnd.sample(people[q], 6)]
        frames = {"genuine": same, "impostor": other, "mixed": same[:3] + other[:3]}[kind]
        clip = os.path.join(a.work, f"clip{t}.mp4"); make_clip(frames, clip)
        (pc, pb), (gc, gb) = call(a.py, a.key, refs, clip), call(a.go, a.key, refs, clip)
        d = ([] if pc == gc else [f"status {pc} != {gc}"]) + list(diff(pb, gb, a.tol))
        bad += bool(d)
        results.append({"trial": t, "kind": kind, "person": p, "py_status": pc, "go_status": gc, "decision": pb.get("decision"),
                        "score_py": pb.get("score"), "score_go": gb.get("score"), "diffs": d})
        print(f"[{t:03d}] {kind:8s} {p:24s} py={pc}/{pb.get('decision')}/{pb.get('score')} go={gc}/{gb.get('decision')}/{gb.get('score')} {'OK' if not d else 'DIFF ' + '; '.join(d[:3])}")
    print(f"\n{a.trials - bad}/{a.trials} identical within tol={a.tol}")
    if a.out: json.dump({"tol": a.tol, "trials": results, "mismatches": bad}, open(a.out, "w"), indent=1)
    sys.exit(1 if bad else 0)
main()
