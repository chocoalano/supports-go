#!/usr/bin/env python3
"""Attendance peak: many people verifying their face in the same minute.

Sends what the attendance application sends to `/face/verify-image` - five reference photographs
and one capture - for COUNT people, all at once (`--over 0`) or spread evenly over a window.
Standard library only, so it runs on the server itself.

    python3 loadtest_face.py http://127.0.0.1:8001 KEY ref1.jpg ... ref5.jpg capture.jpg
    python3 loadtest_face.py ... --count 100 --over 60 --tenant acme

Use photographs of one consenting person, at the size the phones send (about 720x480). Nothing of
the images or of the response bodies is printed or stored: only statuses, error codes and times.
Exit status 1 when any request did not get a 200.
"""

from __future__ import annotations

import argparse
import collections
import json
import os
import sys
import threading
import time
import urllib.error
import urllib.request
import uuid

CLIENT_TIMEOUT = 45  # the attendance application's FACE_API_TIMEOUT


def multipart(references: list[bytes], capture: bytes) -> tuple[bytes, str]:
    boundary = uuid.uuid4().hex
    parts = [("images", payload) for payload in references] + [("image", capture)]
    body = b"".join(
        f'--{boundary}\r\nContent-Disposition: form-data; name="{name}"; filename="{name}.jpg"\r\n'
        f"Content-Type: image/jpeg\r\n\r\n".encode() + payload + b"\r\n"
        for name, payload in parts
    )
    return body + f"--{boundary}--\r\n".encode(), f"multipart/form-data; boundary={boundary}"


def send(url: str, headers: dict[str, str], body: bytes) -> tuple[str, float]:
    started = time.monotonic()
    request = urllib.request.Request(url, data=body, headers=headers, method="POST")
    try:
        with urllib.request.urlopen(request, timeout=CLIENT_TIMEOUT) as response:
            response.read()
            outcome = str(response.status)
    except urllib.error.HTTPError as error:
        try:
            code = json.load(error)["error"]["code"]
        except Exception:  # noqa: BLE001 - a proxy's own page, not the service's envelope
            code = "no-error-code"
        outcome = f"{error.code} {code}"
    except Exception as error:  # noqa: BLE001 - a timeout or a refused connection is the result
        outcome = f"failed {type(getattr(error, 'reason', error)).__name__}"

    return outcome, time.monotonic() - started


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("url")
    parser.add_argument("key")
    parser.add_argument("images", nargs="+", help="five reference photographs, then the capture")
    parser.add_argument("--count", type=int, default=100)
    parser.add_argument("--over", type=float, default=0, help="seconds to spread the requests over")
    parser.add_argument("--tenant", default="loadtest", help="X-Tenant; empty sends none")
    parser.add_argument("--prefix", default="/api/v1")
    args = parser.parse_args()
    if len(args.images) < 2:
        parser.error("give the reference photographs and then the capture")

    payloads = [open(path, "rb").read() for path in args.images]
    body, content_type = multipart(payloads[:-1], payloads[-1])
    headers = {"X-API-Key": args.key, "Content-Type": content_type}
    if args.tenant:
        headers["X-Tenant"] = args.tenant
    url = args.url.rstrip("/") + args.prefix + "/face/verify-image"

    results: list[tuple[str, float]] = []
    lock = threading.Lock()

    def one(delay: float) -> None:
        time.sleep(delay)
        result = send(url, headers, body)
        with lock:
            results.append(result)

    threads = [
        threading.Thread(target=one, args=(args.over * n / args.count,)) for n in range(args.count)
    ]
    started = time.monotonic()
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    elapsed = time.monotonic() - started

    outcomes = collections.Counter(outcome for outcome, _ in results)
    ok = sorted(seconds for outcome, seconds in results if outcome == "200")

    def at(share: float) -> float | None:
        return round(ok[min(len(ok) - 1, int(share * len(ok)))], 2) if ok else None

    summary = {
        "requests": args.count,
        "spread_over_seconds": args.over,
        "upload_kib_per_request": round(len(body) / 1024),
        "elapsed_seconds": round(elapsed, 1),
        "outcomes": dict(sorted(outcomes.items())),
        "served": outcomes.get("200", 0),
        "seconds_p50": at(0.50),
        "seconds_p95": at(0.95),
        "seconds_max": at(1.0),
        "cpus_here": os.cpu_count(),
    }
    print(json.dumps(summary, indent=2))

    return 0 if outcomes.get("200", 0) == args.count else 1


if __name__ == "__main__":
    sys.exit(main())
