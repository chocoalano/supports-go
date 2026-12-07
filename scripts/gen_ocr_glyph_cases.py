"""Differential oracle generator for app/services/ocr/glyphs.py.

Runs the real Python glyphs module on both PIL-rendered words (lifted from
tests/test_ocr_glyphs.py) and synthetic geometric bitmaps, writing inputs
(base64 PNGs + parameters) and exact Python outputs to
internal/ocr/testdata/glyphs_cases.json.

Usage:
    PYTHONPATH=../supports ../supports/.venv/bin/python scripts/gen_ocr_glyph_cases.py
"""

from __future__ import annotations

import base64
import io
import json
from pathlib import Path

import numpy as np
from PIL import Image, ImageDraw, ImageFont

from app.services.ocr import glyphs

OUT_PATH = Path("internal/ocr/testdata/glyphs_cases.json")

SIZE = 48
PLAIN_WORDS = (
    "2026",
    "1050100",
    "20260417",
    "10102026",
    "NOMOR",
    "INVOICE",
    "KOTA",
    "INFORMASI",
    "tanggal",
    "mulai",
    "total",
    "alamat",
)


def encode_png(arr: np.ndarray) -> str:
    buf = io.BytesIO()
    Image.fromarray(arr.astype(np.uint8), mode="L").save(buf, format="PNG")
    return base64.b64encode(buf.getvalue()).decode("ascii")


def draw_text(text: str, size: int = SIZE) -> np.ndarray:
    font = ImageFont.load_default(size=size)
    left, top, right, bottom = font.getbbox(text)
    image = Image.new("L", (right - left + 60, bottom - top + 60), 255)
    ImageDraw.Draw(image).text((30 - left, 30 - top), text, fill=0, font=font)
    return np.asarray(image)


def shear(picture: np.ndarray, factor: float = 0.2) -> np.ndarray:
    height, width = picture.shape
    out = np.full((height, width + int(height * factor) + 2), 255, dtype=np.uint8)
    for row in range(height):
        shift = int((height - row) * factor)
        out[row, shift : shift + width] = picture[row]
    return out


def mark_spans(picture: np.ndarray) -> list[tuple[int, int]]:
    columns = np.where((picture < 128).any(axis=0))[0]
    spans: list[tuple[int, int]] = []
    start = int(columns[0])
    for a, b in zip(columns, columns[1:], strict=False):
        if int(b) - int(a) > 1:
            spans.append((start, int(a)))
            start = int(b)
    spans.append((start, int(columns[-1])))
    return spans


def draw_ring(canvas: np.ndarray, x: int, y: int, w: int, h: int, thick: int = 4) -> None:
    canvas[y : y + h, x : x + w] = 0
    canvas[y + thick : y + h - thick, x + thick : x + w - thick] = 255


def draw_bar(canvas: np.ndarray, x: int, y: int, w: int, h: int) -> None:
    canvas[y : y + h, x : x + w] = 0


def draw_flagged_one(canvas: np.ndarray, x: int, y: int, w: int, h: int, stem: int = 4) -> None:
    # Vertical stem on right side + left-protruding flag near the top
    sx = x + w - stem
    canvas[y : y + h, sx : sx + stem] = 0
    canvas[y : y + max(4, h // 6), x : sx + stem] = 0


def draw_slashed_zero(canvas: np.ndarray, x: int, y: int, w: int, h: int, thick: int = 4) -> None:
    draw_ring(canvas, x, y, w, h, thick)
    # Horizontal bar splitting the interior hole into 2 holes
    mid = y + h // 2
    canvas[mid - 2 : mid + 2, x : x + w] = 0


def draw_dotted_zero(canvas: np.ndarray, x: int, y: int, w: int, h: int, thick: int = 4) -> None:
    draw_ring(canvas, x, y, w, h, thick)
    cx, cy = x + w // 2, y + h // 2
    half = max(3, h // 8)
    canvas[cy - half : cy + half, cx - half : cx + half] = 0


def synth_word(glyph_kinds: list[str], h: int = 36, pad: int = 12, gap: int = 10) -> np.ndarray:
    widths = {
        "zero": int(h * 0.55),
        "O": int(h * 0.85),
        "slashed0": int(h * 0.65),
        "dotted0": int(h * 0.65),
        "one": int(h * 0.45),
        "stroke": max(5, int(h * 0.18)),
        "square": int(h * 0.90),
    }
    total_w = pad * 2 + sum(widths[k] for k in glyph_kinds) + gap * max(0, len(glyph_kinds) - 1)
    canvas = np.full((h + pad * 2, total_w), 255, dtype=np.uint8)
    cx = pad
    for k in glyph_kinds:
        w = widths[k]
        if k == "zero":
            draw_ring(canvas, cx, pad, w, h, thick=max(2, h // 9))
        elif k == "O":
            draw_ring(canvas, cx, pad, w, h, thick=max(2, h // 9))
        elif k == "slashed0":
            draw_slashed_zero(canvas, cx, pad, w, h, thick=max(2, h // 9))
        elif k == "dotted0":
            draw_dotted_zero(canvas, cx, pad, w, h, thick=max(2, h // 9))
        elif k == "one":
            draw_flagged_one(canvas, cx, pad, w, h, stem=max(2, h // 9))
        elif k == "stroke":
            draw_bar(canvas, cx, pad, w, h)
        elif k == "square":
            draw_bar(canvas, cx, pad, w, h)
        cx += w + gap
    return canvas


def ser_evidence(ev: list[glyphs.Evidence] | None) -> list[dict] | None:
    if ev is None:
        return None
    return [
        {
            "index": item.index,
            "char": item.char,
            "allows": sorted(item.allows) if item.allows is not None else None,
            "why": item.why,
        }
        for item in ev
    ]


def ser_resolution(res: glyphs.Resolution) -> dict:
    return {
        "text": res.text,
        "replaced": [[i, old, new] for i, old, new in res.replaced],
        "doubts": [
            {"index": d.index, "char": d.char, "allows": sorted(d.allows)} for d in res.doubts
        ],
    }


def main() -> None:
    images: dict[str, str] = {}
    img_arrays: dict[str, np.ndarray] = {}

    def put_img(key: str, arr: np.ndarray) -> str:
        if key not in images:
            images[key] = encode_png(arr)
            img_arrays[key] = arr
        return key

    # Build reusable calibration sets (list of [image_key, text])
    cal_specs: dict[str, list[list[str]]] = {}
    cal_objs: dict[str, glyphs.Calibration] = {}

    def register_cal(name: str, items: list[tuple[str, np.ndarray, str]]) -> str:
        spec: list[list[str]] = []
        cal = glyphs.Calibration()
        for img_key, arr, text in items:
            put_img(img_key, arr)
            cal.add(arr, text)
            spec.append([img_key, text])
        cal_specs[name] = spec
        cal_objs[name] = cal
        return name

    for sz in (16, 30, 48, 96):
        register_cal(
            f"page_{sz}",
            [(f"pil_{w}_{sz}", draw_text(w, sz), w) for w in PLAIN_WORDS],
        )

    register_cal(
        "italic_48",
        [(f"pil_shear_{w}_48", shear(draw_text(w, 48)), w) for w in PLAIN_WORDS],
    )
    register_cal(
        "thin_48",
        [("pil_2026_48", draw_text("2026", 48), "2026")],
    )
    register_cal(
        "alike_48",
        [
            (f"pil_{w}_48", draw_text(w, 48), "0" * len(w))
            for w in ("OOOO", "OOOOO", "OOOOOO")
        ]
        + [(f"pil_{w}_48", draw_text(w, 48), w) for w in ("OOOO", "OOOOO", "OOOOOO")],
    )
    register_cal(
        "only_l_48",
        [
            (f"pil_{w}_48", draw_text(w, 48), w)
            for w in ("2026", "1050100", "20260417", "10102026", "total", "alamat", "tanggal", "kapal")
        ],
    )
    register_cal(
        "only_i_48",
        [
            (f"pil_{w}_48", draw_text(w, 48), w)
            for w in ("2026", "1050100", "20260417", "10102026", "INVOICE", "INFORMASI", "ISTIRAHAT")
        ],
    )
    register_cal(
        "synth_36",
        [
            ("synth_0000_36", synth_word(["zero", "zero", "zero", "zero"], 36), "0000"),
            ("synth_1111_36", synth_word(["one", "one", "one", "one"], 36), "1111"),
            ("synth_OOOO_36", synth_word(["O", "O", "O", "O"], 36), "OOOO"),
            ("synth_IIII_36", synth_word(["stroke", "stroke", "stroke", "stroke"], 36), "IIII"),
            ("synth_llll_36", synth_word(["stroke", "stroke", "stroke", "stroke"], 36), "llll"),
        ],
    )
    register_cal(
        "synth_small_14",
        [
            ("synth_0000_14", synth_word(["zero", "zero", "zero", "zero"], 14, pad=6, gap=6), "0000"),
            ("synth_1111_14", synth_word(["one", "one", "one", "one"], 14, pad=6, gap=6), "1111"),
            ("synth_OOOO_14", synth_word(["O", "O", "O", "O"], 14, pad=6, gap=6), "OOOO"),
            ("synth_IIII_14", synth_word(["stroke", "stroke", "stroke", "stroke"], 14, pad=6, gap=6), "IIII"),
            ("synth_llll_14", synth_word(["stroke", "stroke", "stroke", "stroke"], 14, pad=6, gap=6), "llll"),
        ],
    )

    # 1. Calibration.add cases
    add_cases: list[dict] = []

    def add_cal_case(name: str, img_key: str, arr: np.ndarray, text: str) -> None:
        put_img(img_key, arr)
        cal = glyphs.Calibration()
        kept = cal.add(arr, text)
        add_cases.append({"name": name, "image": img_key, "text": text, "kept": kept})

    for name, text in [
        ("mixed_code", "RC-BSO0-109"),
        ("too_short_upper", "NO"),
        ("three_upper", "OOO"),
        ("three_lower", "ooo"),
        ("four_digits_2026", "2026"),
        ("digits_1050100", "1050100"),
        ("date_slash", "12/10/2026"),
        ("amount_dots", "1.250.000"),
        ("ordinary_olahan", "Olahan"),
        ("ordinary_alamat", "Alamat"),
        ("prefix_letters_digits", "Rp1250"),
        ("digits_around_letters", "10AB02"),
        ("leading_sep", "/102026"),
        ("trailing_sep", "102026-"),
        ("three_digits", "100"),
        ("no_confusable_digits", "23456"),
        ("no_confusable_word", "KARTU"),
        ("empty_text", ""),
    ]:
        arr = draw_text(text if text else "2026", 48)
        add_cal_case(name, f"pil_{text or 'empty'}_48", arr, text)

    add_cal_case(
        "blank_image",
        "blank_80x400",
        np.full((80, 400), 255, dtype=np.uint8),
        "2026",
    )
    add_cal_case(
        "slashed_zero_skipped",
        "synth_slashed_0000",
        synth_word(["slashed0", "slashed0", "slashed0", "slashed0"], 36),
        "0000",
    )
    add_cal_case(
        "dotted_zero_skipped",
        "synth_dotted_0000",
        synth_word(["dotted0", "dotted0", "dotted0", "dotted0"], 36),
        "0000",
    )
    add_cal_case(
        "small_16px_upscaled",
        "pil_2026_16",
        draw_text("2026", 16),
        "2026",
    )

    # 2. Inspect + Resolve cases
    inspect_cases: list[dict] = []

    def add_inspect_case(
        name: str,
        img_key: str,
        arr: np.ndarray,
        text: str,
        cal_name: str | None,
    ) -> None:
        put_img(img_key, arr)
        cal = cal_objs[cal_name] if cal_name is not None else None
        ev = glyphs.inspect(arr, text, calibration=cal)
        res = glyphs.resolve(text, ev)
        inspect_cases.append(
            {
                "name": name,
                "image": img_key,
                "text": text,
                "calibration": cal_name,
                "evidence": ser_evidence(ev),
                "resolution": ser_resolution(res),
            }
        )

    # Core PIL cases from test_ocr_glyphs.py
    add_inspect_case("zero_between_digits", "pil_4205839_48", draw_text("4205839", 48), "4205839", "page_48")
    add_inspect_case("o_between_digits", "pil_42O5839_48", draw_text("42O5839", 48), "42O5839", "page_48")
    add_inspect_case("mixed_code_RC_BSO0", "pil_RC-BSO0-2958_48", draw_text("RC-BSO0-2958", 48), "RC-BSO0-2958", "page_48")
    add_inspect_case("book_word", "pil_BOOK_48", draw_text("BOOK", 48), "BOOK", "page_48")

    for sz in (16, 30, 48, 96):
        add_inspect_case(f"zero_size_{sz}", f"pil_4205839_{sz}", draw_text("4205839", sz), "4205839", f"page_{sz}")
        add_inspect_case(f"o_size_{sz}", f"pil_42O5839_{sz}", draw_text("42O5839", sz), "42O5839", f"page_{sz}")

    add_inspect_case("zero_no_cal", "pil_4205839_48", draw_text("4205839", 48), "4205839", None)
    add_inspect_case("o_no_cal", "pil_42O5839_48", draw_text("42O5839", 48), "42O5839", None)
    add_inspect_case("size_mismatch_48_vs_96", "pil_4205839_48", draw_text("4205839", 48), "4205839", "page_96")
    add_inspect_case("thin_cal", "pil_4205839_48", draw_text("4205839", 48), "4205839", "thin_48")
    add_inspect_case("alike_cal_zero", "pil_4205839_48", draw_text("4205839", 48), "4205839", "alike_48")
    add_inspect_case("alike_cal_o", "pil_42O5839_48", draw_text("42O5839", 48), "42O5839", "alike_48")

    # Dotted zero (real dot inside 0)
    dot_pic = draw_text("4205839", 48).copy()
    left, right = mark_spans(dot_pic)[2]
    rows = np.where((dot_pic[:, left : right + 1] < 128).any(axis=1))[0]
    y, x = (int(rows.min()) + int(rows.max())) // 2, (left + right) // 2
    half = max(3, (int(rows.max()) - int(rows.min())) // 6)
    dot_pic[y - half : y + half, x - half : x + half] = 0
    add_inspect_case("dotted_zero_no_cal", "pil_4205839_dot_48", dot_pic, "4205839", None)

    # Speck inside O (3x3 dust)
    speck_pic = draw_text("42O5839", 48).copy()
    left, right = mark_spans(speck_pic)[2]
    rows = np.where((speck_pic[:, left : right + 1] < 128).any(axis=1))[0]
    y, x = (int(rows.min()) + int(rows.max())) // 2, (left + right) // 2
    speck_pic[y - 1 : y + 2, x - 1 : x + 2] = 0
    add_inspect_case("speck_inside_o", "pil_42O5839_speck_48", speck_pic, "42O5839", "page_48")

    # Dust grain between characters (2x2)
    dust_pic = draw_text("4205839", 48).copy()
    spans = mark_spans(dust_pic)
    gap = (spans[2][1] + spans[3][0]) // 2
    top = int(np.where((dust_pic < 128).any(axis=1))[0].min())
    dust_pic[top + 3 : top + 5, gap : gap + 2] = 0
    add_inspect_case("dust_between_chars", "pil_4205839_dust_48", dust_pic, "4205839", "page_48")

    # Strokes: 1, I, l
    add_inspect_case("one_vs_I", "pil_A1B2C3_48", draw_text("A1B2C3", 48), "A1B2C3", "page_48")
    add_inspect_case("capital_I_stroke", "pil_AIB2C3_48", draw_text("AIB2C3", 48), "AIB2C3", "page_48")
    add_inspect_case("small_l_stroke", "pil_AlB2C3_48", draw_text("AlB2C3", 48), "AlB2C3", "page_48")
    add_inspect_case("stroke_one_no_cal", "pil_A1B2C3_48", draw_text("A1B2C3", 48), "A1B2C3", None)
    add_inspect_case("stroke_I_no_cal", "pil_AIB2C3_48", draw_text("AIB2C3", 48), "AIB2C3", None)
    add_inspect_case("italic_I", "pil_shear_AIB2C3_48", shear(draw_text("AIB2C3", 48)), "AIB2C3", "italic_48")
    add_inspect_case("only_l_cal_one", "pil_A1B2C3_48", draw_text("A1B2C3", 48), "A1B2C3", "only_l_48")
    add_inspect_case("only_l_cal_I", "pil_AIB2C3_48", draw_text("AIB2C3", 48), "AIB2C3", "only_l_48")
    add_inspect_case("only_i_cal_one", "pil_A1B2C3_48", draw_text("A1B2C3", 48), "A1B2C3", "only_i_48")
    add_inspect_case("only_i_cal_l", "pil_AlB2C3_48", draw_text("AlB2C3", 48), "AlB2C3", "only_i_48")

    # Refusals / edge cases
    add_inspect_case("no_confusable", "pil_ABC-249_48", draw_text("ABC-249", 48), "ABC-249", "page_48")
    add_inspect_case("mark_count_mismatch", "pil_4205839_48", draw_text("4205839", 48), "42058", "page_48")

    frag_pic = draw_text("4205839", 48).copy()
    left, right = mark_spans(frag_pic)[3]
    rows = np.where((frag_pic[:, left : right + 1] < 128).any(axis=1))[0]
    frag_pic[:, left : right + 1] = 255
    frag_pic[int(rows.min()) : int(rows.min()) + 6, left : left + 6] = 0
    add_inspect_case("fragment_implausible", "pil_4205839_frag_48", frag_pic, "4205839", "page_48")

    add_inspect_case("two_piece_char_i", "pil_4i05839_48", draw_text("4i05839", 48), "4i05839", "page_48")
    add_inspect_case("blank_picture", "blank_80x400", np.full((80, 400), 255, dtype=np.uint8), "4205839", "page_48")
    add_inspect_case("all_black_picture", "black_80x400", np.zeros((80, 400), dtype=np.uint8), "4205839", "page_48")
    add_inspect_case("light_on_dark", "pil_4205839_inv_48", 255 - draw_text("4205839", 48), "4205839", "page_48")

    # Misread -> resolve cases
    add_inspect_case("misread_O_as_0", "pil_42O5839_48", draw_text("42O5839", 48), "4205839", "page_48")
    add_inspect_case("misread_I_as_1", "pil_AIB2C3_48", draw_text("AIB2C3", 48), "A1B2C3", "page_48")
    add_inspect_case("misread_1_as_I", "pil_A1B2C3_48", draw_text("A1B2C3", 48), "AIB2C3", "page_48")
    add_inspect_case("misread_0_as_O", "pil_4205839_48", draw_text("4205839", 48), "42O5839", "page_48")

    # Synthetic bitmap cases (exercising every branch directly)
    add_inspect_case(
        "synth_0O1I_correct",
        "synth_0O1I_36",
        synth_word(["zero", "O", "one", "stroke"], 36),
        "0O1I",
        "synth_36",
    )
    add_inspect_case(
        "synth_0O1I_all_misread",
        "synth_0O1I_36",
        synth_word(["zero", "O", "one", "stroke"], 36),
        "O0I1",
        "synth_36",
    )
    add_inspect_case(
        "synth_slashed_zero_read_as_O",
        "synth_slashed_one_36",
        synth_word(["slashed0", "one"], 36),
        "O1",
        None,
    )
    add_inspect_case(
        "synth_dotted_zero_read_as_O",
        "synth_dotted_one_36",
        synth_word(["dotted0", "one"], 36),
        "O1",
        None,
    )
    add_inspect_case(
        "synth_neither_round_nor_stroke",
        "synth_square_0_36",
        synth_word(["square", "zero"], 36),
        "O0",
        "synth_36",
    )
    add_inspect_case(
        "synth_small_14px_upscaled",
        "synth_0O1I_14",
        synth_word(["zero", "O", "one", "stroke"], 14, pad=6, gap=6),
        "O0I1",
        "synth_small_14",
    )
    add_inspect_case(
        "synth_light_on_dark",
        "synth_0O1I_36_inv",
        255 - synth_word(["zero", "O", "one", "stroke"], 36),
        "O0I1",
        "synth_36",
    )

    # 3. Pure Resolve unit cases (including test_ocr_fields_glyphs.py scenarios)
    resolve_cases: list[dict] = []

    def add_resolve_case(name: str, text: str, ev: list[glyphs.Evidence] | None) -> None:
        res = glyphs.resolve(text, ev)
        resolve_cases.append(
            {
                "name": name,
                "text": text,
                "evidence": ser_evidence(ev),
                "resolution": ser_resolution(res),
            }
        )

    add_resolve_case("none_evidence", "BOOK", None)
    add_resolve_case("empty_evidence", "KTR/211/X1/2026", [])
    add_resolve_case(
        "rc_bsoo_second_o_is_zero",
        "RC-BSOO-109",
        [
            glyphs.Evidence(5, "O", frozenset({"O"}), "test"),
            glyphs.Evidence(6, "O", frozenset({"0"}), "test"),
        ],
    )
    add_resolve_case(
        "rc_bso0_agrees",
        "RC-BSO0-109",
        [
            glyphs.Evidence(6, "0", frozenset({"0"}), "test"),
            glyphs.Evidence(5, "O", frozenset({"O"}), "test"),
        ],
    )
    add_resolve_case(
        "ktr1_doubt_I_l",
        "KTR1-2026",
        [glyphs.Evidence(3, "1", frozenset({"I", "l"}), "test")],
    )
    add_resolve_case(
        "roman_month_x1_confirmed_one",
        "KTR/211/X1/2026",
        [glyphs.Evidence(9, "1", frozenset({"1"}), "test")],
    )
    add_resolve_case(
        "roman_month_xi_allows_Il_agrees",
        "KTR/211/XI/2026",
        [glyphs.Evidence(9, "I", frozenset({"I", "l"}), "test")],
    )
    add_resolve_case(
        "roman_month_x1_allows_1l_agrees",
        "KTR/211/X1/2026",
        [glyphs.Evidence(9, "1", frozenset({"1", "l"}), "test")],
    )
    add_resolve_case(
        "allows_none_ignored",
        "4205839",
        [glyphs.Evidence(2, "0", None, "not_shown_by_the_page")],
    )
    add_resolve_case(
        "multi_replace_and_doubt",
        "O1I0",
        [
            glyphs.Evidence(0, "O", frozenset({"0"}), "test"),
            glyphs.Evidence(1, "1", frozenset({"I", "l"}), "test"),
            glyphs.Evidence(2, "I", frozenset({"1"}), "test"),
            glyphs.Evidence(3, "0", None, "not_shown_by_the_page"),
        ],
    )
    add_resolve_case(
        "unicode_index_replace",
        "№-O1",
        [glyphs.Evidence(2, "O", frozenset({"0"}), "test")],
    )

    OUT_PATH.parent.mkdir(parents=True, exist_ok=True)
    payload = {
        "images": images,
        "calibrations": cal_specs,
        "add_cases": add_cases,
        "inspect_cases": inspect_cases,
        "resolve_cases": resolve_cases,
    }
    OUT_PATH.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    print(
        f"Wrote {OUT_PATH}: {len(images)} images, {len(cal_specs)} calibrations, "
        f"{len(add_cases)} add_cases, {len(inspect_cases)} inspect_cases, "
        f"{len(resolve_cases)} resolve_cases"
    )


if __name__ == "__main__":
    main()
