#!/usr/bin/env python3
"""Generate differential golden test cases from the Python baseline for:
- app.services.ocr.fields.lexicon -> internal/fields/testdata/lexicon_cases.json
- app.services.ocr.types, layout, fields.document, fields.results -> internal/fields/testdata/document_cases.json

Run from repo root:
    PYTHONPATH=../supports ../supports/.venv/bin/python scripts/gen_fields_document_cases.py
"""

from __future__ import annotations

import json
import math
from pathlib import Path
from typing import Any

from app.services.ocr import layout as ocr_layout
from app.services.ocr.fields import document as doc_mod
from app.services.ocr.fields import lexicon as lex_mod
from app.services.ocr.fields import results as res_mod
from app.services.ocr.types import Box, Line, Page, RawWord, Word
from tests.ocr_layouts import form, page_of

OUT_DIR = Path("internal/fields/testdata")
OUT_DIR.mkdir(parents=True, exist_ok=True)


def ser_box(b: Box | None) -> dict[str, float] | None:
    if b is None:
        return None
    return {"x": b.x, "y": b.y, "width": b.width, "height": b.height}


def ser_ref(r: doc_mod.Ref | None) -> dict[str, int] | None:
    if r is None:
        return None
    return {"page": r.page, "line": r.line, "start": r.start, "end": r.end}


def ser_word(w: Word) -> dict[str, Any]:
    return {
        "index": w.index,
        "text": w.text,
        "confidence": w.confidence,
        "box": ser_box(w.box),
    }


def ser_line(l: Line) -> dict[str, Any]:
    return {
        "index": l.index,
        "text": l.text,
        "confidence": l.confidence,
        "box": ser_box(l.box),
        "words": [ser_word(w) for w in l.words],
    }


def ser_page(p: Page) -> dict[str, Any]:
    return {
        "page": p.page,
        "method": p.method,
        "status": p.status,
        "text": p.text,
        "confidence": p.confidence,
        "lines": [ser_line(l) for l in p.lines],
        "warnings": list(p.warnings),
        "rotation_applied": p.rotation_applied,
    }


def ser_label(lbl: doc_mod.Label, dm: doc_mod.DocumentModel) -> dict[str, Any]:
    return {
        "text": lbl.text,
        "kind": lbl.kind,
        "segment_ref": ser_ref(lbl.segment.ref),
        "inline": ser_ref(lbl.inline),
        "inline_text": dm.text_of(lbl.inline) if lbl.inline is not None else None,
        "stands_as_label": dm.stands_as_label(lbl),
        "values_right": [ser_ref(r) for r in dm.values_right(lbl)],
        "values_right_texts": [dm.text_of(r) for r in dm.values_right(lbl)],
        "values_below": [ser_ref(r) for r in dm.values_below(lbl)],
        "values_below_texts": [dm.text_of(r) for r in dm.values_below(lbl)],
        "headings_above": dm.headings_above(lbl),
    }


def generate_lexicon_cases() -> dict[str, Any]:
    # 1. phrase_tokens cases (from tests/test_ocr_fields_lexicon.py + Unicode / edge cases)
    phrases = [
        "Date of Birth",
        "tempat_lahir",
        "dateOfBirth",
        "TTL",
        "DOB",
        "dob_date",
        "Nama Lengkap",
        "Full Name",
        "Official Complete Name",
        "Sub Total",
        "Sub-Total",
        "Sub_Total",
        "SUB\u00a0TOTAL",
        "E-Mail",
        "e mail",
        "E\u2003mail",
        "Service 5%",
        "Tax (11%)",
        "PB1 10 %",
        "PPN 11,5%",
        "Service ٥%",  # Arabic-Indic digit
        "Alamat 2",
        "No. HP",
        "Phone Number",
        "Tempat/Tgl Lahir",
        "Company / Instansi",
        "Café Résumé naïve",
        "ﬁle ﬂow ﬀ",  # ligatures
        "Straße GROSS\u1e9e",  # ß and ẞ -> ss
        "İSTANBUL",  # U+0130 -> i
        "Ｎａｍａ\u3000Ｌｅｎｇｋａｐ",  # fullwidth + ideographic space
        "a1B2C3def",
        "ABCdefGHI",
        "   ",
        "",
        "yang dan atau of the in on at",
        "jumlah total jml",
        "from to",
        "e\u0301mail",  # decomposed combining accent
        "T\u00b2 2\u00b9",  # superscripts
        "ſubtotal",  # long s U+017F
    ]
    phrase_token_cases = []
    for p in phrases:
        toks = lex_mod.phrase_tokens(p)
        phrase_token_cases.append(
            {
                "phrase": p,
                "tokens": [
                    {
                        "text": t.text,
                        "concepts": list(t.concepts),
                        "weight": t.weight,
                        "words": sorted(t.words),
                    }
                    for t in toks
                ],
            }
        )

    # 2. similarity, coverage, label_coverage, covered_by, remainder pairs
    pairs = [
        # Lifted directly from tests/test_ocr_fields_lexicon.py
        ("tempat_lahir", "Tempat Lahir"),
        ("tempat_lahir", "Place of Birth"),
        ("tempat_lahir", "Tempat Kelahiran"),
        ("tempat_lahir", "Tempat/Tgl Lahir"),
        ("tanggal_lahir", "Tempat/Tgl Lahir"),
        ("tanggal_lahir", "TTL"),
        ("tanggal_lahir", "Date of Birth"),
        ("tanggal_lahir", "DOB"),
        ("tanggal_lahir", "Birth Date"),
        ("tanggal_lahir", "Tanggal Faktur"),
        ("tanggal_lahir", "Nama"),
        ("umur", "Usia"),
        ("umur", "Age"),
        ("name", "Nama"),
        ("name", "Full Name"),
        ("name", "Nama Lengkap"),
        ("name", "Nama Perusahaan"),
        ("grand_total", "Grand Total"),
        ("grand_total", "Total"),
        ("grand_total", "Subtotal"),
        ("dateOfBirth", "Tanggal Lahir"),
        ("alamat", "Address"),
        ("nomor_telepon", "No. HP"),
        ("nomor_telepon", "Phone Number"),
        ("tempat_lahir", "Tempat Lahlr"),
        ("tanggal", "Tangga1"),
        ("nama", "jama"),
        ("no", "na"),
        ("grand_total", "Alamat Pengiriman"),
        ("umur", ""),
        ("", "Nama"),
        ("tanggal_lahir", "lahir di Bandung pada tanggal"),
        ("tanggal_lahir", "lahir di Bandung"),
        ("tanggal_lahir", "tidak ada hubungannya"),
        ("service", "Service 5%"),
        ("tax", "Tax (11%)"),
        ("pb1", "PB1 10 %"),
        ("ppn", "PPN 11,5%"),
        ("alamat", "Alamat 2"),
        ("company", "Company / Instansi"),
        ("ticket_number", "Ticket No. / No. Tiket"),
        ("attendee", "Attendee / Peserta"),
        ("sender name", "Name"),
        ("receiver phone", "Phone"),
        ("name", "Name"),
        # Additional edge & Unicode cases
        ("dose", "vaccine dose"),
        ("batch", "Batch No."),
        ("invoice_date", "Tanggal"),
        ("subtotal", "Sub-Total"),
        ("email", "E-Mail"),
        ("email", "e mail"),
        ("alamat", "Alamat\u0301"),
        ("perusahaan", "Perusahan"),  # 10 chars, 1 deletion -> edit dist 1 <= 2
        ("perusahaan", "Perusahn"),  # 10 vs 8, edit dist 2 <= 2
        ("perusahaan", "Perusah"),  # 10 vs 7, edit dist 3 > 2
        ("tanggal", "Tangga"),  # 7 vs 6, edit dist 1 <= 1
        ("tanggal", "Tangg"),  # 7 vs 5, edit dist 2 > 1 (max len 7 < 8)
        ("kewarganegaraan", "kewarganegaran"),  # long word edit 1
        ("kewarganegaraan", "kewargnegarn"),  # long word edit 3 > 2
        ("nama_lengkap", "Nama"),
        ("nama_lengkap", "Nama Lengkap"),
        ("sender_name", "Sender / Pengirim Name"),
        ("company", "Company\u00a0/\u00a0Instansi"),
        ("strasse", "Straße"),
        ("nama", "Ｎａｍａ"),
        ("total_jumlah", "Total"),
        ("qty", "Total"),  # jumlah overlaps both qty and total? qty->jumlah, total->total; no direct overlap
        ("jumlah", "Total"),  # jumlah has concepts (jumlah, total)
        ("receiver_name", "To Name"),
        ("sender_name", "From Name"),
        ("start_date", "From Date"),
        ("end_date", "Until Date"),
        ("lahir", "blrh"),  # 4 chars < 5 -> no fuzzy
        ("lahir", "blrtg"),  # 5 chars, birth vs blrtg dist 2 > 1
        ("lahir", "blrth"),  # 5 chars, birth vs blrth dist 1 <= 1 (asymmetric via a.words!)
        ("blrth", "lahir"),  # reverse: blrth.words={blrth} vs lahir -> False!
    ]
    pair_cases = []
    for a, b in pairs:
        pair_cases.append(
            {
                "a": a,
                "b": b,
                "similarity": lex_mod.similarity(a, b),
                "coverage": lex_mod.coverage(a, b),
                "label_coverage": lex_mod.label_coverage(a, b),
                "covered_by": lex_mod.covered_by(a, b),
                "remainder": lex_mod.remainder(a, b),
            }
        )

    # 3. alternatives cases
    alt_inputs = [
        "Tempat/Tgl Lahir",
        "Company / Instansi",
        "Ticket No. / No. Tiket",
        "A / B / C",
        "A  /  ",
        " / B",
        "A\u00a0/\u2003B",
        "Single",
        "",
        "A/ B",
        "A /B",
    ]
    alt_cases = [{"input": s, "alternatives": lex_mod.alternatives(s)} for s in alt_inputs]

    # 4. is_telephone_field cases
    tel_inputs = [
        "phone",
        "no_hp",
        "receiver_phone",
        "whatsapp",
        "wa_number",
        "fax",
        "faks_kantor",
        "telepon",
        "telp",
        "mobile_no",
        "handphone",
        "ponsel",
        "email",
        "nama",
        "alamat",
        "hp_model",
        "",
    ]
    tel_cases = [{"field_name": s, "is_telephone": lex_mod.is_telephone_field(s)} for s in tel_inputs]

    return {
        "phrase_tokens": phrase_token_cases,
        "pairs": pair_cases,
        "alternatives": alt_cases,
        "telephone": tel_cases,
    }


def eval_doc_scenario(
    name: str,
    pages: list[Page],
    *,
    extra_refs: list[doc_mod.Ref] | None = None,
    dash_fields: list[str] | None = None,
    continuation_refs: list[dict[str, Any]] | None = None,
    level_box: tuple[int, Box] | None = None,
) -> dict[str, Any]:
    dm = doc_mod.DocumentModel.from_pages(pages)
    page_nums = dm.page_numbers()

    # Rows per page
    rows_out: dict[str, list[dict[str, Any]]] = {}
    page_metrics: dict[str, dict[str, Any]] = {}
    for p in page_nums:
        rows = dm.rows(p)
        rows_out[str(p)] = [
            {
                "index": r.index,
                "top": r.top,
                "bottom": r.bottom,
                "center": r.center,
                "segments": [
                    {
                        "page": s.page,
                        "line": s.line,
                        "index": s.index,
                        "start": s.start,
                        "end": s.end,
                        "text": s.text,
                        "box": ser_box(s.box),
                        "row": s.row,
                    }
                    for s in r.segments
                ],
            }
            for r in rows
        ]
        page_metrics[str(p)] = {
            "method": dm.method(p),
            "slope": dm.slope(p),
            "pitch": dm.pitch(p),
            "text_height": dm.text_height(p),
        }

    # Lines & segments
    lines_out = [
        {
            "page": l.page,
            "index": l.index,
            "text": l.text,
            "box": ser_box(l.box),
            "confidence": l.confidence,
            "segments": [
                {
                    "index": s.index,
                    "start": s.start,
                    "end": s.end,
                    "text": s.text,
                    "box": ser_box(s.box),
                    "row": s.row,
                    "labels_in": (
                        {
                            "text": li.text,
                            "kind": li.kind,
                            "inline": ser_ref(li.inline),
                        }
                        if (li := dm.labels_in(s)) is not None
                        else None
                    ),
                }
                for s in l.segments
            ],
        }
        for l in dm.lines
    ]

    labels_strict = [ser_label(lbl, dm) for lbl in dm.labels(include_bare=False)]
    labels_bare = [ser_label(lbl, dm) for lbl in dm.labels(include_bare=True)]

    dash_out = None
    if dash_fields is not None:
        allowed = set(dash_fields)

        def names_a_field(text: str) -> bool:
            return any(lex_mod.similarity(f, text) >= 0.5 for f in allowed)

        dash_out = {
            "fields": dash_fields,
            "labels": [ser_label(lbl, dm) for lbl in dm.dash_labels(names_a_field)],
        }

    refs_out = []
    for ref in extra_refs or []:
        seg = dm.segment_at(ref)
        refs_out.append(
            {
                "ref": ser_ref(ref),
                "text_of": dm.text_of(ref),
                "box_of": ser_box(dm.box_of(ref)),
                "confidence_of": dm.confidence_of(ref),
                "min_confidence_of": dm.min_confidence_of(ref),
                "segment_at_text": seg.text if seg is not None else None,
            }
        )

    cont_out = []
    for cspec in continuation_refs or []:
        ref = cspec["ref"]
        stop_texts = set(cspec.get("stop_texts", []))
        max_lines = cspec.get("max_lines", 3)
        res = dm.continuation_after(ref, lambda t, st=stop_texts: t in st, max_lines=max_lines)
        cont_out.append(
            {
                "ref": ser_ref(ref),
                "stop_texts": sorted(stop_texts),
                "max_lines": max_lines,
                "result": [ser_ref(r) for r in res],
                "texts": [dm.text_of(r) for r in res],
            }
        )

    level_out = None
    if level_box is not None:
        lp, lb = level_box
        level_out = {
            "page": lp,
            "box": ser_box(lb),
            "level": dm.level_of(lp, lb),
        }

    return {
        "name": name,
        "pages": [ser_page(p) for p in pages],
        "character_count": dm.character_count(),
        "page_numbers": page_nums,
        "page_metrics": page_metrics,
        "lines": lines_out,
        "rows": rows_out,
        "labels_strict": labels_strict,
        "labels_bare": labels_bare,
        "dash": dash_out,
        "refs": refs_out,
        "continuations": cont_out,
        "level_of": level_out,
    }


def generate_document_cases() -> dict[str, Any]:
    # 1. Box cases
    box_clamped_inputs = [
        (0.1, 0.2, 0.3, 0.4),
        (-0.1, -0.2, 0.5, 0.5),
        (0.8, 0.8, 0.5, 0.5),
        (1.1, 0.2, 0.3, 0.3),
        (0.2, 0.2, 0.0, 0.3),
        (0.2, 0.2, 0.3, -0.1),
        (0.1234565, 0.2675, 0.0000005, 0.0000015),
        (0.0, 0.0, 1.0, 1.0),
    ]
    box_clamped_cases = [
        {"args": list(a), "result": ser_box(Box.clamped(*a))} for a in box_clamped_inputs
    ]
    box_pixels_inputs = [
        (10, 20, 100, 50, 1000, 2000),
        (-5, 0, 100, 50, 1000, 2000),
        (10, 20, 100, 50, 0, 2000),
        (10, 20, 100, 50, 1000, -1),
        (950, 1950, 200, 200, 1000, 2000),
    ]
    box_pixels_cases = [
        {"args": list(a), "result": ser_box(Box.from_pixels(*a))} for a in box_pixels_inputs
    ]
    box_union_cases = [
        {
            "a": ser_box(Box(0.1, 0.2, 0.2, 0.1)),
            "b": ser_box(Box(0.25, 0.15, 0.3, 0.2)),
            "result": ser_box(Box(0.1, 0.2, 0.2, 0.1).union(Box(0.25, 0.15, 0.3, 0.2))),
        },
        {
            "a": ser_box(Box(0.123456, 0.234567, 0.111111, 0.055555)),
            "b": ser_box(Box(0.333333, 0.200001, 0.222222, 0.099999)),
            "result": ser_box(
                Box(0.123456, 0.234567, 0.111111, 0.055555).union(
                    Box(0.333333, 0.200001, 0.222222, 0.099999)
                )
            ),
        },
    ]

    # 2. Layout cases (lines_from_raw, renumber, mean_confidence)
    raw_words = [
        RawWord("Nama", 0.95, 80, 60, 44, 16, (1, 1, 1)),
        RawWord(":", 0.91, 130, 60, 10, 16, (1, 1, 1)),
        RawWord("Budi", 0.98, 200, 60, 44, 16, (1, 1, 1)),
        RawWord("Alamat", None, 80, 100, 60, 16, (1, 1, 2)),
        RawWord("Bandung", 0.87654, 200, 100, 70, 16, (1, 1, 2)),
        # Non-consecutive repeat of (1, 1, 1) -> groupby keeps as a new line!
        RawWord("Catatan", 0.75, 80, 140, 70, 16, (1, 1, 1)),
    ]
    layout_lines_with = ocr_layout.lines_from_raw(raw_words, 1000, 1000, with_words=True)
    layout_lines_without = ocr_layout.lines_from_raw(raw_words, 1000, 1000, with_words=False)
    renumber_input = [
        Line(0, "bottom", None, Box(0.1, 0.8, 0.2, 0.02), []),
        Line(1, "unboxed", None, None, []),
        Line(2, "top-right", None, Box(0.5, 0.1, 0.2, 0.02), []),
        Line(3, "top-left", None, Box(0.1, 0.1, 0.2, 0.02), []),
    ]
    renumbered = ocr_layout.renumber([Line(l.index, l.text, l.confidence, l.box, list(l.words)) for l in renumber_input])
    layout_case = {
        "page_w": 1000,
        "page_h": 1000,
        "raw_words": [
            {
                "text": w.text,
                "confidence": w.confidence,
                "left": w.left,
                "top": w.top,
                "width": w.width,
                "height": w.height,
                "group": list(w.group),
            }
            for w in raw_words
        ],
        "lines_with_words": [ser_line(l) for l in layout_lines_with],
        "lines_without_words": [ser_line(l) for l in layout_lines_without],
        "renumber_input": [ser_line(l) for l in renumber_input],
        "renumbered": [ser_line(l) for l in renumbered],
        "mean_confidences": [
            {"values": [], "result": ocr_layout.mean_confidence([])},
            {"values": [None, None], "result": ocr_layout.mean_confidence([None, None])},
            {"values": [0.95, None, 0.91], "result": ocr_layout.mean_confidence([0.95, None, 0.91])},
            {"values": [0.12345, 0.54321], "result": ocr_layout.mean_confidence([0.12345, 0.54321])},
        ],
    }

    # 3. Direct separator / helper cases (all cases from test_ocr_fields_separators.py + edge cases)
    sep_strings = [
        ": Wahyu Utami",
        ":Wahyu Utami",
        "= Wahyu Utami",
        "- Wahyu Utami",
        "-- Wahyu Utami",
        "--- Wahyu Utami",
        ":- Wahyu Utami",
        ": - Wahyu Utami",
        ":: Wahyu Utami",
        ":= Wahyu Utami",
        "： Wahyu Utami",
        "：Wahyu Utami",
        ".......... : Wahyu Utami",
        "........ Wahyu Utami",
        "··· : Wahyu Utami",
        "…… : Wahyu Utami",
        ".. Wahyu Utami",
        ": -5",
        "-5",
        "- 5",
        ": - 5",
        ": +62 812-3456-7890",
        ": (021) 555-1234",
        ": #A-12",
        ": 08:30",
        ": Batam - Tanjung Pinang",
        ": Jl. Merdeka No. 5",
        ": Batam: Tanjung Pinang",
        "— Wahyu",
        "– Wahyu",
        "–",
        "-",
        "- ",
        " - ",
        ": -",
        ": --abc",
        ": - -abc",
        "\u00a0:\u2003Wahyu",
        "   ",
        "",
        ":",
        ":::",
        ".....",
    ]
    separator_cases = [
        {
            "text": s,
            "value_offset": doc_mod._value_offset(s),
            "remainder": s[doc_mod._value_offset(s) :],
            "clean_label": doc_mod._clean_label(s),
        }
        for s in sep_strings
    ]
    label_check_strings = [
        "Nama",
        "Nama ..........",
        "No.",
        "Jl.",
        "Nama ···",
        "Nama ………",
        "SEAT",
        "BOARDING TIME",
        "ONE TWO THREE FOUR",
        "ONE TWO THREE FOUR FIVE",
        "ONE TWO THREE FOUR FIVE SIX",
        "ONE TWO THREE FOUR FIVE SIX SEVEN",
        "A" * 60,
        "A" * 61,
        "é" * 60,  # 60 runes, 120 bytes!
        "é" * 61,
        "MAß",  # ß.upper() == SS != ß
        "12345",
        "---",
        "SEAT 1",
        "SEAT²",  # superscript 2: isdigit() == True in Python!
        "中文标题",
        "  ",
        "",
    ]
    label_check_cases = [
        {
            "text": s,
            "clean_label": doc_mod._clean_label(s),
            "plausible_label": doc_mod._plausible_label(s),
            "is_caption": doc_mod._is_caption(s),
        }
        for s in label_check_strings
    ]

    # 4. Full DocumentModel scenarios (from test_ocr_fields_document.py, labels.py, separators.py, + edge cases)
    scenarios: list[dict[str, Any]] = []

    # Doc test 1: column gap segmentation
    scenarios.append(
        eval_doc_scenario(
            "column_gap_segments",
            [page_of([[(0.08, "Nama Lengkap :"), (0.40, "ANDI PRATAMA")]])],
        )
    )

    # Doc test 2: ordinary spacing stays one segment
    scenarios.append(
        eval_doc_scenario(
            "ordinary_spacing_single_segment",
            [page_of([[(0.08, "Jl. Merdeka No. 12 Bandung")]])],
        )
    )

    # Doc test 3: separate lines at same height share one visual row
    scenarios.append(
        eval_doc_scenario(
            "separate_lines_same_visual_row",
            [page_of([[(0.08, "Nama :")], [(0.40, "ANDI")]], pitch=0.0)],
        )
    )

    # Doc test 4: multi-row form
    scenarios.append(
        eval_doc_scenario(
            "multi_row_form",
            [page_of(form(("Nama", "ANDI"), ("Alamat", "Jl. Mawar")))],
            level_box=(1, Box(0.08, 0.06, 0.1, 0.016)),
        )
    )

    # Doc test 5: evidence refs (valid, out-of-range, missing page/line, multi-word box, confidence)
    p_ev = page_of([[(0.08, "Tanggal Lahir : 14 Mei 1990")]], confidence=0.92)
    p_ev.lines[0].words[0].confidence = 0.85
    p_ev.lines[0].words[-1].confidence = 0.99
    scenarios.append(
        eval_doc_scenario(
            "evidence_refs_and_bounds",
            [p_ev],
            extra_refs=[
                doc_mod.Ref(1, 0, 16, 27),  # "14 Mei 1990"
                doc_mod.Ref(1, 99, 0, 3),  # missing line
                doc_mod.Ref(1, 0, 5, 9999),  # runs off end
                doc_mod.Ref(7, 0, 0, 3),  # missing page
                doc_mod.Ref(1, 0, 5, 5),  # empty span
                doc_mod.Ref(1, 0, -1, 3),  # negative start
            ],
        )
    )

    # Doc test 6: partial multi-word span box
    scenarios.append(
        eval_doc_scenario(
            "partial_span_box",
            [page_of([[(0.10, "alpha beta gamma")]])],
            extra_refs=[doc_mod.Ref(1, 0, 6, 16)],  # "beta gamma"
        )
    )

    # Doc test 7: inline colon, stray colon, below aligned, below misaligned, time, long sentence
    scenarios.append(
        eval_doc_scenario(
            "labels_colon_stray_below_time_sentence",
            [
                page_of(
                    [
                        [(0.08, "Tempat Lahir: Bandung")],
                        [(0.08, "Nama"), (0.30, ":"), (0.34, "ANDI")],
                        [(0.08, "Alamat")],
                        [(0.08, "Jl. Mawar No. 3")],
                        [(0.08, "Catatan")],
                        [(0.70, "stray text far right")],
                        [(0.08, "Pukul 09:30 WIB")],
                        [(0.08, "Dengan ini menyatakan dengan sebenarnya bahwa saya: setuju penuh")],
                    ]
                )
            ],
        )
    )

    # Doc test 8: multi-page
    scenarios.append(
        eval_doc_scenario(
            "multi_page",
            [
                page_of(form(("Nama", "ANDI")), number=1, method="ocr"),
                page_of(form(("Nama", "BUDI")), number=2, method="native", confidence=None),
            ],
        )
    )

    # Doc test 9: tilted page (2 rows with tilt=0.02 -> line-based slope)
    scenarios.append(
        eval_doc_scenario(
            "tilted_page_line_slope",
            [
                page_of(
                    [
                        [(0.08, "Kertas A4"), (0.80, "Rp 50.000,00")],
                        [(0.08, "Tinta"), (0.80, "Rp 250.000,00")],
                    ],
                    tilt=0.02,
                )
            ],
            level_box=(1, Box(0.80, 0.066, 0.12, 0.016)),
        )
    )

    # Doc test 10: tilted page with one outlier line
    outlier_page = page_of(
        [[(0.08, "satu dua tiga empat lima enam")]]
        + [[(0.08, "Kertas"), (0.80, "Rp 50.000,00")] for _ in range(4)],
        tilt=0.02,
    )
    for pos, w in enumerate(outlier_page.lines[0].words):
        w.box = Box(w.box.x, w.box.y - 0.02 * pos, w.box.width, w.box.height)
    scenarios.append(eval_doc_scenario("tilted_page_outlier_line", [outlier_page]))

    # Doc test 11: _fit_slope cell-based tilt (1 word per line, >=8 cells, tilted by 0.03)
    cell_lines: list[Line] = []
    tilt_val = 0.03
    for r_idx in range(5):
        base_y = 0.10 + r_idx * 0.05
        for c_idx, (x, txt) in enumerate([(0.08, f"Item{r_idx}"), (0.78, f"Val{r_idx}")]):
            w_width = len(txt) * 0.011
            y = base_y + tilt_val * (x + w_width / 2 - 0.5)
            b = Box.clamped(x, y, w_width, 0.016)
            cell_lines.append(
                Line(
                    index=len(cell_lines),
                    text=txt,
                    confidence=0.95,
                    box=b,
                    words=[Word(0, txt, 0.95, b)],
                )
            )
    scenarios.append(
        eval_doc_scenario(
            "tilted_page_fit_slope_cells",
            [
                Page(
                    page=1,
                    method="ocr",
                    status="completed",
                    text="\n".join(l.text for l in cell_lines),
                    confidence=0.95,
                    lines=cell_lines,
                )
            ],
        )
    )

    # Labels test scenarios (from test_ocr_fields_labels.py)
    scenarios.append(
        eval_doc_scenario(
            "labels_headings_from_to",
            [
                page_of(
                    [
                        [(0.06, "FROM"), (0.52, "TO")],
                        [(0.06, "Name: Dedi Hartono"), (0.52, "Name: Gita Darmawan")],
                        [(0.06, "Phone: (021) 186-4745"), (0.52, "Phone: +62 895-3251-1648")],
                    ],
                    confidence=0.97,
                )
            ],
        )
    )

    scenarios.append(
        eval_doc_scenario(
            "labels_grid_captions",
            [
                page_of(
                    [
                        [(0.06, "SEAT"), (0.40, "BOARDING TIME"), (0.72, "SEQ")],
                        [(0.06, "6E"), (0.40, "09:50"), (0.72, "005")],
                    ],
                    confidence=0.97,
                )
            ],
        )
    )

    scenarios.append(
        eval_doc_scenario(
            "labels_block_heading",
            [
                page_of(
                    [
                        [(0.06, "For the Company"), (0.55, "The Employee")],
                        [(0.06, "Signature: ______"), (0.55, "Signature: ______")],
                        [(0.06, "Name: Farhan Firmansyah"), (0.55, "Name: Mario Sihombing")],
                    ],
                    confidence=0.97,
                )
            ],
        )
    )

    scenarios.append(
        eval_doc_scenario(
            "labels_colon_value_not_block_heading",
            [
                page_of(
                    [
                        [(0.06, "Lokasi"), (0.24, ": Gedung Utama, Lantai 2")],
                        [(0.06, "Tanggal Inspeksi : 24 Oktober 2026")],
                        [(0.06, "Petugas : Budi")],
                    ],
                    confidence=0.97,
                )
            ],
        )
    )

    scenarios.append(
        eval_doc_scenario(
            "labels_one_labelled_line_not_block_heading",
            [
                page_of(
                    [
                        [(0.06, "Lokasi"), (0.40, "Gedung Utama")],
                        [(0.06, "Petugas : Budi")],
                    ],
                    confidence=0.97,
                )
            ],
        )
    )

    scenarios.append(
        eval_doc_scenario(
            "labels_dash_separated",
            [
                page_of(
                    [
                        [(0.08, "Kode Booking - KR7425QT")],
                        [(0.08, "Pemesan – Bima Nasution")],
                        [(0.08, "Rute — Batam - Tanjung Pinang")],
                        [(0.08, "Batam - Tanjung Pinang")],
                        [(0.08, "Nomor 1 - ABC")],  # digit in left rejected
                    ],
                    confidence=0.97,
                )
            ],
            dash_fields=["kode_booking", "pemesan", "rute", "kota", "nomor"],
        )
    )

    # Separators test scenarios (full-width colon + dot leaders + inline & apart)
    scenarios.append(
        eval_doc_scenario(
            "separators_inline_and_apart_unicode",
            [
                page_of(
                    [
                        [(0.08, "Nama ： Wahyu Utami")],
                        [(0.08, "Nama：Wahyu Utami")],
                        [(0.08, "Nama .......... : Wahyu Utami")],
                        [(0.08, "Nama :- Wahyu Utami")],
                        [(0.08, "Nama := Wahyu Utami")],
                        [(0.08, "Jam : 08:30")],
                        [(0.08, "Nama .........."), (0.40, ": Wahyu Utami")],
                        [(0.08, "NIK"), (0.34, ":3201234567890001")],
                        [(0.08, "Saldo"), (0.34, ": -5")],
                        [(0.08, "Saldo2"), (0.34, "- 5")],
                    ],
                    confidence=0.97,
                )
            ],
            extra_refs=[
                doc_mod.Ref(1, 0, 0, 19),  # full line with full-width colon (rune length 19!)
                doc_mod.Ref(1, 0, 7, 18),  # "Wahyu Utami" after full-width colon
            ],
        )
    )

    # Continuation_after scenario (wrapped value lines)
    scenarios.append(
        eval_doc_scenario(
            "continuation_after_wrapped_address",
            [
                page_of(
                    [
                        [(0.08, "Alamat :"), (0.34, "Jl. Merdeka No. 12")],
                        [(0.34, "Kelurahan Babakan")],
                        [(0.34, "Kota Bandung 40111")],
                        [(0.34, "Stop Label")],
                        [(0.08, "Telepon :"), (0.34, "08123456789")],
                    ],
                    pitch=0.024,
                )
            ],
            continuation_refs=[
                {
                    "ref": doc_mod.Ref(1, 0, 9, 27),  # "Jl. Merdeka No. 12"
                    "stop_texts": ["Stop Label"],
                    "max_lines": 5,
                },
                {
                    "ref": doc_mod.Ref(1, 0, 9, 27),
                    "stop_texts": [],
                    "max_lines": 1,
                },
            ],
        )
    )

    # Unboxed native page scenario (words with box=None + line with empty words)
    unboxed_page = Page(
        page=1,
        method="native",
        status="completed",
        text="Nama : Budi\nPlain line",
        confidence=None,
        lines=[
            Line(
                0,
                "Nama : Budi",
                None,
                None,
                [Word(0, "Nama", None, None), Word(1, ":", None, None), Word(2, "Budi", None, None)],
            ),
            Line(1, "Plain line", None, None, []),
        ],
    )
    scenarios.append(
        eval_doc_scenario(
            "unboxed_native_page",
            [unboxed_page],
            extra_refs=[
                doc_mod.Ref(1, 0, 7, 11),
                doc_mod.Ref(1, 1, 0, 5),
            ],
        )
    )

    # 5. Results cases (overall_status + review_required)
    status_combos = [
        ([], True),
        ([], False),
        ([res_mod.EXTRACTED], True),
        ([res_mod.EXTRACTED], False),
        ([res_mod.EXTRACTED, res_mod.DERIVED], True),
        ([res_mod.EXTRACTED, res_mod.NOT_FOUND], True),
        ([res_mod.NOT_FOUND], True),
        ([res_mod.NOT_FOUND, res_mod.NOT_FOUND], False),
        ([res_mod.EXTRACTED, res_mod.AMBIGUOUS], True),
        ([res_mod.EXTRACTED, res_mod.CONFLICT], True),
        ([res_mod.EXTRACTED, res_mod.INVALID], True),
        ([res_mod.EXTRACTED, res_mod.LOW_CONFIDENCE], True),
        ([res_mod.NOT_FOUND, res_mod.AMBIGUOUS], False),
        ([res_mod.DERIVED], True),
        ([res_mod.DERIVED], False),
    ]
    results_cases = {
        "overall_status": [
            {
                "statuses": statuses,
                "coverage_complete": complete,
                "expected": res_mod.overall_status(
                    [res_mod.FieldResult(path=f"f{i}", status=s) for i, s in enumerate(statuses)],
                    coverage_complete=complete,
                ),
            }
            for statuses, complete in status_combos
        ],
        "review_required": [
            {
                "status": s,
                "review_required": res_mod.FieldResult(path="x", status=s).review_required,
            }
            for s in [
                res_mod.EXTRACTED,
                res_mod.DERIVED,
                res_mod.NOT_FOUND,
                res_mod.AMBIGUOUS,
                res_mod.CONFLICT,
                res_mod.INVALID,
                res_mod.LOW_CONFIDENCE,
            ]
        ],
    }

    return {
        "box_clamped": box_clamped_cases,
        "box_from_pixels": box_pixels_cases,
        "box_union": box_union_cases,
        "layout": layout_case,
        "separators": separator_cases,
        "label_checks": label_check_cases,
        "scenarios": scenarios,
        "results": results_cases,
    }


def main() -> None:
    lex_data = generate_lexicon_cases()
    lex_path = OUT_DIR / "lexicon_cases.json"
    lex_path.write_text(json.dumps(lex_data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    doc_data = generate_document_cases()
    doc_path = OUT_DIR / "document_cases.json"
    doc_path.write_text(json.dumps(doc_data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")

    print(
        f"lexicon_cases.json: phrase_tokens={len(lex_data['phrase_tokens'])}, "
        f"pairs={len(lex_data['pairs'])}, alternatives={len(lex_data['alternatives'])}, "
        f"telephone={len(lex_data['telephone'])}"
    )
    print(
        f"document_cases.json: box_clamped={len(doc_data['box_clamped'])}, "
        f"box_from_pixels={len(doc_data['box_from_pixels'])}, "
        f"box_union={len(doc_data['box_union'])}, "
        f"separators={len(doc_data['separators'])}, "
        f"label_checks={len(doc_data['label_checks'])}, "
        f"scenarios={len(doc_data['scenarios'])}, "
        f"results={len(doc_data['results']['overall_status']) + len(doc_data['results']['review_required'])}"
    )


if __name__ == "__main__":
    main()
