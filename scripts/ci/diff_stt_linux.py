#!/usr/bin/env python3
"""The speech service against faster-whisper itself, on this host, with the same model.

The Python service decodes the upload with PyAV and calls faster-whisper with these arguments, so
equal answers here mean equal answers to a caller. Nothing is allowed to differ. The audio is made by the service's own voices:
no recording of anybody.

    diff_stt_linux.py <speech-url> <api-key> <model-dir>

Start the service without a default language or an allow-list, so that detection is really asked.
"""

import io
import json
import subprocess
import sys
import tempfile
import urllib.request
import uuid

import av
import numpy as np

from faster_whisper import WhisperModel

SENTENCES = [
    ("id_female", "id", "Selamat pagi. Hari ini kita mulai rapat pukul sembilan."),
    ("id_male", "id", "Tolong kirimkan laporan penjualan bulan ini sebelum hari Jumat."),
    ("id_female", "id", "Jumlah karyawan yang hadir seratus dua puluh tiga orang."),
    ("id_male", "id", "Cuti tahunan saya tinggal lima hari lagi."),
    ("id_female", "id", "Mohon maaf, saya terlambat karena jalanan macet sekali."),
    ("id_male", "id", "Absensi masuk tercatat jam tujuh lewat lima menit."),
    ("en_female", "en", "Good morning. The meeting starts at nine o'clock."),
    ("en_female", "en", "Please send the monthly sales report before Friday."),
]


def post(url, key, body, content_type):
    request = urllib.request.Request(url, data=body, headers={"X-API-Key": key, "Content-Type": content_type})
    with urllib.request.urlopen(request, timeout=300) as response:
        return response.read()


def transcribe(url, key, audio, language):
    boundary = uuid.uuid4().hex
    body = io.BytesIO()
    body.write(f'--{boundary}\r\nContent-Disposition: form-data; name="audio"; filename="a.mp3"\r\n'
               "Content-Type: audio/mpeg\r\n\r\n".encode())
    body.write(audio)
    fields = {"include_segments": "true"}
    if language:
        fields["language"] = language
    for name, value in fields.items():
        body.write(f'\r\n--{boundary}\r\nContent-Disposition: form-data; name="{name}"\r\n\r\n{value}'.encode())
    body.write(f"\r\n--{boundary}--\r\n".encode())
    return json.loads(post(f"{url}/api/v1/speech/transcribe", key, body.getvalue(),
                           f"multipart/form-data; boundary={boundary}"))


def go_samples(audio):
    """The samples as the Go service decodes them (internal/speech/decode.go)."""
    with tempfile.NamedTemporaryFile(suffix=".mp3") as handle:
        handle.write(audio)
        handle.flush()
        raw = subprocess.run(["ffmpeg", "-nostdin", "-v", "error", "-protocol_whitelist", "file,pipe", "-threads", "1",
                              "-i", handle.name, "-vn", "-sn", "-dn", "-map", "0:a:0", "-ac", "1", "-ar", "16000",
                              "-f", "s16le", "-"], check=True, capture_output=True).stdout
    return np.frombuffer(raw, dtype=np.int16).astype(np.float32) / 32768.0


def baseline_samples(audio):
    """The samples as the Python service decodes them: packet by packet, so that a packet that cannot
    be decoded is skipped and what follows is still heard. (faster-whisper's own decode_audio stops at
    the first one - at the join of two files, say - and the service does not use it.)"""
    chunks, resampler, shape = [], None, None

    def convert(frame):
        chunks.extend(piece.to_ndarray().reshape(-1) for piece in resampler.resample(frame))

    with av.open(io.BytesIO(audio), metadata_errors="ignore") as container:
        try:
            for packet in container.demux(container.streams.audio[0]):
                try:
                    frames = packet.decode()
                except av.error.InvalidDataError:
                    continue
                for frame in frames:
                    if not frame.sample_rate or not frame.samples:
                        continue
                    found = (frame.format.name, frame.layout.name, frame.sample_rate)
                    if found != shape:
                        if resampler is not None:
                            convert(None)
                        resampler = av.AudioResampler(format="s16", layout="mono", rate=16000)
                        shape = found
                    frame.pts = None
                    convert(frame)
        except av.error.FFmpegError:
            pass
    if resampler is not None:
        convert(None)
    return np.concatenate(chunks).astype(np.float32) / 32768.0


def library(model, audio, language):
    segments, info = model.transcribe(baseline_samples(audio), language=language, beam_size=1, vad_filter=True)
    collected = [{"start": round(s.start, 3), "end": round(s.end, 3), "text": s.text.strip()} for s in segments]
    return {
        "text": " ".join(s["text"] for s in collected if s["text"]),
        "language": info.language,
        "language_probability": None if language else round(float(info.language_probability), 4),
        "segments": collected,
    }


def main():
    url, key, model_dir = sys.argv[1:4]
    model = WhisperModel(model_dir, device="cpu", compute_type="int8", num_workers=1)
    recordings = []
    for voice, language, text in SENTENCES:
        audio = post(f"{url}/api/v1/speech/synthesize", key,
                     json.dumps({"text": text, "voice": voice}).encode(), "application/json")
        recordings.append((f"{voice}: {text}", language, audio))
    # Longer than one 30-second window, and silence.
    long_audio = b"".join(audio for _, _, audio in recordings[:6]) * 2
    recordings.append(("long (twelve sentences)", "id", long_audio))
    silence = subprocess.run(["ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono",
                              "-t", "3", "-f", "mp3", "pipe:1"], check=True, capture_output=True).stdout
    recordings.append(("silence", "id", silence))

    heard = []
    for name, _, audio in recordings:
        ours, theirs = go_samples(audio), baseline_samples(audio)
        if not np.array_equal(ours, theirs):
            n = min(len(ours), len(theirs))
            heard.append(f"{name[:40]}: {len(ours)} vs {len(theirs)} samples, "
                         f"{int(np.count_nonzero(ours[:n] != theirs[:n]))} differ")
    print(f"::notice title=STT decoded audio::{len(recordings) - len(heard)} of {len(recordings)} recordings decoded to "
          f"the same samples" + "".join("%0A" + line for line in heard[:5]))

    compared, different = 0, []
    for name, language, audio in recordings:
        # Named, and detected. (What the service says about silence of an unnamed language is its own
        # rule, not the library's; the contract comparison covers it.)
        for asked in (language,) if name == "silence" else (language, None):
            got = transcribe(url, key, audio, asked)
            want = library(model, audio, asked)
            compared += 1
            wrong = {k: (got.get(k), v) for k, v in want.items() if got.get(k) != v}
            if wrong:
                different.append(f"{name} [language={asked}]: " + "; ".join(
                    f"{k} service={g!r} library={w!r}" for k, (g, w) in wrong.items()))

    print(f"STT differential: {compared - len(different)} of {compared} identical")
    for line in different:
        print("DIFF", line[:600])
    summary = f"{compared - len(different)} of {compared} identical to faster-whisper on this host"
    if different:
        shown = "%0A".join(line[:300].replace("%", "%25") for line in different[:6])
        print(f"::error title=STT differential::{summary}%0A{shown}")
        return 1
    print(f"::notice title=STT differential::{summary}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
