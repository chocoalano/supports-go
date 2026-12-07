#!/usr/bin/env python3
"""HTTP-level liveness differential: /liveness/challenge and /liveness/verify, Python vs Go.
Both services must share FSA_CHALLENGE_SECRET (default 'x'). Run with the baseline venv python.
Functional parity ONLY: this proves Go reproduces the baseline's head-pose analysis, not that either detects spoofing.
Usage: diff_liveness.py LFW_DIR PY_URL GO_URL KEY WORKDIR PYREPO [--secret x] [--out report.json]"""
import argparse, base64, hashlib, hmac, json, os, random, subprocess, sys, time
import numpy as np, cv2
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from httpdiff import compare_case, report, curl

ap = argparse.ArgumentParser()
for n in ("lfw", "py", "go", "key", "work", "pyrepo"): ap.add_argument(n)
ap.add_argument("--secret", default="x"); ap.add_argument("--out"); ap.add_argument("--seed", type=int, default=3)
a = ap.parse_args(); os.makedirs(a.work, exist_ok=True); rnd = random.Random(a.seed)
sys.path.insert(0, a.pyrepo)
from app.services.liveness import _nose_in_face_frame  # the baseline's own pose maths
W = lambda n: os.path.join(a.work, n)
MODEL = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "models", "face", "face_detection_yunet_2023mar.onnx")

# ---- head pose of LFW stills (YuNet keypoints -> baseline pose maths) --------------------------
def pose_of(img, det):
    det.setInputSize((img.shape[1], img.shape[0])); _, rows = det.detect(img)
    if rows is None or len(rows) == 0: return None
    r = max(rows, key=lambda r: r[2] * r[3]); k = r[4:14].reshape(5, 2)
    return _nose_in_face_frame(k[0], k[1], (k[3] + k[4]) / 2.0, k[2])
cache = W("poses.json")
P = "George_W_Bush"; Q = "Colin_Powell"
if os.path.exists(cache): poses = json.load(open(cache))
else:
    det = cv2.FaceDetectorYN.create(MODEL, "", (320, 320), 0.85, 0.3, 5000)
    poses = {}
    for f in sorted(os.listdir(os.path.join(a.lfw, P))):
        img = cv2.imread(os.path.join(a.lfw, P, f)); p = pose_of(img, det)
        if p: poses[f] = p
    json.dump(poses, open(cache, "w"))
names = sorted(poses); yaw = np.array([poses[n][0] for n in names]); pit = np.array([poses[n][1] for n in names])
my, mp = float(np.median(yaw)), float(np.median(pit))
def pick(pred, k=1):
    c = [n for n in names if pred(poses[n][0] - my, poses[n][1] - mp)]
    return [cv2.imread(os.path.join(a.lfw, P, n)) for n in rnd.sample(c, min(k, len(c)))] if c else None
centre = pick(lambda dy, dp: abs(dy) < 0.04 and abs(dp) < 0.04, 12)
def target(action, lo, hi):
    s = {"turn_left": (1, 0), "turn_right": (-1, 0), "look_up": (0, -1), "look_down": (0, 1)}[action]
    if s[0]: return pick(lambda dy, dp: lo <= s[0] * dy <= hi and abs(dp) < 0.25, 6)
    return pick(lambda dy, dp: lo <= s[1] * dp <= hi and abs(dy) < 0.25, 6)
print(f"pose pool: {len(names)} stills, centre={len(centre)}; yaw span {yaw.min()-my:.2f}..{yaw.max()-my:.2f}, pitch span {pit.min()-mp:.2f}..{pit.max()-mp:.2f}")

def frame(img, size=360):
    s = cv2.resize(img, (size, size)); return s
def noface(size=360): return np.random.default_rng(9).integers(0, 255, (size, size, 3), dtype=np.uint8)
def write_clip(name, frames, fps=8):
    d = W(name + "_f"); os.makedirs(d, exist_ok=True)
    for i, f in enumerate(frames): cv2.imwrite(os.path.join(d, f"{i:04d}.png"), f)
    out = W(name + ".mp4")
    subprocess.run(["ffmpeg", "-y", "-loglevel", "error", "-framerate", str(fps), "-i", os.path.join(d, "%04d.png"), "-vf", "format=yuv420p", "-c:v", "libx264", "-crf", "14", out], check=True)
    return out

def build(kind, actions):
    C = lambda n=1: [frame(centre[rnd.randrange(len(centre))]) for _ in range(n)]
    seq = C(8)
    for act in actions:
        if kind == "none": seq += C(8); continue
        opp = {"turn_left": "turn_right", "turn_right": "turn_left", "look_up": "look_down", "look_down": "look_up"}[act]
        lo, hi = {"perform": (0.45, 9), "opposite": (0.45, 9), "subtle": (0.08, 0.18), "near_hi": (0.31, 0.36), "near_lo": (0.22, 0.29), "vanish": (0.45, 9), "multi": (0.45, 9)}.get(kind, (0.45, 9))
        T = target(opp if kind == "opposite" else act, lo, hi)
        if not T: return None
        t = [frame(T[0])] * 4
        if kind == "vanish": t = [noface()] * 4
        if kind == "multi":
            other = cv2.imread(os.path.join(a.lfw, Q, sorted(os.listdir(os.path.join(a.lfw, Q)))[0]))
            t = [np.hstack([cv2.resize(frame(T[0]), (240, 240)), cv2.resize(other, (240, 240))])] * 4
            t = [cv2.resize(x, (360, 360)) for x in t]
        seq += t + C(4)
    if kind == "reversed": return build("perform", list(reversed(actions)))
    if kind == "short": seq = seq[:4]
    if kind == "single_frame": seq = seq[:1]
    if kind == "tiny": seq = [cv2.resize(f, (48, 48)) for f in seq]
    if kind == "no_face": seq = [noface()] * 24
    return write_clip(f"{kind}_{'_'.join(actions)}", seq)

# ---- token minting / tampering ----------------------------------------------------------------
b64 = lambda b: base64.urlsafe_b64encode(b).decode().rstrip("=")
def mint(actions, iat=None, exp=None, cid="c0ffee", secret=None):
    iat = iat or int(time.time()); exp = exp or iat + 120
    p = json.dumps({"cid": cid, "act": actions, "iat": iat, "exp": exp}, separators=(",", ":"), sort_keys=True).encode()
    return b64(p) + "." + b64(hmac.new((secret or a.secret).encode(), p, hashlib.sha256).digest())

results = []
def verify(name, token, video, ct="video/mp4", **kw):
    results.append(compare_case(name, a.py, a.go, a.key, "/api/v1/liveness/verify", [("token", token), ("video", (video, ct, None))], **kw))

# ---- challenge endpoint -----------------------------------------------------------------------
def shape(b):
    return {"keys": sorted(b), "n": len(b["actions"]), "actions": sorted(x["action"] for x in b["actions"]), "ttl": b["ttl_seconds"] in (119, 120), "instr": [x["instruction"] for x in b["actions"]]}
for body in (None, {}, {"action_count": 1}, {"action_count": 2}, {"action_count": 4}, {"action_count": 6}, {"action_count": 0}, {"action_count": 7}, {"action_count": "x"}, {"action_count": 2.5}, {"action_count": None}, {"extra": 1}, {"action_count": "2"}, {"action_count": "2.0"}, {"action_count": 2.0}, {"action_count": True}, {"action_count": []}, {"action_count": {}}, {"action_count": 1e2}, {"action_count": -1}, {"action_count": "  3 "}):  # 1e400/Infinity omitted: the baseline answers 500 (its own bug), Go answers 422 json_invalid - deliberate deviation
    ps, _, pb = curl(a.py, a.key, "/api/v1/liveness/challenge", [], json_body=body if body is not None else None) if body is not None else curl(a.py, a.key, "/api/v1/liveness/challenge", [])
    gs, _, gb = curl(a.go, a.key, "/api/v1/liveness/challenge", [], json_body=body) if body is not None else curl(a.go, a.key, "/api/v1/liveness/challenge", [])
    d = [] if ps == gs else [f"status {ps} != {gs}"]
    if ps == 200 and gs == 200:
        sp, sg = shape(pb), shape(gb)
        if sp["keys"] != sg["keys"] or sp["n"] != sg["n"] or not (sp["ttl"] and sg["ttl"]): d.append(f"shape {sp['keys']},{sp['n']} != {sg['keys']},{sg['n']}")
        cat_p = {x["action"]: x["instruction"] for x in pb["actions"]}; cat_g = {x["action"]: x["instruction"] for x in gb["actions"]}
        d += [f"instruction text for {k}" for k in cat_p if k in cat_g and cat_p[k] != cat_g[k]]
        if len(pb["token"].split(".")) != len(gb["token"].split(".")): d.append("token format")
        d += list(__import__("httpdiff").type_mismatches(pb, gb))
    elif ps != 200: d += [x for x in __import__("httpdiff").diff(pb, gb, 1e-4)]
    results.append({"case": f"challenge:{json.dumps(body)}", "py_status": ps, "go_status": gs, "py_code": (pb.get("error") or {}).get("code"), "decision": None, "class": "DIFF" if d else "IDENTICAL", "diffs": d})
# cross-verification: a token minted by either service verifies in the other (same secret)
for src, url in (("py", a.py), ("go", a.go)):
    _, _, b = curl(url, a.key, "/api/v1/liveness/challenge", [], json_body={"action_count": 2})
    clip = write_clip("xv_" + src, [frame(c) for c in centre[:6]] * 4)
    verify(f"token minted by {src}", b["token"], clip)

# ---- tokens that must be refused identically ---------------------------------------------------
clip0 = write_clip("tok", [frame(c) for c in centre[:6]] * 4)
now = int(time.time()); good = mint(["turn_left", "turn_right"])
verify("token:valid", good, clip0)
verify("token:expired", mint(["turn_left"], iat=now - 500, exp=now - 5), clip0)
verify("token:expires_exactly_now", mint(["turn_left"], iat=now - 100, exp=now), clip0)
verify("token:wrong_secret", mint(["turn_left"], secret="not-x"), clip0)
verify("token:unknown_action", mint(["fly"]), clip0)
verify("token:empty_actions", mint([]), clip0)
verify("token:duplicate_actions", mint(["turn_left", "turn_left"]), clip0)
verify("token:landmark_action_blink", mint(["blink"]), clip0)
verify("token:landmark_action_open_mouth", mint(["open_mouth"]), clip0)
verify("token:future_iat", mint(["turn_left"], iat=now + 9999, exp=now + 10100), clip0)
verify("token:ten_actions", mint(["turn_left", "turn_right", "look_up", "look_down"] * 3), clip0)
p, s = good.split(".")
verify("token:tampered_payload", b64(b'{"act":["turn_left"],"cid":"x","exp":9999999999,"iat":1}') + "." + s, clip0)
verify("token:tampered_signature", p + "." + s[:-2] + ("AA" if not s.endswith("AA") else "BB"), clip0)
verify("token:no_dot", p + s, clip0)
verify("token:three_parts", good + ".x", clip0)
verify("token:padding", p + "==." + s, clip0)
verify("token:standard_b64_chars", good.replace("-", "+").replace("_", "/") + "+", clip0)
verify("token:whitespace_suffix", good + " ", clip0)
verify("token:newline_suffix", good + "\n", clip0)
verify("token:empty", "", clip0)
verify("token:garbage", "garbage", clip0)
open(W("tok_1m"), "w").write("A" * (1024 * 1024 + 10)); open(W("tok_900k"), "w").write("A" * 900000)
results.append(compare_case("token:field_over_1MiB", a.py, a.go, a.key, "/api/v1/liveness/verify", [("token", ("<file", W("tok_1m"))), ("video", (clip0, "video/mp4", None))]))
results.append(compare_case("token:field_900KB", a.py, a.go, a.key, "/api/v1/liveness/verify", [("token", ("<file", W("tok_900k"))), ("video", (clip0, "video/mp4", None))]))
verify("token:very_long", "A" * 100000 + "." + "B" * 100, clip0)
verify("token:unicode", "tökén.sïg", clip0)
verify("token:replay_1", good, clip0)
verify("token:replay_2_same_token_again", good, clip0)
results.append(compare_case("form:no token", a.py, a.go, a.key, "/api/v1/liveness/verify", [("video", (clip0, "video/mp4", None))]))
results.append(compare_case("form:no video", a.py, a.go, a.key, "/api/v1/liveness/verify", [("token", good)]))
results.append(compare_case("form:nothing", a.py, a.go, a.key, "/api/v1/liveness/verify", []))
verify("video:wrong_content_type", good, clip0, ct="video/ogg")
verify("video:octet-stream", good, clip0, ct="application/octet-stream")
bad = W("bad.mp4"); open(bad, "wb").write(b"not a video" * 200); verify("video:garbage", good, bad)
empty = W("empty.mp4"); open(empty, "wb").write(b""); verify("video:empty", good, empty)
raw = open(clip0, "rb").read(); tr = W("trunc.mp4"); open(tr, "wb").write(raw[: len(raw) // 3]); verify("video:truncated", good, tr)
big = W("big.mp4"); open(big, "wb").write(raw + b"\0" * (65 << 20)); verify("video:oversized_65MB", good, big)

# ---- head-movement behaviour: same token+clip to both ----------------------------------------
KINDS = ["perform", "none", "opposite", "subtle", "near_hi", "near_lo", "vanish", "multi", "reversed", "short", "single_frame", "tiny", "no_face"]
ACT = ["turn_left", "turn_right", "look_up", "look_down"]
n_built = 0
for acts in ([[x] for x in ACT] + [[x, y] for x in ACT for y in ACT if x != y][:8]):
    for kind in KINDS:
        if kind == "reversed" and len(acts) < 2: continue
        vid = build(kind, acts)
        if vid is None: print("skip (no suitable stills):", kind, acts); continue
        n_built += 1
        verify(f"move:{kind}:{'+'.join(acts)}", mint(acts), vid, decoder_delta=True)
print(f"built {n_built} movement clips")
bad = sum(1 for r in results if r["diffs"]); live = {}
for r in results: live[r["decision"]] = live.get(r["decision"], 0) + 1
rc = report(results, a.out)
sys.exit(rc)
