#!/usr/bin/env python3
"""`/ocr/extract-fields` HTTP differential: the same request to the Python baseline and to Go.

Compared: status, the whole body, and the headers a caller reads. Left out of the comparison:
the request id and the timings (wall clock). Nothing else is tolerated.

Part 1 sends every document of the baseline's field corpora (bin/fields-corpus, written by
gen_fields_engine_cases.py), rotating the evidence level. Part 2 sends contract and refusal
cases to server pairs configured to reach each limit. Part 3 checks, on the Go side, that no
working directory is left behind and that the log holds no document values.

Needs bin/fsa (-tags opencv), bin/native/fsa-pdfium-worker and the baseline's venv.
Writes docs/evidence/ocr_extract_fields_diff.json. Exit status 1 when anything differs.

    ../supports/.venv/bin/python scripts/diff_ocr_fields.py
"""
from __future__ import annotations

import concurrent.futures
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
from datetime import datetime, timezone
from pathlib import Path

import httpx

ROOT = Path(__file__).resolve().parent.parent
PY_REPO = (ROOT.parent / "supports").resolve()
PY_BIN = PY_REPO / ".venv" / "bin" / "python"
GO_BIN = ROOT / "bin" / "fsa"
WORKER = ROOT / "bin" / "native" / "fsa-pdfium-worker"
CORPUS = ROOT / "bin" / "fields-corpus"
OUT = ROOT / "docs" / "evidence" / "ocr_extract_fields_diff.json"
KEY = "verify-key"
URL = "/api/v1/ocr/extract-fields"
HEADERS = ("content-type", "retry-after", "www-authenticate", "allow", "connection")


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Pair:
    """The baseline and Go, started with the same configuration."""

    def __init__(self, name: str, **settings: str):
        self.name, self.settings = name, settings
        self.procs, self.clients, self.logs = [], {}, {}
        self.dir = Path(tempfile.mkdtemp(prefix=f"fsa-fields-{name}-"))
        base = {k: v for k, v in os.environ.items() if not k.startswith("FSA_")}
        base.update(
            FSA_RUNTIME_ROLE="ocr", FSA_OCR_ENABLED="true", FSA_API_KEYS=f"verify:{KEY}",
            FSA_RATE_LIMIT_PER_MINUTE="0", FSA_OCR_TESSDATA_DIR=str(ROOT / "models" / "ocr" / "tessdata"),
        )  # fmt: skip
        base.update(settings)
        for side in ("py", "go"):
            port = free_port()
            temp = self.dir / f"{side}-work"
            temp.mkdir(mode=0o700)
            env = {**base, "FSA_OCR_TEMP_DIR": str(temp)}
            if side == "py":
                command = [str(PY_BIN), "-m", "uvicorn", "--app-dir", str(PY_REPO), "app.main:app",
                           "--host", "127.0.0.1", "--port", str(port)]  # fmt: skip
            else:
                env.update(FSA_LISTEN_ADDR=f"127.0.0.1:{port}", FSA_OCR_PDF_WORKER_COMMAND=str(WORKER))
                command = [str(GO_BIN), "--role", "ocr"]
            log = open(self.dir / f"{side}.log", "wb")
            self.logs[side] = self.dir / f"{side}.log"
            self.procs.append(subprocess.Popen(command, cwd=self.dir, env=env, stdout=log, stderr=log))
            self.clients[side] = httpx.Client(base_url=f"http://127.0.0.1:{port}", timeout=180)
        for side, client in self.clients.items():
            for _ in range(120):
                try:
                    client.get("/api/v1/health")
                    break
                except httpx.HTTPError:
                    time.sleep(0.5)
            else:
                raise SystemExit(f"{side} of {name} did not start:\n{self.logs[side].read_text()[-2000:]}")

    def close(self) -> None:
        for proc in self.procs:
            proc.terminate()
        for proc in self.procs:
            try:
                proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                proc.kill()
        for client in self.clients.values():
            client.close()

    def left_behind(self) -> list[str]:
        return [p.name for p in (self.dir / "go-work").iterdir()]


def strip(body):
    if isinstance(body, dict):
        body = dict(body)
        body.pop("request_id", None)
        meta = body.get("meta")
        if isinstance(meta, dict):
            body["meta"] = {k: v for k, v in meta.items() if k not in ("timings", "processing_time_ms")}
    return body


def differences(a, b, path=""):
    if isinstance(a, dict) and isinstance(b, dict):
        for key in sorted(set(a) | set(b)):
            if key not in a or key not in b:
                yield f"{path}/{key}: only in {'go' if key in b else 'py'}"
            else:
                yield from differences(a[key], b[key], f"{path}/{key}")
    elif isinstance(a, list) and isinstance(b, list):
        if len(a) != len(b):
            yield f"{path}: py has {len(a)}, go has {len(b)}"
        else:
            for i, (x, y) in enumerate(zip(a, b)):
                yield from differences(x, y, f"{path}[{i}]")
    elif type(a) is not type(b) or a != b:
        yield f"{path}: py {a!r} != go {b!r}"


def ask(pair: Pair, side: str, request: dict):
    reply = pair.clients[side].request(**request)
    try:
        body = reply.json()
    except ValueError:
        body = {"raw": reply.text[:300]}
    headers = {h: reply.headers[h] for h in HEADERS if h in reply.headers}
    return reply.status_code, headers, strip(body), body


def compare(pair: Pair, case: str, request: dict) -> dict:
    py_status, py_headers, py_body, _ = ask(pair, "py", request)
    go_status, go_headers, go_body, go_full = ask(pair, "go", request)
    found = []
    if py_status != go_status:
        found.append(f"status: py {py_status} != go {go_status}")
    if py_headers != go_headers:
        found.append(f"headers: py {py_headers} != go {go_headers}")
    found += list(differences(py_body, go_body))
    record = {"config": pair.name, "case": case, "status": py_status, "same": not found}
    if isinstance(py_body, dict) and "error" in py_body:
        record["code"] = py_body["error"].get("code")
    if found and (listed := deviation(pair.name, found)):
        record["same"], record["deviation"] = True, listed
    elif found:
        record["differences"] = found[:8]
        record["go_body"] = go_full
    return record


DEVIATIONS = {
    "validation-echo-of-the-file-object": "A 422 `missing` error echoes the whole form. The baseline "
    "serialises its internal upload object there (headers, spool settings); Go echoes the file name "
    "only. Same status, error type and location. As for `/ocr/extract`.",
    "connection-close-on-unread-body": "With OCR disabled the refusal is sent without reading the "
    "upload; Go's HTTP server then closes a connection whose large body was not consumed. Same "
    "status and body.",
}


def deviation(config: str, found: list[str]) -> str | None:
    """The listed deviation that explains every difference of a case, or None."""
    echo = re.compile(r"^/detail\[\d+\]/input/file/[A-Za-z_]+: only in py$")
    if all(echo.match(d) for d in found):
        return "validation-echo-of-the-file-object"
    close = ("headers: py {'content-type': 'application/json'} != "
             "go {'content-type': 'application/json', 'connection': 'close'}")  # fmt: skip
    if config == "disabled" and found == [close]:
        return "connection-close-on-unread-body"
    return None


def post(data: bytes | None, form: dict, *, name="doc.png", content_type="application/octet-stream",
         key: str | None = KEY, headers: dict | None = None) -> dict:  # fmt: skip
    request = {"method": "POST", "url": URL, "data": form, "headers": dict(headers or {})}
    if data is not None:
        request["files"] = {"file": (name, data, content_type)}
    if key is not None:
        request["headers"]["X-API-Key"] = key
    return request


def corpus_cases() -> list[tuple[str, dict]]:
    index = json.loads((CORPUS / "index.json").read_text())
    known = {entry["file"] for entry in index}
    out = []
    for number, entry in enumerate(index):
        options = json.loads(entry["options"])
        options["evidence"] = ("detailed", "standard", "minimal")[number % 3]
        out.append((entry["id"], post((CORPUS / entry["file"]).read_bytes(),
                                      {"schema": entry["schema"], "options": json.dumps(options)},
                                      name=entry["file"])))  # fmt: skip
    # The corpus documents whose schema the baseline refuses.
    sys.path[:0] = [str(PY_REPO), str(PY_REPO / "scripts")]
    import field_corpus_independent3

    schemas = {c.id: c for c in field_corpus_independent3.build_all()}
    for path in sorted(CORPUS.iterdir()):
        case_id = path.stem.split("-", 1)[1] if "-" in path.stem else ""
        if path.name not in known and case_id in schemas:
            case = schemas[case_id]
            out.append((f"refused-{case_id}", post(path.read_bytes(), {
                "schema": json.dumps(case.schema), "options": json.dumps(case.options)}, name=path.name)))  # fmt: skip
    return out


def contract_cases() -> list[tuple[str, dict]]:
    png = (CORPUS / "0000-dev-01-ktp.png").read_bytes()
    pdf = (CORPUS / "0002-dev-03-ktp.pdf").read_bytes()
    schema = json.dumps({"nik": "string", "name": "string", "tanggal_lahir": "date"})
    ok = {"schema": schema}
    out: list[tuple[str, dict]] = []

    def case(name: str, data, form, **kwargs):
        out.append((name, post(data, form, **kwargs)))

    case("ok png", png, ok)
    case("ok pdf", pdf, ok)
    for level in ("minimal", "standard", "detailed"):
        case(f"evidence {level}", png, {**ok, "options": json.dumps({"evidence": level})})
    for semantic in ("auto", "off", "required"):
        case(f"semantic {semantic}", png, {**ok, "options": json.dumps({"semantic": semantic})})
    case("no key", png, ok, key=None)
    case("bad key", png, ok, key="nope")
    case("no key and no fields", None, {}, key=None)
    case("missing file", None, ok)
    case("missing schema", png, {})
    case("missing both", None, {"languages": "eng"})
    case("file as text", None, {"file": "hello", "schema": schema})
    case("extra field", png, {**ok, "detail": "word"})
    for value in ("0", "-1", "abc", "1.5", "", " 1 "):
        case(f"page_from {value!r}", png, {**ok, "page_from": value})
    case("page_from after page_to", pdf, {**ok, "page_from": "2", "page_to": "1"})
    case("page beyond the document", pdf, {**ok, "page_from": "5"})
    case("page_from 1 of a png", png, {**ok, "page_from": "1", "page_to": "1"})
    case("page_from 2 of a png", png, {**ok, "page_from": "2"})
    for languages in ("eng", "ind+eng", "ENG, ind", "xxx", "eng,fra,deu,spa,ita", ""):
        case(f"languages {languages!r}", png, {**ok, "languages": languages})
    refused = {
        "empty": "", "not json": "{nik", "array": "[]", "empty object": "{}", "number": "5",
        "unknown type": '{"a":"text"}', "unknown keyword": '{"a":{"type":"string","default":"x"}}',
        "bad name": '{"a b$":"string"}', "duplicate key": '{"a":"string","a":"string"}',
        "bad pattern": '{"a":{"type":"string","pattern":"("}}',
        "costly pattern": '{"a":{"type":"string","pattern":"(a+)+b"}}',
        "nan": '{"a":{"type":"number","minimum":NaN}}', "enum empty": '{"a":{"type":"enum","enum":[]}}',
        "too deep": '{"a":{"b":{"c":{"d":{"e":{"f":"string"}}}}}}',
        "derive unknown": '{"a":{"type":"integer","derive":{"operation":"sum","operands":["x","y"]}}}',
        "derive cycle": '{"a":{"type":"integer","derive":{"operation":"sum","operands":["a","a"]}}}',
        "too large": json.dumps({f"field_{i}": {"type": "string", "description": "d" * 400} for i in range(90)}),
        "too many fields": json.dumps({f"f{i}": "string" for i in range(201)}),
    }  # fmt: skip
    for name, text in refused.items():
        case(f"schema {name}", png, {"schema": text})
    for name, text in {
        "not json": "{", "array": "[]", "unknown": '{"foo":1}', "bad evidence": '{"evidence":"all"}',
        "bad semantic": '{"semantic":true}', "bad date_order": '{"date_order":"ymd"}',
        "bad number_style": '{"number_style":"fr"}', "bad reference_date": '{"reference_date":"2024-13-01"}',
        "blank": "   ",
    }.items():  # fmt: skip
        case(f"options {name}", png, {**ok, "options": text})
    age = json.dumps({"tanggal_lahir": "date",
                      "umur": {"type": "integer", "derive": {"operation": "age_in_years", "from": "tanggal_lahir"}}})  # fmt: skip
    case("age without a reference date", png, {"schema": age})
    case("age with a reference date", png, {"schema": age, "options": '{"reference_date":"2026-01-01","evidence":"detailed"}'})
    case("not a document", b"hello there, not a picture", ok)
    case("jpeg bytes", b"\xff\xd8\xff\xe0" + bytes(100), ok)
    case("declared jpeg", png, ok, content_type="image/jpeg")
    case("empty upload", b"", ok)
    case("truncated png", png[:200], ok)
    case("truncated pdf", pdf[:300], ok)
    case("blank page", _blank(), ok)
    out.append(("capabilities", {"method": "GET", "url": URL + "/capabilities", "headers": {"X-API-Key": KEY}}))
    out.append(("capabilities no key", {"method": "GET", "url": URL + "/capabilities"}))
    out.append(("get on extract-fields", {"method": "GET", "url": URL, "headers": {"X-API-Key": KEY}}))
    out.append(("post on capabilities", {"method": "POST", "url": URL + "/capabilities", "headers": {"X-API-Key": KEY}}))
    return out


def _blank() -> bytes:
    import io

    from PIL import Image

    buffer = io.BytesIO()
    Image.new("L", (600, 400), 255).save(buffer, "PNG")
    return buffer.getvalue()


def limit_configs() -> list[tuple[Pair | None, str, dict, list[str]]]:
    """(name, settings, corpus ids) for server pairs that reach what the defaults do not."""
    return [
        ("limits", {"FSA_OCR_EXTRACT_MAX_CHARS": "60", "FSA_OCR_MAX_UPLOAD_BYTES": "100000"}),
        ("output", {"FSA_OCR_EXTRACT_MAX_OUTPUT_BYTES": "1000"}),
        ("arrays", {"FSA_OCR_SCHEMA_MAX_ARRAY_ITEMS": "2"}),
        ("verify-all", {"FSA_OCR_VERIFY_SCOPE": "all", "FSA_OCR_VERIFY_CONFIDENCE": "0.99",
                        "FSA_OCR_GLYPH_CHECK": "correct", "FSA_OCR_SINGLE_SLOT": "true"}),
        ("no-retry", {"FSA_OCR_VERIFY_RETRY": "false", "FSA_OCR_GLYPH_CHECK": "off"}),
        ("deadline", {"FSA_OCR_EXTRACT_DEADLINE_SECONDS": "0.0001"}),
        ("disabled", {"FSA_OCR_ENABLED": "false"}),
        ("semantic-no-dir", {"FSA_OCR_SEMANTIC_ENABLED": "true"}),
        ("rate", {"FSA_RATE_LIMIT_PER_MINUTE": "2"}),
        ("low-resource", {"FSA_OCR_PROFILE": "low_resource", "FSA_RUNTIME_ROLE": "ocr"}),
    ]  # fmt: skip


def only(names: list[str]) -> None:
    """Run some configurations and print what differs; writes no evidence."""
    configs = dict(limit_configs())
    contract, corpus = contract_cases(), corpus_cases()
    for name in names:
        pair = Pair(name, **configs.get(name, {}))
        try:
            cases = contract if name in ("default", "deadline", "disabled", "semantic-no-dir") else corpus[::7]
            found = [compare(pair, case, request) for case, request in cases]
        finally:
            pair.close()
        different = [r for r in found if not r["same"]]
        print(f"{name}: {len(found)} cases, {len(different)} differ")
        for r in different[:14]:
            print("  ", r["case"], r["status"], r["differences"][:3])


def main() -> None:
    if len(sys.argv) > 2 and sys.argv[1] == "--only":
        return only(sys.argv[2].split(","))
    for needed in (GO_BIN, WORKER, CORPUS / "index.json", PY_BIN):
        if not needed.exists():
            raise SystemExit(f"missing: {needed}")
    results, leftovers, log_leaks = [], {}, []
    corpus = corpus_cases()
    contract = contract_cases()
    sample = [c for i, c in enumerate(corpus) if i % 9 == 0]

    pair = Pair("default")
    try:
        for number, (case, request) in enumerate(corpus):
            results.append(compare(pair, f"corpus {case}", request))
            if (number + 1) % 25 == 0:
                print(f"corpus {number + 1}/{len(corpus)}, differences so far: "
                      f"{sum(not r['same'] for r in results)}", flush=True)  # fmt: skip
        for case, request in contract:
            results.append(compare(pair, case, request))

        # Several at once: the gates queue or refuse, and nothing is left behind.
        with concurrent.futures.ThreadPoolExecutor(8) as pool:
            burst = list(pool.map(lambda c: ask(pair, "go", c[1])[0], sample[:16]))
        concurrency = {"requests": len(burst), "statuses": {str(s): burst.count(s) for s in set(burst)}}
        leftovers[pair.name] = pair.left_behind()

        # The log says what happened and how much - never a value, a label or a schema.
        log = pair.logs["go"].read_text(errors="replace")
        lines = [ln for ln in log.splitlines() if "ocr.extract_fields" in ln]
        index = json.loads((CORPUS / "index.json").read_text())
        recorded = {entry["id"] for entry in index[:30]}
        values = set()
        for case, request in corpus[:30]:
            if case in recorded:
                body = ask(pair, "go", request)[3]
                values |= {v for v in (body.get("data") or {}).values() if isinstance(v, str) and len(v) >= 6}
        log = pair.logs["go"].read_text(errors="replace")
        log_leaks = sorted(v for v in values if v in log)
        logging = {"lines": len(lines), "values_searched": len(values), "values_found_in_log": len(log_leaks)}
    finally:
        pair.close()

    for name, settings in limit_configs():
        pair = Pair(name, **settings)
        try:
            if name in ("limits", "output"):
                cases = [c for c in contract if c[0].startswith(("ok", "evidence", "blank"))] + sample[:6]
                cases.append(("upload over the limit", post(bytes(150_000), {"schema": '{"a":"string"}'})))
                cases.append(("request over the limit", post(bytes(400_000), {"schema": '{"a":"string"}'})))
            elif name in ("arrays", "verify-all", "no-retry", "low-resource"):
                cases = corpus[: len(corpus) : 3] if name != "arrays" else corpus[::5]
            elif name == "rate":
                cases = [(f"rate {i}", post(None, {})) for i in range(2)]
                # Each side has its own window, so the pair is asked the same number of times.
                cases.append(("rate 3rd", post(None, {})))
            else:
                cases = contract
            for case, request in cases:
                results.append(compare(pair, case, request))
            leftovers[name] = pair.left_behind()
            print(f"{name}: {len(cases)} cases, differences so far: {sum(not r['same'] for r in results)}", flush=True)
        finally:
            pair.close()

    differing = [r for r in results if not r["same"]]
    summary = {
        "generated": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "compared": len(results),
        "identical": sum(r["same"] and "deviation" not in r for r in results),
        "listed_deviations": {
            name: {"cases": sum(r.get("deviation") == name for r in results), "what": what}
            for name, what in DEVIATIONS.items()
        },
        "unexplained_differences": len(differing),
        "by_config": {
            name: {"compared": sum(r["config"] == name for r in results),
                   "different": sum(r["config"] == name and not r["same"] for r in results)}
            for name in dict.fromkeys(r["config"] for r in results)
        },
        "statuses": {str(s): sum(r["status"] == s for r in results) for s in sorted({r["status"] for r in results})},
        "go_concurrent_burst": concurrency,
        "go_work_dirs_left_behind": {k: v for k, v in leftovers.items() if v},
        "go_logging": logging,
        "not_compared": ["request_id", "meta.timings", "meta.processing_time_ms"],
        "differences": differing[:40],
    }  # fmt: skip
    OUT.write_text(json.dumps(summary, indent=1, ensure_ascii=False) + "\n")
    print(json.dumps({k: v for k, v in summary.items() if k != "differences"}, indent=1))
    for r in differing[:25]:
        print(r["config"], "|", r["case"], "|", r["differences"][:3])
    sys.exit(1 if differing or log_leaks or any(leftovers.values()) else 0)


if __name__ == "__main__":
    main()
