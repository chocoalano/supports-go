#!/usr/bin/env python3
"""Differential fuzzing of the field engine: the recorded corpus documents, damaged.

Each case takes one document of `engine_cases.json.gz`, drops, moves, splits and misreads
parts of it, adds derived fields to its schema, picks engine settings and scripted re-read and
glyph answers, and records what the *baseline* engine says. `TestEngineReplaysTheBaseline`
then asks the Go engine the same. Seeded, so a run can be repeated.

    <baseline venv>/bin/python scripts/gen_fields_engine_fuzz.py --cases 5000 --out /tmp/f.json.gz
    FSA_FIELDS_REPLAY=/tmp/f.json.gz go test ./internal/fields -run TestEngineReplaysTheBaseline
"""

from __future__ import annotations

import argparse
import copy
import gzip
import json
import random
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
BASELINE = ROOT.parent / "supports"
SOURCE = ROOT / "internal" / "fields" / "testdata" / "engine_cases.json.gz"
sys.path[:0] = [str(BASELINE), str(ROOT / "scripts")]

from gen_fields_engine_cases import recorded_glyphs, recorded_reread, serialise  # noqa: E402

from app.core.config import get_settings  # noqa: E402
from app.services.ocr.fields.document import DocumentModel  # noqa: E402
from app.services.ocr.fields.engine import FieldEngine  # noqa: E402
from app.services.ocr.fields.schema import Limits, parse_options, parse_schema  # noqa: E402
from app.services.ocr.glyphs import CONFUSABLE, Evidence  # noqa: E402
from app.services.ocr.types import Box, Line, Page, Word  # noqa: E402

LOOK_ALIKES = {"0": "O", "O": "0", "o": "0", "1": "l", "l": "1", "I": "1", "5": "S", "S": "5",
               "8": "B", "B": "8", ".": ",", ",": "."}  # fmt: skip
EXTRA_WORDS = ["Total", "Subtotal", ":", "-", "[x]", "[ ]", "☑", "☐", "•", "1.", "I.", "(IDR)",
               "No", "TOTAL:", "Qty", "Oty", "|", "/", "Rp", "12.500,00", "2024-03-05", "n/a"]  # fmt: skip


def damage(case: dict, rng: random.Random) -> list[Page]:
    lines = copy.deepcopy(case["lines"])
    kinds = rng.sample(
        ["drop_lines", "drop_words", "jitter", "confidence", "duplicate", "misread", "pages",
         "insert", "tilt", "merge", "native", "case"],
        rng.randint(0, 4),
    )  # fmt: skip
    if "drop_lines" in kinds:
        share = rng.choice([0.03, 0.1, 0.3])
        lines = [ln for ln in lines if rng.random() > share]
    if "duplicate" in kinds and lines:
        for _ in range(rng.randint(1, 5)):
            twin = copy.deepcopy(rng.choice(lines))
            dy = rng.choice([0.012, 0.02, 0.05, -0.012])
            for item in [twin, *twin["words"]]:
                if item["box"]:
                    item["box"][1] = round(min(max(item["box"][1] + dy, 0), 0.98), 6)
            lines.insert(rng.randrange(len(lines) + 1), twin)
    if "merge" in kinds:
        for _ in range(min(rng.randint(1, 4), max(len(lines) - 2, 0))):
            at = rng.randrange(len(lines) - 1)
            if lines[at]["page"] == lines[at + 1]["page"]:
                lines[at]["words"] += lines.pop(at + 1)["words"]
    for ln in lines:
        words = []
        for word in ln["words"]:
            if "drop_words" in kinds and rng.random() < 0.06:
                continue
            if "jitter" in kinds and word["box"] and rng.random() < 0.3:
                size = rng.choice([0.002, 0.01, 0.04])
                for axis in (0, 1):
                    moved = word["box"][axis] + rng.uniform(-size, size)
                    word["box"][axis] = round(min(max(moved, 0), 0.97), 6)
            if "confidence" in kinds and rng.random() < 0.5:
                word["confidence"] = round(rng.uniform(0.15, 0.99), 4)
            if "misread" in kinds and rng.random() < 0.15:
                spots = [i for i, c in enumerate(word["text"]) if c in LOOK_ALIKES]
                if spots:
                    i = rng.choice(spots)
                    word["text"] = word["text"][:i] + LOOK_ALIKES[word["text"][i]] + word["text"][i + 1 :]
                elif len(word["text"]) > 2:
                    i = rng.randrange(len(word["text"]))
                    word["text"] = word["text"][:i] + word["text"][i + 1 :]
            if "case" in kinds and rng.random() < 0.1:
                word["text"] = rng.choice([word["text"].upper(), word["text"].lower(), word["text"] + ":"])
            words.append(word)
        if "insert" in kinds and words and rng.random() < 0.12:
            at = rng.randrange(len(words) + 1)
            model = words[min(at, len(words) - 1)]
            box = model["box"] and list(model["box"])
            if box:
                if at == len(words):
                    box[0] = round(min(box[0] + box[2] + rng.choice([0.008, 0.08]), 0.95), 6)
                else:
                    box[0] = round(max(box[0] - 0.03, 0), 6)
                box[2] = 0.025
            words.insert(at, {"text": rng.choice(EXTRA_WORDS), "confidence": model["confidence"], "box": box})
        ln["words"] = words
        if "tilt" in kinds:
            for word in words:
                if word["box"]:
                    word["box"][1] = round(min(max(word["box"][1] + 0.025 * (word["box"][0] - 0.5), 0), 0.98), 6)
    lines = [ln for ln in lines if ln["words"]]
    if "pages" in kinds and len(lines) > 4:
        cut = rng.randrange(2, len(lines) - 1)
        for ln in lines[cut:]:
            ln["page"] += 1

    native = "native" in kinds
    pages: dict[int, list[Line]] = {}
    for ln in sorted(lines, key=lambda item: item["page"]):
        words = [
            Word(i, w["text"], None if native else w["confidence"], w["box"] and Box(*w["box"]))
            for i, w in enumerate(ln["words"])
        ]
        boxes = [w.box for w in words if w.box]
        box = None
        if boxes:
            left, top = min(b.x for b in boxes), min(b.y for b in boxes)
            right = max(b.x + b.width for b in boxes)
            bottom = max(b.y + b.height for b in boxes)
            box = Box(round(left, 6), round(top, 6), round(right - left, 6), round(bottom - top, 6))
        into = pages.setdefault(ln["page"], [])
        into.append(Line(len(into), " ".join(w.text for w in words), None, box, words))

    return [
        Page(number, "native" if native else "ocr", "completed", "", None, found)
        for number, found in pages.items()
    ]


def with_derivations(schema: str, rng: random.Random) -> str:
    """Add computed fields over the numbers and dates a schema already has."""
    root = json.loads(schema)
    if rng.random() > 0.45:
        return schema

    def kind(node):
        return node if isinstance(node, str) else node.get("type") if isinstance(node, dict) else None

    scopes = [root]
    scopes += [
        node["items"]["properties"]
        for node in root.values()
        if isinstance(node, dict) and isinstance(node.get("items"), dict)
        and "properties" in node["items"]
    ]  # fmt: skip
    for scope in scopes:
        numbers = [n for n, v in scope.items() if kind(v) in ("integer", "number", "decimal")]
        dates = [n for n, v in scope.items() if kind(v) in ("date", "datetime")]
        if len(numbers) >= 2:
            operation = rng.choice(["sum", "difference", "product"])
            count = 2 if operation == "difference" else rng.randint(2, min(3, len(numbers)))
            scope["computed_figure"] = {
                "type": rng.choice(["decimal", "decimal", "number", "integer"]),
                "derive": {"operation": operation, "operands": rng.sample(numbers, count)},
            }
            if rng.random() < 0.4:
                scope["computed_again"] = {
                    "type": "decimal",
                    "derive": {"operation": "product", "operands": ["computed_figure", numbers[0]]},
                }
        # A figure the page also writes: it agrees with the derivation, or conflicts with it.
        if len(numbers) >= 3 and rng.random() < 0.6:
            target, *others = rng.sample(numbers, len(numbers))
            node = scope[target] if isinstance(scope[target], dict) else {"type": scope[target]}
            operation = rng.choice(["sum", "difference", "product"])
            scope[target] = {**node, "derive": {"operation": operation, "operands": others[:2]}}
        if rng.random() < 0.15 and scope is not root:
            # item structures the engine does not read, or reads flattened
            scope["tags"] = {"type": "array", "items": "string"}
        if rng.random() < 0.2:
            names = [n for n, v in scope.items() if kind(v) == "string" and "_" in n]
            if names:
                parent, child = rng.choice(names).split("_", 1)
                if parent not in scope:
                    scope[parent] = {"type": "object", "properties": {child: "string"}}
        if dates:
            operation = rng.choice(["age_in_years", "duration_days", "duration_months", "duration_years"])
            derive = {"operation": operation, "from": rng.choice(dates)}
            if operation != "age_in_years" and len(dates) > 1 and rng.random() < 0.5:
                derive["to"] = rng.choice(dates)
            elif rng.random() < 0.5:
                derive["as_of"] = rng.choice(["2026-01-31", "1990-05-05", "2031-12-01"])
            scope["computed_span"] = {"type": "integer", "derive": derive}

    return json.dumps(root, ensure_ascii=False)


def with_options(options: str, rng: random.Random) -> str:
    out = json.loads(options)
    if rng.random() < 0.15:
        out["date_order"] = rng.choice(["dmy", "mdy", "ymd"])
    if rng.random() < 0.15:
        out["number_style"] = rng.choice(["id", "en"])
    out["reference_date"] = out.get("reference_date") or rng.choice(["2026-06-30", "2001-02-28"])

    return json.dumps(out)


def scripted_reread(doc: DocumentModel, rng: random.Random):
    def reread(page, box, languages, scale):
        inside = []
        for line in doc.lines:
            if line.page != page:
                continue
            for word in line.words:
                if word.box is None:
                    continue
                x, y = word.box.x + word.box.width / 2, word.box.y + word.box.height / 2
                if box.x <= x <= box.x + box.width and box.y <= y <= box.y + box.height:
                    inside.append(word.text)
        text = " ".join(inside)
        roll = rng.random()
        if roll < 0.5:
            return text or None
        if roll < 0.6:
            return None
        if roll < 0.85 and text:
            spots = [i for i, c in enumerate(text) if c in LOOK_ALIKES]
            if spots:
                i = rng.choice(spots)
                return text[:i] + LOOK_ALIKES[text[i]] + text[i + 1 :]
            return text[:-1]
        if roll < 0.93:
            return f"x {text} y"

        return rng.choice(["", "???", "12.000", "05-03-2024"])

    return reread


def scripted_glyphs(rng: random.Random):
    def glyphs(page, box, text):
        if rng.random() < 0.2:
            return None
        found = []
        for index, char in enumerate(text):
            if char in CONFUSABLE and rng.random() < 0.8:
                family = "0Oo" if char in "0Oo" else "Il1|"
                allows = None
                if rng.random() < 0.75:
                    allows = frozenset(rng.sample(family, rng.randint(1, 2)))
                found.append(Evidence(index, char, allows, "scripted"))

        return found

    return glyphs


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--cases", type=int, default=2000)
    parser.add_argument("--seed", type=int, default=1)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()

    with gzip.open(SOURCE) as handle:
        sources = json.load(handle)
    limits = Limits.from_settings(get_settings())

    records, refused, crashed = [], 0, []
    for number in range(args.cases):
        rng = random.Random(args.seed * 1_000_003 + number)
        source = sources[number % len(sources)]
        options_text = with_options(source["options"], rng)
        schema_text = with_derivations(source["schema"], rng)
        settings = {
            "max_array_items": rng.choice([200, 200, 200, 3, 1]),
            "max_rereads": rng.choice([12, 12, 3, 1, 0]),
            "verify_below": rng.choice([0.85, 0.85, 0.99, 0.5]),
            "verify_scope": rng.choice(["critical", "critical", "all"]),
            "glyph_mode": rng.choice(["suggest", "correct", "off"]),
            "max_verify_scale": rng.choice([3.0, 3.0, 1.5]),
        }
        pages = damage(source, rng)
        try:
            options = parse_options(options_text)
            schema = parse_schema(schema_text, limits)
        except Exception:  # noqa: BLE001 - a schema the baseline refuses is not an engine case
            refused += 1
            continue
        doc = DocumentModel.from_pages(pages)
        rereads, looks = [], []
        try:
            outcome = FieldEngine(**settings).run(
                doc, schema, options,
                reread=recorded_reread(scripted_reread(doc, rng), rereads),
                glyphs=recorded_glyphs(scripted_glyphs(rng), looks),
            )  # fmt: skip
        except Exception as error:  # noqa: BLE001 - reported, not hidden
            crashed.append((number, source["id"], type(error).__name__, str(error)[:120]))
            continue
        records.append({
            "id": f"fuzz-{args.seed}-{number}-{source['id']}", "file": "", "schema": schema_text,
            "options": options_text, "engine": settings,
            **serialise(doc, ("ind", "eng"), rereads, looks, outcome), "response": None,
        })  # fmt: skip

    with gzip.GzipFile(args.out, "wb", mtime=0) as handle:
        handle.write(json.dumps(records, ensure_ascii=False, default=str).encode())
    print(f"recorded {len(records)}, schema refused {refused}, baseline raised {len(crashed)}: {crashed[:5]}")


if __name__ == "__main__":
    main()
