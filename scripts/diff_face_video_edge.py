#!/usr/bin/env python3
"""Video edge cases for POST /face/verify, Python vs Go (venv python: cv2/numpy).
Usage: diff_face_video_edge.py LFW_DIR PY_URL GO_URL KEY WORKDIR [--out report.json]"""
import argparse, os, subprocess, sys
import numpy as np, cv2
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from httpdiff import compare_case, report

ap = argparse.ArgumentParser()
for n in ("lfw", "py", "go", "key", "work"): ap.add_argument(n)
ap.add_argument("--out"); a = ap.parse_args(); os.makedirs(a.work, exist_ok=True)
W = lambda n: os.path.join(a.work, n)
L = lambda p, i: os.path.join(a.lfw, p, sorted(os.listdir(os.path.join(a.lfw, p)))[i])
P, Q = "George_W_Bush", "Colin_Powell"
refs = [L(P, i) for i in range(5)]
same = [L(P, i) for i in range(5, 12)]
other = [L(Q, i) for i in range(6)]

def canvas(path, w, h, noface=False):
    img = cv2.imread(path)
    if noface: img = np.random.default_rng(3).integers(0, 255, (h, w, 3), dtype=np.uint8)
    else:
        s = min(w, h); img = cv2.resize(img, (s, s))
        c = np.zeros((h, w, 3), np.uint8); c[(h - s) // 2:(h - s) // 2 + s, (w - s) // 2:(w - s) // 2 + s] = img; img = c
    return img

def frames_to_dir(name, imgs):
    d = W(name + "_f"); os.makedirs(d, exist_ok=True)
    out = []
    for i, im in enumerate(imgs):
        p = os.path.join(d, f"{i:04d}.png"); cv2.imwrite(p, im); out.append(p)
    return out

def ff(*args): subprocess.run(["ffmpeg", "-y", "-loglevel", "error", *args], check=True)

def clip(name, imgs, ext="mp4", fps=4, durations=None, vcodec="libx264", extra=(), vf=None):
    fr = frames_to_dir(name, imgs); lst = W(name + ".txt")
    with open(lst, "w") as f:
        for i, p in enumerate(fr): f.write(f"file '{p}'\nduration {durations[i] if durations else 1 / fps}\n")
        f.write(f"file '{fr[-1]}'\n")
    out = W(f"{name}.{ext}")
    filt = vf or "format=yuv420p"
    ff("-f", "concat", "-safe", "0", "-i", lst, "-vf", filt, "-r", str(fps) if not durations else "30", "-c:v", vcodec, *extra, out)
    return out

cases = []  # (name, path, content_type)
def add(name, path, ct="video/mp4"): cases.append((name, path, ct))
G = [canvas(p, 360, 360) for p in same[:6]]
add("ok:mp4_square_genuine", clip("sq", G))
add("ok:impostor", clip("imp", [canvas(p, 360, 360) for p in other]))
add("ok:landscape_640x360", clip("land", [canvas(p, 640, 360) for p in same[:6]]))
add("ok:portrait_360x640", clip("port", [canvas(p, 360, 640) for p in same[:6]]))
add("container:webm_vp9", clip("w", G, "webm", vcodec="libvpx-vp9"), "video/webm")
add("container:mov", clip("m", G, "mov"), "video/quicktime")
add("container:mkv", clip("k", G, "mkv"), "video/x-matroska")
add("container:avi_mpeg4", clip("av", G, "avi", vcodec="mpeg4"), "video/x-msvideo")
add("container:3gp", clip("g3", G, "3gp", vcodec="h263", vf="scale=352:288,format=yuv420p"), "video/3gpp")
add("rotation:metadata90_pixels_sideways", clip("r90", [cv2.rotate(g, cv2.ROTATE_90_CLOCKWISE) for g in G], extra=("-metadata:s:v", "rotate=90")))
add("rotation:metadata270", clip("r270", [cv2.rotate(g, cv2.ROTATE_90_COUNTERCLOCKWISE) for g in G], extra=("-metadata:s:v", "rotate=270")))
add("rotation:pixels_sideways_no_metadata", clip("rs", [cv2.rotate(g, cv2.ROTATE_90_CLOCKWISE) for g in G]))
add("rotation:upside_down_pixels", clip("rud", [cv2.rotate(g, cv2.ROTATE_180) for g in G]))
add("fps:vfr", clip("vfr", G, durations=[0.05, 0.4, 0.1, 0.8, 0.05, 0.3]))
add("fps:1fps", clip("f1", G, fps=1))
add("fps:60fps_30frames", clip("f60", [G[i % 6] for i in range(30)], fps=60))
add("len:1_frame", clip("one", G[:1]))
add("len:2_frames", clip("two", G[:2]))
add("len:3_frames_min", clip("three", G[:3]))
add("len:30s_at_4fps_120frames", clip("l30", [G[i % 6] for i in range(120)], fps=4))
add("len:70s_over_max_seconds", clip("l70", [G[i % 6] for i in range(70)], fps=1))
add("len:2000_frames_cap", clip("l2k", [G[i % 6] for i in range(200)] * 10, fps=30))
add("faces:two_faces_in_frame", clip("two_f", [np.hstack([canvas(s, 320, 320), canvas(o, 320, 320)]) for s, o in zip(same[:6], other)]))
add("faces:none_noise", clip("nof", [canvas(same[0], 360, 360, noface=True)] * 6))
add("faces:only_first_2_frames_have_face", clip("f2", G[:2] + [canvas(same[0], 360, 360, noface=True)] * 6))
add("faces:half_frames_have_face", clip("fh", [G[i // 2] if i % 2 == 0 else canvas(same[0], 360, 360, noface=True) for i in range(8)]))
add("size:12MP_frames", clip("mp12", [canvas(same[i], 4000, 3000) for i in range(3)], fps=1))
add("size:tiny_64x64", clip("tiny", [canvas(p, 64, 64) for p in same[:6]]))
good = W("sq.mp4"); raw = open(good, "rb").read()
def blob(name, data): p = W(name); open(p, "wb").write(data); return p
add("bad:empty", blob("e.mp4", b""))
add("bad:random_bytes", blob("r.mp4", np.random.default_rng(4).bytes(20000)))
add("bad:truncated_30pct", blob("t30.mp4", raw[: len(raw) * 3 // 10]))
add("bad:truncated_90pct", blob("t90.mp4", raw[: len(raw) * 9 // 10]))
add("bad:header_only_ftyp", blob("ftyp.mp4", raw[:32]))
add("bad:text", blob("t.mp4", b"hello\n" * 500))
add("bad:flipped_bytes_mid", blob("fl.mp4", raw[: len(raw) // 2] + bytes(b ^ 0xFF for b in raw[len(raw) // 2: len(raw) // 2 + 3000]) + raw[len(raw) // 2 + 3000:]))
add("bad:oversized_65MB", blob("big.mp4", raw + b"\0" * (65 * 1024 * 1024)))
add("type:video/ogg_unsupported", good, "video/ogg")
add("type:application/octet-stream", good, "application/octet-stream")
add("type:image/png_for_video", good, "image/png")
add("type:video/MP4_upper", good, "VIDEO/MP4")
add("type:mp4_body_labelled_webm", good, "video/webm")

results = []
R = [("images", (r, None, None)) for r in refs]
for name, path, ct in cases:
    results.append(compare_case(name, a.py, a.go, a.key, "/api/v1/face/verify", R + [("video", (path, ct, None))], decoder_delta=True))
# form-level
V = ("video", (good, "video/mp4", None))
for nm, extra in (("form:min_match_ratio=0", [("min_match_ratio", "0")]), ("form:min_match_ratio=1", [("min_match_ratio", "1")]),
                  ("form:min_match_ratio=1.1", [("min_match_ratio", "1.1")]), ("form:include_best_frame=true", [("include_best_frame", "true")]),
                  ("form:match_threshold=0.9", [("match_threshold", "0.9")]), ("form:match_threshold=-1", [("match_threshold", "-1")]),
                  ("form:challenge_token=''", [("challenge_token", "")]), ("form:challenge_token=garbage", [("challenge_token", "abc.def")])):
    results.append(compare_case(nm, a.py, a.go, a.key, "/api/v1/face/verify", R + [V] + extra))
results.append(compare_case("form:no video", a.py, a.go, a.key, "/api/v1/face/verify", R))
results.append(compare_case("form:video twice(last wins)", a.py, a.go, a.key, "/api/v1/face/verify", R + [V, ("video", (W("imp.mp4"), "video/mp4", None))]))
sys.exit(report(results, a.out))
