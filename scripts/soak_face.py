#!/usr/bin/env python3
"""Repeated-request soak against a running Face service, sampling the server process from outside.
Distinguishes warm-up (allocator/model caches fill in the first ~10% of requests) from a leak (RSS keeps rising linearly afterwards).
Usage: soak_face.py URL PID LFW_DIR WORKDIR --requests 3000 --concurrency 4 [--label go] [--out file.json]"""
import argparse, json, os, random, statistics, subprocess, sys, threading, time
from concurrent.futures import ThreadPoolExecutor
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from httpdiff import curl

ap = argparse.ArgumentParser()
for n in ("url", "pid", "lfw", "work"): ap.add_argument(n)
ap.add_argument("--requests", type=int, default=3000); ap.add_argument("--concurrency", type=int, default=4)
ap.add_argument("--label", default="svc"); ap.add_argument("--out"); ap.add_argument("--key", default="testkey"); ap.add_argument("--video-clip")
a = ap.parse_args(); pid = int(a.pid)
P = "George_W_Bush"; L = lambda i: os.path.join(a.lfw, P, sorted(os.listdir(os.path.join(a.lfw, P)))[i])
refs = [("images", (L(i), None, None)) for i in range(5)]

def sample():
    out = subprocess.run(["ps", "-o", "rss=,%cpu=,nlwp=,thcount=", "-p", str(pid)], capture_output=True, text=True).stdout.split()
    rss = int(out[0]) / 1024 if out else None
    fds = int(subprocess.run(f"lsof -p {pid} 2>/dev/null | wc -l", shell=True, capture_output=True, text=True).stdout.strip() or 0)
    thr = subprocess.run(["ps", "-M", "-p", str(pid)], capture_output=True, text=True).stdout.count("\n") - 1
    cpu = float(out[1]) if len(out) > 1 else None
    return {"t": time.time(), "rss_mb": rss, "fds": fds, "threads": thr, "cpu": cpu}

samples, lat, errs, stop = [], [], {}, threading.Event()
def sampler():
    while not stop.is_set(): samples.append(sample()); stop.wait(3)
th = threading.Thread(target=sampler); th.start(); t0 = time.time()
lock = threading.Lock(); done = [0]
def one(i):
    parts = refs + ([("video", (a.video_clip, "video/mp4", None))] if a.video_clip and i % 5 == 0 else [("image", (L(5 + i % 6), "image/jpeg", None))])
    path = "/api/v1/face/verify" if a.video_clip and i % 5 == 0 else "/api/v1/face/verify-image"
    s = time.time(); st, _, _ = curl(a.url, a.key, path, parts); d = time.time() - s
    with lock:
        lat.append(d); errs[st] = errs.get(st, 0) + 1; done[0] += 1
        if done[0] % 500 == 0: print(f"  {done[0]}/{a.requests} requests, elapsed {time.time() - t0:.0f}s, rss {samples[-1]['rss_mb']:.0f} MB" if samples else "", flush=True)
with ThreadPoolExecutor(a.concurrency) as ex: list(ex.map(one, range(a.requests)))
stop.set(); th.join(); samples.append(sample())
el = time.time() - t0
rss = [s["rss_mb"] for s in samples if s["rss_mb"]]
k = max(2, len(rss) // 10); steady = rss[k:]
def _slope(ys):  # least squares, MB per sample (3 s)
    n = len(ys); xm = (n - 1) / 2; ym = sum(ys) / n
    den = sum((x - xm) ** 2 for x in range(n)) or 1
    return sum((x - xm) * (y - ym) for x, y in enumerate(ys)) / den
slope = _slope(steady) if len(steady) > 3 else 0.0
lat.sort(); q = lambda p: lat[min(len(lat) - 1, int(p * len(lat)))] * 1000
res = {"label": a.label, "requests": a.requests, "concurrency": a.concurrency, "elapsed_s": round(el, 1), "throughput_rps": round(a.requests / el, 2), "status": errs,
       "p50_ms": round(q(.5)), "p95_ms": round(q(.95)), "p99_ms": round(q(.99)), "rss_start_mb": round(rss[0]), "rss_after_warmup_mb": round(steady[0]), "rss_end_mb": round(rss[-1]), "rss_peak_mb": round(max(rss)),
       "steady_slope_mb_per_min": round(slope * 20, 2), "fds_start": samples[0]["fds"], "fds_end": samples[-1]["fds"], "threads_end": samples[-1]["threads"],
       "mean_cpu_pct": round(statistics.mean(s["cpu"] for s in samples if s["cpu"] is not None), 1)}
print(json.dumps(res, indent=1))
if a.out: json.dump({"summary": res, "samples": samples}, open(a.out, "w"))
