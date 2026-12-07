"""Image-header oracle: the baseline's sniffed_image_type / image_dimensions on real encoded images
and on hostile ones (truncated, wrong magic, huge declared sizes).

    ../supports/.venv/bin/python -I scripts/gen_media_cases.py ../supports
"""
import base64, json, random, sys
sys.path.insert(0, sys.argv[1])
import cv2, numpy as np  # noqa: E402
from app.services.media import image_dimensions, sniffed_image_type  # noqa: E402

rng = random.Random(3)
cases = []
def add(name, data):
    d = image_dimensions(data)
    cases.append({"name": name, "b64": base64.b64encode(data).decode(), "type": sniffed_image_type(data), "dims": list(d) if d else None})

for w, h in [(1, 1), (17, 9), (320, 240), (641, 479)]:
    img = (np.random.RandomState(w).rand(h, w, 3) * 255).astype(np.uint8)
    for ext in (".png", ".jpg", ".bmp", ".webp"):
        ok, buf = cv2.imencode(ext, img)
        if ok:
            add(f"{ext}-{w}x{h}", buf.tobytes())
            add(f"{ext}-{w}x{h}-truncated", buf.tobytes()[:30])
            add(f"{ext}-{w}x{h}-cut-mid", buf.tobytes()[: len(buf) // 2])
add("gif-7x5", b"GIF89a" + (7).to_bytes(2, "little") + (5).to_bytes(2, "little") + b"\x00" * 20)
add("empty", b"")
add("random", bytes(rng.randrange(256) for _ in range(200)))
add("png-huge-declared", b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR" + (60000).to_bytes(4, "big") * 2 + b"\x08\x02\x00\x00\x00")
add("bmp-negative-height", b"BM" + b"\x00" * 12 + (40).to_bytes(4, "little") + (30).to_bytes(4, "little") + (-20 & 0xFFFFFFFF).to_bytes(4, "little") + b"\x00" * 20)
add("jpeg-exif-thumbnail-first", b"\xff\xd8\xff\xe1\x00\x14" + b"Exif\x00\x00" + b"\xff\xd8\xff\xc0\x00\x11\x08\x00\x10\x00\x10" + b"\x00" * 3 + b"\xff\xc0\x00\x11\x08\x01\x00\x02\x00" + b"\x03" + b"\x00" * 10)
json.dump(cases, open("fixtures/face/media_cases.json", "w"))
print(len(cases), "cases;", sum(1 for c in cases if c["dims"]), "with dimensions")
