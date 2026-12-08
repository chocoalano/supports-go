#!/usr/bin/env python3
"""B-02 STT Golden Corpus Generator, Live Python-vs-Go HTTP Differential Runner, and Reliability Suite.

Generates deterministic, non-biometric Indonesian/English/mixed/noisy/long/corrupt audio fixtures
using the offline TTS helper (`bin/native/fsa-tts-helper`) and FFmpeg, stores them outside
the repo in `~/.cache/esas-fsa-testdata/stt_corpus/`, runs live HTTP differential tests
against BOTH the Python baseline (`../supports`) and Go (`bin/fsa --role speech`) using the exact
same Whisper `small` int8 model + Silero VAD v6, and runs Go STT reliability tests.

All acceptance criteria are defined upfront below and are NEVER widened after observing results.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import hashlib
import http.client
import json
import math
import os
import random
import re
import shutil
import signal
import socket
import statistics
import struct
import subprocess
import sys
import tempfile
import time
import urllib.parse
import wave
from pathlib import Path
from typing import Any

sys.path.insert(0, str(Path(__file__).resolve().parent))
from httpdiff import type_mismatches  # noqa: E402

REPO_ROOT = Path(__file__).resolve().parent.parent
PY_REPO = (REPO_ROOT.parent / "supports").resolve()
PY_BIN = PY_REPO / ".venv" / "bin" / "python"
GO_BIN = REPO_ROOT / "bin" / "fsa"
STT_HELPER = REPO_ROOT / "bin" / "native" / "fsa-stt-helper"
TTS_HELPER = REPO_ROOT / "bin" / "native" / "fsa-tts-helper"
STT_MODEL_DIR = REPO_ROOT / "models" / "stt" / "small"
STT_VAD_MODEL = STT_MODEL_DIR / "silero_vad_v6.onnx"
TTS_MODEL_DIR = REPO_ROOT / "models" / "tts"

CACHE_ROOT = Path.home() / ".cache/esas-fsa-testdata"
CORPUS_DIR = CACHE_ROOT / "stt_corpus"
PY_MODEL_DIR = CACHE_ROOT / "stt_py_model"
EVIDENCE_DIR = REPO_ROOT / "docs" / "evidence"
CORPUS_EVIDENCE_PATH = EVIDENCE_DIR / "stt_golden_corpus.json"
RELIABILITY_EVIDENCE_PATH = EVIDENCE_DIR / "stt_reliability.json"

API_KEY = "testkey"
SEED = 20261206

# =============================================================================
# UPFRONT ACCEPTANCE CRITERIA (LOCKED BEFORE RUNNING CORPUS — DO NOT WIDEN)
# =============================================================================
ACCEPTANCE_CRITERIA = {
    "http_status_exact_match": True,
    "error_code_exact_match": True,
    "response_schema_exact_match": True,
    "detected_language_exact_match_clean_single_lang": True,
    "max_wer_go_vs_py": 0.05,
    "max_cer_go_vs_py": 0.03,
    "max_segment_timestamp_delta_s": 0.20,
    "max_duration_delta_s": 0.01,
    "silence_empty_transcript": True,
    "silence_null_language_on_autodetect": True,
    "explicit_language_null_probability": True,
    "reliability_sequential_requests": 20,
    "reliability_single_pid_reused": True,
    "reliability_concurrent_requests": 6,
    "reliability_cancel_recovery": True,
    "reliability_sigkill_restart_recovery": True,
    "reliability_zero_orphan_helpers_after_shutdown": True,
}

# Clean categories where language detection / WER / CER must pass strictly
CLEAN_SINGLE_LANG_CATEGORIES = {"id_clear", "en_clear"}
SPEECH_CATEGORIES = {
    "id_clear",
    "en_clear",
    "mixed_lang",
    "numbers_nominal",
    "business_terms",
    "background_noise",
    "multi_segment",
    "short_audio",
    "long_audio",
    "sample_rates",
    "mono_stereo",
    "formats",
}


# =============================================================================
# TEXT & METRIC HELPERS (HONEST — NEVER MASK MISSING SPACES OR PUNCTUATION)
# =============================================================================
_EDGE_PUNCT_RE = re.compile(r"^[^\w]+|[^\w]+$", re.UNICODE)


def tokenize_for_wer(text: str) -> list[str]:
    """Whitespace-split, lowercase, strip ONLY leading/trailing punctuation per token.

    Deliberately does NOT convert internal punctuation to spaces, so a missing space
    between sentences/segments (e.g. 'akhir.Selamat') remains one wrong token and is
    honestly penalized in WER.
    """
    tokens = []
    for raw in text.strip().split():
        cleaned = _EDGE_PUNCT_RE.sub("", raw.lower())
        if cleaned:
            tokens.append(cleaned)
    return tokens


def levenshtein(seq_a: list[Any] | str, seq_b: list[Any] | str) -> int:
    n, m = len(seq_a), len(seq_b)
    if n == 0:
        return m
    if m == 0:
        return n
    prev = list(range(m + 1))
    curr = [0] * (m + 1)
    for i in range(1, n + 1):
        curr[0] = i
        a_i = seq_a[i - 1]
        for j in range(1, m + 1):
            cost = 0 if a_i == seq_b[j - 1] else 1
            curr[j] = min(prev[j] + 1, curr[j - 1] + 1, prev[j - 1] + cost)
        prev, curr = curr, prev
    return prev[m]


def compute_wer(ref: str, hyp: str) -> float:
    ref_toks = tokenize_for_wer(ref)
    hyp_toks = tokenize_for_wer(hyp)
    if not ref_toks:
        return 0.0 if not hyp_toks else 1.0
    return round(levenshtein(ref_toks, hyp_toks) / len(ref_toks), 6)


def compute_cer(ref: str, hyp: str) -> float:
    r = re.sub(r"\s+", " ", ref.strip().lower())
    h = re.sub(r"\s+", " ", hyp.strip().lower())
    if not r:
        return 0.0 if not h else 1.0
    return round(levenshtein(r, h) / len(r), 6)


def compute_cer_raw(ref: str, hyp: str) -> float:
    if not ref:
        return 0.0 if not hyp else 1.0
    return round(levenshtein(ref, hyp) / len(ref), 6)


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        while chunk := f.read(1 << 20):
            h.update(chunk)
    return h.hexdigest()


# =============================================================================
# DETERMINISTIC AUDIO SYNTHESIS & MIXING (ZERO BIOMETRICS)
# =============================================================================
def run_cmd(cmd: list[str], *, stdin_bytes: bytes | None = None, check: bool = True) -> subprocess.CompletedProcess[bytes]:
    proc = subprocess.run(cmd, input=stdin_bytes, capture_output=True)
    if check and proc.returncode != 0:
        raise RuntimeError(f"Command failed ({proc.returncode}): {' '.join(cmd)}\n{proc.stderr.decode('utf-8', 'replace')}")
    return proc


def tts_to_wav(text: str, voice: str, out_wav: Path, speed: float = 1.0) -> None:
    payload = json.dumps({"text": text, "voice": voice, "speed": speed}).encode("utf-8") + b"\n"
    proc = run_cmd([str(TTS_HELPER), "--model-dir", str(TTS_MODEL_DIR)], stdin_bytes=payload)
    if not proc.stdout.startswith(b"RIFF"):
        raise RuntimeError(f"fsa-tts-helper did not return WAV for voice={voice}")
    raw_wav = out_wav.with_suffix(".raw.wav")
    raw_wav.write_bytes(proc.stdout)
    # Normalize to clean 16kHz mono PCM s16le as canonical base
    run_cmd([
        "ffmpeg", "-y", "-v", "error", "-i", str(raw_wav),
        "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", str(out_wav),
    ])
    raw_wav.unlink(missing_ok=True)


def read_wav_mono_f32(path: Path) -> tuple[list[float], int]:
    with wave.open(str(path), "rb") as wf:
        assert wf.getnchannels() == 1, f"expected mono wav: {path}"
        assert wf.getsampwidth() == 2, f"expected s16 wav: {path}"
        sr = wf.getframerate()
        raw = wf.readframes(wf.getnframes())
    n = len(raw) // 2
    samples = struct.unpack(f"<{n}h", raw)
    return [s / 32768.0 for s in samples], sr


def write_wav_mono_f32(path: Path, samples: list[float], sr: int = 16000) -> None:
    clamped = [max(-32768, min(32767, int(round(s * 32767.0)))) for s in samples]
    raw = struct.pack(f"<{len(clamped)}h", *clamped)
    with wave.open(str(path), "wb") as wf:
        wf.setnchannels(1)
        wf.setsampwidth(2)
        wf.setframerate(sr)
        wf.writeframes(raw)


def write_wav_stereo_f32(path: Path, left: list[float], right: list[float], sr: int = 16000) -> None:
    assert len(left) == len(right)
    interleaved: list[int] = []
    for l_s, r_s in zip(left, right):
        interleaved.append(max(-32768, min(32767, int(round(l_s * 32767.0)))))
        interleaved.append(max(-32768, min(32767, int(round(r_s * 32767.0)))))
    raw = struct.pack(f"<{len(interleaved)}h", *interleaved)
    with wave.open(str(path), "wb") as wf:
        wf.setnchannels(2)
        wf.setsampwidth(2)
        wf.setframerate(sr)
        wf.writeframes(raw)


def gen_white_noise(n: int, rng: random.Random) -> list[float]:
    return [rng.uniform(-1.0, 1.0) for _ in range(n)]


def gen_pink_noise(n: int, rng: random.Random) -> list[float]:
    """Paul Kellet 7-pole pink noise filter (deterministic)."""
    b0 = b1 = b2 = b3 = b4 = b5 = b6 = 0.0
    out = []
    for _ in range(n):
        w = rng.uniform(-1.0, 1.0)
        b0 = 0.99886 * b0 + w * 0.0555179
        b1 = 0.99332 * b1 + w * 0.0750759
        b2 = 0.96900 * b2 + w * 0.1538520
        b3 = 0.86650 * b3 + w * 0.3104856
        b4 = 0.55000 * b4 + w * 0.5329522
        b5 = -0.7616 * b5 - w * 0.0168980
        pink = b0 + b1 + b2 + b3 + b4 + b5 + b6 + w * 0.5362
        b6 = w * 0.115926
        out.append(pink * 0.11)
    return out


def rms(samples: list[float]) -> float:
    if not samples:
        return 0.0
    return math.sqrt(sum(x * x for x in samples) / len(samples))


def mix_at_snr(speech: list[float], noise: list[float], snr_db: float) -> list[float]:
    s_rms = rms(speech)
    n_rms = rms(noise)
    if s_rms == 0 or n_rms == 0:
        return list(speech)
    target_n_rms = s_rms / (10.0 ** (snr_db / 20.0))
    scale = target_n_rms / n_rms
    mixed = [s + n * scale for s, n in zip(speech, noise)]
    peak = max((abs(x) for x in mixed), default=1.0)
    if peak > 0.95:
        gain = 0.95 / peak
        mixed = [x * gain for x in mixed]
    return mixed


def concat_with_silences(parts: list[tuple[list[float], float]], sr: int = 16000) -> list[float]:
    """parts: list of (samples, trailing_silence_seconds)."""
    out: list[float] = []
    for seg, gap_s in parts:
        out.extend(seg)
        if gap_s > 0:
            out.extend([0.0] * int(round(gap_s * sr)))
    return out


def trim_silence_edges(samples: list[float], threshold: float = 0.008, pad_samples: int = 800) -> list[float]:
    lo = 0
    while lo < len(samples) and abs(samples[lo]) < threshold:
        lo += 1
    hi = len(samples) - 1
    while hi > lo and abs(samples[hi]) < threshold:
        hi -= 1
    lo = max(0, lo - pad_samples)
    hi = min(len(samples), hi + pad_samples)
    return samples[lo:hi]


def probe_audio(path: Path) -> dict[str, Any]:
    proc = run_cmd(
        [
            "ffprobe", "-v", "error",
            "-show_entries", "format=duration,format_name:stream=codec_name,sample_rate,channels",
            "-of", "json", str(path),
        ],
        check=False,
    )
    if proc.returncode != 0:
        return {}
    try:
        data = json.loads(proc.stdout.decode("utf-8"))
        fmt = data.get("format", {})
        streams = data.get("streams", [])
        st = streams[0] if streams else {}
        return {
            "format_name": fmt.get("format_name"),
            "duration_s": round(float(fmt["duration"]), 3) if fmt.get("duration") else None,
            "codec": st.get("codec_name"),
            "sample_rate": int(st["sample_rate"]) if st.get("sample_rate") else None,
            "channels": int(st["channels"]) if st.get("channels") else None,
        }
    except Exception:
        return {}


def make_1x1_png_bytes() -> bytes:
    """Minimal valid 1x1 RGB PNG (for disguised-file negative test)."""
    import zlib

    def chunk(tag: bytes, data: bytes) -> bytes:
        crc = zlib.crc32(tag + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", crc)

    ihdr = struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0)
    idat = zlib.compress(b"\x00\xff\x00\x00")
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", idat) + chunk(b"IEND", b"")


def generate_corpus(force: bool = False) -> list[dict[str, Any]]:
    CORPUS_DIR.mkdir(parents=True, exist_ok=True)
    manifest_path = CORPUS_DIR / "manifest.json"
    if manifest_path.exists() and not force:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        if manifest.get("seed") == SEED and manifest.get("version") == 1:
            all_present = all((CORPUS_DIR / c["filename"]).exists() for c in manifest["cases"])
            if all_present:
                print(f"[corpus] Reusing cached corpus ({len(manifest['cases'])} cases) at {CORPUS_DIR}")
                return manifest["cases"]

    print(f"[corpus] Generating deterministic golden STT corpus in {CORPUS_DIR} (seed={SEED})...")
    rng = random.Random(SEED)
    tmp_dir = CORPUS_DIR / "_tmp"
    tmp_dir.mkdir(exist_ok=True)

    id_voice = "supertonic-f3-id"
    en_male = "supertonic-m1-en"
    en_female = "supertonic-f3-en"

    cases: list[dict[str, Any]] = []

    def add_case(
        case_id: str,
        category: str,
        filename: str,
        content_type: str,
        language: str | None,
        include_segments: bool = True,
        expected_status: int = 200,
        expected_lang: str | None = None,
        source_text: str = "",
        extra_fields: dict[str, str] | None = None,
        notes: str = "",
    ) -> None:
        fpath = CORPUS_DIR / filename
        probe = probe_audio(fpath) if expected_status == 200 else {}
        cases.append({
            "id": case_id,
            "category": category,
            "filename": filename,
            "content_type": content_type,
            "language": language,
            "include_segments": include_segments,
            "expected_status": expected_status,
            "expected_lang": expected_lang,
            "source_text": source_text,
            "extra_fields": extra_fields or {},
            "notes": notes,
            "bytes": fpath.stat().st_size,
            "sha256": sha256_file(fpath),
            "probe": probe,
        })

    # ------------------------------------------------------------------
    # 1. Bahasa Indonesia (clear)
    # ------------------------------------------------------------------
    id_01_text = "Selamat pagi Bapak dan Ibu sekalian. Hari ini kita akan membahas laporan kinerja operasional bulan November."
    tts_to_wav(id_01_text, id_voice, CORPUS_DIR / "01_id_clear_autodetect.wav")
    add_case("id_clear_01", "id_clear", "01_id_clear_autodetect.wav", "audio/wav", None, True, 200, "id", id_01_text,
             notes="Clear Indonesian speech with language auto-detection")

    id_02_text = "Sistem verifikasi absensi berjalan dengan baik di seluruh kantor cabang sejak awal tahun ini."
    tts_to_wav(id_02_text, id_voice, CORPUS_DIR / "01_id_clear_explicit.wav")
    add_case("id_clear_02", "id_clear", "01_id_clear_explicit.wav", "audio/wav", "id", True, 200, "id", id_02_text,
             notes="Clear Indonesian speech with explicit language=id")

    # ------------------------------------------------------------------
    # 2. Bahasa Inggris (clear)
    # ------------------------------------------------------------------
    en_01_text = "Good morning everyone. Today we will review the quarterly engineering reliability report and deployment checklist."
    tts_to_wav(en_01_text, en_male, CORPUS_DIR / "02_en_clear_autodetect.wav")
    add_case("en_clear_01", "en_clear", "02_en_clear_autodetect.wav", "audio/wav", None, True, 200, "en", en_01_text,
             notes="Clear English speech (male) with language auto-detection")

    en_02_text = "The automated verification pipeline completed all integration checks without any unexpected latency spikes."
    tts_to_wav(en_02_text, en_female, CORPUS_DIR / "02_en_clear_explicit.wav")
    add_case("en_clear_02", "en_clear", "02_en_clear_explicit.wav", "audio/wav", "en", True, 200, "en", en_02_text,
             notes="Clear English speech (female) with explicit language=en")

    # ------------------------------------------------------------------
    # 3. Mixed-language speech (ID + EN code-switching)
    # ------------------------------------------------------------------
    mix1_a, mix1_b, mix1_c = (
        "Tim operasional sedang melakukan pembaruan",
        "deployment pipeline and monitoring dashboard",
        "sebelum jam kerja dimulai besok pagi.",
    )
    tts_to_wav(mix1_a, id_voice, tmp_dir / "mix1_a.wav")
    tts_to_wav(mix1_b, en_male, tmp_dir / "mix1_b.wav")
    tts_to_wav(mix1_c, id_voice, tmp_dir / "mix1_c.wav")
    s1a, _ = read_wav_mono_f32(tmp_dir / "mix1_a.wav")
    s1b, _ = read_wav_mono_f32(tmp_dir / "mix1_b.wav")
    s1c, _ = read_wav_mono_f32(tmp_dir / "mix1_c.wav")
    write_wav_mono_f32(
        CORPUS_DIR / "03_mixed_id_en_01.wav",
        concat_with_silences([(trim_silence_edges(s1a), 0.18), (trim_silence_edges(s1b), 0.18), (trim_silence_edges(s1c), 0.15)]),
    )
    add_case("mixed_lang_01", "mixed_lang", "03_mixed_id_en_01.wav", "audio/wav", None, True, 200, None,
             f"{mix1_a} {mix1_b} {mix1_c}", notes="ID+EN code-switching auto-detect")

    mix2_a, mix2_b, mix2_c = (
        "Mohon pastikan semua dokumen",
        "purchase order and invoice approval",
        "sudah diunggah ke sistem hari ini.",
    )
    tts_to_wav(mix2_a, id_voice, tmp_dir / "mix2_a.wav")
    tts_to_wav(mix2_b, en_female, tmp_dir / "mix2_b.wav")
    tts_to_wav(mix2_c, id_voice, tmp_dir / "mix2_c.wav")
    s2a, _ = read_wav_mono_f32(tmp_dir / "mix2_a.wav")
    s2b, _ = read_wav_mono_f32(tmp_dir / "mix2_b.wav")
    s2c, _ = read_wav_mono_f32(tmp_dir / "mix2_c.wav")
    write_wav_mono_f32(
        CORPUS_DIR / "03_mixed_id_en_02.wav",
        concat_with_silences([(trim_silence_edges(s2a), 0.18), (trim_silence_edges(s2b), 0.18), (trim_silence_edges(s2c), 0.15)]),
    )
    add_case("mixed_lang_02", "mixed_lang", "03_mixed_id_en_02.wav", "audio/wav", "id", True, 200, "id",
             f"{mix2_a} {mix2_b} {mix2_c}", notes="ID+EN code-switching with language=id")

    # ------------------------------------------------------------------
    # 4. Angka dan nominal
    # ------------------------------------------------------------------
    num_id_text = "Total tagihan bulan Oktober sebesar dua belas juta lima ratus ribu rupiah dengan pajak sebelas persen jatuh tempo tanggal dua puluh lima November dua ribu dua puluh enam."
    tts_to_wav(num_id_text, id_voice, CORPUS_DIR / "04_numbers_id.wav")
    add_case("numbers_id_01", "numbers_nominal", "04_numbers_id.wav", "audio/wav", "id", True, 200, "id", num_id_text,
             notes="Indonesian currency (Rp), percentage, and date")

    num_en_text = "Invoice number four zero eight two totals three thousand seven hundred fifty dollars with a twelve point five percent discount valid until December fifteenth twenty twenty six."
    tts_to_wav(num_en_text, en_male, CORPUS_DIR / "04_numbers_en.wav")
    add_case("numbers_en_01", "numbers_nominal", "04_numbers_en.wav", "audio/wav", "en", True, 200, "en", num_en_text,
             notes="English invoice numbers, dollar amount, decimal percentage, and date")

    # ------------------------------------------------------------------
    # 5. Istilah bisnis
    # ------------------------------------------------------------------
    biz_01_text = "Departemen keuangan PT Sinergi Abadi Sentosa memproses invoice, faktur pajak, nomor rekening karyawan, persetujuan cuti tahunan, serta perpanjangan kontrak kerja."
    tts_to_wav(biz_01_text, id_voice, CORPUS_DIR / "05_business_id_01.wav")
    add_case("business_id_01", "business_terms", "05_business_id_01.wav", "audio/wav", "id", True, 200, "id", biz_01_text,
             notes="Indonesian business/HR/finance terminology")

    biz_02_text = "Setiap pengajuan cuti dan lembur karyawan wajib mendapatkan persetujuan manajer sebelum penggajian dan pemotongan pajak dilakukan."
    tts_to_wav(biz_02_text, id_voice, CORPUS_DIR / "05_business_id_02.wav")
    add_case("business_id_02", "business_terms", "05_business_id_02.wav", "audio/wav", None, True, 200, None, biz_02_text,
             notes="Indonesian HR/payroll business terms with auto-detect")

    # ------------------------------------------------------------------
    # 6. Silence (pure silence 3s)
    # ------------------------------------------------------------------
    write_wav_mono_f32(CORPUS_DIR / "06_silence_3s.wav", [0.0] * (16000 * 3))
    add_case("silence_3s", "silence", "06_silence_3s.wav", "audio/wav", None, True, 200, None, "",
             notes="3.0s pure digital silence (auto-detect)")

    # ------------------------------------------------------------------
    # 7. Background noise (speech + pink/white noise ~12-15 dB SNR, + pure noise)
    # ------------------------------------------------------------------
    noise_id_text = "Laporan kehadiran karyawan bulan ini sudah diverifikasi oleh tim sumber daya manusia."
    tts_to_wav(noise_id_text, id_voice, tmp_dir / "noise_id_clean.wav")
    nid_samples, _ = read_wav_mono_f32(tmp_dir / "noise_id_clean.wav")
    pink_n = gen_pink_noise(len(nid_samples), rng)
    write_wav_mono_f32(CORPUS_DIR / "07_noise_id_pink_14db.wav", mix_at_snr(nid_samples, pink_n, 14.0))
    add_case("noise_id_pink_14db", "background_noise", "07_noise_id_pink_14db.wav", "audio/wav", "id", True, 200, "id",
             noise_id_text, notes="Indonesian speech + deterministic pink noise at 14 dB SNR")

    noise_en_text = "Please verify the account balance and submit the signed contract before Friday afternoon."
    tts_to_wav(noise_en_text, en_female, tmp_dir / "noise_en_clean.wav")
    nen_samples, _ = read_wav_mono_f32(tmp_dir / "noise_en_clean.wav")
    white_n = gen_white_noise(len(nen_samples), rng)
    write_wav_mono_f32(CORPUS_DIR / "07_noise_en_white_13db.wav", mix_at_snr(nen_samples, white_n, 13.0))
    add_case("noise_en_white_13db", "background_noise", "07_noise_en_white_13db.wav", "audio/wav", "en", True, 200, "en",
             noise_en_text, notes="English speech + deterministic white noise at 13 dB SNR")

    pure_pink = gen_pink_noise(16000 * 3, rng)
    # Scale to ~-28 dBFS
    cur_r = rms(pure_pink)
    target_r = 10.0 ** (-28.0 / 20.0)
    pure_pink_scaled = [x * (target_r / cur_r) for x in pure_pink]
    write_wav_mono_f32(CORPUS_DIR / "07_noise_pure_3s.wav", pure_pink_scaled)
    add_case("noise_pure_3s", "background_noise", "07_noise_pure_3s.wav", "audio/wav", None, True, 200, None, "",
             notes="3.0s pure pink noise at -28 dBFS (no speech)")

    # ------------------------------------------------------------------
    # 8. Multiple speech segments (separated by 1.8s–2.6s silences to exercise VAD)
    # ------------------------------------------------------------------
    ms_id = [
        "Bagian pertama membahas pencapaian target penjualan kuartal ini.",
        "Bagian kedua menjelaskan rencana perekrutan karyawan baru di kantor pusat.",
        "Bagian ketiga merangkum jadwal audit keuangan akhir tahun.",
    ]
    ms_id_parts = []
    for idx, txt in enumerate(ms_id):
        p = tmp_dir / f"ms_id_{idx}.wav"
        tts_to_wav(txt, id_voice, p)
        s, _ = read_wav_mono_f32(p)
        ms_id_parts.append((trim_silence_edges(s), 2.5 if idx < len(ms_id) - 1 else 0.3))
    write_wav_mono_f32(CORPUS_DIR / "08_multi_seg_id.wav", concat_with_silences(ms_id_parts))
    add_case("multi_seg_id_01", "multi_segment", "08_multi_seg_id.wav", "audio/wav", "id", True, 200, "id",
             " ".join(ms_id), notes="3 Indonesian segments separated by 2.5s silences (>2s Silero VAD split)")

    ms_en = [
        "First, confirm that all database backups completed overnight.",
        "Second, verify the TLS certificate renewal schedule for production gateways.",
        "Third, publish the maintenance summary to the operations channel.",
    ]
    ms_en_parts = []
    gaps = [1.8, 2.6, 0.3]
    for idx, txt in enumerate(ms_en):
        p = tmp_dir / f"ms_en_{idx}.wav"
        tts_to_wav(txt, en_male, p)
        s, _ = read_wav_mono_f32(p)
        ms_en_parts.append((trim_silence_edges(s), gaps[idx]))
    write_wav_mono_f32(CORPUS_DIR / "08_multi_seg_en.wav", concat_with_silences(ms_en_parts))
    add_case("multi_seg_en_01", "multi_segment", "08_multi_seg_en.wav", "audio/wav", "en", True, 200, "en",
             " ".join(ms_en), notes="3 English segments with 1.8s and 2.6s silences exercising VAD boundaries")

    # ------------------------------------------------------------------
    # 9. Audio pendek (< 1.5s short utterance)
    # ------------------------------------------------------------------
    short_id_text = "Halo selamat pagi."
    tts_to_wav(short_id_text, id_voice, tmp_dir / "short_id_raw.wav", speed=1.2)
    sid, _ = read_wav_mono_f32(tmp_dir / "short_id_raw.wav")
    sid = trim_silence_edges(sid, pad_samples=400)
    if len(sid) >= int(1.45 * 16000):
        sid = sid[: int(1.4 * 16000)]
    write_wav_mono_f32(CORPUS_DIR / "09_short_id.wav", sid)
    add_case("short_id_01", "short_audio", "09_short_id.wav", "audio/wav", "id", True, 200, "id", short_id_text,
             notes=f"Short Indonesian utterance ({len(sid)/16000:.2f}s < 1.5s)")

    short_en_text = "Confirmed and approved."
    tts_to_wav(short_en_text, en_male, tmp_dir / "short_en_raw.wav", speed=1.15)
    sen, _ = read_wav_mono_f32(tmp_dir / "short_en_raw.wav")
    sen = trim_silence_edges(sen, pad_samples=400)
    if len(sen) >= int(1.45 * 16000):
        sen = sen[: int(1.4 * 16000)]
    write_wav_mono_f32(CORPUS_DIR / "09_short_en.wav", sen)
    add_case("short_en_01", "short_audio", "09_short_en.wav", "audio/wav", "en", True, 200, "en", short_en_text,
             notes=f"Short English utterance ({len(sen)/16000:.2f}s < 1.5s)")

    # ------------------------------------------------------------------
    # 10. Audio panjang (35–45s crossing Whisper's 30s seek boundary)
    # ------------------------------------------------------------------
    long_id_sents = [
        "Selamat pagi seluruh tim operasional dan manajemen PT Sinergi Abadi Sentosa.",
        "Pada pertemuan pagi ini kita akan mengevaluasi kesiapan layanan absensi dan administrasi karyawan di seluruh wilayah.",
        "Pertama, seluruh pengajuan cuti tahunan dan izin sakit wajib diproses melalui portal internal dalam waktu dua puluh empat jam.",
        "Kedua, bagian keuangan mengingatkan agar setiap faktur pajak dan invoice vendor dilengkapi nomor rekening resmi perusahaan.",
        "Ketiga, jadwal perpanjangan kontrak kerja untuk periode semester depan akan diumumkan minggu depan oleh divisi sumber daya manusia.",
        "Keempat, tim teknologi informasi telah meningkatkan kapasitas server agar waktu respons tetap stabil pada jam sibuk pagi hari.",
        "Kelima, semua kepala cabang diminta mengirim laporan rekapitulasi lembur paling lambat hari Jumat pukul lima sore.",
        "Terima kasih atas kerja sama dan perhatian Bapak serta Ibu sekalian, semoga target bulan ini tercapai dengan baik.",
    ]
    lid_parts = []
    for idx, txt in enumerate(long_id_sents):
        p = tmp_dir / f"long_id_{idx}.wav"
        tts_to_wav(txt, id_voice, p)
        s, _ = read_wav_mono_f32(p)
        lid_parts.append((trim_silence_edges(s), 0.35))
    lid_audio = concat_with_silences(lid_parts)
    write_wav_mono_f32(CORPUS_DIR / "10_long_id_40s.wav", lid_audio)
    add_case("long_id_40s", "long_audio", "10_long_id_40s.wav", "audio/wav", "id", True, 200, "id",
             " ".join(long_id_sents),
             notes=f"Long Indonesian audio ({len(lid_audio)/16000:.2f}s) crossing Whisper 30s seek window")

    long_en_sents = [
        "Good afternoon engineering and operations teams. This briefing summarizes our quarterly production readiness review.",
        "First, all speech transcription services now run offline using quantized local models without external network dependencies.",
        "Second, automated audio validation inspects container signatures, stream headers, and decoded duration before inference begins.",
        "Third, memory stability checks confirm that persistent worker processes reuse loaded weights across consecutive requests.",
        "Fourth, our deployment checklist requires verifying rate limits, authentication keys, and structured error envelopes.",
        "Fifth, monitoring dashboards track queue wait times, transcription throughput, and worker restart counts in real time.",
        "Sixth, regional offices should archive monthly compliance reports before the final business day of the quarter.",
        "Thank you everyone for preparing these metrics ahead of the release window.",
    ]
    len_parts = []
    for idx, txt in enumerate(long_en_sents):
        p = tmp_dir / f"long_en_{idx}.wav"
        tts_to_wav(txt, en_male, p)
        s, _ = read_wav_mono_f32(p)
        len_parts.append((trim_silence_edges(s), 0.35))
    len_audio = concat_with_silences(len_parts)
    write_wav_mono_f32(CORPUS_DIR / "10_long_en_38s.wav", len_audio)
    add_case("long_en_38s", "long_audio", "10_long_en_38s.wav", "audio/wav", "en", True, 200, "en",
             " ".join(long_en_sents),
             notes=f"Long English audio ({len(len_audio)/16000:.2f}s) crossing Whisper 30s seek window")

    # ------------------------------------------------------------------
    # 11. Different sample rates (8000, 16000, 44100, 48000 Hz)
    # ------------------------------------------------------------------
    sr_text = "Pengujian kualitas rekaman suara pada beberapa tingkat frekuensi sampling yang berbeda."
    sr_src = tmp_dir / "sr_base_48k.wav"
    # Synthesize raw (the voice model's 44100Hz) and render directly to 48000Hz base first
    payload = json.dumps({"text": sr_text, "voice": id_voice, "speed": 1.0}).encode("utf-8") + b"\n"
    raw_sr_wav = tmp_dir / "sr_tts_raw.wav"
    raw_sr_wav.write_bytes(run_cmd([str(TTS_HELPER), "--model-dir", str(TTS_MODEL_DIR)], stdin_bytes=payload).stdout)
    for rate in (8000, 16000, 44100, 48000):
        out_name = f"11_sr_{rate}hz.wav"
        run_cmd([
            "ffmpeg", "-y", "-v", "error", "-i", str(raw_sr_wav),
            "-ac", "1", "-ar", str(rate), "-c:a", "pcm_s16le", str(CORPUS_DIR / out_name),
        ])
        add_case(f"sample_rate_{rate}", "sample_rates", out_name, "audio/wav", "id", True, 200, "id", sr_text,
                 notes=f"Mono WAV at {rate} Hz")

    # ------------------------------------------------------------------
    # 12. Mono and stereo
    # ------------------------------------------------------------------
    ms_text = "Audio channel testing verifies that mono and stereo recordings produce identical transcripts."
    tts_to_wav(ms_text, en_female, CORPUS_DIR / "12_mono_16k.wav")
    add_case("mono_16k", "mono_stereo", "12_mono_16k.wav", "audio/wav", "en", True, 200, "en", ms_text,
             notes="1-channel mono 16kHz WAV")

    mono_s, _ = read_wav_mono_f32(CORPUS_DIR / "12_mono_16k.wav")
    # Real stereo: slightly different L/R gain (1.0 / 0.85) at 44100 Hz
    tmp_stereo_16k = tmp_dir / "stereo_16k.wav"
    write_wav_stereo_f32(tmp_stereo_16k, mono_s, [x * 0.85 for x in mono_s], sr=16000)
    run_cmd([
        "ffmpeg", "-y", "-v", "error", "-i", str(tmp_stereo_16k),
        "-ac", "2", "-ar", "44100", "-c:a", "pcm_s16le", str(CORPUS_DIR / "12_stereo_44k.wav"),
    ])
    add_case("stereo_44k", "mono_stereo", "12_stereo_44k.wav", "audio/wav", "en", True, 200, "en", ms_text,
             notes="2-channel stereo 44.1kHz WAV (L=1.0, R=0.85)")

    # ------------------------------------------------------------------
    # 13. All formats supported by baseline (audio.py SIGNATURES + AUDIO_DEMUXERS)
    # ------------------------------------------------------------------
    fmt_text = "Dokumen persetujuan cuti karyawan telah diterima dan diverifikasi oleh sistem."
    fmt_base = CORPUS_DIR / "13_format_wav.wav"
    tts_to_wav(fmt_text, id_voice, fmt_base)
    add_case("format_wav", "formats", "13_format_wav.wav", "audio/wav", "id", True, 200, "id", fmt_text,
             notes="WAV PCM s16le")

    # MP3
    run_cmd(["ffmpeg", "-y", "-v", "error", "-i", str(fmt_base), "-c:a", "libmp3lame", "-b:a", "128k",
             str(CORPUS_DIR / "13_format_mp3.mp3")])
    add_case("format_mp3", "formats", "13_format_mp3.mp3", "audio/mpeg", "id", True, 200, "id", fmt_text,
             notes="MP3 (libmp3lame 128k)")

    # Ogg/Opus
    run_cmd(["ffmpeg", "-y", "-v", "error", "-i", str(fmt_base), "-c:a", "libopus", "-b:a", "64k",
             str(CORPUS_DIR / "13_format_opus.ogg")])
    add_case("format_ogg_opus", "formats", "13_format_opus.ogg", "audio/ogg", "id", True, 200, "id", fmt_text,
             notes="Ogg/Opus (libopus 64k)")

    # WebM/Opus
    run_cmd(["ffmpeg", "-y", "-v", "error", "-i", str(fmt_base), "-c:a", "libopus", "-b:a", "64k", "-f", "webm",
             str(CORPUS_DIR / "13_format_opus.webm")])
    add_case("format_webm_opus", "formats", "13_format_opus.webm", "audio/webm", "id", True, 200, "id", fmt_text,
             notes="WebM/Opus (libopus 64k)")

    # M4A/AAC (MP4 container)
    run_cmd(["ffmpeg", "-y", "-v", "error", "-i", str(fmt_base), "-c:a", "aac", "-b:a", "128k",
             str(CORPUS_DIR / "13_format_aac.m4a")])
    add_case("format_m4a_aac", "formats", "13_format_aac.m4a", "audio/mp4", "id", True, 200, "id", fmt_text,
             notes="M4A/MP4 container with AAC")

    # Raw ADTS AAC
    run_cmd(["ffmpeg", "-y", "-v", "error", "-i", str(fmt_base), "-c:a", "aac", "-b:a", "128k", "-f", "adts",
             str(CORPUS_DIR / "13_format_raw.aac")])
    add_case("format_raw_aac", "formats", "13_format_raw.aac", "audio/aac", "id", True, 200, "id", fmt_text,
             notes="Raw ADTS AAC stream (explicitly in baseline SIGNATURES & AUDIO_DEMUXERS)")

    # FLAC
    run_cmd(["ffmpeg", "-y", "-v", "error", "-i", str(fmt_base), "-c:a", "flac",
             str(CORPUS_DIR / "13_format_flac.flac")])
    add_case("format_flac", "formats", "13_format_flac.flac", "audio/flac", "id", True, 200, "id", fmt_text,
             notes="FLAC lossless")

    # ------------------------------------------------------------------
    # 14. Corrupted / empty / disguised / no-audio-stream
    # ------------------------------------------------------------------
    (CORPUS_DIR / "14_corrupt_0byte.wav").write_bytes(b"")
    add_case("corrupt_0byte", "corrupted", "14_corrupt_0byte.wav", "audio/wav", None, False, 422,
             notes="0-byte empty upload")

    # Truncated WAV: valid RIFF..WAVE signature, broken/truncated header (20 bytes)
    valid_head = fmt_base.read_bytes()[:20]
    (CORPUS_DIR / "14_corrupt_truncated_wav.wav").write_bytes(valid_head)
    add_case("corrupt_truncated_wav", "corrupted", "14_corrupt_truncated_wav.wav", "audio/wav", None, False, 422,
             notes="Truncated 20-byte WAV header")

    # Garbage bytes disguised as WAV
    (CORPUS_DIR / "14_corrupt_garbage.wav").write_bytes(bytes(rng.getrandbits(8) for _ in range(256)))
    add_case("corrupt_garbage_bytes", "corrupted", "14_corrupt_garbage.wav", "audio/wav", None, False, 422,
             notes="256 deterministic random garbage bytes sent as audio/wav")

    # PNG disguised as WAV
    (CORPUS_DIR / "14_corrupt_png_as_wav.wav").write_bytes(make_1x1_png_bytes())
    add_case("corrupt_png_as_wav", "corrupted", "14_corrupt_png_as_wav.wav", "audio/wav", None, False, 422,
             notes="Valid 1x1 PNG disguised as .wav / audio/wav")

    # Video-only MP4 (no audio stream)
    run_cmd([
        "ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "color=c=black:s=64x64:d=1",
        "-an", "-c:v", "mpeg4", "-f", "mp4", str(CORPUS_DIR / "14_corrupt_video_only.mp4"),
    ])
    add_case("corrupt_video_only_mp4", "corrupted", "14_corrupt_video_only.mp4", "video/mp4", None, False, 422,
             notes="Valid MP4 container with video stream only (no audio stream)")

    # ------------------------------------------------------------------
    # 15. Parameter & Contract Audit Cases (live HTTP parity verification)
    # ------------------------------------------------------------------
    # Reuse 01_id_clear_explicit.wav for parameter edge cases + generate a 65s silence FLAC for audio_too_long
    run_cmd([
        "ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono",
        "-t", "65", "-c:a", "flac", str(CORPUS_DIR / "15_too_long_65s.flac"),
    ])
    add_case("param_include_segments_false", "param_audit", "01_id_clear_explicit.wav", "audio/wav", "id", False, 200, "id",
             id_02_text, notes="include_segments=false must return empty segments=[]")
    add_case("param_include_segments_invalid", "param_audit", "01_id_clear_explicit.wav", "audio/wav", "id", True, 422, None,
             "", extra_fields={"__override_include_segments__": "banana"},
             notes="Invalid boolean string for include_segments (expects 422 validation)")
    add_case("param_extra_field", "param_audit", "01_id_clear_explicit.wav", "audio/wav", "id", False, 422, None,
             "", extra_fields={"format": "wav"},
             notes="Unknown form field format=wav (expects 422 extra_forbidden)")
    add_case("param_missing_audio", "param_audit", "01_id_clear_explicit.wav", "audio/wav", "id", False, 422, None,
             "", extra_fields={"__omit_audio__": "1"},
             notes="Missing required audio file part (expects 422 missing)")
    add_case("param_unsupported_ct", "param_audit", "01_id_clear_explicit.wav", "text/plain", "id", False, 415, None,
             "", notes="Unsupported declared Content-Type text/plain (expects 415 unsupported_media_type)")
    add_case("param_invalid_lang_format", "param_audit", "01_id_clear_explicit.wav", "audio/wav", "english", False, 422, None,
             "", notes="Non-ISO-639 language string 'english' (expects 422 invalid_request)")
    add_case("param_unsupported_lang_code", "param_audit", "01_id_clear_explicit.wav", "audio/wav", "xx", False, 422, None,
             "", notes="ISO-shaped but unsupported Whisper language 'xx' (expects 422 language_not_supported)")
    add_case("param_audio_too_long", "param_audit", "15_too_long_65s.flac", "audio/flac", "id", False, 422, None,
             "", notes="65s FLAC exceeding max_audio_seconds=60 (expects 422 audio_too_long)")

    shutil.rmtree(tmp_dir, ignore_errors=True)
    manifest = {
        "version": 1,
        "seed": SEED,
        "generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "biometric_data_used": False,
        "tts_helper": str(TTS_HELPER),
        "cases": cases,
    }
    manifest_path.write_text(json.dumps(manifest, indent=2), encoding="utf-8")
    print(f"[corpus] Generated {len(cases)} test cases in {CORPUS_DIR}")
    return cases


# =============================================================================
# PYTHON MODEL DIRECTORY SETUP (SYMLINKS + MANIFEST, NO MUTATION TO REPO)
# =============================================================================
def prepare_py_model_dir() -> Path:
    PY_MODEL_DIR.mkdir(parents=True, exist_ok=True)
    for fname in ("config.json", "model.bin", "tokenizer.json", "vocabulary.txt"):
        src = STT_MODEL_DIR / fname
        dst = PY_MODEL_DIR / fname
        if dst.is_symlink() or dst.exists():
            if dst.resolve() != src.resolve():
                dst.unlink()
                dst.symlink_to(src)
        else:
            dst.symlink_to(src)

    manifest_file = PY_MODEL_DIR / "model_manifest.json"
    if not manifest_file.exists():
        print(f"[setup] Writing Python model_manifest.json in {PY_MODEL_DIR} for identical model weights...")
        script = (
            "import sys; sys.path.insert(0, sys.argv[1]); "
            "from pathlib import Path; "
            "from app.services.speech import model_manifest; "
            "d = Path(sys.argv[2]); "
            "m = model_manifest.build(d, model='small', repository='local/small', revision=None); "
            "model_manifest.write(d, m); "
            "print('manifest ok:', len(m['artifacts']), 'artifacts')"
        )
        run_cmd([str(PY_BIN), "-c", script, str(PY_REPO), str(PY_MODEL_DIR)])
    return PY_MODEL_DIR


# =============================================================================
# MULTIPART HTTP CLIENT (PURE STDLIB — SUPPORTS CANCELLATION & EXACT HEADERS)
# =============================================================================
def build_multipart(fields: list[tuple[str, str]], files: list[tuple[str, str, str, bytes]]) -> tuple[bytes, str]:
    boundary = "----FSAGoldenCorpusBoundary7e9a2c"
    lines: list[bytes] = []
    for name, val in fields:
        lines.append(f"--{boundary}\r\n".encode())
        lines.append(f'Content-Disposition: form-data; name="{name}"\r\n\r\n'.encode())
        lines.append(val.encode("utf-8") + b"\r\n")
    for field_name, filename, content_type, data in files:
        lines.append(f"--{boundary}\r\n".encode())
        named = "" if filename is None else f'; filename="{filename}"'  # None: a text part
        lines.append(f'Content-Disposition: form-data; name="{field_name}"{named}\r\n'.encode())
        if content_type:
            lines.append(f"Content-Type: {content_type}\r\n".encode())
        lines.append(b"\r\n")
        lines.append(data + b"\r\n")
    lines.append(f"--{boundary}--\r\n".encode())
    return b"".join(lines), f"multipart/form-data; boundary={boundary}"


def http_request(
    host: str,
    port: int,
    method: str,
    path: str,
    *,
    headers: dict[str, str] | None = None,
    body: bytes | None = None,
    timeout: float = 180.0,
) -> tuple[int, dict[str, str], Any, float]:
    t0 = time.perf_counter()
    conn = http.client.HTTPConnection(host, port, timeout=timeout)
    try:
        hdrs = dict(headers or {})
        conn.request(method, path, body=body, headers=hdrs)
        resp = conn.getresponse()
        raw = resp.read()
        elapsed_ms = (time.perf_counter() - t0) * 1000.0
        resp_hdrs = {k.lower(): v for k, v in resp.getheaders()}
        try:
            parsed = json.loads(raw.decode("utf-8"))
        except Exception:
            parsed = {"__raw__": raw[:300].decode("latin1")}
        return resp.status, resp_hdrs, parsed, round(elapsed_ms, 2)
    finally:
        conn.close()


def find_free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def wait_for_ready(port: int, path: str = "/api/v1/speech/ready", timeout_s: float = 45.0) -> dict[str, Any]:
    deadline = time.time() + timeout_s
    last_err = ""
    while time.time() < deadline:
        try:
            st, _, body, _ = http_request("127.0.0.1", port, "GET", path, timeout=5.0)
            if st == 200:
                return body
            last_err = f"status={st} body={body}"
        except Exception as e:
            last_err = str(e)
        time.sleep(0.3)
    raise RuntimeError(f"Server on port {port} did not become ready ({path}): {last_err}")


def start_py_speech_server(
    port: int, py_model_dir: Path, log_dir: Path, extra_env: dict[str, str] | None = None
) -> subprocess.Popen[bytes]:
    run_cwd = log_dir / "py_cwd"
    run_cwd.mkdir(parents=True, exist_ok=True)
    env = os.environ.copy()
    env.update({
        "FSA_RUNTIME_ROLE": "speech",
        "FSA_API_KEYS": f"test:{API_KEY}",
        "FSA_RATE_LIMIT_PER_MINUTE": "0",
        "FSA_STT_ENABLED": "true",
        "FSA_STT_MODEL": str(py_model_dir),
        "FSA_STT_DEVICE": "cpu",
        "FSA_STT_COMPUTE_TYPE": "int8",
        "FSA_STT_CPU_THREADS": "4",
        "FSA_STT_BEAM_SIZE": "1",
        "FSA_STT_VAD_FILTER": "true",
        "FSA_STT_MAX_AUDIO_SECONDS": "60",
        "FSA_STT_WARM_UP_ON_STARTUP": "false",
        "FSA_TTS_ENABLED": "false",
        "HF_HUB_OFFLINE": "1",
    })
    if extra_env:
        env.update(extra_env)
    log_f = (log_dir / "py_speech.log").open("wb")
    proc = subprocess.Popen(
        [
            str(PY_BIN), "-m", "uvicorn",
            "--app-dir", str(PY_REPO),
            "app.main:app",
            "--host", "127.0.0.1",
            "--port", str(port),
        ],
        cwd=str(run_cwd),
        env=env,
        stdout=log_f,
        stderr=subprocess.STDOUT,
    )
    return proc


# The FFmpeg line decoding is verified with (keg-only on Homebrew, so named in full).
PINNED_FFMPEG = Path("/opt/homebrew/opt/ffmpeg@8/bin")


def go_decoder() -> tuple[str, str]:
    default = PINNED_FFMPEG if (PINNED_FFMPEG / "ffmpeg").exists() else Path()
    return (os.environ.get("FSA_FFMPEG_BINARY", str(default / "ffmpeg")),
            os.environ.get("FSA_FFPROBE_BINARY", str(default / "ffprobe")))


def decoder_banner() -> str:
    out = subprocess.run([go_decoder()[0], "-version"], capture_output=True, text=True, check=True).stdout
    return out.splitlines()[0]


def start_go_speech_server(port: int, log_dir: Path, extra_env: dict[str, str] | None = None) -> subprocess.Popen[bytes]:
    env = os.environ.copy()
    env.update({
        "FSA_RUNTIME_ROLE": "speech",
        "FSA_LISTEN_ADDR": f"127.0.0.1:{port}",
        "FSA_API_KEYS": f"test:{API_KEY}",
        "FSA_RATE_LIMIT_PER_MINUTE": "0",
        "FSA_STT_ENABLED": "true",
        "FSA_STT_HELPER_BINARY": str(STT_HELPER),
        "FSA_STT_MODEL": str(STT_MODEL_DIR),
        "FSA_STT_VAD_MODEL": str(STT_VAD_MODEL),
        "FSA_STT_DEVICE": "cpu",
        "FSA_STT_COMPUTE_TYPE": "int8",
        "FSA_STT_CPU_THREADS": "4",
        "FSA_STT_BEAM_SIZE": "1",
        "FSA_STT_VAD_FILTER": "true",
        "FSA_STT_MAX_AUDIO_SECONDS": "60",
        "FSA_STT_LOAD_RETRY_SECONDS": "120",
        "FSA_STT_WARM_UP_ON_STARTUP": "false",
        "FSA_TTS_ENABLED": "false",
    })
    env["FSA_FFMPEG_BINARY"], env["FSA_FFPROBE_BINARY"] = go_decoder()
    if extra_env:
        env.update(extra_env)
    log_f = (log_dir / "go_speech.log").open("wb")
    proc = subprocess.Popen(
        [str(GO_BIN), "--role", "speech"],
        cwd=str(REPO_ROOT),
        env=env,
        stdout=log_f,
        stderr=subprocess.STDOUT,
    )
    return proc


def stop_proc(proc: subprocess.Popen[bytes] | None) -> None:
    if proc is None or proc.poll() is not None:
        return
    proc.terminate()
    try:
        proc.wait(timeout=10)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait(timeout=5)


# =============================================================================
# SCHEMA & TIMESTAMP COMPARISON
# =============================================================================
EXPECTED_TRANSCRIPTION_KEYS = {
    "text",
    "language",
    "language_probability",
    "duration_seconds",
    "segments",
    "processing_ms",
}
EXPECTED_SEGMENT_KEYS = {"start", "end", "text"}


def check_response_schema(py_body: Any, go_body: Any, status: int, language_requested: str | None) -> list[str]:
    diffs: list[str] = []
    if not isinstance(py_body, dict) or not isinstance(go_body, dict):
        return ["non-object JSON body"]
    if status == 200:
        py_keys = set(py_body.keys())
        go_keys = set(go_body.keys())
        if py_keys != EXPECTED_TRANSCRIPTION_KEYS:
            diffs.append(f"py_keys={sorted(py_keys)}")
        if go_keys != EXPECTED_TRANSCRIPTION_KEYS:
            diffs.append(f"go_keys={sorted(go_keys)}")
        # Check language_probability nullability when explicit language requested
        if language_requested is not None:
            if py_body.get("language_probability") is None and go_body.get("language_probability") is not None:
                diffs.append(
                    f"language_probability: py=null vs go={go_body.get('language_probability')} (explicit language)"
                )
        # Check silence language retraction when auto-detecting empty transcript
        if language_requested is None and not (py_body.get("text") or "").strip():
            if py_body.get("language") is None and go_body.get("language") is not None:
                diffs.append(
                    f"silence_language: py=null vs go={go_body.get('language')!r} (prob={go_body.get('language_probability')})"
                )
        # Check duration_seconds precision rounding (Python rounds to 3 decimals)
        go_dur = go_body.get("duration_seconds")
        if isinstance(go_dur, float) and round(go_dur, 3) != go_dur:
            diffs.append(f"duration_seconds_unrounded: py={py_body.get('duration_seconds')} vs go={go_dur}")
        # Check segments item schema
        for seg in go_body.get("segments", []):
            if not isinstance(seg, dict) or set(seg.keys()) != EXPECTED_SEGMENT_KEYS:
                diffs.append(f"go_segment_keys={sorted(seg.keys()) if isinstance(seg, dict) else type(seg).__name__}")
                break
    else:
        py_has_err = "error" in py_body
        go_has_err = "error" in go_body
        py_has_det = "detail" in py_body
        go_has_det = "detail" in go_body
        if py_has_err != go_has_err or py_has_det != go_has_det:
            diffs.append(f"error_envelope_mismatch: py_keys={sorted(py_body.keys())} go_keys={sorted(go_body.keys())}")
    return diffs


def compare_segments(py_segs: list[dict[str, Any]], go_segs: list[dict[str, Any]]) -> dict[str, Any]:
    out: dict[str, Any] = {
        "py_count": len(py_segs),
        "go_count": len(go_segs),
        "count_match": len(py_segs) == len(go_segs),
        "max_start_delta_s": 0.0,
        "max_end_delta_s": 0.0,
        "max_ts_delta_s": 0.0,
        "per_segment_deltas": [],
    }
    if not py_segs and not go_segs:
        return out
    if len(py_segs) == len(go_segs):
        for i, (ps, gs) in enumerate(zip(py_segs, go_segs)):
            ds = round(abs(float(gs["start"]) - float(ps["start"])), 4)
            de = round(abs(float(gs["end"]) - float(ps["end"])), 4)
            out["per_segment_deltas"].append({"index": i, "start_delta_s": ds, "end_delta_s": de})
            out["max_start_delta_s"] = max(out["max_start_delta_s"], ds)
            out["max_end_delta_s"] = max(out["max_end_delta_s"], de)
        out["max_ts_delta_s"] = max(out["max_start_delta_s"], out["max_end_delta_s"])
    else:
        # Compare span bounds even when counts differ, and flag count mismatch clearly
        if py_segs and go_segs:
            ds = round(abs(float(go_segs[0]["start"]) - float(py_segs[0]["start"])), 4)
            de = round(abs(float(go_segs[-1]["end"]) - float(py_segs[-1]["end"])), 4)
            out["max_start_delta_s"] = ds
            out["max_end_delta_s"] = de
            out["max_ts_delta_s"] = max(ds, de)
        else:
            out["max_ts_delta_s"] = None
    return out


# =============================================================================
# DIFFERENTIAL RUNNER
# =============================================================================
def run_differential(cases: list[dict[str, Any]]) -> dict[str, Any]:
    py_model_dir = prepare_py_model_dir()
    log_dir = Path(tempfile.mkdtemp(prefix="fsa-stt-diff-"))
    py_port = find_free_port()
    go_port = find_free_port()

    py_proc = go_proc = None
    try:
        print(f"[diff] Starting Python baseline speech server on 127.0.0.1:{py_port}...")
        py_proc = start_py_speech_server(py_port, py_model_dir, log_dir)
        print(f"[diff] Starting Go speech server on 127.0.0.1:{go_port}...")
        go_proc = start_go_speech_server(go_port, log_dir)

        py_ready = wait_for_ready(py_port)
        go_ready = wait_for_ready(go_port)
        print(f"[diff] Both servers ready. py={py_ready} go={go_ready}")

        # Audit GET /speech/ready & GET /speech/capabilities
        _, _, py_cap, _ = http_request("127.0.0.1", py_port, "GET", "/api/v1/speech/capabilities",
                                       headers={"X-API-Key": API_KEY})
        _, _, go_cap, _ = http_request("127.0.0.1", go_port, "GET", "/api/v1/speech/capabilities",
                                       headers={"X-API-Key": API_KEY})

        endpoint_audit = {
            "ready": {"py": py_ready, "go": go_ready, "exact_match": py_ready == go_ready},
            "capabilities": {
                "py_stt": py_cap.get("stt"),
                "go_stt": go_cap.get("stt"),
                "supported_containers_diff": {
                    "py": (py_cap.get("stt") or {}).get("supported_containers"),
                    "go": (go_cap.get("stt") or {}).get("supported_containers"),
                },
                "allowed_content_types_match": (
                    (py_cap.get("stt") or {}).get("allowed_content_types")
                    == (go_cap.get("stt") or {}).get("allowed_content_types")
                ),
            },
        }

        results: list[dict[str, Any]] = []
        for idx, case in enumerate(cases, 1):
            extra = dict(case.get("extra_fields") or {})
            fields: list[tuple[str, str]] = []
            if case["language"] is not None:
                fields.append(("language", case["language"]))
            if "__override_include_segments__" in extra:
                fields.append(("include_segments", extra.pop("__override_include_segments__")))
            else:
                fields.append(("include_segments", "true" if case["include_segments"] else "false"))
            omit_audio = extra.pop("__omit_audio__", None) is not None
            for k, v in extra.items():
                fields.append((k, v))

            files: list[tuple[str, str, str, bytes]] = []
            if not omit_audio:
                raw_bytes = (CORPUS_DIR / case["filename"]).read_bytes()
                files.append(("audio", case["filename"], case["content_type"], raw_bytes))

            body, ct = build_multipart(fields, files)
            hdrs = {"X-API-Key": API_KEY, "Content-Type": ct}

            py_st, py_h, py_b, py_ms = http_request("127.0.0.1", py_port, "POST", "/api/v1/speech/transcribe",
                                                    headers=hdrs, body=body)
            go_st, go_h, go_b, go_ms = http_request("127.0.0.1", go_port, "POST", "/api/v1/speech/transcribe",
                                                    headers=hdrs, body=body)

            status_match = py_st == go_st
            py_err_code = (py_b.get("error") or {}).get("code") if isinstance(py_b, dict) else None
            go_err_code = (go_b.get("error") or {}).get("code") if isinstance(go_b, dict) else None
            err_code_match = True if py_st == 200 and go_st == 200 else (py_err_code == go_err_code)

            schema_diffs = check_response_schema(py_b, go_b, py_st, case["language"]) if status_match else [f"status {py_st} != {go_st}"]

            entry: dict[str, Any] = {
                "id": case["id"],
                "category": case["category"],
                "filename": case["filename"],
                "content_type": case["content_type"],
                "language_param": case["language"],
                "include_segments": case["include_segments"],
                "notes": case["notes"],
                "source_text": case["source_text"],
                "probe": case["probe"],
                "py_status": py_st,
                "go_status": go_st,
                "status_match": status_match,
                "py_error_code": py_err_code,
                "go_error_code": go_err_code,
                "error_code_match": err_code_match,
                "py_wall_ms": py_ms,
                "go_wall_ms": go_ms,
                "schema_diffs": schema_diffs,
            }

            failures: list[str] = []
            if not status_match:
                failures.append(f"http_status({py_st}!={go_st})")
            if not err_code_match:
                failures.append(f"error_code({py_err_code}!={go_err_code})")

            if py_st == 200 and go_st == 200:
                py_text = py_b.get("text", "")
                go_text = go_b.get("text", "")
                py_lang = py_b.get("language")
                go_lang = go_b.get("language")
                py_lp = py_b.get("language_probability")
                go_lp = go_b.get("language_probability")
                py_dur = py_b.get("duration_seconds")
                go_dur = go_b.get("duration_seconds")
                dur_delta = round(abs(float(go_dur) - float(py_dur)), 6) if (py_dur is not None and go_dur is not None) else None

                wer = compute_wer(py_text, go_text)
                cer = compute_cer(py_text, go_text)
                cer_raw = compute_cer_raw(py_text, go_text)

                py_segs = py_b.get("segments") or []
                go_segs = go_b.get("segments") or []
                go_seg_joined = " ".join(s.get("text", "") for s in go_segs if s.get("text", ""))
                seg_joined_wer = compute_wer(py_text, go_seg_joined) if go_segs else wer
                seg_joined_cer = compute_cer(py_text, go_seg_joined) if go_segs else cer

                seg_cmp = compare_segments(py_segs, go_segs)
                failures.extend(f"number_type{m}" for m in type_mismatches(py_b, go_b))

                entry.update({
                    "py_text": py_text,
                    "go_text": go_text,
                    "exact_text_match": py_text == go_text,
                    "wer": wer,
                    "cer": cer,
                    "cer_raw": cer_raw,
                    "diagnostic_go_segments_space_joined_wer": seg_joined_wer,
                    "diagnostic_go_segments_space_joined_cer": seg_joined_cer,
                    "py_language": py_lang,
                    "go_language": go_lang,
                    "language_match": py_lang == go_lang,
                    "py_language_probability": py_lp,
                    "go_language_probability": go_lp,
                    "py_duration_seconds": py_dur,
                    "go_duration_seconds": go_dur,
                    "duration_delta_s": dur_delta,
                    "py_processing_ms": py_b.get("processing_ms"),
                    "go_processing_ms": go_b.get("processing_ms"),
                    "segment_comparison": seg_cmp,
                    "py_segments": py_segs,
                    "go_segments": go_segs,
                })

                # Evaluate against upfront acceptance criteria
                if wer > ACCEPTANCE_CRITERIA["max_wer_go_vs_py"]:
                    failures.append(f"wer({wer:.4f}>{ACCEPTANCE_CRITERIA['max_wer_go_vs_py']})")
                if cer > ACCEPTANCE_CRITERIA["max_cer_go_vs_py"]:
                    failures.append(f"cer({cer:.4f}>{ACCEPTANCE_CRITERIA['max_cer_go_vs_py']})")
                if dur_delta is not None and dur_delta > ACCEPTANCE_CRITERIA["max_duration_delta_s"]:
                    failures.append(f"duration_delta({dur_delta:.4f}s>{ACCEPTANCE_CRITERIA['max_duration_delta_s']}s)")
                if case["category"] in CLEAN_SINGLE_LANG_CATEGORIES and py_lang != go_lang:
                    failures.append(f"language({py_lang}!={go_lang})")
                if case["category"] == "silence":
                    if go_text.strip() != "":
                        failures.append(f"silence_non_empty({go_text!r})")
                    if py_lang is None and go_lang is not None:
                        failures.append(f"silence_language_not_retracted(go={go_lang!r})")
                if case["include_segments"]:
                    if not seg_cmp["count_match"]:
                        failures.append(f"segment_count({seg_cmp['py_count']}!={seg_cmp['go_count']})")
                    if seg_cmp["max_ts_delta_s"] is None or seg_cmp["max_ts_delta_s"] > ACCEPTANCE_CRITERIA["max_segment_timestamp_delta_s"]:
                        failures.append(f"ts_delta({seg_cmp['max_ts_delta_s']}>{ACCEPTANCE_CRITERIA['max_segment_timestamp_delta_s']}s)")
                else:
                    if go_segs != [] or py_segs != []:
                        failures.append("segments_returned_when_false")
                if schema_diffs:
                    failures.append("schema_diff:" + ",".join(schema_diffs))
            else:
                entry["py_body"] = py_b
                entry["go_body"] = go_b
                if schema_diffs:
                    failures.append("schema_diff:" + ",".join(schema_diffs))

            entry["pass"] = len(failures) == 0
            entry["failures"] = failures
            results.append(entry)

            tag = "PASS" if entry["pass"] else "FAIL"
            extra_info = ""
            if py_st == 200 and go_st == 200:
                extra_info = (
                    f"lang={py_b.get('language')}/{go_b.get('language')} "
                    f"WER={entry['wer']:.4f} CER={entry['cer']:.4f} "
                    f"tsΔ={entry['segment_comparison']['max_ts_delta_s']}s "
                    f"segs={entry['segment_comparison']['py_count']}/{entry['segment_comparison']['go_count']}"
                )
            else:
                extra_info = f"code={py_err_code}/{go_err_code}"
            fail_str = f"  FAILS={failures}" if failures else ""
            print(f"[{idx:02d}/{len(cases):02d}] {tag} {case['id']:30s} ({case['category']:15s}) st={py_st}/{go_st} {extra_info}{fail_str}")

        # Build category summaries
        by_cat: dict[str, list[dict[str, Any]]] = {}
        for r in results:
            by_cat.setdefault(r["category"], []).append(r)

        category_summary: dict[str, Any] = {}
        for cat, items in by_cat.items():
            wers = [x["wer"] for x in items if "wer" in x]
            cers = [x["cer"] for x in items if "cer" in x]
            seg_wers = [x["diagnostic_go_segments_space_joined_wer"] for x in items if "diagnostic_go_segments_space_joined_wer" in x]
            ts_deltas = [
                x["segment_comparison"]["max_ts_delta_s"]
                for x in items
                if "segment_comparison" in x and x["segment_comparison"]["max_ts_delta_s"] is not None
            ]
            category_summary[cat] = {
                "total": len(items),
                "strict_pass": sum(1 for x in items if x["pass"]),
                "strict_fail": sum(1 for x in items if not x["pass"]),
                "status_matches": sum(1 for x in items if x["status_match"]),
                "error_code_matches": sum(1 for x in items if x["error_code_match"]),
                "max_wer": max(wers) if wers else None,
                "mean_wer": round(statistics.mean(wers), 6) if wers else None,
                "max_cer": max(cers) if cers else None,
                "mean_cer": round(statistics.mean(cers), 6) if cers else None,
                "diagnostic_max_space_joined_wer": max(seg_wers) if seg_wers else None,
                "max_ts_delta_s": max(ts_deltas) if ts_deltas else None,
            }

        report = {
            "date": time.strftime("%Y-%m-%d"),
            "generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "host": {"os": sys.platform, "machine": os.uname().machine},
            "go_decoder": decoder_banner(),
            "models": {
                "whisper_model_dir": str(STT_MODEL_DIR),
                "whisper_model_bin_sha256": sha256_file(STT_MODEL_DIR / "model.bin"),
                "silero_vad_sha256": sha256_file(STT_VAD_MODEL),
                "identical_weights_both_sides": True,
                "compute_type": "int8",
                "beam_size": 1,
                "vad_filter": True,
                "cpu_threads": 4,
                "max_audio_seconds": 60,
            },
            "acceptance_criteria": ACCEPTANCE_CRITERIA,
            "endpoint_audit": endpoint_audit,
            "totals": {
                "total_cases": len(results),
                "strict_pass": sum(1 for r in results if r["pass"]),
                "strict_fail": sum(1 for r in results if not r["pass"]),
                "status_matches": sum(1 for r in results if r["status_match"]),
                "error_code_matches": sum(1 for r in results if r["error_code_match"]),
            },
            "category_summary": category_summary,
            "cases": results,
        }
        EVIDENCE_DIR.mkdir(parents=True, exist_ok=True)
        CORPUS_EVIDENCE_PATH.write_text(json.dumps(report, indent=2), encoding="utf-8")
        print(f"\n[diff] Evidence written to {CORPUS_EVIDENCE_PATH}")
        print(f"[diff] Totals: {report['totals']}")
        return report
    finally:
        stop_proc(py_proc)
        stop_proc(go_proc)
        shutil.rmtree(log_dir, ignore_errors=True)


# =============================================================================
# RELIABILITY VERIFICATION SUITE (GO SPEECH RUNTIME + PERSISTENT HELPER)
# =============================================================================
def child_helper_pids(go_pid: int) -> list[int]:
    proc = subprocess.run(["pgrep", "-P", str(go_pid), "-f", "fsa-stt-helper"], capture_output=True, text=True)
    if proc.returncode != 0:
        return []
    return [int(line.strip()) for line in proc.stdout.splitlines() if line.strip().isdigit()]


def process_rss_kb(pid: int) -> int | None:
    proc = subprocess.run(["ps", "-o", "rss=", "-p", str(pid)], capture_output=True, text=True)
    if proc.returncode != 0:
        return None
    val = proc.stdout.strip()
    return int(val) if val.isdigit() else None


def transcribe_once(port: int, wav_path: Path, language: str = "id", include_segments: bool = True, timeout: float = 120.0) -> dict[str, Any]:
    body, ct = build_multipart(
        [("language", language), ("include_segments", "true" if include_segments else "false")],
        [("audio", wav_path.name, "audio/wav", wav_path.read_bytes())],
    )
    st, _, resp, wall_ms = http_request(
        "127.0.0.1", port, "POST", "/api/v1/speech/transcribe",
        headers={"X-API-Key": API_KEY, "Content-Type": ct},
        body=body,
        timeout=timeout,
    )
    return {"status": st, "wall_ms": wall_ms, "body": resp}


def run_reliability() -> dict[str, Any]:
    # Ensure corpus files exist
    cases = generate_corpus(force=False)
    short_id = CORPUS_DIR / "01_id_clear_explicit.wav"
    short_en = CORPUS_DIR / "02_en_clear_explicit.wav"
    long_id = CORPUS_DIR / "10_long_id_40s.wav"

    log_dir = Path(tempfile.mkdtemp(prefix="fsa-stt-rel-"))
    go_port = find_free_port()
    go_proc = start_go_speech_server(go_port, log_dir, extra_env={"FSA_STT_QUEUE_TIMEOUT_SECONDS": "120"})
    try:
        wait_for_ready(go_port)
        go_pid = go_proc.pid
        print(f"[reliability] Go speech server running pid={go_pid} on 127.0.0.1:{go_port}")

        # ------------------------------------------------------------------
        # 1. Repeated inference (20 sequential requests): PID reuse + RSS stability
        # ------------------------------------------------------------------
        print("[reliability] Phase 1: 20 sequential requests (model reuse & RSS stability)...")
        seq_runs: list[dict[str, Any]] = []
        observed_pids: set[int] = set()
        expected_text = None
        for i in range(1, 21):
            r = transcribe_once(go_port, short_id, language="id", include_segments=True)
            hpids = child_helper_pids(go_pid)
            hpid = hpids[0] if hpids else None
            if hpid is not None:
                observed_pids.add(hpid)
            hrss = process_rss_kb(hpid) if hpid else None
            grss = process_rss_kb(go_pid)
            txt = (r["body"].get("text") if isinstance(r["body"], dict) else "") or ""
            if expected_text is None and r["status"] == 200:
                expected_text = txt
            seq_runs.append({
                "iter": i,
                "status": r["status"],
                "wall_ms": r["wall_ms"],
                "processing_ms": r["body"].get("processing_ms") if isinstance(r["body"], dict) else None,
                "helper_pid": hpid,
                "helper_count": len(hpids),
                "helper_rss_kb": hrss,
                "go_rss_kb": grss,
                "text_matches_first": txt == expected_text,
            })

        warm_rss = [x["helper_rss_kb"] for x in seq_runs[1:] if x["helper_rss_kb"] is not None]
        warm_ms = [x["processing_ms"] for x in seq_runs[1:] if x["processing_ms"] is not None]
        cold_ms = seq_runs[0]["processing_ms"]
        rss_delta_kb = (warm_rss[-1] - warm_rss[0]) if len(warm_rss) >= 2 else None
        seq_summary = {
            "total_requests": len(seq_runs),
            "http_200_count": sum(1 for x in seq_runs if x["status"] == 200),
            "all_text_identical": all(x["text_matches_first"] for x in seq_runs),
            "unique_helper_pids": sorted(observed_pids),
            "single_persistent_pid_reused": len(observed_pids) == 1,
            "cold_request_1_ms": cold_ms,
            "warm_requests_2_to_20_median_ms": round(statistics.median(warm_ms), 1) if warm_ms else None,
            "warm_requests_2_to_20_max_ms": max(warm_ms) if warm_ms else None,
            "helper_rss_kb_req2": warm_rss[0] if warm_rss else None,
            "helper_rss_kb_req20": warm_rss[-1] if warm_rss else None,
            "helper_rss_kb_max": max(warm_rss) if warm_rss else None,
            "helper_rss_delta_req2_to_req20_kb": rss_delta_kb,
            "go_rss_kb_req2": seq_runs[1]["go_rss_kb"],
            "go_rss_kb_req20": seq_runs[-1]["go_rss_kb"],
            "runs": seq_runs,
        }
        print(
            f"[reliability] Seq 20/20: ok={seq_summary['http_200_count']}/20 "
            f"pids={seq_summary['unique_helper_pids']} cold={cold_ms}ms "
            f"warm_med={seq_summary['warm_requests_2_to_20_median_ms']}ms "
            f"helper_rss={seq_summary['helper_rss_kb_req2']}->{seq_summary['helper_rss_kb_req20']} KB (Δ={rss_delta_kb} KB)"
        )

        # ------------------------------------------------------------------
        # 2. Concurrency (6 simultaneous HTTP requests)
        # ------------------------------------------------------------------
        print("[reliability] Phase 2: 6 concurrent requests through Go HTTP /speech/transcribe...")
        pid_before_conc = child_helper_pids(go_pid)
        conc_inputs = [
            (short_id, "id"), (short_en, "en"), (short_id, "id"),
            (short_en, "en"), (short_id, "id"), (short_en, "en"),
        ]
        t0 = time.perf_counter()
        with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
            futs = [pool.submit(transcribe_once, go_port, wav, lang, True, 120.0) for wav, lang in conc_inputs]
            conc_raw = [f.result() for f in futs]
        conc_total_ms = round((time.perf_counter() - t0) * 1000.0, 1)
        pid_after_conc = child_helper_pids(go_pid)
        conc_summary = {
            "concurrency": len(conc_inputs),
            "http_200_count": sum(1 for r in conc_raw if r["status"] == 200),
            "all_non_empty": all(bool((r["body"] or {}).get("text")) for r in conc_raw if r["status"] == 200),
            "total_wall_ms": conc_total_ms,
            "per_request_wall_ms": [r["wall_ms"] for r in conc_raw],
            "helper_pids_before": pid_before_conc,
            "helper_pids_after": pid_after_conc,
            "helper_reused_without_crash": pid_before_conc == pid_after_conc and len(pid_after_conc) == 1,
        }
        print(
            f"[reliability] Concurrency 6x: ok={conc_summary['http_200_count']}/6 "
            f"wall={conc_total_ms}ms pids={pid_before_conc}->{pid_after_conc}"
        )

        # ------------------------------------------------------------------
        # 3. Mid-request cancellation + subsequent health check
        # ------------------------------------------------------------------
        # Under FSA_STT_MAX_AUDIO_SECONDS, so it reaches the helper: 10_long_id_40s is 68 s and
        # was refused before inference, which made this phase test nothing.
        cancel_audio = CORPUS_DIR / "10_long_en_38s.wav"
        print("[reliability] Phase 3: Mid-request cancellation on 52s audio + recovery...")
        pid_before_cancel = child_helper_pids(go_pid)
        body_long, ct_long = build_multipart(
            [("language", "en"), ("include_segments", "true")],
            [("audio", cancel_audio.name, "audio/wav", cancel_audio.read_bytes())],
        )
        t_cancel_start = time.perf_counter()
        raw_sock = socket.create_connection(("127.0.0.1", go_port), timeout=10.0)
        req_head = (
            f"POST /api/v1/speech/transcribe HTTP/1.1\r\n"
            f"Host: 127.0.0.1:{go_port}\r\n"
            f"X-API-Key: {API_KEY}\r\n"
            f"Content-Type: {ct_long}\r\n"
            f"Content-Length: {len(body_long)}\r\n"
            f"Connection: close\r\n\r\n"
        ).encode("ascii")
        raw_sock.sendall(req_head)
        raw_sock.sendall(body_long)
        # Wait until the decode is over and the model is working, then drop the connection
        time.sleep(1.5)
        raw_sock.close()
        cancel_drop_ms = round((time.perf_counter() - t_cancel_start) * 1000.0, 1)
        time.sleep(0.5)

        # Immediately send a follow-up request and measure recovery
        t_rec = time.perf_counter()
        rec_resp = transcribe_once(go_port, short_id, language="id", include_segments=True)
        rec_ms = round((time.perf_counter() - t_rec) * 1000.0, 1)
        pid_after_cancel = child_helper_pids(go_pid)
        cancel_summary = {
            "aborted_after_ms": cancel_drop_ms,
            "helper_pids_before": pid_before_cancel,
            "helper_pids_after_recovery": pid_after_cancel,
            "followup_status": rec_resp["status"],
            "followup_wall_ms": rec_ms,
            "followup_text_matches": (rec_resp["body"].get("text") if isinstance(rec_resp["body"], dict) else "") == expected_text,
            # The model call cannot be interrupted; the process is, so its PID must change.
            "helper_was_stopped": bool(pid_before_cancel) and not set(pid_before_cancel) & set(pid_after_cancel),
            "recovered_cleanly": rec_resp["status"] == 200 and len(pid_after_cancel) == 1
            and bool(pid_before_cancel) and not set(pid_before_cancel) & set(pid_after_cancel),
        }
        print(
            f"[reliability] Cancel recovery: followup_status={rec_resp['status']} "
            f"wall={rec_ms}ms pids={pid_before_cancel}->{pid_after_cancel}"
        )

        # ------------------------------------------------------------------
        # 4. Worker SIGKILL restart recovery
        # ------------------------------------------------------------------
        print("[reliability] Phase 4: Killing fsa-stt-helper with SIGKILL and verifying supervisor restart...")
        pids_before_kill = child_helper_pids(go_pid)
        assert len(pids_before_kill) == 1, f"expected 1 live helper before SIGKILL, got {pids_before_kill}"
        killed_pid = pids_before_kill[0]
        os.kill(killed_pid, signal.SIGKILL)
        # Wait until OS reaps/removes killed_pid
        dead_deadline = time.time() + 5.0
        while time.time() < dead_deadline and killed_pid in child_helper_pids(go_pid):
            time.sleep(0.05)
        pids_while_dead = child_helper_pids(go_pid)

        t_restart = time.perf_counter()
        restart_resp = transcribe_once(go_port, short_id, language="id", include_segments=True)
        restart_ms = round((time.perf_counter() - t_restart) * 1000.0, 1)
        pids_after_kill = child_helper_pids(go_pid)
        # Also verify a second post-restart request reuses the newly restarted PID
        post_resp = transcribe_once(go_port, short_id, language="id", include_segments=True)
        pids_after_post = child_helper_pids(go_pid)

        restart_summary = {
            "killed_helper_pid": killed_pid,
            "pids_immediately_after_kill": pids_while_dead,
            "recovery_status": restart_resp["status"],
            "recovery_wall_ms": restart_ms,
            "recovery_text_matches": (restart_resp["body"].get("text") if isinstance(restart_resp["body"], dict) else "") == expected_text,
            "new_helper_pids": pids_after_kill,
            "new_pid_differs_from_killed": len(pids_after_kill) == 1 and pids_after_kill[0] != killed_pid,
            "followup_after_restart_status": post_resp["status"],
            "followup_reused_new_pid": pids_after_post == pids_after_kill,
        }
        print(
            f"[reliability] SIGKILL restart: killed={killed_pid} -> new={pids_after_kill} "
            f"status={restart_resp['status']} wall={restart_ms}ms reuse_ok={restart_summary['followup_reused_new_pid']}"
        )

        # ------------------------------------------------------------------
        # 5. Clean shutdown orphan check
        # ------------------------------------------------------------------
        last_helper_pid = pids_after_kill[0] if pids_after_kill else None
        stop_proc(go_proc)
        go_proc = None
        time.sleep(0.3)
        orphan_alive = False
        if last_helper_pid is not None:
            try:
                os.kill(last_helper_pid, 0)
                orphan_alive = True
            except ProcessLookupError:
                orphan_alive = False

        all_passed = (
            seq_summary["http_200_count"] == 20
            and seq_summary["all_text_identical"]
            and seq_summary["single_persistent_pid_reused"]
            and conc_summary["http_200_count"] == 6
            and conc_summary["all_non_empty"]
            and conc_summary["helper_reused_without_crash"]
            and cancel_summary["recovered_cleanly"]
            and cancel_summary["followup_text_matches"]
            and restart_summary["recovery_status"] == 200
            and restart_summary["recovery_text_matches"]
            and restart_summary["new_pid_differs_from_killed"]
            and restart_summary["followup_reused_new_pid"]
            and not orphan_alive
        )

        report = {
            "date": time.strftime("%Y-%m-%d"),
            "generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
            "host": {"os": sys.platform, "machine": os.uname().machine},
            "go_decoder": decoder_banner(),
            "all_passed": all_passed,
            "sequential_20x": seq_summary,
            "concurrency_6x": conc_summary,
            "cancellation_mid_request": cancel_summary,
            "worker_sigkill_restart": restart_summary,
            "shutdown_orphan_helper_alive": orphan_alive,
        }
        EVIDENCE_DIR.mkdir(parents=True, exist_ok=True)
        RELIABILITY_EVIDENCE_PATH.write_text(json.dumps(report, indent=2), encoding="utf-8")
        print(f"\n[reliability] Evidence written to {RELIABILITY_EVIDENCE_PATH} (all_passed={all_passed})")
        return report
    finally:
        stop_proc(go_proc)
        shutil.rmtree(log_dir, ignore_errors=True)


def main() -> int:
    ap = argparse.ArgumentParser(description="B-02 STT Golden Corpus Differential & Reliability Runner")
    ap.add_argument("--generate-only", action="store_true", help="Only generate deterministic audio corpus")
    ap.add_argument("--force-regen", action="store_true", help="Force regenerate audio corpus even if cached")
    ap.add_argument("--diff", action="store_true", help="Run live Python vs Go HTTP differential on full corpus")
    ap.add_argument("--reliability", action="store_true", help="Run Go STT reliability suite")
    args = ap.parse_args()

    run_all = not (args.generate_only or args.diff or args.reliability)
    cases = generate_corpus(force=args.force_regen)
    if args.generate_only:
        return 0
    exit_code = 0
    if run_all or args.diff:
        diff_report = run_differential(cases)
        if diff_report["totals"]["strict_fail"] > 0:
            exit_code = 1
    if run_all or args.reliability:
        rel_report = run_reliability()
        if not rel_report["all_passed"]:
            exit_code = 1
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
