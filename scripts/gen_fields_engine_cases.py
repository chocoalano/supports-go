#!/usr/bin/env python3
"""Record what the baseline field engine is given and what it answers, for the Go port.

Every document of the baseline's field corpora goes through the baseline's own
`/ocr/extract-fields`. Recorded per document: the pages the engine was handed (text, boxes,
confidences), every re-read and glyph question it asked with the answer it got, its outcome,
and the HTTP body. Go replays the pages and answers into its own engine and must produce the
same outcome, with no OCR involved.

    <baseline venv>/bin/python scripts/gen_fields_engine_cases.py [--limit N]

Writes internal/fields/testdata/engine_cases.json.gz and engine_documents/ (the rendered
files, for the live HTTP differential; not committed to evidence).
"""

from __future__ import annotations

import argparse
import dataclasses
import gzip
import json
import os
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
BASELINE = ROOT.parent / "supports"
OUT = ROOT / "internal" / "fields" / "testdata" / "engine_cases.json.gz"
DOCS = ROOT / "bin" / "fields-corpus"


def box_of(box):
    return None if box is None else [box.x, box.y, box.width, box.height]


def recorded_reread(reread, into: list):
    def ask(page, box, languages, scale):
        text = reread(page, box, languages, scale)
        into.append({"page": page, "box": box_of(box), "languages": list(languages),
                     "scale": scale, "text": text})  # fmt: skip
        return text

    return ask


def recorded_glyphs(glyphs, into: list):
    def ask(page, box, text):
        found = glyphs(page, box, text)
        into.append({
            "page": page, "box": box_of(box), "text": text,
            "evidence": None if found is None else [
                {"index": e.index, "char": e.char, "why": e.why,
                 "allows": None if e.allows is None else sorted(e.allows)}
                for e in found
            ],
        })  # fmt: skip
        return found

    return ask


def serialise(doc, languages, rereads, looks, outcome) -> dict:
    """What the engine was given, what it asked, and what it answered."""
    return dict(
        lines=[
            {"page": ln.page, "index": ln.index, "text": ln.text, "box": box_of(ln.box),
             "words": [{"text": w.text, "start": w.start, "end": w.end,
                        "confidence": w.confidence, "box": box_of(w.box)} for w in ln.words]}
            for ln in doc.lines
        ],
        methods={str(p): doc.method(p) for p in doc.page_numbers()},
        languages=list(languages),
        rereads=rereads,
        glyphs=looks,
        outcome={
            "results": [
                {**{f.name: getattr(r, f.name) for f in dataclasses.fields(r)},
                 "refs": [[x.page, x.line, x.start, x.end] for x in r.refs],
                 "box": box_of(r.box),
                 "steps": list(r.steps), "source_fields": list(r.source_fields),
                 "reference_date": r.reference_date and r.reference_date.isoformat(),
                 "value": r.value,
                 "candidates": [dataclasses.asdict(c) for c in r.candidates]}
                for r in outcome.results.values()
            ],
            "data": outcome.data,
            "verification": outcome.verification,
            "provenance": {
                k: {**v, "refs": [[x.page, x.line, x.start, x.end] for x in v["refs"]]}
                for k, v in outcome.provenance.items()
            },
        },
    )  # fmt: skip


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--limit", type=int)
    parser.add_argument("--out", type=Path, default=OUT)
    args = parser.parse_args()

    os.environ.update(
        FSA_RUNTIME_ROLE="ocr",
        FSA_OCR_ENABLED="true",
        FSA_OCR_TESSDATA_DIR=str(ROOT / "models" / "ocr" / "tessdata"),
        FSA_API_KEYS="verify:verify-key",
        FSA_RATE_LIMIT_PER_MINUTE="0",
        FSA_OCR_MAX_CONCURRENT="1",
    )
    sys.path[:0] = [str(BASELINE), str(BASELINE / "scripts")]
    os.chdir(tempfile.mkdtemp(prefix="fsa-fields-cwd-"))  # no repository `.env`

    import field_corpus
    import field_corpus_independent
    import field_corpus_independent2
    import field_corpus_independent3
    from fastapi.testclient import TestClient

    from app.main import create_app
    from app.services.ocr.fields.engine import FieldEngine

    seen: dict = {}
    original = FieldEngine.run

    def run(self, doc, schema, options, *, deadline=None, reread=None, glyphs=None,
            languages=("ind", "eng")):  # fmt: skip
        rereads, looks = [], []
        outcome = original(
            self, doc, schema, options, deadline=deadline,
            reread=recorded_reread(reread, rereads) if reread else None,
            glyphs=recorded_glyphs(glyphs, looks) if glyphs else None, languages=languages,
        )  # fmt: skip
        seen.update(serialise(doc, languages, rereads, looks, outcome))
        return outcome

    FieldEngine.run = run

    cases = list(field_corpus.build_all())
    for module in (field_corpus_independent, field_corpus_independent2, field_corpus_independent3):
        cases += module.build_all()
    if args.limit:
        cases = cases[: args.limit]

    DOCS.mkdir(parents=True, exist_ok=True)
    records, skipped = [], []
    with TestClient(create_app()) as client:
        for number, case in enumerate(cases):
            data, extension = field_corpus.render(case)
            name = f"{number:04d}-{case.id}.{extension}"
            (DOCS / name).write_bytes(data)
            form = {
                "schema": json.dumps(case.schema, ensure_ascii=False),
                "options": json.dumps({"evidence": "detailed", **case.options}),
            }
            seen.clear()
            reply = client.post(
                "/api/v1/ocr/extract-fields",
                files={"file": (f"doc.{extension}", data, "application/octet-stream")},
                data=form,
                headers={"X-API-Key": "verify-key"},
            )
            if reply.status_code != 200 or not seen:
                skipped.append((name, reply.status_code, reply.text[:200]))
                continue
            body = reply.json()
            body.pop("request_id", None)
            for key in ("timings", "processing_time_ms"):
                body["meta"].pop(key, None)
            records.append({"id": case.id, "file": name, **form, **seen, "response": body})
            print(f"{number + 1}/{len(cases)} {case.id} {body['meta']['status']}", flush=True)

    # Decimals and dates in the outcome are written as the response writes them: as strings.
    args.out.parent.mkdir(parents=True, exist_ok=True)
    with gzip.GzipFile(args.out, "wb", mtime=0) as handle:
        handle.write(json.dumps(records, ensure_ascii=False, default=str).encode())
    (DOCS / "index.json").write_text(
        json.dumps([{k: r[k] for k in ("id", "file", "schema", "options")} for r in records])
    )
    print(f"recorded {len(records)} documents, skipped {len(skipped)}: {skipped[:5]}")


if __name__ == "__main__":
    main()
