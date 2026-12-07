#!/usr/bin/env python3
"""Generate differential test fixtures from the real Python baseline for internal/fields (Wave A1).

Run with:
    PYTHONPATH=../supports ../supports/.venv/bin/python scripts/gen_fields_schema_cases.py

Writes:
    internal/fields/testdata/patterns_cases.json
    internal/fields/testdata/schema_cases.json
"""

from __future__ import annotations

import json
import random
import re
from pathlib import Path
from typing import Any

from app.core.config import Settings
from app.core.errors import InvalidOptionsError, InvalidSchemaError
from app.schemas.ocr_fields import SCHEMA_VERSION, FieldsCapabilities, SemanticMeta
from app.services.ocr.fields import patterns as patterns_mod
from app.services.ocr.fields.patterns import (
    MAX_TEXT,
    PatternRefused,
    PatternTooCostly,
    compile_pattern,
)
from app.services.ocr.fields.schema import (
    DERIVE_OPERATIONS,
    DESCRIPTOR_KEYWORDS,
    MAX_DERIVE_DEPTH,
    TYPE_NAMES,
    FieldSpec,
    Limits,
    Options,
    SchemaSpec,
    parse_options,
    parse_schema,
    require_reference_dates,
)

try:
    from re import _constants as sre_constants
    from re import _parser as sre_parse
except ImportError:
    import sre_constants  # type: ignore[no-redef]
    import sre_parse  # type: ignore[no-redef]


OUT_DIR = Path(__file__).resolve().parent.parent / "internal" / "fields" / "testdata"

# Lifted verbatim from ../supports/tests/test_ocr_fields_patterns.py
IN_USE = [
    r"^[0-9]{16}$", r"^[0-9]{10}$", r"\d{16}", r"[\w.]+@[\w.]+", r"^[A-Z0-9]{6}$",
    r"^[A-Z]{4} [0-9]{7}$", r"^[A-Z0-9]{4}-[A-Z0-9]{4}$", r"^[0-9]{13}$", r"^[0-9]{12}$",
    r"^[0-9.]{12}-[0-9.]{7}$", r"^[0-9.-]{20}$", r"^[A-Z0-9 \-]+$", r"\d{4}", r"\d{15}",
    r"^[IVX]+-[A-C]$", r"^[A-Za-z0-9]{4}-[A-Za-z0-9]{4}$", r"^[A-Z]{3}-[A-Z0-9]{4}-[0-9]$",
    r"^[A-Z]{3}-[A-Z0-9]{4}$", r"^[A-Z]{3}-[0-9]{4}$", r"^[A-Z]{2}-[0-9]{4}$",
    r"^[A-Z]{1,2} [0-9]{4} [A-Z]{1,3}$", r"^[A-Z] [0-9]{4} [A-Z]{3}$", r"^[A-Z0-9]{4}/DU/2026$",
    r"^[A-Z0-9]{3}-[A-Z0-9]{4}$", r"^[A-Z0-9]{10}$", r"^[A-HJ-NPR-Z0-9]{17}$",
    r"^[0-9]{8}[A-Z0-9]{6}$", r"^[0-9]{8}$", r"^[0-9]{3}[A-Z]$", r"^[0-9]{3}/NK/[IVX]+/2026$",
    r"^[0-9]{2}:[0-9]{2}$", r"^[0-9]{2}-[0-9]{3}-[0-9]{2}$", r"^[0-9]{11}$", r"^VR-[A-Z0-9]{6}$",
    r"^TS/[0-9]{3}/[IVX]+/2026$", r"^TRX-[A-Z0-9]{4}-[A-Z0-9]{4}$",
    r"^SN-[A-Z0-9]{4}-[A-Z0-9]{4}-[A-Z0-9]{2}$", r"^RC-[A-Z]{4}-[0-9]{3}$",
    r"^RC-[A-Z0-9]{4}-[0-9]{3}$", r"^QT/III/2026/[A-Z0-9]{3}$", r"^PTW-[A-Za-z0-9]{4}$",
    r"^PT-[A-Z0-9]{6}$", r"^PR-2026-[A-Z0-9]{4}$", r"^POD-[A-Z0-9]{6}$",
    r"^PL-[IVX]+/2026/[A-Z0-9]{4}$", r"^NSX-[A-Z0-9]{10}$", r"^NS [0-9]{3}$",
    r"^LIB-[A-Za-z0-9]{6}$", r"^KB[A-Z0-9]{6}$", r"^HF-[A-Za-z0-9]{6}$", r"^GYM-[A-Z0-9]{5}$",
    r"^GRN-[A-Z0-9]{5}$", r"^GP-[IVX]+-[0-9]{4}$", r"^EC-[IVX]+-2026-[A-Z0-9]{3}$",
    r"^E-[A-Z0-9]{5}$", r"^CLM-[A-Z0-9]{5}$", r"^CK-[A-Z0-9]{5}$", r"^CD/2026/[IVX]+/[0-9]{3}$",
    r"^CC-[0-9]{4}-[A-Z0-9]{2}$", r"^AL-[A-Z0-9]{4}-2026$", r"^045/SK/[IVX]+/2026$",
    r"^#T-[A-Z0-9]{5}$", r"^#P-[A-Z0-9]{5}$", r"[A-Z ]+", r"[A-Z]{2}-\d{4}", r"\d+\.\d{2}",
    r"(abc|def)\d+", r"(a|b)*c", "", r"[A-Z]{3}-\d{3}", r"[A-Z]{2} \d{4} [A-Z]{2} \d{4}",
    r"[A-Z]\d", r"\d{8,}", r"[A-Z]-\d+",
]

CONSTRUCTS = [
    r"(?i)inv-\d+", r"(?i:ab)C", r"[^a-c]x", r"[^a]b", r".a.", r"(?s).+", r"\Aab\Z", r"(?m)^a$",
    r"\bab\b", r"a\Bb", r"a{2,4}b", r"a{2,}", r"a??b", r"a+?b", r"(?:ab){2,3}c", r"(ab|cd|e)f",
    r"(?:x|yz)(?:1|23)", r"\w+\s\W", r"\D\S\d", r"(?a)\w+", r"(?x) a b \d ", r"[\d.,]+",
    r"(?i)[a-c]+é", r"é{2}", r"(?i)straße", r"[Ā-ſ]+", r"a|", r"(?:)a", r"a$",
    r"a?a?a?aaa", r"x*y*z*", r"(a)(b)?", r"(?P<n>ab)+", r"[-+]?\d{1,3}",
]

EXTRA_ACCEPTED_PATTERNS = [
    r"(a|b|c)*",
    r"(a|[bc])*",
    r"([a-c]|d)*",
    r"(?i)(?m)a",
    r"a{}",
    r"a{,}",
    r"a{,3}",
    r"a$\n",
    r"(?m)^a$\n^b$",
    r"(?i)[Ā-ſ]+",
    r"(?i)k+",
    r"(?i)i+",
    r"(?i)s+",
    r"(?a)(?i)[a-z]+",
    r"(?x) a # comment\n b",
    r"(?#a comment)abc",
    r"[]a]+",
    r"[^]a]+",
    r"[a-]+",
    r"[-a]+",
    r"[--0]+",
    r"\x41\u00e9\U0001f600",
    r"\0\07\101",
    r"[\b\t\n\r\f\v]",
    r"[\d\s\w]+",
    r"[\D\S\W]+",
    r"(?i:a(?-i:b))c",
    r"a{1}",
    r"a{0}",
    r"a{0,0}",
    r"a{100}",  # counts as 1 unbounded repeat (BIG_REPEAT=100), <= 3 so accepted
    r"a{100}b{100}c{100}",  # 3 unbounded repeats: accepted
    r"a" * 200,  # exact MAX_PATTERN_LENGTH
]

REFUSED_PATTERNS = [
    # From test_ocr_fields_schema.py
    "(a+)+",
    "(a*)*b",
    "(a|aa)+",
    "(?=a)b",
    "(?!a)b",
    "(?<=a)b",
    r"(a)\1",
    "a*a*a*a*b",
    "a" * 201,
    # From test_ocr_fields_patterns.py
    "x{2001}",
    "(?:abcdefghij){0,99}" * 2,
    "(?>a+)b",
    "a++b",
    "a*+b",
    "a?+b",
    "a{1,2}+b",
    "(?P<x>a)(?(x)b|c)",
    "(?!)",
    # Additional edge cases: invalid vs unsafe
    "(",
    ")",
    "[",
    "[]",
    "[^]",
    "[z-a]",
    r"[\d-a]",
    r"[a-\d]",
    "a{3,2}",
    "a**",
    "^*",
    r"\b+",
    "(?=a)+",
    "(?<!ab)c",
    "(?<=ab|c)d",
    r"(a)\2",
    r"\1(a)",
    r"(?P<x>a)(?P=x)",
    r"(?P<x>a)(?P=y)",
    r"(?P<x>a)(?P<x>b)",
    r"(?P<1bad>a)",
    r"(?P<x>a)(?(y)b|c)",
    r"(?P<x>a)(?(x)b|c|d)",
    "a(?i)",
    "(?-u:a)",
    "(?a-u:a)",
    "(?au:a)",
    "(?L)a",
    "(?-i)a",
    "(?i-i:a)",
    "(?-:a)",
    "(?#unclosed",
    r"\q",
    r"\x4",
    r"\u123",
    r"\U0001234",
    r"\U00110000",
    "\\",
    "(a|b|)*",
    "(a|a)*",
    "a{100}b{100}c{100}d{100}",
    "a{99999999999}",
    r"[\A]",
    r"[\B]",
    r"[\Z]",
    r"[\8]",
]

ALPHABET = "aAbcCdefxyzXIV019 .-/#:@_éÉßẞıİſK\n\t\x1c\u00a0\u3000Kk٠١😀"


def generated(pattern: str, rng: random.Random) -> str:
    constants = sre_constants

    def one_of(items: Any) -> str:
        pool = [
            ch
            for ch in ALPHABET + "BDGHJNPRSTZ23456789"
            if re.fullmatch(patterns_mod._class_source(items), ch)
        ]
        return rng.choice(pool) if pool else "?"

    def write(tree: Any) -> str:
        out: list[str] = []
        for op, arg in tree:
            if op is constants.LITERAL:
                out.append(chr(arg))
            elif op is constants.NOT_LITERAL:
                out.append("q" if arg != ord("q") else "r")
            elif op is constants.ANY:
                out.append(rng.choice("a9 -é"))
            elif op is constants.IN:
                out.append(one_of(arg))
            elif op is constants.SUBPATTERN:
                out.append(write(arg[-1]))
            elif op is constants.BRANCH:
                out.append(write(rng.choice(arg[1])))
            elif op in (constants.MAX_REPEAT, constants.MIN_REPEAT):
                low, high, inner = arg
                top = min(high, low + 3)
                out.extend(write(inner) for _ in range(rng.randint(low, top)))
        return "".join(out)

    return write(sre_parse.parse(pattern))


def mutated(text: str, rng: random.Random) -> str:
    if not text:
        return rng.choice(["", "a", " ", "é"])
    at = rng.randrange(len(text))
    how = rng.randrange(5)
    if how == 0:
        return text[:at] + text[at + 1 :]
    if how == 1:
        return text[:at] + rng.choice(ALPHABET) + text[at:]
    if how == 2:
        return text[:at] + rng.choice(ALPHABET) + text[at + 1 :]
    if how == 3:
        return text.swapcase()
    return text + rng.choice(ALPHABET)


def texts_for(pattern: str, rng: random.Random, count: int = 12) -> list[str]:
    out = [
        "", "a", "A", "0012345678901234", "AB-1234", "andi@example.com", "ABC 123",
        "a\n", "a\nb", "éé", "STRASSE", "Straße", "STRAẞE", "ıİiI", "ſS", "KkK",
        "١٢٣٤", " \t\x1c\u00a0", "Aé😀",
    ]
    for _ in range(count):
        text = generated(pattern, rng)
        out += [text, mutated(text, rng)]
    # Deduplicate while preserving order
    return list(dict.fromkeys(out))


def build_patterns_cases() -> dict[str, Any]:
    accepted_cases: list[dict[str, Any]] = []
    all_accepted = IN_USE + CONSTRUCTS + EXTRA_ACCEPTED_PATTERNS
    for pat in all_accepted:
        rng = random.Random(pat)
        cp = compile_pattern(pat)
        checks = []
        for text in texts_for(pat, rng, count=8):
            try:
                matched = cp.fullmatch(text)
                checks.append({"text": text, "match": matched, "error": None})
            except PatternTooCostly as exc:
                checks.append({"text": text, "match": False, "error": exc.reason})
        accepted_cases.append(
            {
                "pattern": pat,
                "min_width": cp.min_width,
                "state_count": len(cp._kind),
                "checks": checks,
            }
        )

    # Random subset patterns (deterministic seed matching Python tests)
    rng = random.Random(20261125)
    atoms = ["a", "b", "[ab]", "[^a]", r"\d", r"\w", ".", "x", "-", r"\.", "[A-C]", "é"]
    repeats = ["", "", "", "?", "*", "+", "{2}", "{1,3}", "{0,2}", "{2,}", "??", "*?"]
    random_cases: list[dict[str, Any]] = []
    for _ in range(150):
        pieces = []
        for _ in range(rng.randint(1, 6)):
            atom = rng.choice(atoms)
            if rng.random() < 0.15:
                atom = "(?:" + atom + rng.choice(atoms) + ")"
            pieces.append(atom + rng.choice(repeats))
        if rng.random() < 0.25:
            pieces = ["(" + "".join(pieces[:2]) + "|" + rng.choice(atoms) + ")", *pieces[2:]]
        pat = rng.choice(["", "", "^", "(?i)"]) + "".join(pieces) + rng.choice(["", "", "$"])
        try:
            cp = compile_pattern(pat)
        except PatternRefused as exc:
            random_cases.append({"pattern": pat, "refused": exc.reason})
            continue
        checks = []
        for text in texts_for(pat, rng, count=4)[:12]:
            matched = cp.fullmatch(text)
            assert matched is (re.fullmatch(pat, text) is not None)
            checks.append({"text": text, "match": matched, "error": None})
        random_cases.append(
            {
                "pattern": pat,
                "refused": None,
                "min_width": cp.min_width,
                "state_count": len(cp._kind),
                "checks": checks,
            }
        )

    refused_cases: list[dict[str, Any]] = []
    for pat in REFUSED_PATTERNS:
        try:
            cp = compile_pattern(pat)
            raise AssertionError(f"Expected refusal for {pat!r}, got compiled")
        except PatternRefused as exc:
            refused_cases.append({"pattern": pat, "reason": exc.reason})

    # Length/cost boundary cases
    boundary_cases = [
        {"pattern": ".*", "text": "x" * MAX_TEXT, "match": True, "error": None},
        {"pattern": ".*", "text": "x" * (MAX_TEXT + 1), "match": False, "error": "too_long_for_pattern"},
        {"pattern": ".+", "text": "é" * MAX_TEXT, "match": True, "error": None},
        {"pattern": ".+", "text": "é" * (MAX_TEXT + 1), "match": False, "error": "too_long_for_pattern"},
        {"pattern": "a?" * 32 + "a" * 32, "text": "a" * 32, "match": True, "error": None},
        {"pattern": "a?" * 32 + "a" * 32, "text": "a" * 31, "match": False, "error": None},
        {"pattern": "a?" * 90 + "b", "text": "aaaaaab", "match": True, "error": None},
        {"pattern": "a?" * 90 + "b", "text": "aaaaaac", "match": False, "error": None},
        {"pattern": "a{0,99}" * 6 + "b", "text": "a" * 250 + "c", "match": False, "error": None},
        {"pattern": r"\w*\w*\w*!", "text": "a" * MAX_TEXT, "match": False, "error": None},
        {"pattern": r"\w*\w*\w*!", "text": "a" * (MAX_TEXT - 1) + "!", "match": True, "error": None},
    ]
    for bc in boundary_cases:
        cp = compile_pattern(bc["pattern"])
        try:
            got = cp.fullmatch(bc["text"])
            assert bc["error"] is None and got == bc["match"]
        except PatternTooCostly as exc:
            assert bc["error"] == exc.reason

    return {
        "accepted": accepted_cases,
        "random": random_cases,
        "refused": refused_cases,
        "boundaries": boundary_cases,
    }


def serialize_field(f: FieldSpec) -> dict[str, Any]:
    return {
        "name": f.name,
        "path": f.path,
        "type": f.type,
        "description": f.description,
        "aliases": list(f.aliases),
        "required": f.required,
        "format": f.format,
        "enum": list(f.enum) if f.enum is not None else None,
        "pattern": f.pattern,
        "pattern_min_width": f.matcher.min_width if f.matcher is not None else None,
        "minimum": str(f.minimum) if f.minimum is not None else None,
        "maximum": str(f.maximum) if f.maximum is not None else None,
        "min_length": f.min_length,
        "max_length": f.max_length,
        "derive": (
            {
                "operation": f.derive.operation,
                "sources": list(f.derive.sources),
                "as_of": f.derive.as_of.isoformat() if f.derive.as_of is not None else None,
            }
            if f.derive is not None
            else None
        ),
        "children": [serialize_field(c) for c in f.children],
        "item": serialize_field(f.item) if f.item is not None else None,
    }


def serialize_limits(lim: Limits) -> dict[str, int]:
    return {
        "max_bytes": lim.max_bytes,
        "max_fields": lim.max_fields,
        "max_depth": lim.max_depth,
        "max_array_items": lim.max_array_items,
        "max_derive_dependencies": lim.max_derive_dependencies,
        "max_name_length": lim.max_name_length,
        "max_description_length": lim.max_description_length,
        "max_aliases": lim.max_aliases,
    }


def small_limits(**overrides: int) -> Limits:
    base = {
        "max_bytes": 4096,
        "max_fields": 6,
        "max_depth": 3,
        "max_array_items": 50,
        "max_derive_dependencies": 2,
        "max_name_length": 12,
        "max_description_length": 20,
        "max_aliases": 2,
    }
    return Limits(**{**base, **overrides})


def derive_chain(levels: int) -> dict[str, Any]:
    schema: dict[str, Any] = {"a": "int", "b": "int"}
    for level in range(levels):
        source = "a" if level == 0 else f"p{level - 1}"
        schema[f"p{level}"] = {
            "type": "int",
            "derive": {"operation": "sum", "operands": [source, "b"]},
        }
    return schema


def build_schema_cases() -> dict[str, Any]:
    default_settings = Settings(_env_file=None)
    default_limits = Limits.from_settings(default_settings)
    SURR = "\\ud800"

    def raw_of(schema: Any) -> str:
        return schema if isinstance(schema, str) else json.dumps(schema, ensure_ascii=False)

    schema_inputs: list[tuple[str, str, Limits]] = [
        # Compact & ordering
        ("compact_order", raw_of({"name": "string", "umur": "int", "berat": "float", "ok": "bool", "tgl": "date"}), default_limits),
        ("compact_all_types", raw_of({
            "a": "string", "b": "int", "c": "integer", "d": "float", "e": "number",
            "f": "decimal", "g": "bool", "h": "boolean", "i": "date", "j": "datetime",
        }), default_limits),
        ("compact_nested", raw_of({
            "supplier": {"name": "string", "address": "string"},
            "items": [{"product_name": "string", "quantity": "int", "unit_price": "decimal"}],
            "tags": ["string"],
            "grand_total": "decimal",
        }), default_limits),
        ("nested_field_called_type", raw_of({"doc": {"type": "string", "name": "string"}}), default_limits),
        # Extended descriptors
        ("extended_all_keywords", raw_of({
            "name": {
                "type": "string",
                "description": "Nama lengkap subjek dokumen",
                "aliases": ["Nama", "Full Name"],
                "required": True,
                "min_length": 2,
                "max_length": 80,
                "pattern": "[A-Z ]+",
            },
            "gender": {"type": "enum", "enum": ["LAKI-LAKI", "PEREMPUAN"]},
            "tanggal_lahir": {"type": "date", "format": "YYYY-MM-DD"},
            "total": {"type": "decimal", "minimum": 0, "maximum": "1000000.50"},
        }), default_limits),
        ("extended_obj_arr", raw_of({
            "buyer": {"type": "object", "description": "Pihak pembeli", "properties": {"name": "string"}},
            "lines": {"type": "array", "items": {"qty": "int"}},
            "skills": {"type": "array", "items": "string"},
        }), default_limits),
        ("extended_date_formats", raw_of({
            "d1": {"type": "date", "format": "YYYY-MM-DD"},
            "d2": {"type": "date", "format": "DD-MM-YYYY"},
            "d3": {"type": "date", "format": "DD/MM/YYYY"},
            "d4": {"type": "date", "format": "DD.MM.YYYY"},
            "d5": {"type": "date", "format": "MM/DD/YYYY"},
            "d6": {"type": "date", "format": "MM-DD-YYYY"},
            "dt": {"type": "datetime", "format": "DD/MM/YYYY"},
        }), default_limits),
        ("extended_number_formats", raw_of({
            "n1": {"type": "decimal", "format": "id"},
            "n2": {"type": "number", "format": "en"},
            "n3": {"type": "integer", "format": "id"},
        }), default_limits),
        # From test_ocr_fields_notation.py
        ("notation_decimal", raw_of({"total": "decimal"}), default_limits),
        # Derive valid
        ("derive_age", raw_of({
            "tanggal_lahir": "date",
            "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir", "as_of": "2026-11-19"}},
        }), default_limits),
        ("derive_array_and_duration", raw_of({
            "items": [{
                "quantity": "int",
                "unit_price": "decimal",
                "subtotal": {"type": "decimal", "derive": {"operation": "product", "operands": ["quantity", "unit_price"]}},
            }],
            "start": "date",
            "end": "date",
            "days": {"type": "int", "derive": {"operation": "duration_days", "from": "start", "to": "end"}},
            "months": {"type": "int", "derive": {"operation": "duration_months", "from": "start", "as_of": "2030-01-01"}},
            "years": {"type": "int", "derive": {"operation": "duration_years", "from": "start", "to": "end"}},
        }), default_limits),
        ("derive_difference_and_chain8", raw_of(derive_chain(8)), default_limits),
        ("derive_chain9_too_deep", raw_of(derive_chain(9)), default_limits),
        # Ordinary patterns kept
        ("patterns_ordinary", raw_of({
            "p1": {"type": "string", "pattern": r"\d{16}"},
            "p2": {"type": "string", "pattern": r"[A-Z]{2}-\d{4}"},
            "p3": {"type": "string", "pattern": r"\d+\.\d{2}"},
            "p4": {"type": "string", "pattern": r"(abc|def)\d+"},
            "p5": {"type": "string", "pattern": "(a|b)*c"},
            "p6": {"type": "string", "pattern": ""},
        }), default_limits),
        # Decimal / numeric edge cases
        ("numeric_edges_valid", raw_of({
            "a": {"type": "int", "minimum": -10, "maximum": 10},
            "b": {"type": "decimal", "minimum": " 10 ", "maximum": "10.00"},
            "c": {"type": "number", "minimum": 1e5, "maximum": 1e308},
            "d": {"type": "decimal", "minimum": 1.50, "maximum": "1.50"},
            "e": {"type": "decimal", "minimum": "1e999999999"},
            "f": {"type": "string", "description": None},
        }), default_limits),
        # Unicode rune length vs byte length
        ("unicode_desc_fits_runes", raw_of({"a": {"type": "string", "description": "é" * 20}}), small_limits()),
        ("unicode_desc_too_long_runes", raw_of({"a": {"type": "string", "description": "é" * 21}}), small_limits()),
        ("unicode_enum_distinct", raw_of({"a": {"type": "enum", "enum": ["Kafé", "Straße", "日本語", "😀"]}}), default_limits),
        ("unicode_enum_casefold_dup", raw_of({"a": {"type": "enum", "enum": ["ß", "SS"]}}), default_limits),
        ("unicode_surrogate_pair_emoji_key", '{"\\uD83D\\uDE00": "string"}', default_limits),
        ("array_item_reason_field", raw_of({"riwayat": [{"__reason__": "string", "institusi": "string", "tahun": "int"}]}), default_limits),
        ("outside_array_same_flat_names_ok", raw_of({"lahir_tanggal": "string", "lahir": {"tanggal": "date"}}), default_limits),
        # Refused vocabulary cases from test_ocr_fields_schema.py
        ("refuse_uuid", raw_of({"a": "uuid"}), default_limits),
        ("refuse_null_type", raw_of({"a": "null"}), default_limits),
        ("refuse_descriptor_null", raw_of({"a": {"type": "null"}}), default_limits),
        ("refuse_obj_with_null_type", raw_of({"a": {"type": "null", "x": "string"}}), default_limits),
        ("refuse_dollar_ref", raw_of({"a": {"type": "string", "$ref": "#/x"}}), default_limits),
        ("refuse_oneOf", raw_of({"a": {"type": "string", "oneOf": []}}), default_limits),
        ("refuse_default", raw_of({"a": {"type": "string", "default": "x"}}), default_limits),
        ("refuse_required_list", raw_of({"a": {"type": "string", "required": ["a"]}}), default_limits),
        ("refuse_int_min_length", raw_of({"a": {"type": "integer", "min_length": 1}}), default_limits),
        ("refuse_str_minimum", raw_of({"a": {"type": "string", "minimum": 1}}), default_limits),
        ("refuse_enum_missing", raw_of({"a": {"type": "enum"}}), default_limits),
        ("refuse_enum_compact", raw_of({"a": "enum"}), default_limits),
        ("refuse_object_compact", raw_of({"a": "object"}), default_limits),
        ("refuse_array_compact", raw_of({"a": "array"}), default_limits),
        ("refuse_str_enum", raw_of({"a": {"type": "string", "enum": ["x"]}}), default_limits),
        ("refuse_obj_props", raw_of({"a": {"type": "object"}}), default_limits),
        ("refuse_obj_empty_props", raw_of({"a": {"type": "object", "properties": {}}}), default_limits),
        ("refuse_arr_items", raw_of({"a": {"type": "array"}}), default_limits),
        ("refuse_arr_empty", raw_of({"a": []}), default_limits),
        ("refuse_arr_two", raw_of({"a": ["string", "int"]}), default_limits),
        ("refuse_nested_arr", raw_of({"a": [["string"]]}), default_limits),
        ("refuse_nested_arr_desc", raw_of({"a": {"type": "array", "items": {"type": "array", "items": "string"}}}), default_limits),
        ("refuse_int_node", raw_of({"a": 5}), default_limits),
        ("refuse_null_node", raw_of({"a": None}), default_limits),
        ("refuse_bad_date_format", raw_of({"a": {"type": "date", "format": "DD Mon YYYY"}}), default_limits),
        ("refuse_bad_num_format", raw_of({"a": {"type": "decimal", "format": "us"}}), default_limits),
        ("refuse_bad_pattern", raw_of({"a": {"type": "string", "pattern": "("}}), default_limits),
        ("refuse_neg_min_len", raw_of({"a": {"type": "string", "min_length": -1}}), default_limits),
        ("refuse_float_min_len", raw_of({"a": {"type": "string", "min_length": 2.0}}), default_limits),
        ("refuse_bool_min_len", raw_of({"a": {"type": "string", "min_length": True}}), default_limits),
        ("refuse_len_range", raw_of({"a": {"type": "string", "min_length": 5, "max_length": 2}}), default_limits),
        ("refuse_num_range", raw_of({"a": {"type": "integer", "minimum": 5, "maximum": 2}}), default_limits),
        ("refuse_min_abc", raw_of({"a": {"type": "integer", "minimum": "abc"}}), default_limits),
        ("refuse_min_nan_str", raw_of({"a": {"type": "integer", "minimum": "NaN"}}), default_limits),
        ("refuse_min_inf_str", raw_of({"a": {"type": "integer", "minimum": "Infinity"}}), default_limits),
        ("refuse_min_1e400", '{"a": {"type": "int", "minimum": 1e400}}', default_limits),
        ("refuse_min_bool", raw_of({"a": {"type": "integer", "minimum": False}}), default_limits),
        ("refuse_aliases_str", raw_of({"a": {"type": "string", "aliases": "Nama"}}), default_limits),
        ("refuse_aliases_int", raw_of({"a": {"type": "string", "aliases": [1]}}), default_limits),
        ("refuse_aliases_blank", raw_of({"a": {"type": "string", "aliases": ["  "]}}), default_limits),
        ("refuse_aliases_null", raw_of({"a": {"type": "string", "aliases": None}}), default_limits),
        ("refuse_desc_int", raw_of({"a": {"type": "string", "description": 5}}), default_limits),
        ("refuse_req_str", raw_of({"a": {"type": "string", "required": "yes"}}), default_limits),
        ("refuse_req_null", raw_of({"a": {"type": "string", "required": None}}), default_limits),
        ("refuse_pattern_null", raw_of({"a": {"type": "string", "pattern": None}}), default_limits),
        ("refuse_min_len_null", raw_of({"a": {"type": "string", "min_length": None}}), default_limits),
        ("refuse_minimum_null", raw_of({"a": {"type": "int", "minimum": None}}), default_limits),
        ("refuse_derive_null", raw_of({"a": {"type": "int", "derive": None}}), default_limits),
        ("refuse_format_null", raw_of({"a": {"type": "date", "format": None}}), default_limits),
        ("refuse_bad_name_space", raw_of({"bad name": "string"}), default_limits),
        ("refuse_bad_name_dot", raw_of({"a.b": "string"}), default_limits),
        ("refuse_bad_name_digit", raw_of({"1a": "string"}), default_limits),
        ("refuse_bad_name_empty", raw_of({"": "string"}), default_limits),
        ("refuse_nested_path", raw_of({"supplier": {"address": "uuid"}}), default_limits),
        # Non-JSON / duplicate keys / constants
        ("refuse_not_json", "not json", default_limits),
        ("refuse_truncated_json", '{"a": "string"', default_limits),
        ("refuse_trailing_json", '{"a": "string"} trailing', default_limits),
        ("refuse_root_array", "[]", default_limits),
        ("refuse_root_string", '"string"', default_limits),
        ("refuse_empty_schema", "{}", default_limits),
        ("refuse_dup_key_top", '{"a": "string", "a": "int"}', default_limits),
        ("refuse_dup_key_nested", '{"a": {"x": "string", "x": "string"}}', default_limits),
        ("refuse_nan_const", '{"a": NaN}', default_limits),
        ("refuse_inf_const", '{"a": {"type": "integer", "minimum": Infinity}}', default_limits),
        ("refuse_deep_arrays", '{"a":' + "[" * 600 + "1" + "]" * 600 + "}", default_limits),
        ("refuse_deep_objects", '{"a":' * 600 + "1" + "}" * 600, default_limits),
        # Limits
        ("limit_too_large", raw_of({"a": "string", "pad": "x" * 5000}), small_limits()),
        ("limit_too_many_fields", raw_of({"a": "string", "o": {"b": "string", "c": "string"}, "l": [{"d": "int", "e": "int"}]}), small_limits()),
        ("limit_exact_fields", raw_of({"a": "string", "o": {"b": "string", "c": "string"}, "l": [{"d": "int", "e": "int"}]}), small_limits(max_fields=7)),
        ("limit_too_deep", raw_of({"a": {"b": {"c": {"d": "string"}}}}), small_limits(max_depth=3)),
        ("limit_name_len", raw_of({"x" * 13: "string"}), small_limits()),
        ("limit_desc_len", raw_of({"a": {"type": "string", "description": "d" * 21}}), small_limits()),
        ("limit_too_many_aliases", raw_of({"a": {"type": "string", "aliases": ["a", "b", "c"]}}), small_limits()),
        ("limit_alias_too_long", raw_of({"a": {"type": "string", "aliases": ["a" * 101]}}), small_limits()),
        ("limit_enum_too_large", raw_of({"a": {"type": "enum", "enum": [str(i) for i in range(101)]}}), default_limits),
        ("limit_enum_dup", raw_of({"a": {"type": "enum", "enum": ["x", "x"]}}), default_limits),
        ("limit_enum_blank", raw_of({"a": {"type": "enum", "enum": [" "]}}), default_limits),
        ("limit_enum_item_len", raw_of({"a": {"type": "enum", "enum": ["x" * 101]}}), default_limits),
        # Derive errors
        ("derive_eval", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "eval", "from": "tanggal_lahir"}}}), default_limits),
        ("derive_missing_op", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"from": "tanggal_lahir"}}}), default_limits),
        ("derive_missing_src", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years"}}}), default_limits),
        ("derive_unknown_field", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "nope"}}}), default_limits),
        ("derive_self_cycle", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "umur"}}}), default_limits),
        ("derive_bad_as_of", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir", "as_of": "19/11/2026"}}}), default_limits),
        ("derive_extra_kw", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir", "code": "x"}}}), default_limits),
        ("derive_age_with_to", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir", "to": "umur"}}}), default_limits),
        ("derive_age_with_operands", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir", "operands": ["a"]}}}), default_limits),
        ("derive_from_list", raw_of({"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": ["tanggal_lahir", "umur"]}}}), default_limits),
        ("derive_cycle_2", raw_of({
            "a": {"type": "integer", "derive": {"operation": "sum", "operands": ["b", "c"]}},
            "b": {"type": "integer", "derive": {"operation": "sum", "operands": ["c", "a"]}},
            "c": "integer",
        }), default_limits),
        ("derive_too_many_deps", raw_of({
            "t": {"type": "integer", "derive": {"operation": "sum", "operands": ["a", "b", "c"]}},
            "a": "integer", "b": "integer", "c": "integer",
        }), small_limits()),
        ("derive_mismatch_date_input", raw_of({"d": "string", "n": {"type": "integer", "derive": {"operation": "age_in_years", "from": "d"}}}), default_limits),
        ("derive_mismatch_num_input", raw_of({"a": "string", "b": "integer", "t": {"type": "integer", "derive": {"operation": "sum", "operands": ["a", "b"]}}}), default_limits),
        ("derive_mismatch_output", raw_of({"d": "date", "t": {"type": "decimal", "derive": {"operation": "age_in_years", "from": "d"}}}), default_limits),
        ("derive_on_string", raw_of({"d": "date", "t": {"type": "string", "derive": {"operation": "age_in_years", "from": "d"}}}), default_limits),
        ("derive_diff_3_operands", raw_of({"a": "int", "b": "int", "c": "int", "d": {"type": "int", "derive": {"operation": "difference", "operands": ["a", "b", "c"]}}}), default_limits),
        ("derive_sum_1_operand", raw_of({"a": "int", "d": {"type": "int", "derive": {"operation": "sum", "operands": ["a"]}}}), default_limits),
        ("derive_scalar_array_item", raw_of({"angka": [{"type": "int", "derive": {"operation": "sum", "operands": ["a", "b"]}}]}), default_limits),
        ("derive_duration_to_and_as_of", raw_of({
            "mulai": "date", "selesai": "date",
            "lama": {"type": "int", "derive": {"operation": "duration_days", "from": "mulai", "to": "selesai", "as_of": "2030-01-01"}},
        }), default_limits),
        # Item name collisions (test_ocr_fields_array_items.py)
        ("item_collision_1", raw_of({"items": [{"lahir_tanggal": "string", "lahir": {"tanggal": "date"}}]}), default_limits),
        ("item_collision_2", raw_of({"items": [{"a": {"b_c": "string"}, "a_b": {"c": "string"}}]}), default_limits),
        ("item_collision_3", raw_of({"items": [{"x": {"y": {"z": "int"}}, "x_y_z": "int"}]}), default_limits),
        # Untrusted inputs (test_ocr_fields_untrusted.py)
        ("untrusted_format_list", raw_of({"d": {"type": "date", "format": ["x"]}}), default_limits),
        ("untrusted_format_obj", raw_of({"n": {"type": "int", "format": {"a": 1}}}), default_limits),
        ("untrusted_derive_op_list", raw_of({"s": "date", "d": {"type": "int", "derive": {"operation": ["sum"], "from": "s"}}}), default_limits),
        ("untrusted_surr_key", f'{{"a{SURR}": "string"}}', default_limits),
        ("untrusted_surr_dup_key", f'{{"{SURR}": "string", "{SURR}": "int"}}', default_limits),
        ("untrusted_surr_diff_keys", '{"\\ud800": "string", "\\ud801": "int"}', default_limits),
        ("untrusted_surr_alias", f'{{"a": {{"type": "string", "aliases": ["nama {SURR}"]}}}}', default_limits),
        ("untrusted_surr_desc", f'{{"a": {{"type": "string", "description": "x{SURR}y"}}}}', default_limits),
        ("untrusted_surr_enum", f'{{"a": {{"type": "enum", "enum": ["{SURR}"]}}}}', default_limits),
        ("untrusted_surr_pattern", f'{{"a": {{"type": "string", "pattern": "{SURR}"}}}}', default_limits),
        ("untrusted_surr_min", f'{{"a": {{"type": "int", "minimum": "{SURR}"}}}}', default_limits),
        ("untrusted_huge_name_echo", raw_of({"a" * 20000: "string"}), default_limits),
    ]

    schema_cases = []
    for name, raw, lim in schema_inputs:
        entry: dict[str, Any] = {"name": name, "raw": raw, "limits": serialize_limits(lim)}
        try:
            spec: SchemaSpec = parse_schema(raw, lim)
            entry["ok"] = True
            entry["field_count"] = spec.field_count
            entry["root"] = serialize_field(spec.root)
            entry["walk_paths"] = [f.path for f in spec.walk()]
        except InvalidSchemaError as exc:
            entry["ok"] = False
            entry["error"] = {
                "code": exc.code,
                "status_code": exc.status_code,
                "message": exc.message,
                "details": exc.details,
            }
        schema_cases.append(entry)

    # Options cases
    option_inputs: list[tuple[str, str | None]] = [
        ("none", None),
        ("empty", ""),
        ("whitespace", "   \t\n "),
        ("empty_obj", "{}"),
        ("all_valid", json.dumps({
            "evidence": "detailed",
            "semantic": "off",
            "date_order": "dmy",
            "number_style": "id",
            "reference_date": "2026-11-19",
        })),
        ("minimal_required_mdy_en", json.dumps({
            "evidence": "minimal",
            "semantic": "required",
            "date_order": "mdy",
            "number_style": "en",
            "reference_date": "2024-02-29",
        })),
        ("null_optional_fields", json.dumps({
            "date_order": None,
            "number_style": None,
            "reference_date": None,
        })),
        ("null_evidence", json.dumps({"evidence": None})),
        ("null_semantic", json.dumps({"semantic": None})),
        ("not_json", "nope"),
        ("not_object", "[]"),
        ("bad_evidence", '{"evidence": "everything"}'),
        ("bad_semantic", '{"semantic": "maybe"}'),
        ("bad_date_order", '{"date_order": "xyz"}'),
        ("bad_number_style", '{"number_style": "us"}'),
        ("bad_ref_date_word", '{"reference_date": "tomorrow"}'),
        ("bad_ref_date_nonleap", '{"reference_date": "2025-02-29"}'),
        ("bad_ref_date_year0", '{"reference_date": "0000-01-01"}'),
        ("bad_ref_date_arabic", '{"reference_date": "٢٠٢٦-٠١-٠١"}'),
        ("bad_ref_date_int", '{"reference_date": 20260101}'),
        ("unknown_key", '{"unknown": 1}'),
        ("dup_key", '{"evidence": "full", "evidence": "none"}'),
        ("list_evidence", '{"evidence": ["minimal"]}'),
        ("obj_semantic", '{"semantic": {"a": 1}}'),
        ("int_date_order", '{"date_order": 5}'),
        ("bool_number_style", '{"number_style": true}'),
        ("surrogate_unknown_key", f'{{"{SURR}": 1}}'),
        ("surrogate_evidence_val", f'{{"evidence": "{SURR}"}}'),
        ("surrogate_prefixed_key", f'{{"x{SURR}": [1]}}'),
        ("long_unknown_key", json.dumps({"k" * 60: 1})),
    ]
    option_cases = []
    for name, raw in option_inputs:
        entry = {"name": name, "raw": raw}
        try:
            opt: Options = parse_options(raw)
            entry["ok"] = True
            entry["options"] = {
                "evidence": opt.evidence,
                "semantic": opt.semantic,
                "date_order": opt.date_order,
                "number_style": opt.number_style,
                "reference_date": opt.reference_date.isoformat() if opt.reference_date else None,
            }
        except InvalidOptionsError as exc:
            entry["ok"] = False
            entry["error"] = {
                "code": exc.code,
                "status_code": exc.status_code,
                "message": exc.message,
                "details": exc.details,
            }
        option_cases.append(entry)

    # require_reference_dates cases
    ref_date_inputs = [
        ("age_no_ref", {"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir"}}}, None),
        ("age_with_opt_ref", {"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir"}}}, '{"reference_date": "2026-11-19"}'),
        ("age_with_as_of", {"tanggal_lahir": "date", "umur": {"type": "int", "derive": {"operation": "age_in_years", "from": "tanggal_lahir", "as_of": "2026-11-19"}}}, None),
        ("nested_obj_age_no_ref", {"person": {"dob": "date", "age": {"type": "int", "derive": {"operation": "age_in_years", "from": "dob"}}}}, None),
        ("array_item_age_no_ref", {"people": [{"dob": "date", "age": {"type": "int", "derive": {"operation": "age_in_years", "from": "dob"}}}]}, None),
        ("duration_two_sources_ok", {"a": "date", "b": "date", "d": {"type": "int", "derive": {"operation": "duration_days", "from": "a", "to": "b"}}}, None),
    ]
    ref_date_cases = []
    for name, schema_obj, opt_raw in ref_date_inputs:
        spec = parse_schema(json.dumps(schema_obj), default_limits)
        opt = parse_options(opt_raw)
        entry = {"name": name, "raw_schema": json.dumps(schema_obj), "raw_options": opt_raw}
        try:
            require_reference_dates(spec.root, opt)
            entry["ok"] = True
        except InvalidSchemaError as exc:
            entry["ok"] = False
            entry["error"] = {
                "code": exc.code,
                "status_code": exc.status_code,
                "message": exc.message,
                "details": exc.details,
            }
        ref_date_cases.append(entry)

    # Capabilities snapshot
    cap = FieldsCapabilities(
        schema_version=SCHEMA_VERSION,
        types=sorted(set(TYPE_NAMES)),
        keywords=sorted(DESCRIPTOR_KEYWORDS),
        derive_operations=sorted(DERIVE_OPERATIONS),
        limits={
            "schema_bytes": default_settings.ocr_schema_max_bytes,
            "fields": default_settings.ocr_schema_max_fields,
            "depth": default_settings.ocr_schema_max_depth,
            "array_items": default_settings.ocr_schema_max_array_items,
            "derive_dependencies": default_settings.ocr_schema_max_derive_dependencies,
            "derive_depth": MAX_DERIVE_DEPTH,
            "document_characters": default_settings.ocr_extract_max_chars,
            "output_bytes": default_settings.ocr_extract_max_output_bytes,
            "deadline_seconds": default_settings.ocr_extract_deadline_seconds,
        },
        semantic=SemanticMeta(requested="auto", status="unavailable", reason="disabled"),
    )

    return {
        "schema_cases": schema_cases,
        "option_cases": option_cases,
        "reference_date_cases": ref_date_cases,
        "capabilities_default": cap.model_dump(),
    }


def main() -> None:
    OUT_DIR.mkdir(parents=True, exist_ok=True)
    patterns_data = build_patterns_cases()
    schema_data = build_schema_cases()

    p_path = OUT_DIR / "patterns_cases.json"
    s_path = OUT_DIR / "schema_cases.json"
    p_path.write_text(json.dumps(patterns_data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    s_path.write_text(json.dumps(schema_data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

    p_checks = sum(len(c["checks"]) for c in patterns_data["accepted"]) + sum(
        len(c.get("checks", [])) for c in patterns_data["random"]
    )
    print(
        f"Wrote {p_path}: accepted={len(patterns_data['accepted'])}, "
        f"random={len(patterns_data['random'])}, refused={len(patterns_data['refused'])}, "
        f"boundaries={len(patterns_data['boundaries'])}, total_match_checks={p_checks}"
    )
    print(
        f"Wrote {s_path}: schema={len(schema_data['schema_cases'])}, "
        f"options={len(schema_data['option_cases'])}, "
        f"ref_dates={len(schema_data['reference_date_cases'])}"
    )


if __name__ == "__main__":
    main()
