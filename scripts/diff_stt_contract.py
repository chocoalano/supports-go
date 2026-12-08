#!/usr/bin/env python3
"""Speech HTTP contract differential: the same request to the Python baseline and to Go,
comparing status and the whole body (only `processing_ms` is dropped - it is a timing).

Needs the corpus of diff_stt_corpus.py (run that once first) and bin/fsa.
Writes docs/evidence/stt_contract_diff.json. Exit status 1 when anything differs.
"""
from __future__ import annotations

import json
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import diff_stt_corpus as h  # noqa: E402 - servers and HTTP client
from httpdiff import as_baseline_provider, same  # noqa: E402

OUT = h.EVIDENCE_DIR / "stt_contract_diff.json"
C = h.CORPUS_DIR


def pairs(log_dir: Path, py_model: Path, name: str, env: dict[str, str]):
    """A baseline and a Go server with the same extra settings."""
    # The baseline has only Edge; Go has no such provider (B-07). /capabilities reports the TTS
    # provider too: Go is given a command that is never run here, and the name is the one listed
    # difference. Speech output: diff_tts_contract.py.
    py_port, go_port = h.find_free_port(), h.find_free_port()
    d = log_dir / name
    d.mkdir()
    py = h.start_py_speech_server(py_port, py_model, d, env)
    # One model directory for both, so /capabilities names the same model.
    go = h.start_go_speech_server(go_port, d, {"FSA_STT_MODEL": str(py_model), "FSA_TTS_PROVIDER": "command",
                                              "FSA_TTS_COMMAND": "/bin/cat", **env})
    for port, proc in ((py_port, py), (go_port, go)):
        deadline = time.time() + 60
        while True:
            try:
                h.http_request("127.0.0.1", port, "GET", "/health", timeout=2)
                break
            except OSError:
                if time.time() > deadline or proc.poll() is not None:
                    raise RuntimeError(f"{name}: server on {port} did not start; see {d}")
                time.sleep(0.2)
    return (py_port, py), (go_port, go)


def call(port: int, method: str, path: str, fields=None, files=None, key=True):
    headers = {"X-API-Key": h.API_KEY} if key else {}
    body = None
    if method == "POST":
        body, ctype = h.build_multipart(fields or [], files or [])
        headers["Content-Type"] = ctype
    status, _, parsed, _ = h.http_request("127.0.0.1", port, method, path, headers=headers, body=body)
    if isinstance(parsed, dict):
        parsed.pop("processing_ms", None)
    return status, parsed


def audio(name: str, ctype: str = "audio/wav", field: str = "audio", path: Path | None = None):
    p = path or C / name
    return (field, name, ctype, p.read_bytes())


def without_input(body):
    detail = body.get("detail") if isinstance(body, dict) else None
    if not isinstance(detail, list):
        return object()  # equal to nothing
    return [{k: v for k, v in e.items() if k != "input"} for e in detail]


def main() -> int:
    py_model = h.prepare_py_model_dir()
    log_dir = Path(tempfile.mkdtemp(prefix="fsa-stt-contract-"))
    extra = log_dir / "extra"
    extra.mkdir()
    silence = "07_silence_3s.wav" if (C / "07_silence_3s.wav").exists() else next(C.glob("*silence*")).name
    speech, lang_auto = "01_id_clear_explicit.wav", "01_id_clear_autodetect.wav"
    long_wav = next(C.glob("*long_id*")).name
    small_id, small_en = next(C.glob("*short_id*")).name, next(C.glob("*short_en*")).name
    for ext, codec in (("mp3", "libmp3lame"), ("webm", "libopus"), ("m4a", "aac")):
        subprocess.run(["ffmpeg", "-y", "-v", "error", "-i", str(C / long_wav), "-c:a", codec,
                        str(extra / f"long.{ext}")], check=True)
    (extra / "id3_then_text.mp3").write_bytes(b"ID3\x03\x00\x00\x00\x00\x00\x00" + b"not audio at all " * 50)
    (extra / "riff_only.wav").write_bytes(b"RIFF\x24\x00\x00\x00WAVE")
    T = "/api/v1/speech/transcribe"

    def post(*files, **fields):
        return ("POST", T, [(k, v) for k, v in fields.items()], list(files))

    default_cases = {
        "autodetect_segments": post(audio(lang_auto), include_segments="true"),
        "explicit_language": post(audio(speech), language="id", include_segments="true"),
        "segments_omitted": post(audio(speech), language="id"),
        "segments_yes": post(audio(speech), language="id", include_segments="yes"),
        "segments_blank": post(audio(speech), language="id", include_segments=""),
        "segments_invalid": post(audio(speech), include_segments="maybe"),
        "segments_invalid_and_extra": post(audio(speech), include_segments="maybe", foo="1"),
        "extra_field": post(audio(speech), foo="1"),
        "missing_audio": post(language="id"),
        "missing_everything": post(),
        "missing_audio_extra_field": post(foo="1"),
        "missing_audio_bad_bool": post(include_segments="maybe"),
        "audio_sent_as_text": post(audio="hello"),
        "segments_padded": post(audio(speech), language="id", include_segments=" true "),
        "segments_upper": post(audio(speech), language="id", include_segments="TRUE"),
        "language_blank": post(audio(lang_auto), language=""),
        "language_padded_upper": post(audio(speech), language=" ID "),
        "language_not_a_code": post(audio(speech), language="english1"),
        "language_unknown_code": post(audio(speech), language="xx"),
        "silence_autodetect": post(audio(silence), include_segments="true"),
        "silence_explicit": post(audio(silence), language="id", include_segments="true"),
        "content_type_wrong": post(audio(speech, "text/plain")),
        "content_type_absent": post(audio(speech, ""), language="id"),
        "content_type_params": post(audio(speech, "audio/wav; codecs=1"), language="id"),
        "empty_file": post(audio("14_corrupt_0byte.wav")),
        "garbage": post(audio("14_corrupt_garbage.wav")),
        "png_as_wav": post(audio("14_corrupt_png_as_wav.wav")),
        "truncated_wav": post(audio("14_corrupt_truncated_wav.wav")),
        "riff_header_only": post(audio("riff_only.wav", path=extra / "riff_only.wav")),
        "id3_then_text": post(audio("x.mp3", "audio/mpeg", path=extra / "id3_then_text.mp3")),
        "video_only": post(audio("14_corrupt_video_only.mp4", "audio/mp4")),
        "too_long_wav": post(audio(long_wav)),
        "too_long_m4a": post(audio("long.m4a", "audio/mp4", path=extra / "long.m4a")),
        "too_long_mp3_decoded": post(audio("long.mp3", "audio/mpeg", path=extra / "long.mp3")),
        "too_long_webm": post(audio("long.webm", "audio/webm", path=extra / "long.webm")),
        "two_audio_parts_last_wins": post(audio("14_corrupt_garbage.wav"), audio(speech), language="id"),
        "unknown_file_part": post(audio(speech), audio(silence, field="foo"), language="id"),
        "language_sent_as_file": post(audio(speech), audio(silence, field="language")),
        "segments_sent_as_file": post(audio(speech), audio(silence, field="include_segments")),
        "audio_empty_filename": post(("audio", "", "audio/wav", (C / speech).read_bytes()), language="id"),
        "language_text_part_with_content_type": post(audio(speech), ("language", None, "text/plain", b"xx")),
        "extra_text_part_with_content_type": post(audio(speech), ("foo", None, "text/plain", b"1")),
        "too_many_fields": ("POST", T, [("language", "id")] * 1001, [audio(speech)]),
        "too_many_files": post(*[audio("14_corrupt_garbage.wav")] * 1001),
        "many_audio_parts_last_wins": post(*[audio("14_corrupt_garbage.wav")] * 50, audio(speech), language="id"),
        "capabilities": ("GET", "/api/v1/speech/capabilities", None, None),
        "ready": ("GET", "/api/v1/speech/ready", None, None),
        "voices_tts_disabled": ("GET", "/api/v1/speech/voices", None, None),
    }
    restricted_env = {"FSA_STT_ALLOWED_LANGUAGES": "id", "FSA_STT_MAX_AUDIO_BYTES": "200000"}
    restricted_cases = {
        "allowed_language": post(audio(small_id), language="id"),
        "language_outside_allow_list": post(audio(speech), language="en"),
        "detected_outside_allow_list": post(audio(small_en)),
        "silence_with_allow_list": post(audio(silence)),
        "capabilities_restricted": ("GET", "/api/v1/speech/capabilities", None, None),
        "too_large": post(audio(speech), language="id"),
        "bad_language_beats_bad_type": post(audio(speech, "text/plain"), language="en"),
    }
    disabled_cases = {
        "stt_disabled": post(audio(speech)),
        "ready_disabled": ("GET", "/api/v1/speech/ready", None, None),
    }
    groups = [("default", {}, default_cases), ("restricted", restricted_env, restricted_cases),
              ("disabled", {"FSA_STT_ENABLED": "false"}, disabled_cases)]

    results = []
    try:
        for group, env, cases in groups:
            (py_port, py), (go_port, go) = pairs(log_dir, py_model, group, env)
            try:
                for name, (method, path, fields, files) in cases.items():
                    p = call(py_port, method, path, fields, files)
                    g = call(go_port, method, path, fields, files)
                    verdict = "same" if same(p, g) else "DIFF"
                    if verdict == "DIFF" and same(p, as_baseline_provider(g)):
                        verdict = "deviation:provider_name"
                    # A length measured by decoding is "at least this": it depends on where
                    # the decoder happened to be when it crossed the cap. Recorded, not hidden.
                    if verdict == "DIFF" and p[0] == g[0] and isinstance(p[1], dict):
                        pd = (p[1].get("error") or {}).get("details") or {}
                        gd = (g[1].get("error") or {}).get("details") or {}
                        if pd.get("measured") == gd.get("measured") == "decoded":
                            a, b = json.loads(json.dumps(p[1])), json.loads(json.dumps(g[1]))
                            a["error"]["details"].pop("duration_seconds")
                            b["error"]["details"].pop("duration_seconds")
                            if same(a, b):
                                verdict = "deviation:decoded_length_lower_bound"
                    # The baseline echoes its in-memory file object (attributes and all) as the
                    # "input" of a file sent where text belongs. Not reproduced; the rest is.
                    if verdict == "DIFF" and p[0] == g[0] == 422 and same(without_input(p[1]), without_input(g[1])) \
                            and any(isinstance(e["input"], dict) and "_max_size" in json.dumps(e["input"])
                                    for e in p[1]["detail"]):
                        verdict = "deviation:file_object_not_echoed"
                    results.append({"group": group, "case": name, "verdict": verdict,
                                    "python": {"status": p[0], "body": p[1]}, "go": {"status": g[0], "body": g[1]}})
                    print(f"{verdict[:9]:9s} {group}/{name} {p[0]}/{g[0]}")
                    if verdict != "same":
                        print("          py:", json.dumps(p[1], ensure_ascii=False)[:300])
                        print("          go:", json.dumps(g[1], ensure_ascii=False)[:300])
            finally:
                h.stop_proc(py)
                h.stop_proc(go)
    finally:
        shutil.rmtree(log_dir, ignore_errors=True)
    totals = {v: sum(r["verdict"] == v for r in results) for v in sorted({r["verdict"] for r in results})}
    OUT.write_text(json.dumps({"generated_at": time.strftime("%Y-%m-%dT%H:%M:%S%z"), "go_decoder": h.decoder_banner(), "totals": totals,
                               "cases": results}, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print("totals:", totals)
    return 1 if totals.get("DIFF") else 0


if __name__ == "__main__":
    raise SystemExit(main())
