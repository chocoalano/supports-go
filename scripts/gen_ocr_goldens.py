#!/usr/bin/env python3
"""Golden pictures for internal/ocr, computed by the Python baseline's own imaging module.

    ../supports/.venv/bin/python scripts/gen_ocr_goldens.py

Writes internal/ocr/testdata/imaging/: PNGs of every colour type the decoder meets with the gray
pixels the baseline makes of them, and tilted pages with the baseline's straightening of them.
The Go tests compare byte for byte. Rerun after a change of the baseline's imaging.py.
"""

from __future__ import annotations

import io
import json
import struct
import sys
import zlib
from pathlib import Path

import numpy as np

REPO = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(REPO.parent / "supports"))

from PIL import Image, ImageDraw, ImageFont  # noqa: E402

from app.services.ocr import imaging  # noqa: E402

OUT = REPO / "internal" / "ocr" / "testdata" / "imaging"


def png(width: int, height: int, depth: int, colour: int, rows: np.ndarray, *chunks) -> bytes:
    """A PNG written by hand, so that every colour type and depth can be made exactly."""

    def chunk(kind: bytes, body: bytes) -> bytes:
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))

    raw = b"".join(b"\x00" + rows[y].tobytes() for y in range(height))
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, depth, colour, 0, 0, 0))
        + b"".join(chunk(kind, body) for kind, body in chunks)
        + chunk(b"IDAT", zlib.compress(raw))
        + chunk(b"IEND", b"")
    )


def colour_cases() -> dict[str, bytes]:
    rng = np.random.default_rng(7)
    w, h = 16, 12

    def noise(bytes_per_row: int) -> np.ndarray:
        return rng.integers(0, 256, (h, bytes_per_row), dtype=np.uint8)

    palette = rng.integers(0, 256, 16 * 3, dtype=np.uint8).tobytes()
    alphas = rng.integers(0, 256, 9, dtype=np.uint8).tobytes()
    cases = {
        "gray1": png(w, h, 1, 0, noise(2)),
        "gray2": png(w, h, 2, 0, noise(4)),
        "gray4": png(w, h, 4, 0, noise(8)),
        "gray8": png(w, h, 8, 0, noise(w)),
        "gray16": png(w, h, 16, 0, noise(w * 2)),
        "rgb8": png(w, h, 8, 2, noise(w * 3)),
        "rgb16": png(w, h, 16, 2, noise(w * 6)),
        "graya8": png(w, h, 8, 4, noise(w * 2)),
        "graya16": png(w, h, 16, 4, noise(w * 4)),
        "rgba8": png(w, h, 8, 6, noise(w * 4)),
        "rgba16": png(w, h, 16, 6, noise(w * 8)),
        "palette4": png(w, h, 4, 3, noise(8), (b"PLTE", palette)),
        "palette4_trns": png(w, h, 4, 3, noise(8), (b"PLTE", palette), (b"tRNS", alphas)),
        "palette_short": png(w, h, 8, 3, noise(w) % 20, (b"PLTE", palette)),
    }
    flat = np.tile(np.array([0x55], dtype=np.uint8), (h, w))
    flat[:, ::2] = 0x20
    cases["gray8_trns"] = png(w, h, 8, 0, flat, (b"tRNS", struct.pack(">H", 0x55)))
    rgb = np.tile(np.array([10, 20, 30, 200, 100, 50], dtype=np.uint8), (h, w // 2))
    cases["rgb8_trns"] = png(w, h, 8, 2, rgb, (b"tRNS", struct.pack(">HHH", 10, 20, 30)))
    wide = noise(w * 2)
    wide[:, ::2] = 0
    cases["gray16_small_values"] = png(w, h, 16, 0, wide)
    return cases


def text_page(tilt: float, size=(900, 640), ink=0, paper=255) -> np.ndarray:
    img = Image.new("L", size, paper)
    draw = ImageDraw.Draw(img)
    font = ImageFont.load_default(size=30)
    for i in range(9):
        draw.text((90, 80 + i * 55), f"Line {i + 1}: invoice total 1,250,000 due 2026-12-{i + 10}", fill=ink, font=font)
    if tilt:
        img = img.rotate(tilt, resample=Image.BICUBIC, fillcolor=paper)
    return np.asarray(img, dtype=np.uint8)


def main() -> None:
    OUT.mkdir(parents=True, exist_ok=True)
    manifest: dict = {"colour": {}, "skew": {}}

    for name, data in colour_cases().items():
        (OUT / f"{name}.png").write_bytes(data)
        gray = imaging.decode_png(data, max_pixels=10_000)
        (OUT / f"{name}.gray").write_bytes(gray.tobytes())
        manifest["colour"][name] = {"width": int(gray.shape[1]), "height": int(gray.shape[0])}

    rng = np.random.default_rng(11)
    pages = {
        "level": text_page(0),
        "tilt_plus3": text_page(3.0),
        "tilt_minus5": text_page(-5.2),
        "tilt_small": text_page(0.3),
        "tilt_beyond": text_page(14),
        "faded_tilt": text_page(2.1, ink=150, paper=200),
        "odd_size_tilt": text_page(-1.7, size=(1403, 907)),
        "noise": rng.integers(0, 256, (300, 400), dtype=np.uint8),
        "strip": np.zeros((2000, 3), dtype=np.uint8),
        "blank": np.full((200, 300), 255, dtype=np.uint8),
    }
    for name, gray in pages.items():
        buf = io.BytesIO()
        Image.fromarray(gray).save(buf, format="PNG")
        (OUT / f"page_{name}.png").write_bytes(buf.getvalue())
        prepared = imaging.prepare(gray)
        level, inverse = imaging.deskew(prepared)
        manifest["skew"][name] = {
            "angle": imaging.estimate_skew(prepared),
            "width": int(level.shape[1]),
            "height": int(level.shape[0]),
            "prepared_sha256": __import__("hashlib").sha256(prepared.tobytes()).hexdigest(),
            "level_sha256": __import__("hashlib").sha256(level.tobytes()).hexdigest(),
            "inverse": None if inverse is None else inverse.reshape(-1).tolist(),
        }

    (OUT / "manifest.json").write_text(json.dumps(manifest, indent=1) + "\n")
    print({k: v["angle"] for k, v in manifest["skew"].items()})


if __name__ == "__main__":
    main()
