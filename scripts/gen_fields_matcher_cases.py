#!/usr/bin/env python3
"""Generate differential golden test cases from the Python baseline for:
- app.services.ocr.fields.matcher
- app.services.ocr.fields.semantic

Run from repo root:
    PYTHONPATH=../supports ../supports/.venv/bin/python scripts/gen_fields_matcher_cases.py
"""

from __future__ import annotations

import hashlib
import json
import random
import tempfile
from pathlib import Path
from typing import Any

import numpy as np

from app.core.config import Settings
from app.services.ocr.fields import document as doc_mod
from app.services.ocr.fields import matcher as matcher_mod
from app.services.ocr.fields import schema as schema_mod
from app.services.ocr.fields import semantic as sem_mod
from app.services.ocr.fields.engine import _collect
from app.services.ocr.types import Box, Line, Page, Word
from tests.ocr_layouts import form, page_of

OUT_PATH = Path("internal/fields/testdata/matcher_cases.json")
OUT_PATH.parent.mkdir(parents=True, exist_ok=True)

LIMITS = schema_mod.Limits.from_settings(Settings(_env_file=None))


def ser_box(b: Box | None) -> dict[str, float] | None:
    if b is None:
        return None
    return {"x": b.x, "y": b.y, "width": b.width, "height": b.height}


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


def ser_score(s: matcher_mod.Score) -> dict[str, Any]:
    return {
        "lexical": s.lexical,
        "semantic": s.semantic,
        "combined": s.combined,
        "basis": s.basis,
    }


def ser_spec(spec: schema_mod.FieldSpec) -> dict[str, Any]:
    return {
        "name": spec.name,
        "path": spec.path,
        "type": spec.type,
        "description": spec.description,
        "aliases": list(spec.aliases),
    }


class DeterministicScorer:
    """Same deterministic unit-vector scorer as tests/test_ocr_fields_semantic_bounds.py."""

    name = "stand-in"

    def __init__(self, size: int = 8, spread: float = 1.0) -> None:
        self.size = size
        self.spread = spread
        self.asked: list[int] = []
        self.vectors: dict[str, list[float]] = {}

    def _vec(self, text: str) -> np.ndarray:
        seed = int(hashlib.md5(text.encode()).hexdigest()[:8], 16)
        v = (np.random.RandomState(seed).rand(self.size) * self.spread + 1.0).astype(np.float32)
        v = v / np.linalg.norm(v)
        return v.astype(np.float32)

    def embed(self, texts: list[str]) -> np.ndarray:
        self.asked.append(len(texts))
        rows = np.zeros((len(texts), self.size), dtype=np.float32)
        for idx, text in enumerate(texts):
            v = self._vec(text)
            rows[idx] = v
            self.vectors[text] = [float(x) for x in v]
        return rows


class TableScorer:
    """Explicit unit-vector table scorer for hitting exact semantic threshold boundaries."""

    name = "table-scorer"

    def __init__(self, table: dict[str, list[float]]) -> None:
        self.table = {k: np.asarray(v, dtype=np.float32) for k, v in table.items()}
        self.asked: list[int] = []

    def embed(self, texts: list[str]) -> np.ndarray:
        self.asked.append(len(texts))
        dim = len(next(iter(self.table.values())))
        rows = np.zeros((len(texts), dim), dtype=np.float32)
        for idx, t in enumerate(texts):
            rows[idx] = self.table[t]
        return rows


def words(rng: random.Random, count: int, length: int = 6) -> list[str]:
    return ["".join(rng.choice("bcdfghjklmpqrstvwxz") for _ in range(length)) for _ in range(count)]


def gen_phrases_cases() -> list[dict[str, Any]]:
    specs = [
        schema_mod.FieldSpec(name="nama", path="nama", type="string", aliases=("Nama Lengkap",)),
        schema_mod.FieldSpec(
            name="tanggal_lahir", path="tanggal_lahir", type="date", aliases=("DOB", "Tgl Lahir")
        ),
        schema_mod.FieldSpec(name="start_date", path="start_date", type="date"),
        schema_mod.FieldSpec(name="invoice_date", path="invoice_date", type="date"),
        schema_mod.FieldSpec(name="created_at_date", path="created_at_date", type="datetime"),
        schema_mod.FieldSpec(name="tanggal", path="tanggal", type="date"),
        schema_mod.FieldSpec(name="lahir_tanggal", path="lahir.tanggal", type="date"),
        schema_mod.FieldSpec(
            name="shot_batch", path="items[].shot.batch", type="string", aliases=("Lot",)
        ),
        schema_mod.FieldSpec(
            name="shot_batch", path="items[].shot.batch", type="string", aliases=("batch",)
        ),
        schema_mod.FieldSpec(name="custom_label", path="parent.other", type="string"),
        schema_mod.FieldSpec(
            name="event_date", path="items[].event_date[0]", type="date", aliases=("event",)
        ),
        schema_mod.FieldSpec(
            name="pemesan_nama",
            path="pemesan.nama",
            type="string",
            description="Nama pemesan tiket",
        ),
        schema_mod.FieldSpec(
            name="date_of_birth",
            path="person.date_of_birth",
            type="date",
            aliases=("Tanggal Lahir",),
        ),
        schema_mod.FieldSpec(
            name="café_date",
            path="visit.café_date",
            type="date",
            aliases=("Date du Café",),
        ),
    ]
    out = []
    for s in specs:
        out.append(
            {
                "spec": ser_spec(s),
                "bare_true": matcher_mod.phrases(s, bare=True),
                "bare_false": matcher_mod.phrases(s, bare=False),
            }
        )
    return out


def gen_lexical_cases() -> list[dict[str, Any]]:
    scenarios = [
        {
            "name": "bilingual_labels_from_test_ocr_fields_labels",
            "rows": [
                [(0.08, "Ticket No. / No. Tiket"), (0.50, "#T-85G25")],
                [(0.08, "Attendee / Peserta"), (0.50, "Nanda Effendi")],
                [(0.08, "Company / Instansi"), (0.50, "CV Lentera Karya")],
            ],
            "schema": {"ticket_number": "string", "attendee": "string", "company": "string"},
            "extra_texts": ["Ticket No.", "No. Tiket", "Unrelated"],
        },
        {
            "name": "rates_in_labels_from_test_ocr_fields_labels",
            "rows": [
                [(0.50, "Subtotal"), (0.80, "210.000,00")],
                [(0.50, "Service 5%"), (0.80, "10.500,00")],
                [(0.50, "PB1 (10%)"), (0.80, "22.050,00")],
            ],
            "schema": {"service": "decimal", "pb1": "decimal", "subtotal": "decimal"},
            "extra_texts": ["PPN 11%", "Service (5.5%)", "Total"],
        },
        {
            "name": "heading_qualification_from_to",
            "rows": [
                [(0.06, "FROM"), (0.52, "TO")],
                [(0.06, "Name: Dedi Hartono"), (0.52, "Name: Gita Darmawan")],
                [(0.06, "Phone: (021) 186-4745"), (0.52, "Phone: +62 895-3251-1648")],
            ],
            "schema": {
                "sender_name": "string",
                "receiver_name": "string",
                "sender_phone": "string",
                "receiver_phone": "string",
            },
            "extra_texts": ["Name", "Phone", "Sender Name", "Receiver Phone"],
        },
        {
            "name": "wrong_heading_supplier_vs_customer",
            "rows": [
                [(0.06, "SUPPLIER")],
                [(0.06, "Name: PT Maju Jaya")],
            ],
            "schema": {"customer_name": "string"},
            "extra_texts": ["Name", "Supplier Name"],
        },
        {
            "name": "nested_objects_sections_and_context",
            "rows": [
                [(0.06, "SUPPLIER"), (0.52, "CUSTOMER")],
                [(0.06, "Nama: PT Sumber Makmur"), (0.52, "Nama: CV Bintang")],
                [(0.06, "Alamat: Jl. Sudirman 1"), (0.52, "Alamat: Jl. Thamrin 2")],
                [(0.06, "Telepon: 021-5551234"), (0.52, "Telepon: 021-9998888")],
            ],
            "schema": {
                "supplier": {
                    "type": "object",
                    "properties": {
                        "nama": "string",
                        "alamat": "string",
                        "telepon": "string",
                    },
                },
                "customer": {
                    "type": "object",
                    "properties": {
                        "nama": "string",
                        "alamat": "string",
                        "telepon": "string",
                    },
                },
            },
            "extra_texts": ["Nama", "Alamat", "Telepon", "Supplier", "Pelanggan"],
        },
        {
            "name": "dash_labels_and_rivals",
            "rows": [
                [(0.08, "Kode Booking - KR7425QT")],
                [(0.08, "Pemesan - Bima Nasution")],
                [(0.08, "Rute - Batam - Tanjung Pinang")],
                [(0.08, "Batam - Tanjung Pinang")],
            ],
            "schema": {
                "kode_booking": "string",
                "pemesan": "string",
                "rute": "string",
                "nama_pemesan": {"type": "string", "aliases": ["Pemesan"]},
                "kode_booking_num": {"type": "integer", "aliases": ["Kode Booking"]},
            },
            "extra_texts": ["Kode Booking", "Pemesan", "Rute", "Batam", "Tanjung Pinang"],
        },
        {
            "name": "derive_and_array_items_schema",
            "rows": [
                [(0.06, "Tanggal Lahir: 14 Maret 1990")],
                [(0.06, "Umur: 36")],
                [(0.06, "Qty"), (0.30, "Harga"), (0.60, "Subtotal")],
            ],
            "schema": {
                "tanggal_lahir": "date",
                "umur": {
                    "type": "int",
                    "derive": {"operation": "age_in_years", "from": "tanggal_lahir"},
                },
                "items": [
                    {
                        "qty": "int",
                        "harga": "decimal",
                        "subtotal": {
                            "type": "decimal",
                            "derive": {"operation": "product", "operands": ["qty", "harga"]},
                        },
                    }
                ],
            },
            "extra_texts": ["Tanggal Lahir", "Date of Birth", "Qty", "Harga", "Subtotal"],
        },
    ]

    out = []
    for sc in scenarios:
        schema_json = json.dumps(sc["schema"])
        spec = schema_mod.parse_schema(schema_json, LIMITS)
        page = page_of(sc["rows"], confidence=0.97)
        doc = doc_mod.DocumentModel.from_pages([page])
        leaves: list[schema_mod.FieldSpec] = []
        objects: list[schema_mod.FieldSpec] = []
        parents: dict[str, schema_mod.FieldSpec | None] = {}
        table_fields: list[schema_mod.FieldSpec] = []
        _collect(spec.root, leaves, objects, parents, table_fields)
        labels = doc.labels(include_bare=True)

        m = matcher_mod.Matcher(
            leaves=leaves,
            extra_leaves=table_fields,
            objects=objects,
            labels=labels,
            scorer=None,
            max_texts=4000,
        )

        probe_texts = list(dict.fromkeys([lb.text for lb in labels] + sc["extra_texts"]))
        pair_results = []
        for leaf in leaves:
            for text in probe_texts:
                sc_val = m.score(leaf, text)
                pair_results.append(
                    {
                        "path": leaf.path,
                        "text": text,
                        "lexical": m.lexical(leaf, text),
                        "score": ser_score(sc_val),
                        "rival": m.rival(leaf, text, sc_val.combined),
                        "rivals_at_par": [
                            o.path for o in m.rivals_at_par(leaf, text, sc_val.combined)
                        ],
                    }
                )

        named_results = {t: m.names_a_field(t) for t in probe_texts}

        label_checks = []
        for idx, lb in enumerate(labels):
            sec = m.section(doc, lb)
            per_leaf = []
            for leaf in leaves:
                parent = parents.get(leaf.path)
                per_leaf.append(
                    {
                        "path": leaf.path,
                        "qualified": m.qualified(doc, lb, leaf),
                        "context": m.context(doc, lb, parent),
                    }
                )
            label_checks.append(
                {
                    "label_index": idx,
                    "label_text": lb.text,
                    "section": sec,
                    "per_leaf": per_leaf,
                }
            )

        out.append(
            {
                "name": sc["name"],
                "schema_json": schema_json,
                "pages": [ser_page(page)],
                "leaves": [ser_spec(x) for x in leaves],
                "extra_leaves": [ser_spec(x) for x in table_fields],
                "objects": [ser_spec(x) for x in objects],
                "parents": {k: (v.path if v is not None else None) for k, v in parents.items()},
                "probe_texts": probe_texts,
                "names_a_field": named_results,
                "pairs": pair_results,
                "label_checks": label_checks,
            }
        )
    return out


def gen_semantic_cases() -> list[dict[str, Any]]:
    cases = []

    # A. Hand-crafted boundary cases covering every branch & threshold in Matcher._score
    def unit(vec: list[float]) -> list[float]:
        arr = np.asarray(vec, dtype=np.float32)
        arr = arr / np.linalg.norm(arr)
        return [float(x) for x in arr]

    # Build orthonormal-ish 4D vectors with controlled cosines:
    # cos(v0, v0) = 1.0
    # cos([1,0,0,0], [c, s, 0, 0]) = c
    def vec_with_cos(c: float, axis: int = 1) -> list[float]:
        s = float(np.sqrt(max(0.0, 1.0 - c * c)))
        v = [c, 0.0, 0.0, 0.0]
        v[axis] = s
        return unit(v)

    boundary_table = {
        # field phrases (bare=False):
        "tanggal faktur": unit([1.0, 0.0, 0.0, 0.0]),
        "Invoice Date": vec_with_cos(0.95, 1),
        "tanggal faktur: date of the invoice": vec_with_cos(0.98, 1),
        "blood type": unit([0.0, 0.0, 1.0, 0.0]),
        "nama lengkap": unit([0.0, 1.0, 0.0, 0.0]),
        "items": unit([0.0, 0.0, 0.0, 1.0]),
        "qty": unit([0.0, 0.0, 0.0, 1.0]),
        # label texts:
        "Tanggal": vec_with_cos(0.92, 1),          # generalises tanggal_faktur, clear top by >0.02
        "Tanggal Lain": vec_with_cos(0.88, 1),     # runner-up for tanggal_faktur
        "Tanggal Faktur": vec_with_cos(0.96, 1),   # lexical=1.0 -> boost branch, clamped to 1.0
        "Tgl": vec_with_cos(0.80, 1),              # sem < SEMANTIC_FLOOR
        "Golongan Darah": unit([0.0, 0.0, 0.99, 0.14]),  # semantic-only for blood_type (>0.90)
        "Rival Label": unit([0.0, 0.0, 0.85, 0.52]),     # below margin / runner-up
        "Nama": unit([0.0, 0.99, 0.0, 0.14]),            # lex >= ACCEPT (~0.8696) + sem boost
        "Jumlah": unit([0.0, 0.0, 0.0, 0.995]),          # matches extra_leaf qty
        "val": unit([0.25, 0.25, 0.25, 0.25]),           # bare value segment from form()
    }

    boundary_schema = {
        "tanggal_faktur": {
            "type": "date",
            "aliases": ["Invoice Date"],
            "description": "date of the invoice",
        },
        "blood_type": "string",
        "nama_lengkap": "string",
        "items": [{"qty": "int"}],
    }
    boundary_labels = [
        "Tanggal",
        "Tanggal Lain",
        "Tanggal Faktur",
        "Tgl",
        "Golongan Darah",
        "Rival Label",
        "Nama",
        "Jumlah",
    ]
    for allow_only in (False, True):
        for comp_mode in ("none", "subset", "empty"):
            spec = schema_mod.parse_schema(json.dumps(boundary_schema), LIMITS)
            page = page_of(form(*[(t, "val") for t in boundary_labels]), confidence=0.97)
            doc = doc_mod.DocumentModel.from_pages([page])
            leaves, objects, parents, table_fields = [], [], {}, []
            _collect(spec.root, leaves, objects, parents, table_fields)
            labels = doc.labels(include_bare=True)

            if comp_mode == "none":
                competitors = None
            elif comp_mode == "subset":
                competitors = {"Tanggal", "Tanggal Lain", "Golongan Darah", "Nama"}
            else:
                competitors = set()

            scorer = TableScorer(boundary_table)
            m = matcher_mod.Matcher(
                leaves=leaves,
                extra_leaves=table_fields,
                objects=objects,
                labels=labels,
                competitors=competitors,
                scorer=scorer,
                max_texts=400,
                allow_semantic_only=allow_only,
            )

            probe_texts = list(dict.fromkeys([lb.text for lb in labels] + ["Not In Doc"]))
            scores = []
            for leaf in [*leaves, *table_fields]:
                for text in probe_texts:
                    sc = m.score(leaf, text)
                    scores.append(
                        {
                            "path": leaf.path,
                            "text": text,
                            "score": ser_score(sc),
                            "rival": m.rival(leaf, text, sc.combined),
                            "rivals_at_par": [
                                o.path for o in m.rivals_at_par(leaf, text, sc.combined)
                            ],
                        }
                    )
            cases.append(
                {
                    "name": f"boundary_allow_{allow_only}_comp_{comp_mode}",
                    "schema_json": json.dumps(boundary_schema),
                    "label_texts": [lb.text for lb in labels],
                    "competitors": sorted(competitors) if competitors is not None else None,
                    "max_texts": 400,
                    "allow_semantic_only": allow_only,
                    "vectors": {k: [float(x) for x in v] for k, v in boundary_table.items()},
                    "expected_asked": scorer.asked,
                    "semantic_used": m.semantic_used,
                    "semantic_partial": m.semantic_partial,
                    "probe_texts": probe_texts,
                    "scores": scores,
                }
            )

    # B. Budget truncation edge cases (from test_ocr_fields_semantic_bounds.py)
    for max_texts, case_name in [
        (400, "budget_fits_whole"),
        (6, "budget_truncates_both"),
        (2, "budget_tiny"),
        (1, "budget_one_leaves_zero_queries"),
        (0, "budget_zero"),
    ]:
        rng = random.Random(101)
        sc_schema = {
            f"k{w}": {"type": "string", "aliases": words(rng, 2), "description": "desc"}
            for w in words(rng, 4)
        }
        lbl_texts = words(rng, 10)
        spec = schema_mod.parse_schema(json.dumps(sc_schema), LIMITS)
        page = page_of(form(*[(t, "x") for t in lbl_texts]), confidence=0.97)
        doc = doc_mod.DocumentModel.from_pages([page])
        leaves, objects, parents, table_fields = [], [], {}, []
        _collect(spec.root, leaves, objects, parents, table_fields)
        labels = doc.labels(include_bare=True)

        scorer = DeterministicScorer(size=4, spread=2.0)
        m = matcher_mod.Matcher(
            leaves=leaves,
            extra_leaves=table_fields,
            objects=objects,
            labels=labels,
            competitors=None,
            scorer=scorer,
            max_texts=max_texts,
            allow_semantic_only=False,
        )
        probe_texts = list(dict.fromkeys([lb.text for lb in labels]))
        scores = []
        for leaf in leaves:
            for text in probe_texts:
                sc = m.score(leaf, text)
                scores.append(
                    {
                        "path": leaf.path,
                        "text": text,
                        "score": ser_score(sc),
                        "rival": m.rival(leaf, text, sc.combined),
                        "rivals_at_par": [
                            o.path for o in m.rivals_at_par(leaf, text, sc.combined)
                        ],
                    }
                )
        cases.append(
            {
                "name": case_name,
                "schema_json": json.dumps(sc_schema),
                "label_texts": [lb.text for lb in labels],
                "competitors": None,
                "max_texts": max_texts,
                "allow_semantic_only": False,
                "vectors": scorer.vectors,
                "expected_asked": scorer.asked,
                "semantic_used": m.semantic_used,
                "semantic_partial": m.semantic_partial,
                "probe_texts": probe_texts,
                "scores": scores,
            }
        )

    # C. Randomized differential matrix lifted directly from test_ocr_fields_semantic_bounds.py
    vocabulary = ["tanggal", "nama", "nomor", "alamat", "total", "faktur", "lahir", "kode"]
    bases_count: dict[str, int] = {}
    for allow_only in (False, True):
        for with_competitors in (False, True):
            for seed in range(40):
                rng = random.Random(seed)
                unknown = words(rng, 4)
                sc_schema: dict[str, Any] = {}
                for _ in range(6):
                    name = "_".join(rng.sample(vocabulary, 2))
                    sc_schema[name] = {
                        "type": "string",
                        "aliases": [" ".join(rng.sample(vocabulary, 2))],
                    }
                for name in unknown[:2]:
                    sc_schema[name] = "string"
                lbls = [w.title() for w in rng.sample(vocabulary, 5)]
                lbls += [" ".join(rng.sample(vocabulary, 2)).title() for _ in range(3)]
                lbls += [w.title() for w in words(rng, 3)] + lbls[:2]
                spread = rng.choice([0.5, 4.0, 40.0])
                scorer = DeterministicScorer(size=3, spread=spread)
                competitors = set(rng.sample(lbls, 6)) if with_competitors else None

                spec = schema_mod.parse_schema(json.dumps(sc_schema), LIMITS)
                page = page_of(form(*[(t, "x") for t in lbls]), confidence=0.97, pitch=0.03)
                doc = doc_mod.DocumentModel.from_pages([page])
                leaves, objects, parents, table_fields = [], [], {}, []
                _collect(spec.root, leaves, objects, parents, table_fields)
                labels = doc.labels(include_bare=True)

                m = matcher_mod.Matcher(
                    leaves=leaves,
                    extra_leaves=table_fields,
                    objects=objects,
                    labels=labels,
                    competitors=competitors,
                    scorer=scorer,
                    max_texts=4000,
                    allow_semantic_only=allow_only,
                )
                probe_texts = [*dict.fromkeys(lb.text for lb in labels), "tidak ada di halaman"]
                scores = []
                for leaf in leaves:
                    for text in probe_texts:
                        sc = m.score(leaf, text)
                        bases_count[sc.basis] = bases_count.get(sc.basis, 0) + 1
                        scores.append(
                            {
                                "path": leaf.path,
                                "text": text,
                                "score": ser_score(sc),
                                "rival": m.rival(leaf, text, sc.combined),
                                "rivals_at_par": [
                                    o.path for o in m.rivals_at_par(leaf, text, sc.combined)
                                ],
                            }
                        )
                cases.append(
                    {
                        "name": f"rand_allow_{allow_only}_comp_{with_competitors}_seed_{seed}",
                        "schema_json": json.dumps(sc_schema),
                        "label_texts": [lb.text for lb in labels],
                        "competitors": sorted(competitors) if competitors is not None else None,
                        "max_texts": 4000,
                        "allow_semantic_only": allow_only,
                        "vectors": scorer.vectors,
                        "expected_asked": scorer.asked,
                        "semantic_used": m.semantic_used,
                        "semantic_partial": m.semantic_partial,
                        "probe_texts": probe_texts,
                        "scores": scores,
                    }
                )

    assert bases_count.get("lexical", 0) > 100, bases_count
    assert bases_count.get("generalised", 0) >= 5, bases_count
    assert bases_count.get("semantic", 0) >= 5, bases_count
    return cases


def gen_semantic_embed_cases() -> list[dict[str, Any]]:
    """Generate golden cases for OnnxEmbeddingScorer batching, padding, prefixing, pooling, L2 norm."""

    class FakeTokenizer:
        def __init__(self) -> None:
            self.seen: list[str] = []

        def encode_batch(self, texts: list[str]):
            self.seen.extend(texts)

            class Encoding:
                def __init__(self, ids: list[int]) -> None:
                    self.ids = ids
                    self.attention_mask = [1] * len(ids)

            return [Encoding(list(range(1, len(t.split()) + 1))) for t in texts]

    class FakeSession:
        def __init__(self, with_token_type_ids: bool = False, zero_output: bool = False) -> None:
            self.with_token_type_ids = with_token_type_ids
            self.zero_output = zero_output
            self.calls: list[dict[str, Any]] = []

        def get_inputs(self):
            names = ["input_ids", "attention_mask"]
            if self.with_token_type_ids:
                names.append("token_type_ids")
            return [type("I", (), {"name": n}) for n in names]

        def run(self, _outputs, feed):
            self.calls.append({k: v.tolist() for k, v in feed.items()})
            ids = feed["input_ids"].astype(np.float32)
            if self.zero_output:
                hidden = np.zeros((*ids.shape, 3), dtype=np.float32)
            else:
                # Non-uniform dimensions to catch axis/broadcast bugs:
                # dim 0 = id, dim 1 = id * 0.5 + 1.0, dim 2 = id * 2.0
                hidden = np.stack([ids, ids * 0.5 + 1.0, ids * 2.0], axis=2).astype(np.float32)
            return [hidden]

    configs = [
        ("two_varying_lengths", ["a b", "a b c d"], 32, False, False),
        ("padding_masked_out", ["a", "a b c"], 32, False, False),
        ("prefix_single_text", ["nama lengkap"], 32, False, False),
        ("bounded_batches_10_by_4", [f"t{i} w{i % 3}" for i in range(10)], 4, False, False),
        ("with_token_type_ids", ["tanggal lahir", "tempat dan tanggal lahir"], 2, True, False),
        ("zero_hidden_norm_floor", ["kosong"], 32, False, True),
        ("empty_input", [], 32, False, False),
    ]
    out = []
    for name, texts, batch_size, with_tti, zero_out in configs:
        tok = FakeTokenizer()
        sess = FakeSession(with_token_type_ids=with_tti, zero_output=zero_out)
        scorer = sem_mod.OnnxEmbeddingScorer(session=sess, tokenizer=tok, batch_size=batch_size)
        vecs = scorer.embed(texts)
        out.append(
            {
                "name": name,
                "texts": texts,
                "batch_size": batch_size,
                "with_token_type_ids": with_tti,
                "zero_output": zero_out,
                "seen_prefixed": tok.seen,
                "calls": sess.calls,
                "vectors": vecs.tolist(),
            }
        )
    return out


def gen_semantic_availability_cases() -> list[dict[str, Any]]:
    """Run real Python semantic_problem & verify_manifest over temporary directory setups."""
    cases = []

    def mk_settings(**kw) -> Settings:
        return Settings(_env_file=None, runtime_role="ocr", ocr_enabled=True, **kw)

    def make_manifest(files: dict[str, bytes], overrides: dict[str, Any] | None = None) -> str:
        artifacts = {
            name: {"sha256": hashlib.sha256(data).hexdigest(), "size": len(data)}
            for name, data in files.items()
        }
        m: dict[str, Any] = {
            "source": {"repository": "example/model", "revision": "abc"},
            "artifacts": artifacts,
        }
        if overrides:
            m.update(overrides)
        return json.dumps(m)

    # 1. Disabled
    s = mk_settings(ocr_semantic_enabled=False)
    cases.append(
        {
            "name": "disabled",
            "enabled": False,
            "model_dir_set": False,
            "files": {},
            "problem": sem_mod.semantic_problem(s),
            "verify": None,
        }
    )

    # 2. Enabled, model dir not set
    s = mk_settings(ocr_semantic_enabled=True, ocr_semantic_model_dir="")
    cases.append(
        {
            "name": "model_dir_not_set",
            "enabled": True,
            "model_dir_set": False,
            "files": {},
            "problem": sem_mod.semantic_problem(s),
            "verify": None,
        }
    )

    # Directory-backed scenarios
    onnx_bytes = b"not an onnx file"
    tok_bytes = b"{}"
    base_files = {sem_mod.MODEL_FILE: onnx_bytes, sem_mod.TOKENIZER_FILE: tok_bytes}
    valid_manifest = make_manifest(base_files)

    dir_scenarios: list[tuple[str, dict[str, str], bool]] = [
        ("empty_dir_files_missing", {}, False),
        ("only_onnx_files_missing", {sem_mod.MODEL_FILE: onnx_bytes.decode()}, False),
        ("only_tokenizer_files_missing", {sem_mod.TOKENIZER_FILE: tok_bytes.decode()}, False),
        (
            "manifest_missing",
            {sem_mod.MODEL_FILE: "x", sem_mod.TOKENIZER_FILE: "{}"},
            True,
        ),
        (
            "manifest_invalid_json",
            {
                sem_mod.MODEL_FILE: "x",
                sem_mod.TOKENIZER_FILE: "{}",
                sem_mod.MANIFEST_FILE: "{bad json",
            },
            True,
        ),
        (
            "manifest_non_object_root",
            {
                sem_mod.MODEL_FILE: "x",
                sem_mod.TOKENIZER_FILE: "{}",
                sem_mod.MANIFEST_FILE: "[]",
            },
            True,
        ),
        (
            "manifest_missing_tokenizer_artifact",
            {
                sem_mod.MODEL_FILE: onnx_bytes.decode(),
                sem_mod.TOKENIZER_FILE: tok_bytes.decode(),
                sem_mod.MANIFEST_FILE: make_manifest(
                    base_files, {"artifacts": {sem_mod.MODEL_FILE: {"sha256": "0" * 64}}}
                ),
            },
            True,
        ),
        (
            "manifest_missing_sha256",
            {
                sem_mod.MODEL_FILE: onnx_bytes.decode(),
                sem_mod.TOKENIZER_FILE: tok_bytes.decode(),
                sem_mod.MANIFEST_FILE: json.dumps(
                    {
                        "artifacts": {
                            sem_mod.MODEL_FILE: {"size": len(onnx_bytes)},
                            sem_mod.TOKENIZER_FILE: {"sha256": "0" * 64, "size": len(tok_bytes)},
                        }
                    }
                ),
            },
            True,
        ),
        (
            "size_mismatch_integrity_failed",
            {
                sem_mod.MODEL_FILE: "swapped with different length",
                sem_mod.TOKENIZER_FILE: tok_bytes.decode(),
                sem_mod.MANIFEST_FILE: valid_manifest,
            },
            True,
        ),
        (
            "same_size_wrong_hash",
            {
                sem_mod.MODEL_FILE: "NOT an onnx file",  # same 16 bytes, different hash
                sem_mod.TOKENIZER_FILE: tok_bytes.decode(),
                sem_mod.MANIFEST_FILE: valid_manifest,
            },
            True,
        ),
        (
            "valid_manifest_without_size",
            {
                sem_mod.MODEL_FILE: onnx_bytes.decode(),
                sem_mod.TOKENIZER_FILE: tok_bytes.decode(),
                sem_mod.MANIFEST_FILE: json.dumps(
                    {
                        "artifacts": {
                            sem_mod.MODEL_FILE: {
                                "sha256": hashlib.sha256(onnx_bytes).hexdigest()
                            },
                            sem_mod.TOKENIZER_FILE: {
                                "sha256": hashlib.sha256(tok_bytes).hexdigest()
                            },
                        }
                    }
                ),
            },
            True,
        ),
        (
            "valid_provisioned_dir",
            {
                sem_mod.MODEL_FILE: onnx_bytes.decode(),
                sem_mod.TOKENIZER_FILE: tok_bytes.decode(),
                sem_mod.MANIFEST_FILE: valid_manifest,
            },
            True,
        ),
    ]

    for name, files, run_verify in dir_scenarios:
        with tempfile.TemporaryDirectory() as tmp:
            p = Path(tmp)
            for fname, content in files.items():
                (p / fname).write_text(content, encoding="utf-8")
            s = mk_settings(ocr_semantic_enabled=True, ocr_semantic_model_dir=str(p))
            prob = sem_mod.semantic_problem(s)
            ver = sem_mod.verify_manifest(p) if run_verify else None
            cases.append(
                {
                    "name": name,
                    "enabled": True,
                    "model_dir_set": True,
                    "files": files,
                    "problem": prob,
                    "verify": ver,
                }
            )

    return cases


def main() -> None:
    payload = {
        "constants": {
            "ACCEPT": matcher_mod.ACCEPT,
            "FLOOR": matcher_mod.FLOOR,
            "SEMANTIC_BOOST": matcher_mod.SEMANTIC_BOOST,
            "SEMANTIC_FLOOR": matcher_mod.SEMANTIC_FLOOR,
            "SEMANTIC_ONLY_SCORE": matcher_mod.SEMANTIC_ONLY_SCORE,
            "GENERALISED_SCORE": matcher_mod.GENERALISED_SCORE,
            "GENERALISED_MIN_LEXICAL": matcher_mod.GENERALISED_MIN_LEXICAL,
            "SEMANTIC_ONLY_MIN": matcher_mod.SEMANTIC_ONLY_MIN,
            "SEMANTIC_MARGIN": matcher_mod.SEMANTIC_MARGIN,
            "RIVAL_MARGIN": matcher_mod.RIVAL_MARGIN,
            "QUALIFIED_SCORE": matcher_mod.QUALIFIED_SCORE,
            "MAX_REMEMBERED": matcher_mod.MAX_REMEMBERED,
            "MODEL_FILE": sem_mod.MODEL_FILE,
            "TOKENIZER_FILE": sem_mod.TOKENIZER_FILE,
            "MANIFEST_FILE": sem_mod.MANIFEST_FILE,
            "PREFIX": sem_mod.PREFIX,
            "MODEL_NAME": sem_mod.OnnxEmbeddingScorer.name,
        },
        "phrases": gen_phrases_cases(),
        "lexical": gen_lexical_cases(),
        "semantic": gen_semantic_cases(),
        "semantic_embed": gen_semantic_embed_cases(),
        "semantic_availability": gen_semantic_availability_cases(),
    }
    OUT_PATH.write_text(
        json.dumps(payload, separators=(",", ":"), ensure_ascii=False) + "\n", encoding="utf-8"
    )
    total_sem_pairs = sum(len(c["scores"]) for c in payload["semantic"])
    total_lex_pairs = sum(len(c["pairs"]) for c in payload["lexical"])
    print(
        f"Wrote {OUT_PATH}: "
        f"{len(payload['phrases'])} phrases, "
        f"{len(payload['lexical'])} lexical scenarios ({total_lex_pairs} pairs), "
        f"{len(payload['semantic'])} semantic scenarios ({total_sem_pairs} pairs), "
        f"{len(payload['semantic_embed'])} embed cases, "
        f"{len(payload['semantic_availability'])} availability cases"
    )


if __name__ == "__main__":
    main()
