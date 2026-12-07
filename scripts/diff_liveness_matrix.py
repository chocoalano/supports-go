#!/usr/bin/env python3
"""Extended HTTP-level liveness media matrix differential harness (Python baseline vs Go OpenCV).

Starts both the Python baseline (../supports/.venv/bin/python) and the OpenCV-tagged Go server
(bin/fsa-face, or builds with `-tags opencv`) on loopback with identical config:
  FSA_CHALLENGE_SECRET=matrix-secret
  FSA_API_KEYS=testkey
  FSA_RATE_LIMIT_PER_MINUTE=0
  FSA_RUNTIME_ROLE=face

Preserves existing scripts/diff_liveness.py and existing evidence files untouched.
Writes full structured Python-vs-Go differential evidence to docs/evidence/liveness_matrix_diff.json.

NOTE ON SCOPE:
  This harness verifies *functional parity* (Go reproduces the Python baseline's HTTP status,
  error codes, decisions, action verdicts, warnings, and pose metrics). Functional parity does NOT
  imply real-world anti-spoofing effectiveness against all presentation attacks (e.g., screen replay
  of a real turning head or stateless HMAC token replay within TTL).
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import hmac
import json
import math
import os
import random
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from datetime import datetime, timezone

import cv2
import numpy as np

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.abspath(os.path.join(SCRIPT_DIR, ".."))
sys.path.insert(0, SCRIPT_DIR)
from httpdiff import HEADERS_COMPARED, curl, diff, only_similarity_drift  # noqa: E402

LICENSE_ACK = "yunet-2023mar+sface-2021dec:training-data-terms-unverified-i-accept-the-risk"
DEFAULT_SECRET = "matrix-secret"
DEFAULT_KEY = "testkey"

PUBLIC_CLIP_META = {
    "filename": "cdc_turns_head.webm",
    "title": "File:2 Month Milestone- Turns head toward sounds.webm",
    "source_page": "https://commons.wikimedia.org/wiki/File:2_Month_Milestone-_Turns_head_toward_sounds.webm",
    "download_url": "https://upload.wikimedia.org/wikipedia/commons/1/16/2_Month_Milestone-_Turns_head_toward_sounds.webm",
    "license": "Public domain (U.S. Federal Government work — Centers for Disease Control and Prevention, 17 U.S.C. § 105)",
    "expected_sha256": "f3ffb16d600dd8aea041c0d43636e23d63d7430b567eaf4765024b83c7c5e207",
}


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def wait_health(url: str, timeout_s: float = 30.0) -> None:
    deadline = time.time() + timeout_s
    while time.time() < deadline:
        try:
            st, _, _ = curl(url, None, "/api/v1/health", [], method="GET", timeout=2)
            if st == 200:
                return
        except Exception:
            pass
        time.sleep(0.3)
    raise RuntimeError(f"Service at {url} did not become healthy within {timeout_s}s")


def start_servers(pyrepo: str, go_bin: str, secret: str, key: str, workdir: str):
    py_port = free_port()
    go_port = free_port()
    py_url = f"http://127.0.0.1:{py_port}"
    go_url = f"http://127.0.0.1:{go_port}"
    model_dir = os.path.join(REPO_ROOT, "models", "face")

    if not os.path.exists(go_bin):
        env_build = os.environ.copy()
        env_build["PKG_CONFIG_PATH"] = "/opt/homebrew/opt/opencv@4/lib/pkgconfig"
        subprocess.run(
            ["go", "build", "-tags", "opencv", "-o", go_bin, "./cmd/fsa"],
            cwd=REPO_ROOT,
            env=env_build,
            check=True,
        )

    common_env = {
        "FSA_RATE_LIMIT_PER_MINUTE": "0",
        "FSA_RUNTIME_ROLE": "face",
        "FSA_API_KEYS": key,
        "FSA_CHALLENGE_SECRET": secret,
        "FSA_FACE_MODEL_DIR": model_dir,
        "FSA_FACE_MODEL_LICENSE_ACK": LICENSE_ACK,
    }

    py_run = os.path.join(workdir, "py_cwd")
    os.makedirs(py_run, exist_ok=True)
    py_env = os.environ.copy()
    py_env.update(common_env)
    py_log = open(os.path.join(workdir, "py_server.log"), "wb")
    py_proc = subprocess.Popen(
        [
            os.path.join(pyrepo, ".venv", "bin", "python"),
            "-m",
            "uvicorn",
            "--app-dir",
            pyrepo,
            "app.main:app",
            "--host",
            "127.0.0.1",
            "--port",
            str(py_port),
        ],
        cwd=py_run,
        env=py_env,
        stdout=py_log,
        stderr=subprocess.STDOUT,
    )

    go_env = os.environ.copy()
    go_env.update(common_env)
    go_env["FSA_LISTEN_ADDR"] = f"127.0.0.1:{go_port}"
    go_log = open(os.path.join(workdir, "go_server.log"), "wb")
    go_proc = subprocess.Popen(
        [go_bin],
        cwd=REPO_ROOT,
        env=go_env,
        stdout=go_log,
        stderr=subprocess.STDOUT,
    )

    try:
        wait_health(py_url, 40.0)
        wait_health(go_url, 30.0)
    except Exception:
        py_proc.terminate()
        go_proc.terminate()
        raise

    def cleanup():
        for p in (py_proc, go_proc):
            if p.poll() is None:
                p.terminate()
                try:
                    p.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    p.kill()
        py_log.close()
        go_log.close()

    return py_url, go_url, cleanup


def sha256_file(path: str) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def b64url(b: bytes) -> str:
    return base64.urlsafe_b64encode(b).decode().rstrip("=")


def mint_token(actions: list[str], secret: str, iat: int | None = None, exp: int | None = None, cid: str = "mat001") -> str:
    now = int(time.time())
    iat = now if iat is None else iat
    exp = iat + 120 if exp is None else exp
    payload = json.dumps({"cid": cid, "act": actions, "iat": iat, "exp": exp}, separators=(",", ":"), sort_keys=True).encode()
    sig = hmac.new(secret.encode(), payload, hashlib.sha256).digest()
    return b64url(payload) + "." + b64url(sig)


def ffprobe_rotation(path: str) -> int | None:
    out = subprocess.run(
        [
            "ffprobe",
            "-v",
            "error",
            "-select_streams",
            "v:0",
            "-show_entries",
            "stream_side_data=rotation:stream_tags=rotate",
            "-of",
            "json",
            path,
        ],
        capture_output=True,
        text=True,
    ).stdout
    try:
        data = json.loads(out)
        for s in data.get("streams", []):
            if "tags" in s and "rotate" in s["tags"]:
                return int(s["tags"]["rotate"])
            for sd in s.get("side_data_list", []):
                if "rotation" in sd:
                    return int(sd["rotation"])
    except Exception:
        pass
    return None


def summarize_actions(body: dict) -> list[dict] | None:
    if not isinstance(body, dict) or not isinstance(body.get("actions"), list):
        return None
    out = []
    for a in body["actions"]:
        if isinstance(a, dict):
            out.append(
                {
                    "action": a.get("action"),
                    "performed": a.get("performed"),
                    "reason": a.get("reason"),
                    "frame_index": a.get("frame_index"),
                    "measured": a.get("measured"),
                    "baseline": a.get("baseline"),
                }
            )
    return out


def compare_liveness_case(
    category: str,
    name: str,
    py_url: str,
    go_url: str,
    key: str,
    parts: list,
    *,
    path: str = "/api/v1/liveness/verify",
    tol: float = 1e-4,
    decoder_delta: bool = False,
    notes: str = "",
) -> dict:
    ps, ph, pb = curl(py_url, key, path, parts)
    gs, gh, gb = curl(go_url, key, path, parts)
    d = [] if ps == gs else [f"status {ps} != {gs}"]
    d += list(diff(pb, gb, tol))
    for h in HEADERS_COMPARED:
        if ph.get(h, "").split(";")[0] != gh.get(h, "").split(";")[0]:
            d.append(f"header {h}: {ph.get(h)!r} != {gh.get(h)!r}")
    cls = "IDENTICAL" if not d else "DIFF"
    raw_diffs = list(d)
    if (
        d
        and decoder_delta
        and ps == gs
        and only_similarity_drift(pb, gb)
        and all(x.startswith("/") for x in d)
        and not any(x.startswith("header") for x in d)
    ):
        cls = "DECODER_DELTA"
        d = []
    return {
        "category": category,
        "case": name,
        "py_status": ps,
        "go_status": gs,
        "py_error_code": (pb.get("error") or {}).get("code") if isinstance(pb, dict) else None,
        "go_error_code": (gb.get("error") or {}).get("code") if isinstance(gb, dict) else None,
        "py_live": pb.get("live") if isinstance(pb, dict) else None,
        "go_live": gb.get("live") if isinstance(gb, dict) else None,
        "py_frames_sampled": pb.get("frames_sampled") if isinstance(pb, dict) else None,
        "go_frames_sampled": gb.get("frames_sampled") if isinstance(gb, dict) else None,
        "py_frames_with_face": pb.get("frames_with_face") if isinstance(pb, dict) else None,
        "go_frames_with_face": gb.get("frames_with_face") if isinstance(gb, dict) else None,
        "py_movement_score": pb.get("movement_score") if isinstance(pb, dict) else None,
        "go_movement_score": gb.get("movement_score") if isinstance(gb, dict) else None,
        "py_actions": summarize_actions(pb),
        "go_actions": summarize_actions(gb),
        "py_warnings": pb.get("warnings") if isinstance(pb, dict) else None,
        "go_warnings": gb.get("warnings") if isinstance(gb, dict) else None,
        "class": cls,
        "diffs": d,
        "raw_diffs_if_delta": raw_diffs if cls == "DECODER_DELTA" else [],
        "notes": notes,
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--lfw", default=os.path.expanduser("~/.cache/esas-fsa-testdata/lfw"))
    ap.add_argument("--public-dir", default=os.path.expanduser("~/.cache/esas-fsa-testdata/liveness_public"))
    ap.add_argument("--pyrepo", default=os.path.abspath(os.path.join(REPO_ROOT, "..", "supports")))
    ap.add_argument("--go-bin", default=os.path.join(REPO_ROOT, "bin", "fsa-face"))
    ap.add_argument("--secret", default=DEFAULT_SECRET)
    ap.add_argument("--key", default=DEFAULT_KEY)
    ap.add_argument("--py-url", default="")
    ap.add_argument("--go-url", default="")
    ap.add_argument("--work", default=tempfile.mkdtemp(prefix="fsa-liveness-matrix-"))
    ap.add_argument("--out", default=os.path.join(REPO_ROOT, "docs", "evidence", "liveness_matrix_diff.json"))
    ap.add_argument("--seed", type=int, default=7)
    args = ap.parse_args()

    os.makedirs(args.work, exist_ok=True)
    rnd = random.Random(args.seed)

    sys.path.insert(0, args.pyrepo)
    from app.services.liveness import _nose_in_face_frame  # noqa: E402

    W = lambda name: os.path.join(args.work, name)
    model_path = os.path.join(REPO_ROOT, "models", "face", "face_detection_yunet_2023mar.onnx")

    # ---- Start or connect to services -----------------------------------------------------------
    cleanup = lambda: None
    if args.py_url and args.go_url:
        py_url, go_url = args.py_url, args.go_url
    else:
        py_url, go_url, cleanup = start_servers(args.pyrepo, args.go_bin, args.secret, args.key, args.work)

    try:
        # ---- Index LFW head poses (at 250x250 native LFW resolution, non-16-aligned width) ------
        P = "George_W_Bush"
        Q = "Colin_Powell"
        det = cv2.FaceDetectorYN.create(model_path, "", (320, 320), 0.85, 0.3, 5000)

        def pose_of(img):
            det.setInputSize((img.shape[1], img.shape[0]))
            _, rows = det.detect(img)
            if rows is None or len(rows) == 0:
                return None
            r = max(rows, key=lambda r: r[2] * r[3])
            k = r[4:14].reshape(5, 2)
            return _nose_in_face_frame(k[0], k[1], (k[3] + k[4]) / 2.0, k[2])

        poses = {}
        p_dir = os.path.join(args.lfw, P)
        for f in sorted(os.listdir(p_dir)):
            img = cv2.imread(os.path.join(p_dir, f))
            if img is None:
                continue
            po = pose_of(img)
            if po is not None:
                poses[f] = po

        names = sorted(poses)
        yaw = np.array([poses[n][0] for n in names])
        pit = np.array([poses[n][1] for n in names])
        my, mp = float(np.median(yaw)), float(np.median(pit))

        def pick(pred, k=6):
            c = [n for n in names if pred(poses[n][0] - my, poses[n][1] - mp)]
            if not c:
                return None
            c = sorted(c)
            chosen = rnd.sample(c, min(k, len(c)))
            return [cv2.imread(os.path.join(p_dir, n)) for n in chosen]

        centre = pick(lambda dy, dp: abs(dy) < 0.04 and abs(dp) < 0.04, 12)
        assert centre, "Failed to find frontal centre stills in LFW"
        frontal_still = centre[0]
        other_person = cv2.imread(os.path.join(args.lfw, Q, sorted(os.listdir(os.path.join(args.lfw, Q)))[0]))

        # Real LFW extreme pitch stills (verified at native 250x250: pitch ~0.418 vs ~0.736 -> delta ~0.318 > 0.22)
        lfw_pitch_up = cv2.imread(os.path.join(args.lfw, "George_W_Bush", "George_W_Bush_0317.jpg"))
        lfw_pitch_down = cv2.imread(os.path.join(args.lfw, "Tony_Blair", "Tony_Blair_0056.jpg"))
        assert lfw_pitch_up is not None and lfw_pitch_down is not None
        # Optional extreme look_up frame from real PD CDC clip (pitch ~0.288) so look_up+look_down can BOTH pass in one clip
        cdc_pitch_up = None
        public_webm_pre = os.path.join(args.public_dir, PUBLIC_CLIP_META["filename"])
        if os.path.exists(public_webm_pre):
            cap_tmp = cv2.VideoCapture(public_webm_pre)
            cap_tmp.set(cv2.CAP_PROP_POS_FRAMES, 232)
            ok_f, fr_232 = cap_tmp.read()
            cap_tmp.release()
            if ok_f and fr_232 is not None:
                # Crop centered square around frame 232 and check pitch at 250x250
                h0, w0 = fr_232.shape[:2]
                off_x = (w0 - h0) // 2
                sq_232 = cv2.resize(fr_232[:, off_x : off_x + h0], (250, 250))
                p232 = pose_of(sq_232)
                if p232 and p232[1] < 0.30:
                    cdc_pitch_up = sq_232

        def target_stills(action: str, lo: float = 0.40, hi: float = 9.0):
            if action == "look_up" and lo >= 0.20:
                return [lfw_pitch_up]
            if action == "look_down" and lo >= 0.20:
                return [lfw_pitch_down]
            s = {"turn_left": (1, 0), "turn_right": (-1, 0), "look_up": (0, -1), "look_down": (0, 1)}[action]
            if s[0]:
                return pick(lambda dy, dp: lo <= s[0] * dy <= hi and abs(dp) < 0.25, 6)
            return pick(lambda dy, dp: lo <= s[1] * dp <= hi and abs(dy) < 0.25, 6)

        def sq(img, size=250):
            if img.shape[0] == size and img.shape[1] == size:
                return img.copy()
            return cv2.resize(img, (size, size))

        def noise_frame(size=250, seed=11):
            return np.random.default_rng(seed).integers(0, 255, (size, size, 3), dtype=np.uint8)

        def write_mp4(name: str, frames: list[np.ndarray], fps: int = 8, extra_ffmpeg: list[str] | None = None) -> str:
            d = W(name + "_frames")
            if os.path.exists(d):
                shutil.rmtree(d)
            os.makedirs(d, exist_ok=True)
            for i, fr in enumerate(frames):
                cv2.imwrite(os.path.join(d, f"{i:04d}.png"), fr)
            out = W(name + ".mp4")
            cmd = [
                "ffmpeg",
                "-y",
                "-loglevel",
                "error",
                "-framerate",
                str(fps),
                "-i",
                os.path.join(d, "%04d.png"),
                "-vf",
                "format=yuv420p",
                "-c:v",
                "libx264",
            ]
            if extra_ffmpeg:
                cmd += extra_ffmpeg
            else:
                cmd += ["-crf", "14"]
            cmd.append(out)
            subprocess.run(cmd, check=True)
            return out

        def make_action_seq(actions: list[str], *, lo=0.40, hi=9.0, rest_n=8, hold_n=4, tail_n=4, size=250):
            # Choose baseline rest frames whose pitch gives >= 0.22 margin for look_up or look_down
            has_up = "look_up" in actions
            has_dn = "look_down" in actions
            if has_up and not has_dn:
                rest_pool = [lfw_pitch_down]
            elif has_dn and not has_up:
                rest_pool = [lfw_pitch_up]
            elif has_up and has_dn and cdc_pitch_up is not None:
                # Centre around pitch ~0.51 so look_up (~0.28) and look_down (~0.736) both exceed 0.22 delta
                rest_pool = pick(lambda dy, dp: abs(dy) < 0.08 and -0.02 <= (poses_pitch_val := dp + mp) - 0.51 <= 0.02, 4) or centre
            else:
                rest_pool = centre
            seq = [sq(rest_pool[i % len(rest_pool)], size) for i in range(rest_n)]
            for act in actions:
                if act == "look_up" and has_up and has_dn and cdc_pitch_up is not None:
                    T = [cdc_pitch_up]
                else:
                    T = target_stills(act, lo, hi)
                assert T, f"No LFW stills for {act} ({lo}..{hi})"
                seq += [sq(T[0], size)] * hold_n
                seq += [sq(rest_pool[(i + 1) % len(rest_pool)], size) for i in range(tail_n)]
            return seq

        results: list[dict] = []

        def run_verify(
            category: str,
            name: str,
            token: str,
            video_path: str,
            ct: str = "video/mp4",
            decoder_delta: bool = False,
            notes: str = "",
        ):
            r = compare_liveness_case(
                category,
                name,
                py_url,
                go_url,
                args.key,
                [("token", token), ("video", (video_path, ct, None))],
                decoder_delta=decoder_delta,
                notes=notes,
            )
            results.append(r)
            return r

        # =========================================================================================
        # 1. SYNTHETIC HEAD-MOTION FOOTAGE (LFW multi-pose positive single & multi-action)
        # =========================================================================================
        single_clips: dict[str, str] = {}
        for act in ("turn_left", "turn_right", "look_up", "look_down"):
            seq = make_action_seq([act])
            clip = write_mp4(f"pos_{act}", seq)
            single_clips[act] = clip
            run_verify(
                "synthetic_head_motion",
                f"pos_single:{act}",
                mint_token([act], args.secret),
                clip,
                notes="LFW multi-pose synthetic sequence (George_W_Bush)",
            )

        multi_seqs = [
            ["turn_left", "turn_right"],
            ["look_up", "look_down"],
            ["turn_left", "look_up"],
            ["turn_right", "look_down"],
            ["turn_left", "turn_right", "look_up"],
            ["look_down", "turn_left", "look_up"],
            ["turn_left", "turn_right", "look_up", "look_down"],
        ]
        for acts in multi_seqs:
            seq = make_action_seq(acts, rest_n=6, hold_n=3, tail_n=3)
            clip = write_mp4("pos_multi_" + "_".join(acts), seq)
            run_verify(
                "synthetic_head_motion",
                "pos_multi:" + "+".join(acts),
                mint_token(acts, args.secret),
                clip,
                notes=f"LFW multi-pose {len(acts)}-action sequence",
            )

        # Cross-service challenge minting (Py->Go and Go->Py) with matching actions
        for src_name, src_url in (("py", py_url), ("go", go_url)):
            st, _, ch_body = curl(src_url, args.key, "/api/v1/liveness/challenge", [], json_body={"action_count": 2})
            assert st == 200, f"challenge mint failed on {src_name}: {st} {ch_body}"
            ch_acts = [a["action"] for a in ch_body["actions"]]
            clip = write_mp4(f"cross_mint_{src_name}", make_action_seq(ch_acts, rest_n=6, hold_n=4, tail_n=3))
            run_verify(
                "synthetic_head_motion",
                f"cross_mint_{src_name}_verified_both:{'+'.join(ch_acts)}",
                ch_body["token"],
                clip,
                notes=f"Token minted via live /liveness/challenge on {src_name}, verified on both services",
            )

        # =========================================================================================
        # 2. REAL HEAD-MOTION FOOTAGE WITH PERMISSION (Public Domain CDC continuous video)
        # =========================================================================================
        public_webm = os.path.join(args.public_dir, PUBLIC_CLIP_META["filename"])
        real_footage_info = dict(PUBLIC_CLIP_META)
        if os.path.exists(public_webm):
            real_sha = sha256_file(public_webm)
            real_footage_info["local_path"] = public_webm
            real_footage_info["actual_sha256"] = real_sha
            real_footage_info["available"] = True

            # Transcode a 360x360 square MP4 (non-16-aligned width so pixel-exact across FFmpeg builds)
            # AND a 720p MP4 (16-aligned width) in addition to the raw 1280x720 WebM.
            public_mp4_360 = W("cdc_turns_head_360.mp4")
            subprocess.run(
                [
                    "ffmpeg",
                    "-y",
                    "-loglevel",
                    "error",
                    "-i",
                    public_webm,
                    "-vf",
                    "scale=360:360:force_original_aspect_ratio=decrease,pad=360:360:(ow-iw)/2:(oh-ih)/2,format=yuv420p",
                    "-an",
                    "-c:v",
                    "libx264",
                    "-crf",
                    "16",
                    public_mp4_360,
                ],
                check=True,
            )
            public_mp4_720 = W("cdc_turns_head_720.mp4")
            subprocess.run(
                [
                    "ffmpeg",
                    "-y",
                    "-loglevel",
                    "error",
                    "-i",
                    public_webm,
                    "-vf",
                    "format=yuv420p",
                    "-an",
                    "-c:v",
                    "libx264",
                    "-crf",
                    "18",
                    public_mp4_720,
                ],
                check=True,
            )

            for act_list in (["turn_left"], ["turn_right"], ["turn_left", "turn_right"], ["turn_right", "turn_left"], ["look_up"], ["look_down"]):
                label = "+".join(act_list)
                run_verify(
                    "real_head_motion_public",
                    f"real_pd_webm_1280x720:{label}",
                    mint_token(act_list, args.secret),
                    public_webm,
                    ct="video/webm",
                    decoder_delta=True,
                    notes="Real continuous Public Domain CDC footage (original 1280x720 WebM)",
                )
                run_verify(
                    "real_head_motion_public",
                    f"real_pd_mp4_360:{label}",
                    mint_token(act_list, args.secret),
                    public_mp4_360,
                    ct="video/mp4",
                    decoder_delta=True,
                    notes="Real continuous Public Domain CDC footage (360x360 MP4 transcode)",
                )
            run_verify(
                "real_head_motion_public",
                "real_pd_mp4_720:turn_left",
                mint_token(["turn_left"], args.secret),
                public_mp4_720,
                ct="video/mp4",
                decoder_delta=True,
                notes="Real continuous Public Domain CDC footage (1280x720 MP4 transcode)",
            )
        else:
            real_footage_info["available"] = False
            real_footage_info["reason"] = f"File not present at {public_webm}"

        # =========================================================================================
        # 3. CHALLENGE LIFECYCLE: EXPIRATION, INVALID, TAMPERED, MALFORMED, REUSE/REPLAY
        # =========================================================================================
        base_pass_clip = single_clips["turn_left"]
        now = int(time.time())
        good_tok = mint_token(["turn_left"], args.secret)
        p_part, s_part = good_tok.split(".")

        token_cases = [
            ("expired_30s_ago", mint_token(["turn_left"], args.secret, iat=now - 300, exp=now - 30)),
            ("expires_exactly_now", mint_token(["turn_left"], args.secret, iat=now - 100, exp=now)),
            ("wrong_secret", mint_token(["turn_left"], "wrong-secret")),
            ("tampered_payload", b64url(b'{"act":["turn_right"],"cid":"mat001","exp":9999999999,"iat":1}') + "." + s_part),
            ("tampered_signature", p_part + "." + s_part[:-2] + ("AA" if not s_part.endswith("AA") else "BB")),
            ("malformed_no_dot", p_part + s_part),
            ("malformed_three_parts", good_tok + ".extra"),
            ("malformed_empty", ""),
            ("malformed_garbage", "not-a-valid-token"),
            ("malformed_bad_b64", "!!!.###"),
            ("invalid_unknown_action", mint_token(["spin_360"], args.secret)),
            ("invalid_empty_actions", mint_token([], args.secret)),
            ("invalid_duplicate_actions", mint_token(["turn_left", "turn_left"], args.secret)),
            ("landmark_action_blink", mint_token(["blink"], args.secret)),
            ("landmark_action_open_mouth", mint_token(["open_mouth"], args.secret)),
        ]
        for cname, tok in token_cases:
            run_verify("challenge_lifecycle", f"token:{cname}", tok, base_pass_clip)

        # Challenge reuse / replay: same valid token submitted twice to BOTH services
        for src_name, src_url in (("py", py_url), ("go", go_url)):
            st, _, ch_body = curl(src_url, args.key, "/api/v1/liveness/challenge", [], json_body={"action_count": 1})
            assert st == 200
            act = ch_body["actions"][0]["action"]
            clip = single_clips[act]
            tok = ch_body["token"]
            run_verify(
                "challenge_lifecycle",
                f"reuse_submit_1_from_{src_name}:{act}",
                tok,
                clip,
                notes="First submission of valid challenge token (stateless HMAC)",
            )
            run_verify(
                "challenge_lifecycle",
                f"reuse_submit_2_same_token_from_{src_name}:{act}",
                tok,
                clip,
                notes="Second submission (replay) of identical valid token within TTL — verifies stateless HMAC parity with baseline",
            )

        # =========================================================================================
        # 4. INCORRECT MOVEMENT (opposite direction, wrong order, partial, subtle)
        # =========================================================================================
        opp_map = {"turn_left": "turn_right", "turn_right": "turn_left", "look_up": "look_down", "look_down": "look_up"}
        for req_act, perf_act in opp_map.items():
            run_verify(
                "incorrect_movement",
                f"opposite:ask_{req_act}_do_{perf_act}",
                mint_token([req_act], args.secret),
                single_clips[perf_act],
            )

        wrong_order_pairs = [
            (["turn_left", "turn_right"], ["turn_right", "turn_left"]),
            (["look_up", "look_down"], ["look_down", "look_up"]),
            (["turn_left", "look_up", "turn_right"], ["turn_right", "look_up", "turn_left"]),
        ]
        for asked, performed in wrong_order_pairs:
            clip = write_mp4("order_" + "_".join(performed), make_action_seq(performed, rest_n=6, hold_n=4, tail_n=3))
            run_verify(
                "incorrect_movement",
                f"wrong_order:ask_{'+'.join(asked)}_do_{'+'.join(performed)}",
                mint_token(asked, args.secret),
                clip,
            )

        # Partial completion: asked 2 actions, only performed 1
        run_verify(
            "incorrect_movement",
            "partial:ask_turn_left+turn_right_do_turn_left",
            mint_token(["turn_left", "turn_right"], args.secret),
            single_clips["turn_left"],
        )

        # Subtle below-threshold movement
        for act in ("turn_left", "look_up"):
            T = target_stills(act, 0.08, 0.18)
            if T:
                seq = [sq(centre[i % len(centre)]) for i in range(8)] + [sq(T[0])] * 4 + [sq(centre[0])] * 4
                clip = write_mp4(f"subtle_{act}", seq)
                run_verify("incorrect_movement", f"subtle_below_threshold:{act}", mint_token([act], args.secret), clip)

        # =========================================================================================
        # 5. STATIC IMAGE, STATIC LOOPED VIDEO, AND FLAT-SHEET SHAKE / REPLAY SCENARIOS
        # =========================================================================================
        still_jpg = W("still_frontal.jpg")
        cv2.imwrite(still_jpg, sq(frontal_still))
        still_png = W("still_frontal.png")
        cv2.imwrite(still_png, sq(frontal_still))

        run_verify(
            "static_and_flat_sheet",
            "static_jpeg_as_video_mp4",
            mint_token(["turn_left"], args.secret),
            still_jpg,
            ct="video/mp4",
            notes="Still JPEG bytes uploaded with Content-Type video/mp4",
        )
        run_verify(
            "static_and_flat_sheet",
            "static_jpeg_as_image_jpeg",
            mint_token(["turn_left"], args.secret),
            still_jpg,
            ct="image/jpeg",
            notes="Still JPEG bytes uploaded with Content-Type image/jpeg",
        )
        run_verify(
            "static_and_flat_sheet",
            "static_png_as_video_mp4",
            mint_token(["turn_left"], args.secret),
            still_png,
            ct="video/mp4",
            notes="Still PNG bytes uploaded with Content-Type video/mp4",
        )

        static_loop = write_mp4("static_loop", [sq(frontal_still)] * 24)
        for act in ("turn_left", "turn_right", "look_up", "look_down"):
            run_verify(
                "static_and_flat_sheet",
                f"static_looped_video:{act}",
                mint_token([act], args.secret),
                static_loop,
                notes="Identical frontal frame looped 24 times",
            )

        # Flat-sheet planar warps mirroring ../supports/tests/test_liveness_flat_sheet.py
        def pad_frontal(img, canvas=360, inner=220):
            bg = np.full((canvas, canvas, 3), 128, dtype=np.uint8)
            r = cv2.resize(img, (inner, inner))
            off = (canvas - inner) // 2
            bg[off : off + inner, off : off + inner] = r
            return bg

        def warp_sheet(img, mat2x2, tx=0.0, ty=0.0):
            h, w = img.shape[:2]
            cx, cy = w / 2.0, h / 2.0
            A = np.array(mat2x2, dtype=np.float64)
            shift = np.array([cx + tx, cy + ty]) - A @ np.array([cx, cy])
            M = np.hstack([A, shift.reshape(2, 1)])
            return cv2.warpAffine(img, M, (w, h), borderMode=cv2.BORDER_REPLICATE)

        def rot2(deg: float):
            r = math.radians(deg)
            return np.array([[math.cos(r), -math.sin(r)], [math.sin(r), math.cos(r)]])

        def turn_v(deg: float):
            return np.diag([math.cos(math.radians(deg)), 1.0])

        def tilt_h(deg: float):
            return np.diag([1.0, math.cos(math.radians(deg))])

        sheet_base = pad_frontal(frontal_still)
        sheet_movements = {
            "rolled_35_cw": (rot2(-35), ["turn_left", "turn_right", "look_up", "look_down"]),
            "rolled_35_ccw": (rot2(35), ["turn_left", "turn_right", "look_up", "look_down"]),
            "turned_46_vertical": (turn_v(46), ["turn_left", "turn_right", "look_up", "look_down"]),
            "tilted_55_horizontal": (tilt_h(55), ["turn_left", "turn_right", "look_up", "look_down"]),
            "rolled_45_then_turned_60": (turn_v(60) @ rot2(45), ["turn_left", "look_down"]),
            "rolled_30_then_tilted_50": (tilt_h(50) @ rot2(-30), ["turn_right", "look_up"]),
        }
        for mname, (mat, acts) in sheet_movements.items():
            warped = warp_sheet(sheet_base, mat)
            frames = [sheet_base] * 10 + [warped] * 5 + [sheet_base] * 9
            clip = write_mp4(f"flat_{mname}", frames)
            for act in acts:
                run_verify(
                    "static_and_flat_sheet",
                    f"flat_sheet_{mname}:{act}",
                    mint_token([act], args.secret),
                    clip,
                    notes="Flat photograph planar transform mirroring test_liveness_flat_sheet.py",
                )

        # Flat-sheet translation shake & zoom pulse
        shake_frames = (
            [sheet_base] * 6
            + [warp_sheet(sheet_base, np.eye(2), tx=-35, ty=0)] * 4
            + [warp_sheet(sheet_base, np.eye(2), tx=35, ty=0)] * 4
            + [warp_sheet(sheet_base, np.eye(2), tx=0, ty=-30)] * 4
            + [warp_sheet(sheet_base, np.eye(2), tx=0, ty=30)] * 4
            + [sheet_base] * 4
        )
        shake_clip = write_mp4("flat_shake_xy", shake_frames)
        for act in ("turn_left", "look_down"):
            run_verify(
                "static_and_flat_sheet",
                f"flat_sheet_shake_xy:{act}",
                mint_token([act], args.secret),
                shake_clip,
                notes="Flat photo shaken side-to-side and up-and-down",
            )

        zoom_frames = (
            [sheet_base] * 8
            + [warp_sheet(sheet_base, np.diag([1.22, 1.22]))] * 4
            + [warp_sheet(sheet_base, np.diag([0.78, 0.78]))] * 4
            + [sheet_base] * 8
        )
        zoom_clip = write_mp4("flat_zoom_pulse", zoom_frames)
        for act in ("turn_left", "look_up"):
            run_verify(
                "static_and_flat_sheet",
                f"flat_sheet_zoom_pulse:{act}",
                mint_token([act], args.secret),
                zoom_clip,
                notes="Flat photo moved toward/away from camera (isotropic scale)",
            )

        # =========================================================================================
        # 6. ROTATED VIDEO (metadata rotation 90/180/270 AND physically rotated frames 90/180/270)
        # =========================================================================================
        rotation_metadata_verified: dict[str, int | None] = {}
        for act in ("turn_left", "look_up"):
            src = single_clips[act]
            for deg in (90, 180, 270):
                out_meta = W(f"meta_rot_{deg}_{act}.mp4")
                subprocess.run(
                    ["ffmpeg", "-y", "-loglevel", "error", "-display_rotation:v:0", str(deg), "-i", src, "-c", "copy", out_meta],
                    check=True,
                )
                probe_rot = ffprobe_rotation(out_meta)
                rotation_metadata_verified[f"{act}_{deg}"] = probe_rot
                run_verify(
                    "rotated_video",
                    f"metadata_rotate_{deg}:{act}",
                    mint_token([act], args.secret),
                    out_meta,
                    notes=f"MP4 Display Matrix rotation={deg} (ffprobe verified={probe_rot})",
                )

            raw_frames = make_action_seq([act])
            rot_codes = {90: cv2.ROTATE_90_CLOCKWISE, 180: cv2.ROTATE_180, 270: cv2.ROTATE_90_COUNTERCLOCKWISE}
            for deg, code in rot_codes.items():
                rframes = [cv2.rotate(fr, code) for fr in raw_frames]
                out_phys = write_mp4(f"phys_rot_{deg}_{act}", rframes)
                run_verify(
                    "rotated_video",
                    f"physical_rotate_{deg}:{act}",
                    mint_token([act], args.secret),
                    out_phys,
                    notes=f"Frames physically rotated {deg} deg CW (no container rotation tag)",
                )

        # =========================================================================================
        # 7. INVALID VIDEO (corrupt bytes, corrupt ftyp, truncated, audio-only MP4, 0-byte)
        # =========================================================================================
        tok_tl = mint_token(["turn_left"], args.secret)

        corrupt_rand = W("corrupt_random.mp4")
        with open(corrupt_rand, "wb") as f:
            f.write(b"not-a-valid-video-stream" * 200)
        run_verify("invalid_video", "corrupt_random_bytes", tok_tl, corrupt_rand)

        corrupt_ftyp = W("corrupt_ftyp.mp4")
        with open(corrupt_ftyp, "wb") as f:
            f.write(b"\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2" + os.urandom(4096))
        run_verify("invalid_video", "corrupt_valid_ftyp_garbage_body", tok_tl, corrupt_ftyp)

        raw_good = open(base_pass_clip, "rb").read()
        trunc_mp4 = W("truncated_33pct.mp4")
        with open(trunc_mp4, "wb") as f:
            f.write(raw_good[: len(raw_good) // 3])
        run_verify("invalid_video", "truncated_mp4_33pct", tok_tl, trunc_mp4)

        audio_only = W("audio_only.mp4")
        subprocess.run(
            [
                "ffmpeg",
                "-y",
                "-loglevel",
                "error",
                "-f",
                "lavfi",
                "-i",
                "sine=frequency=440:duration=2",
                "-c:a",
                "aac",
                "-b:a",
                "64k",
                audio_only,
            ],
            check=True,
        )
        run_verify("invalid_video", "audio_only_mp4", tok_tl, audio_only)

        zero_byte = W("zero_byte.mp4")
        open(zero_byte, "wb").close()
        run_verify("invalid_video", "zero_byte_mp4", tok_tl, zero_byte)

        # =========================================================================================
        # 8. TRANSIENT FACE LOSS
        # =========================================================================================
        T_left = target_stills("turn_left")[0]
        T_right = target_stills("turn_right")[0]
        blank = noise_frame(250, seed=42)

        # Face -> vanish -> turn_left -> vanish -> face returns
        seq_loss_recover = (
            [sq(centre[0])] * 6 + [blank] * 5 + [sq(T_left)] * 5 + [blank] * 4 + [sq(centre[1])] * 6
        )
        run_verify(
            "transient_face_loss",
            "vanish_and_return_completes_turn_left",
            mint_token(["turn_left"], args.secret),
            write_mp4("loss_recover_tl", seq_loss_recover),
        )

        # Face -> turn_left -> vanish mid-clip -> turn_right -> face
        seq_loss_between = (
            [sq(centre[0])] * 6 + [sq(T_left)] * 4 + [blank] * 6 + [sq(T_right)] * 4 + [sq(centre[1])] * 6
        )
        run_verify(
            "transient_face_loss",
            "vanish_between_two_actions",
            mint_token(["turn_left", "turn_right"], args.secret),
            write_mp4("loss_between_tl_tr", seq_loss_between),
        )

        # Face -> vanish during expected action -> face returns (no turn performed)
        seq_loss_during = [sq(centre[0])] * 8 + [blank] * 8 + [sq(centre[1])] * 8
        run_verify(
            "transient_face_loss",
            "vanish_during_action_no_turn",
            mint_token(["turn_left"], args.secret),
            write_mp4("loss_during_only", seq_loss_during),
        )

        # Only 3 frames with face (< min_frames_with_face=6)
        seq_too_few = [blank] * 10 + [sq(centre[0])] * 3 + [blank] * 11
        run_verify(
            "transient_face_loss",
            "below_min_frames_with_face_3_of_24",
            mint_token(["turn_left"], args.secret),
            write_mp4("loss_too_few", seq_too_few),
        )

        # =========================================================================================
        # 9. MULTIPLE FACES IN FRAME
        # =========================================================================================
        def side_by_side(left_img, right_img, size=360):
            a = cv2.resize(left_img, (240, 240))
            b = cv2.resize(right_img, (240, 240))
            return cv2.resize(np.hstack([a, b]), (size, size))

        seq_multi_turn = (
            [side_by_side(centre[0], other_person)] * 8
            + [side_by_side(T_left, other_person)] * 5
            + [side_by_side(centre[1], other_person)] * 8
        )
        run_verify(
            "multiple_faces",
            "two_faces_side_by_side_one_turns_left",
            mint_token(["turn_left"], args.secret),
            write_mp4("multi_side_turn", seq_multi_turn),
        )

        seq_multi_static = [side_by_side(centre[0], other_person)] * 20
        run_verify(
            "multiple_faces",
            "two_faces_both_static",
            mint_token(["turn_left"], args.secret),
            write_mp4("multi_side_static", seq_multi_static),
        )

        # Second larger face enters mid-clip (checks largest-face selection parity)
        def with_larger_intruder(small_face, big_face, size=360):
            canvas = np.full((size, size, 3), 64, dtype=np.uint8)
            canvas[100:220, 10:130] = cv2.resize(small_face, (120, 120))
            canvas[60:280, 135:355] = cv2.resize(big_face, (220, 220))
            return canvas

        seq_intruder = (
            [sq(centre[0], 360)] * 8
            + [with_larger_intruder(T_left, other_person, 360)] * 6
            + [sq(centre[1], 360)] * 8
        )
        run_verify(
            "multiple_faces",
            "larger_second_face_enters_mid_clip",
            mint_token(["turn_left"], args.secret),
            write_mp4("multi_intruder", seq_intruder),
        )

        # =========================================================================================
        # 10. LOW-QUALITY INPUT (heavy blur, 120x120 low-res, very dark, heavy compression 20k/Q5)
        # =========================================================================================
        base_tl_frames = make_action_seq(["turn_left"])

        blur15 = [cv2.GaussianBlur(fr, (15, 15), 5.0) for fr in base_tl_frames]
        run_verify(
            "low_quality_input",
            "heavy_gaussian_blur_15x15",
            mint_token(["turn_left"], args.secret),
            write_mp4("lq_blur15", blur15),
        )

        blur25 = [cv2.GaussianBlur(fr, (25, 25), 9.0) for fr in base_tl_frames]
        run_verify(
            "low_quality_input",
            "heavy_gaussian_blur_25x25",
            mint_token(["turn_left"], args.secret),
            write_mp4("lq_blur25", blur25),
        )

        lowres120 = [cv2.resize(fr, (120, 120)) for fr in base_tl_frames]
        run_verify(
            "low_quality_input",
            "low_resolution_120x120",
            mint_token(["turn_left"], args.secret),
            write_mp4("lq_120x120", lowres120),
        )

        dark15 = [np.clip(fr.astype(np.float32) * 0.15, 0, 255).astype(np.uint8) for fr in base_tl_frames]
        run_verify(
            "low_quality_input",
            "very_dark_15pct_brightness",
            mint_token(["turn_left"], args.secret),
            write_mp4("lq_dark15", dark15),
        )

        dark08 = [np.clip(fr.astype(np.float32) * 0.08, 0, 255).astype(np.uint8) for fr in base_tl_frames]
        run_verify(
            "low_quality_input",
            "very_dark_08pct_brightness",
            mint_token(["turn_left"], args.secret),
            write_mp4("lq_dark08", dark08),
        )

        # Heavy H.264 compression at 20k bitrate
        h264_20k = write_mp4(
            "lq_h264_20k",
            base_tl_frames,
            extra_ffmpeg=["-b:v", "20k", "-maxrate", "20k", "-bufsize", "40k"],
        )
        run_verify(
            "low_quality_input",
            "heavy_h264_compression_20k",
            mint_token(["turn_left"], args.secret),
            h264_20k,
            decoder_delta=True,
        )

        # Heavy JPEG quality=5 recompression before encoding
        jpeg_q5 = []
        for fr in base_tl_frames:
            ok, buf = cv2.imencode(".jpg", fr, [int(cv2.IMWRITE_JPEG_QUALITY), 5])
            assert ok
            jpeg_q5.append(cv2.imdecode(buf, cv2.IMREAD_COLOR))
        run_verify(
            "low_quality_input",
            "heavy_jpeg_q5_frames",
            mint_token(["turn_left"], args.secret),
            write_mp4("lq_jpeg_q5", jpeg_q5),
        )

        # =========================================================================================
        # SUMMARY & EVIDENCE OUTPUT
        # =========================================================================================
        by_category: dict[str, dict] = {}
        for r in results:
            cat = r["category"]
            c = by_category.setdefault(
                cat,
                {"total": 0, "identical": 0, "decoder_delta": 0, "diff": 0, "live_true": 0, "live_false": 0, "error_responses": 0},
            )
            c["total"] += 1
            if r["class"] == "IDENTICAL":
                c["identical"] += 1
            elif r["class"] == "DECODER_DELTA":
                c["decoder_delta"] += 1
            else:
                c["diff"] += 1
            if r["py_status"] == 200:
                if r["py_live"] is True:
                    c["live_true"] += 1
                elif r["py_live"] is False:
                    c["live_false"] += 1
            else:
                c["error_responses"] += 1

        total = len(results)
        n_identical = sum(1 for r in results if r["class"] == "IDENTICAL")
        n_delta = sum(1 for r in results if r["class"] == "DECODER_DELTA")
        n_diff = sum(1 for r in results if r["class"] == "DIFF")

        for r in results:
            tag = "OK  " if r["class"] == "IDENTICAL" else ("DLT " if r["class"] == "DECODER_DELTA" else "DIFF")
            live_str = f"live={r['py_live']}" if r["py_status"] == 200 else f"err={r['py_error_code']}"
            print(f"{tag} [{r['category']:23s}] {r['case']:48s} py={r['py_status']}/{live_str} go={r['go_status']} {'; '.join(r['diffs'][:2])}")

        print(f"\nSUMMARY: {n_identical}/{total} IDENTICAL, {n_delta} DECODER_DELTA, {n_diff} DIFF")
        for cat, stats in by_category.items():
            print(f"  {cat:25s}: {stats}")

        evidence = {
            "generated_at": datetime.now(timezone.utc).isoformat(),
            "config": {
                "secret": args.secret,
                "api_key": args.key,
                "rate_limit_per_minute": 0,
                "runtime_role": "face",
                "go_binary": os.path.relpath(args.go_bin, REPO_ROOT),
                "python_repo": os.path.relpath(args.pyrepo, REPO_ROOT),
            },
            "real_footage": real_footage_info,
            "rotation_metadata_ffprobe": rotation_metadata_verified,
            "summary": {
                "total": total,
                "identical": n_identical,
                "decoder_delta": n_delta,
                "mismatches": n_diff,
                "by_category": by_category,
            },
            "scope_note": (
                "Functional parity (Go matches Python baseline across HTTP status, error codes, decisions, "
                "action verdicts, warnings, and pose metrics) is distinct from real-world anti-spoofing effectiveness. "
                "Challenge tokens are stateless HMAC-SHA256 (replayable within TTL by design in both Python and Go), "
                "and 5-keypoint head-pose liveness cannot defeat video-replay attacks showing a real head turning on a screen."
            ),
            "cases": results,
        }
        os.makedirs(os.path.dirname(os.path.abspath(args.out)), exist_ok=True)
        with open(args.out, "w") as f:
            json.dump(evidence, f, indent=2)
        print(f"Evidence written to {args.out}")
        return 1 if n_diff > 0 else 0
    finally:
        cleanup()


if __name__ == "__main__":
    sys.exit(main())
