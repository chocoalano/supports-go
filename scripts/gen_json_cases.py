#!/usr/bin/env python3
"""Goldens for internal/httpapi/jsonbody.go: what the baseline's `json.loads` makes of a body.

Run with the baseline's Python: ../supports/.venv/bin/python scripts/gen_json_cases.py
"""
import base64
import json
from pathlib import Path

TEXTS = [
    "", " ", "{", "}", "[", "]", "{]", "[}", "nul", "tru", "fals", "x", "'a'", "{'a': 1}", "{a: 1}",
    '{"a"', '{"a":', '{"a" 1}', '{"a": }', '{"a": 1', '{"a": 1 "b": 2}', '{"a": 1,}', '{"a": 1,,}', "{,}",
    "[1", "[1,", "[1,]", "[,1]", "[1 2]", '"abc', '"a\\x"', '"\\u12"', '"\\u123g"', '"\\', '"a\tb"', '"a\nb"',
    "01", "1.", ".5", "+1", "-", "- 1", "1e", "1 1", "{} {}", '{"a": 1} x', "// c\n{}",
    '  \t\r\n {"a": [1, 2.5e3, -0, true, false, null]} \n', "NaN", "Infinity", "-Infinity", "[nan]",
    '"é😀"', '"\\u00e9\\ud83d\\ude00"', '{"é": "é", "x"é}', '{"text": "é" x', "﻿{}", " {}",
    '{"b": 1, "a": 2, "b": 3}', '"\\/\\b\\f\\n\\r\\t\\"\\\\"', '{"a": {"b": [{"c": 1,}]}}',
]

cases = []
for text in TEXTS:
    raw = text.encode("utf-8")
    case = {"body": base64.b64encode(raw).decode()}
    try:
        value = json.loads(raw)
        case["value"] = json.dumps(value)
    except json.JSONDecodeError as exc:
        case["error"], case["pos"] = exc.msg, exc.pos
    cases.append(case)
for raw in (b'{"a": "\xff"}', b"\xff\xfe{\x00}\x00", '{"a": 1}'.encode("utf-16-le"), '{"a": 1}'.encode("utf-32")):
    case = {"body": base64.b64encode(raw).decode()}
    try:
        case["value"] = json.dumps(json.loads(raw))
    except json.JSONDecodeError as exc:
        case["error"], case["pos"] = exc.msg, exc.pos
    except ValueError:
        case["unreadable"] = True
    cases.append(case)

out = Path(__file__).resolve().parent.parent / "internal" / "httpapi" / "testdata" / "json_cases.json"
out.write_text(json.dumps(cases, indent=1) + "\n")
print(len(cases), "cases ->", out)
