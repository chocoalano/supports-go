#!/usr/bin/env python3
"""Text-to-speech HTTP contract differential: the same request to the Python baseline and to Go,
comparing status, the whole body and the headers a caller reads.

No request reaches Microsoft. What is compared is the service around the provider, so the provider
is replaced on both sides by the same test double, which acts on the first word of the text:
the baseline gets a stand-in `edge_tts` module, Go gets `FSA_TTS_PROVIDER=command` (it has no
`edge` provider: see the deviations listed in `record`). Neither double is production code.

Needs bin/fsa. Writes docs/evidence/tts_contract_diff.json. Exit status 1 when anything differs.
"""
from __future__ import annotations

import concurrent.futures
import http.client
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import diff_stt_corpus as h  # noqa: E402 - ports, process handling, locations
from httpdiff import as_baseline_provider, same  # noqa: E402

OUT = h.EVIDENCE_DIR / "tts_contract_diff.json"
GO_BIN = h.REPO_ROOT / "bin" / "fsa"

# What both doubles do, by the first word of the text.
BEHAVIOUR = r'''
import json, time

def chunks(text, voice, rate, volume):
    word = text.split()[0] if text.split() else ""
    if word == "empty":
        return
    if word == "notmp3":
        yield b"RIFF this is not an mp3"
        return
    if word == "boom":
        raise RuntimeError("provider exploded")
    if word == "slow":
        time.sleep(6)
    if word == "big":
        for _ in range(8):
            yield b"\xff\xf3" + bytes(1000)
        return
    head = b"ID3\x03" if word == "tagged" else b"\xff\xf3\x64\xc4"
    # What the provider was asked for, so that it is compared too.
    yield head + json.dumps([text, voice, rate, volume]).encode("ascii")
'''

FAKE_EDGE = BEHAVIOUR + r'''
import asyncio

class Communicate:
    def __init__(self, text, voice, *, rate="+0%", volume="+0%", **_):
        self.args = (text, voice, rate, volume)

    async def stream(self):
        if self.args[0].startswith("slow"):
            await asyncio.sleep(6)
        for data in chunks(*(self.args if not self.args[0].startswith("slow") else ("x", *self.args[1:]))):
            yield {"type": "audio", "data": data}
'''

FAKE_COMMAND = BEHAVIOUR + r'''
import sys
r = json.loads(sys.stdin.readline())
for data in chunks(r["text"], r["voice"], r["rate"], r["volume"]):
    sys.stdout.buffer.write(data)
'''


def start(side: str, port: int, cwd: Path, env_extra: dict[str, str], doubles: Path, go_provider: str):
    env = {k: v for k, v in os.environ.items() if not k.startswith("FSA_")}
    env.update({
        "FSA_RUNTIME_ROLE": "speech",
        "FSA_API_KEYS": f"test:{h.API_KEY}",
        "FSA_RATE_LIMIT_PER_MINUTE": "0",
        "FSA_STT_ENABLED": "false",
        "FSA_TTS_ENABLED": "true",
        "PYTHONDONTWRITEBYTECODE": "1",
    })
    env.update(env_extra)
    cwd.mkdir(parents=True, exist_ok=True)
    log = open(cwd / f"{side}.log", "wb")
    if side == "py":
        env["PYTHONPATH"] = str(doubles)
        cmd = [str(h.PY_BIN), "-m", "uvicorn", "--app-dir", str(h.PY_REPO), "app.main:app",
               "--host", "127.0.0.1", "--port", str(port)]
    else:
        env["FSA_LISTEN_ADDR"] = f"127.0.0.1:{port}"
        env["FSA_TTS_PROVIDER"] = go_provider
        if go_provider == "command":
            env["FSA_TTS_COMMAND"] = str(doubles / "tts-command")
        cmd = [str(GO_BIN), "--role", "speech"]
    return subprocess.Popen(cmd, cwd=str(cwd), env=env, stdout=log, stderr=subprocess.STDOUT, start_new_session=True)


def wait_up(port: int, proc, seconds: float = 40.0) -> bool:
    deadline = time.time() + seconds
    while time.time() < deadline and proc.poll() is None:
        try:
            request(port, "GET", "/health", key=None)
            return True
        except OSError:
            time.sleep(0.15)
    return False


def request(port: int, method: str, path: str, body: bytes | None = None, key: str | None = h.API_KEY,
            ctype: str | None = "application/json") -> dict:
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=30)
    headers = {}
    if key is not None:
        headers["X-API-Key"] = key
    if body is not None and ctype is not None:
        headers["Content-Type"] = ctype
    try:
        conn.request(method, path, body=body, headers=headers)
        response = conn.getresponse()
        raw = response.read()
        out = {"status": response.status}
        for name in ("content-type", "content-disposition", "x-speech-voice", "retry-after"):
            if response.getheader(name) is not None:
                out[name] = response.getheader(name)
        try:
            out["body"] = json.loads(raw)
            out.pop("content-type", None)
        except (ValueError, UnicodeDecodeError):
            out["bytes"] = raw.decode("latin-1")
        return out
    finally:
        conn.close()


S = "/api/v1/speech/synthesize"


def say(payload=None, raw: bytes | None = None, **kw):
    body = raw if raw is not None else json.dumps(payload).encode()
    return ("POST", S, body, kw)


def get(path: str, **kw):
    return ("GET", "/api/v1/speech/" + path, None, kw)


def groups():
    contract = {
        "no_key": say({"text": "a"}, key=None),
        "wrong_key": say({"text": "a"}, key="nope"),
        "wrong_key_bad_json": say(raw=b"{", key="nope"),
        "wrong_key_invalid_body": say({"nope": 1}, key="nope"),
        "body_empty": say(raw=b""),
        "body_not_json": say(raw=b"not json"),
        "body_truncated": say(raw=b'{"text": "a"'),
        "body_trailing": say(raw=b'{"text": ""} x'),
        "body_array": say([1]),
        "body_string": say("hello"),
        "body_number": say(5),
        "body_null": say(None),
        "body_empty_object": say({}),
        "body_not_utf8": say(raw=b'{"text": "\xff"}'),
        "text_number": say({"text": 5}),
        "text_null": say({"text": None}),
        "text_list": say({"text": ["a"]}),
        "text_missing_with_voice": say({"voice": "default"}),
        "extra_field": say({"text": "a", "format": "wav"}),
        "extra_two": say({"zeta": 1, "text": "a", "alpha": {"x": 1}}),
        "voice_number": say({"text": "a", "voice": 5}),
        "rate_number": say({"text": "a", "rate": 10}),
        "volume_bool": say({"text": "a", "volume": True}),
        "several_errors": say({"volume": 1, "x": 3, "voice": 2, "text": 1}),
        "duplicate_key_last_wins": say(raw=b'{"text": "a", "text": ""}'),
        "type_text_plain": say({"text": ""}, ctype="text/plain"),
        "type_absent": say({"text": ""}, ctype=None),
        "type_charset": say({"text": ""}, ctype="application/json; charset=utf-8"),
        "type_suffix_json": say({"text": ""}, ctype="application/vnd.api+json"),
        "type_form": say(raw=b"text=a", ctype="application/x-www-form-urlencoded"),
        "text_empty": say({"text": ""}),
        "text_blank": say({"text": " \n\t "}),
        "text_separators_only": say({"text": "\u001c\u001d "}),
        "text_empty_bad_voice": say({"text": "", "voice": "nope"}),
        "text_too_long": say({"text": "a" * 3001}),
        "text_too_long_multibyte": say({"text": "é" * 3001}),
        "text_too_long_padded": say({"text": "   " + "a" * 3001 + "   "}),
        "text_far_too_long": say({"text": "a" * 200_000}),
        "voice_unknown": say({"text": "a", "voice": "nope"}),
        "voice_provider_id": say({"text": "a", "voice": "id-ID-ArdiNeural"}),
        "voice_long": say({"text": "a", "voice": "v" * 100}),
        "voice_padded": say({"text": "a", "voice": "  nope  "}),
        "voice_case": say({"text": "a", "voice": "DEFAULT"}),
        "voice_bad_rate_bad": say({"text": "a", "voice": "nope", "rate": "fast"}),
        "rate_no_sign": say({"text": "a", "rate": "10%"}),
        "rate_no_percent": say({"text": "a", "rate": "+10"}),
        "rate_word": say({"text": "a", "rate": "fast"}),
        "rate_over": say({"text": "a", "rate": "+101%"}),
        "rate_under": say({"text": "a", "rate": "-101%"}),
        "rate_four_digits": say({"text": "a", "rate": "+1000%"}),
        "rate_bad_volume_bad": say({"text": "a", "rate": "x", "volume": "y"}),
        "volume_over": say({"text": "a", "volume": "+999%"}),
        "voices": get("voices"),
        "voices_no_key": get("voices", key=None),
        "capabilities": get("capabilities"),
        "capabilities_no_key": get("capabilities", key=None),
        "ready": get("ready", key=None),
        "synthesize_get": get("synthesize"),
    }
    disabled = {
        "synthesize": say({"text": "a"}),
        "synthesize_invalid_body": say({"nope": 1}),
        "synthesize_bad_json": say(raw=b"{"),
        "synthesize_no_key": say({"text": "a"}, key=None),
        "voices": get("voices"),
        "capabilities": get("capabilities"),
        "ready": get("ready", key=None),
    }
    custom_env = {
        "FSA_TTS_VOICE_ALIASES": json.dumps([
            {"id": "narator", "provider_voice": "id-ID-GadisNeural", "label": "Narator, wanita",
             "language": "id-ID", "gender": "female"},
            {"id": "kasir", "provider_voice": "id-ID-ArdiNeural", "label": "Kasir <1>",
             "language": "id-ID", "gender": "male"},
        ]),
        "FSA_TTS_DEFAULT_VOICE": "kasir",
        "FSA_TTS_MAX_TEXT_CHARS": "10",
        "FSA_TTS_TIMEOUT_SECONDS": "7.5",
    }
    custom = {
        "voices": get("voices"),
        "capabilities": get("capabilities"),
        "text_too_long": say({"text": "a" * 11}),
        "voice_unknown": say({"text": "a", "voice": "default"}),
        "ready": get("ready", key=None),
    }
    provider_env = {"FSA_TTS_TIMEOUT_SECONDS": "2", "FSA_TTS_MAX_OUTPUT_BYTES": "4096"}
    provider = {
        "ok_default": say({"text": "ok halo dunia"}),
        "ok_all_fields": say({"text": "ok halo", "voice": "id_female", "rate": "-10%", "volume": "+20%"}),
        "ok_nulls": say({"text": "ok", "voice": None, "rate": None, "volume": None}),
        "ok_blank_fields": say({"text": "ok", "voice": "  ", "rate": "", "volume": " "}),
        "ok_padded_fields": say({"text": "  ok padded  ", "voice": " default ", "rate": " +5% "}),
        "ok_leading_zeros": say({"text": "ok", "rate": "+007%", "volume": "-000%"}),
        "ok_other_digits": say({"text": "ok", "rate": "+١%"}),
        "ok_unicode": say({"text": "ok héllo 😀 <speak>&\"'"}),
        "ok_separator_strip": say({"text": "\u001cok\u001d"}),
        "ok_lone_surrogate": say(raw=b'{"text": "ok a\\ud800b"}'),
        "ok_id3": say({"text": "tagged ok"}),
        "provider_empty": say({"text": "empty"}),
        "provider_not_mp3": say({"text": "notmp3"}),
        "provider_error": say({"text": "boom rahasia"}),
        "provider_timeout": say({"text": "slow"}),
        "provider_too_big": say({"text": "big"}),
    }
    return [("contract", {}, "command", contract), ("disabled", {"FSA_TTS_ENABLED": "false"}, "command", disabled),
            ("custom", custom_env, "command", custom), ("provider", provider_env, "command", provider)]


BOOT = {  # settings both must refuse, or both accept
    "default_rate_word": {"FSA_TTS_DEFAULT_RATE": "fast"},
    "default_volume_over": {"FSA_TTS_DEFAULT_VOLUME": "+200%"},
    "default_voice_unknown": {"FSA_TTS_DEFAULT_VOICE": "nope"},
    "aliases_empty": {"FSA_TTS_VOICE_ALIASES": "[]"},
    "aliases_not_json": {"FSA_TTS_VOICE_ALIASES": "default:id-ID-ArdiNeural"},
    "alias_bad_id": {"FSA_TTS_VOICE_ALIASES": '[{"id":"Default","provider_voice":"id-ID-ArdiNeural","label":"a","language":"id-ID","gender":"male"}]', "FSA_TTS_DEFAULT_VOICE": "Default"},
    "alias_bad_provider_voice": {"FSA_TTS_VOICE_ALIASES": '[{"id":"default","provider_voice":"ardi","label":"a","language":"id-ID","gender":"male"}]'},
    "alias_markup_voice": {"FSA_TTS_VOICE_ALIASES": '[{"id":"default","provider_voice":"id-ID-A\'/><x","label":"a","language":"id-ID","gender":"male"}]'},
    "alias_bad_gender": {"FSA_TTS_VOICE_ALIASES": '[{"id":"default","provider_voice":"id-ID-ArdiNeural","label":"a","language":"id-ID","gender":"robot"}]'},
    "alias_extra_key": {"FSA_TTS_VOICE_ALIASES": '[{"id":"default","provider_voice":"id-ID-ArdiNeural","label":"a","language":"id-ID","gender":"male","x":1}]'},
    "alias_twice": {"FSA_TTS_VOICE_ALIASES": '[{"id":"default","provider_voice":"id-ID-ArdiNeural","label":"a","language":"id-ID","gender":"male"},{"id":"default","provider_voice":"id-ID-ArdiNeural","label":"a","language":"id-ID","gender":"male"}]'},
    "max_chars_zero": {"FSA_TTS_MAX_TEXT_CHARS": "0"},
    "timeout_zero": {"FSA_TTS_TIMEOUT_SECONDS": "0"},
    "concurrency_zero": {"FSA_TTS_MAX_CONCURRENT": "0"},
    "queue_timeout_zero": {"FSA_TTS_QUEUE_TIMEOUT_SECONDS": "0"},
}


def main() -> int:
    work = Path(tempfile.mkdtemp(prefix="fsa-tts-contract-"))
    doubles = work / "doubles"
    (doubles / "edge_tts").mkdir(parents=True)
    (doubles / "edge_tts" / "__init__.py").write_text(FAKE_EDGE)
    (doubles / "command.py").write_text(FAKE_COMMAND)
    wrapper = doubles / "tts-command"
    wrapper.write_text(f"#!/bin/sh\nexec '{h.PY_BIN}' -I '{doubles / 'command.py'}'\n")
    wrapper.chmod(0o700)
    results = []

    def record(group: str, name: str, p, g) -> None:
        verdict = "same" if same(p, g) else "DIFF"
        # Known and not reproduced: Go cannot hold half a surrogate pair and speaks U+FFFD in
        # its place. The real baseline does not do what its double does here - edge-tts raises
        # UnicodeEncodeError, a 502 - so Go is the more lenient of the two.
        if verdict == "DIFF" and name == "ok_lone_surrogate" and p["status"] == g["status"] == 200:
            verdict = "deviation:lone_surrogate_replaced"
        # Go has no edge provider, so capabilities names another one,
        if verdict == "DIFF" and same(p, as_baseline_provider(g)):
            verdict = "deviation:provider_name"
        # and does not hold voice names to Microsoft's format.
        if verdict == "DIFF" and name == "alias_bad_provider_voice" and (p, g) == ("refuses", "boots"):
            verdict = "deviation:edge_voice_names_not_checked"
        results.append({"group": group, "case": name, "verdict": verdict, "python": p, "go": g})
        print(f"{verdict[:9]:9s} {group}/{name}")
        if verdict != "same":
            print("       py:", json.dumps(p, ensure_ascii=False)[:260])
            print("       go:", json.dumps(g, ensure_ascii=False)[:260])

    def pair(name: str, env: dict[str, str], go_provider: str):
        out = []
        for side in ("py", "go"):
            port = h.find_free_port()
            proc = start(side, port, work / name, env, doubles, go_provider)
            if not wait_up(port, proc):
                raise RuntimeError(f"{name}: {side} did not start: {(work / name / (side + '.log')).read_text()[-1200:]}")
            out.append((port, proc))
        return out

    try:
        for group, env, go_provider, cases in groups():
            servers = pair(group, env, go_provider)
            try:
                for name, (method, path, body, kw) in cases.items():
                    record(group, name, *(request(port, method, path, body, **kw) for port, _ in servers))
            finally:
                for _, proc in servers:
                    h.stop_proc(proc)

        # One slot and a short wait: the second of two requests is refused alike by both.
        servers = pair("busy", {"FSA_TTS_MAX_CONCURRENT": "1", "FSA_TTS_QUEUE_TIMEOUT_SECONDS": "0.5"}, "command")
        try:
            answers = []
            for port, _ in servers:
                with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                    first = pool.submit(request, port, "POST", S, b'{"text": "slow"}')
                    time.sleep(0.7)
                    second = request(port, "POST", S, b'{"text": "ok"}')
                    answers.append([first.result()["status"], second])
            record("busy", "second_request", *answers)
        finally:
            for _, proc in servers:
                h.stop_proc(proc)

        for name, env in BOOT.items():
            verdicts = []
            for side in ("py", "go"):
                port = h.find_free_port()
                proc = start(side, port, work / f"boot-{name}", env, doubles, "command")
                verdicts.append("boots" if wait_up(port, proc, 20) else "refuses")
                h.stop_proc(proc)
            record("boot", name, *verdicts)
    finally:
        shutil.rmtree(work, ignore_errors=True)

    totals = {v: sum(r["verdict"] == v for r in results) for v in sorted({r["verdict"] for r in results})}
    OUT.write_text(json.dumps({"generated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "totals": totals, "cases": results},
                              indent=2) + "\n", encoding="utf-8")
    print("totals:", totals)
    return 1 if totals.get("DIFF") else 0


if __name__ == "__main__":
    raise SystemExit(main())
