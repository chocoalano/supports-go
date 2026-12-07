#!/usr/bin/env python3
"""Image edge cases for POST /face/verify-image, Python vs Go. Run with the baseline's venv python (cv2, numpy, PIL).
Usage: diff_face_image_edge.py LFW_DIR PY_URL GO_URL KEY WORKDIR [--out report.json]"""
import argparse, io, os, sys
import numpy as np, cv2
from PIL import Image
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from httpdiff import compare_case, report

ap = argparse.ArgumentParser()
for n in ("lfw", "py", "go", "key", "work"): ap.add_argument(n)
ap.add_argument("--out"); a = ap.parse_args(); os.makedirs(a.work, exist_ok=True)
W = lambda n: os.path.join(a.work, n)
L = lambda p, i: os.path.join(a.lfw, p, sorted(os.listdir(os.path.join(a.lfw, p)))[i])
P, Q = "George_W_Bush", "Colin_Powell"
refs = [L(P, i) for i in range(5)]
good = L(P, 6)
src = cv2.imread(good)

def save(name, data): open(W(name), "wb").write(data); return W(name)
def enc(img, ext=".jpg"): return cv2.imencode(ext, img)[1].tobytes()
cap = {}
cap["empty"] = save("empty.jpg", b"")
cap["truncated_jpeg"] = save("trunc.jpg", open(good, "rb").read()[:2000])
cap["text_as_jpg"] = save("text.jpg", b"this is not an image\n" * 50)
cap["random_bytes"] = save("rand.jpg", np.random.default_rng(1).bytes(5000))
cap["png_header_only"] = save("hdr.png", b"\x89PNG\r\n\x1a\n" + b"\0" * 20)
cap["tiny_16x16"] = save("tiny.png", enc(cv2.resize(src, (16, 16)), ".png"))
cap["small_48x48"] = save("small.png", enc(cv2.resize(src, (48, 48)), ".png"))
cap["grayscale"] = save("gray.png", enc(cv2.cvtColor(cv2.cvtColor(src, cv2.COLOR_BGR2GRAY), cv2.COLOR_GRAY2BGR) , ".png"))
g1 = Image.open(good).convert("L"); b = io.BytesIO(); g1.save(b, "PNG"); cap["grayscale_1ch_png"] = save("gray1.png", b.getvalue())
rgba = Image.open(good).convert("RGBA"); al = np.array(rgba); al[..., 3] = 128; b = io.BytesIO(); Image.fromarray(al).save(b, "PNG"); cap["transparent_png"] = save("alpha.png", b.getvalue())
im = Image.open(good); ex = im.getexif(); ex[0x0112] = 6; b = io.BytesIO(); im.rotate(90, expand=True).save(b, "JPEG", exif=ex); cap["exif_orientation6_rotated"] = save("exif6.jpg", b.getvalue())
im = Image.open(good); ex = im.getexif(); ex[0x0112] = 3; b = io.BytesIO(); im.save(b, "JPEG", exif=ex); cap["exif_orientation3_unrotated"] = save("exif3.jpg", b.getvalue())
cap["no_face_noise"] = save("noise.png", enc(np.random.default_rng(2).integers(0, 255, (300, 300, 3), dtype=np.uint8), ".png"))
cap["no_face_flat"] = save("flat.png", enc(np.full((300, 300, 3), 127, np.uint8), ".png"))
other = cv2.imread(L(Q, 0)); h = min(src.shape[0], other.shape[0]); two = np.hstack([cv2.resize(src, (250, 250)), cv2.resize(other, (250, 250))])
cap["two_faces_target_and_other"] = save("two.jpg", enc(two))
cap["partial_face_top_half"] = save("half.jpg", enc(src[: src.shape[0] // 2 - 30, :]))
cap["partial_face_cropped_left"] = save("crop.jpg", enc(src[:, : 95]))
cap["low_light_x0.15"] = save("dark.jpg", enc((src * 0.15).astype(np.uint8)))
cap["low_light_x0.04"] = save("dark2.jpg", enc((src * 0.04).astype(np.uint8)))
cap["overexposed"] = save("bright.jpg", enc(np.clip(src.astype(int) * 3, 0, 255).astype(np.uint8)))
cap["large_4000px"] = save("big.jpg", enc(cv2.resize(src, (4000, 4000), interpolation=cv2.INTER_CUBIC)))
cap["oversized_file_9MB"] = save("huge.jpg", open(good, "rb").read() + b"\0" * (9 * 1024 * 1024))
cap["gif_signature"] = save("a.gif", b"GIF89a" + b"\1\0\1\0" + b"\0" * 30)
cap["webp_decoded"] = save("a.webp", enc(src, ".webp"))
cap["bmp"] = save("a.bmp", enc(src, ".bmp"))
cap["tiff"] = save("a.tiff", enc(src, ".tiff"))
cap["impostor"] = L(Q, 1)

results = []
def run(name, parts, **kw): results.append(compare_case(name, a.py, a.go, a.key, "/api/v1/face/verify-image", parts, **kw))
R = [("images", (r, None, None)) for r in refs]
for n, f in cap.items():
    ct = "image/png" if f.endswith(".png") else "image/jpeg"
    run(f"capture:{n}", R + [("image", (f, ct, None))])
# content-type / metadata handling
run("ct:application/pdf", R + [("image", (good, "application/pdf", None))])
run("ct:text/plain", R + [("image", (good, "text/plain", None))])
run("ct:missing(octet-stream)", R + [("image", (good, "application/octet-stream", None))])
run("ct:image/JPEG uppercase", R + [("image", (good, "IMAGE/JPEG", None))])
run("ct:image/jpeg;charset", R + [("image", (good, "image/jpeg; charset=utf-8", None))])
run("filename:non-ascii/quotes", R + [("image", (good, "image/jpeg", "ünï cødé \"x\".jpg"))])
# reference problems
run("refs:4 (too few)", R[:4] + [("image", (good, "image/jpeg", None))])
run("refs:6 (too many)", R + [("images", (L(P, 7), None, None)), ("image", (good, "image/jpeg", None))])
run("refs:one is empty", R[:4] + [("images", (cap["empty"], "image/jpeg", None)), ("image", (good, "image/jpeg", None))])
run("refs:one corrupt", R[:4] + [("images", (cap["truncated_jpeg"], "image/jpeg", None)), ("image", (good, "image/jpeg", None))])
run("refs:one no-face", R[:4] + [("images", (cap["no_face_noise"], "image/png", None)), ("image", (good, "image/jpeg", None))])
run("refs:all no-face", [("images", (cap["no_face_noise"], "image/png", None))] * 5 + [("image", (good, "image/jpeg", None))])
run("refs:one is different person", R[:4] + [("images", (L(Q, 3), None, None)), ("image", (good, "image/jpeg", None))])
run("refs:duplicates", [("images", (refs[0], None, None))] * 5 + [("image", (good, "image/jpeg", None))])
# form validation
run("form:no image", R)
run("form:no refs", [("image", (good, "image/jpeg", None))])
run("form:match_threshold=abc", R + [("image", (good, None, None)), ("match_threshold", "abc")])
run("form:match_threshold=1.5", R + [("image", (good, None, None)), ("match_threshold", "1.5")])
run("form:match_threshold=-1", R + [("image", (good, None, None)), ("match_threshold", "-1")])
run("form:match_threshold=0.99999", R + [("image", (good, None, None)), ("match_threshold", "0.99999")])
run("form:match_threshold=''", R + [("image", (good, None, None)), ("match_threshold", "")])
for v in ("nan", "NaN", "inf", "-inf"):
    run(f"form:match_threshold={v}", R + [("image", (good, None, None)), ("match_threshold", v)])
run("form:include_capture=maybe", R + [("image", (good, None, None)), ("include_capture", "maybe")])
for v in ("true", "True", "1", "yes", "on", "false", "0", "off"):
    run(f"form:include_capture={v}", R + [("image", (good, None, None)), ("include_capture", v)])
run("form:unknown field ignored", R + [("image", (good, None, None)), ("bogus", "1")])
run("form:image field twice", R + [("image", (good, None, None)), ("image", (L(P, 8), None, None))])
# Threshold / ambiguity boundary: aim the override at the measured score +/- the inconclusive band's edges.
from httpdiff import curl
for label, capf in (("genuine", good), ("impostor", L(Q, 1))):
    base = curl(a.py, a.key, "/api/v1/face/verify-image", R + [("image", (capf, "image/jpeg", None))])[2]
    sc, band = base["score"], base["thresholds"]["inconclusive_band"]
    for off in (0, 1e-4, -1e-4, band - 1e-4, band, band + 1e-4, -(band - 1e-4), -band, -(band + 1e-4), 2e-6):
        t = round(sc - off, 6)
        if t < 0.285:  # below the floor both sides clamp (covered by form:match_threshold=-1)
            continue
        run(f"boundary:{label} thr=score{-off:+.4f}", R + [("image", (capf, "image/jpeg", None)), ("match_threshold", repr(t))])
sys.exit(report(results, a.out))
