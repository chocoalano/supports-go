#!/usr/bin/env python3
"""Auth + rate-limit differential (limiter ACTIVE). Start both services with the same FSA_API_KEYS
('laravel:k1,erp:k2') and FSA_RATE_LIMIT_PER_MINUTE=6 and fresh state, then run this once.
Usage: diff_auth.py PY_URL GO_URL [--wait-reset]"""
import argparse, json, subprocess, sys, time
from concurrent.futures import ThreadPoolExecutor
sys.path.insert(0, __file__.rsplit('/', 1)[0])
from httpdiff import same

ap = argparse.ArgumentParser(); ap.add_argument("py"); ap.add_argument("go"); ap.add_argument("--wait-reset", action="store_true"); ap.add_argument("--limit", type=int, default=6)
ap.add_argument("--out"); a = ap.parse_args()
PATH = "/api/v1/liveness/challenge"

def req(url, headers, path=PATH, method="POST", data="{}"):
    cmd = ["curl", "-s", "-m", "20", "-D", "-", "-X", method, url + path, "-H", "Content-Type: application/json", "--data-binary", data]
    for k, v in headers: cmd += ["-H", f"{k}: {v}"]
    raw = subprocess.run(cmd, capture_output=True).stdout
    head, _, body = raw.rpartition(b"\r\n\r\n")
    lines = head.decode("latin1").split("\r\n\r\n")[-1].split("\r\n")
    h = {l.split(":", 1)[0].lower(): l.split(":", 1)[1].strip() for l in lines[1:] if ":" in l}
    try: j = json.loads(body)
    except Exception: j = {"__raw__": body[:100].decode("latin1")}
    return int(lines[0].split()[1]), h, j

def norm(status, h, j):
    """What must be equal: status, error code/message/details (retry seconds +-1), the headers a client acts on."""
    e = j.get("error") if isinstance(j, dict) else None
    d = dict(e.get("details") or {}) if e else {}
    return {"status": status, "code": e and e.get("code"), "message": e and e.get("message"), "limit": d.get("limit"),
            "retry": d.get("retry_after_seconds"), "retry_header": int(h["retry-after"]) if "retry-after" in h else None,
            "www": h.get("www-authenticate"), "ct": h.get("content-type", "").split(";")[0], "allow": h.get("allow"),
            "has_request_id": "x-request-id" in h, "ok_shape": (sorted(j) if status == 200 and isinstance(j, dict) else None)}

results = []
def both(name, headers, **kw):
    p, g = norm(*req(a.py, headers, **kw)), norm(*req(a.go, headers, **kw))
    d = []
    for k in p:
        if k in ("retry", "retry_header"):
            if (p[k] is None) != (g[k] is None) or (p[k] is not None and abs(p[k] - g[k]) > 1): d.append(f"{k}: {p[k]} != {g[k]}")
        elif not same(p[k], g[k]): d.append(f"{k}: {p[k]!r} != {g[k]!r}")
    results.append({"case": name, "py": p["status"], "go": g["status"], "diffs": d}); return p["status"], g["status"]

K1, K2 = ("X-API-Key", "k1"), ("X-API-Key", "k2")
T = lambda t: ("X-Tenant", t)
# --- authentication (each tenant unique so these do not share a bucket) ---
both("auth:no header", [T("a1")]); both("auth:empty key", [("X-API-Key", ""), T("a2")]); both("auth:wrong key", [("X-API-Key", "nope"), T("a3")])
both("auth:key prefix of valid", [("X-API-Key", "k"), T("a4")]); both("auth:key + suffix", [("X-API-Key", "k1x"), T("a5")]); both("auth:uppercase key", [("X-API-Key", "K1"), T("a6")])
both("auth:key with spaces", [("X-API-Key", " k1 "), T("a7")]); both("auth:unicode key", [("X-API-Key", "kéy"), T("a8")]); both("auth:very long key", [("X-API-Key", "k" * 5000), T("a9")])
both("auth:valid k1", [K1, T("b1")]); both("auth:valid k2", [K2, T("b2")]); both("auth:lowercase header name", [("x-api-key", "k1"), T("b3")])
both("auth:bearer instead of key", [("Authorization", "Bearer k1"), T("b4")]); both("auth:duplicate header (k1 then bad)", [K1, ("X-API-Key", "bad"), T("b5")])
both("route:GET on POST route", [K1], method="GET"); both("route:unknown path", [K1], path="/api/v1/nope"); both("route:health open (no key)", [], path="/api/v1/health", method="GET")
both("route:health with bad key", [("X-API-Key", "bad")], path="/api/v1/health", method="GET"); both("route:wrong prefix", [K1], path="/liveness/challenge")
both("route:trailing slash", [K1, T("b6")], path=PATH + "/"); both("route:HEAD health", [], path="/api/v1/health", method="HEAD")
# --- rate limit: sequence on one bucket ---
seq_p, seq_g = [], []
for i in range(a.limit + 3):
    p, g = both(f"limit:k1/T1 request {i + 1}", [K1, T("T1")]); seq_p.append(p); seq_g.append(g)
print("python statuses:", seq_p, "\ngo statuses:    ", seq_g)
both("limit:k2 same tenant is a separate bucket", [K2, T("T1")]); both("limit:k1 without tenant is a separate bucket", [K1])
both("limit:tenant ' T1 ' trimmed shares bucket (429)", [K1, T(" T1 ")]); both("limit:tenant 't1' lowercase is another bucket", [K1, T("t1")])
long1, long2 = "L" * 64 + "AAAA", "L" * 64 + "BBBB"
for i in range(a.limit): both(f"limit:64-char tenant truncation {i + 1}", [K1, T(long1)])
both("limit:tenants equal in first 64 chars share the bucket (429)", [K1, T(long2)])
# invalid keys never spend a valid key's allowance
for i in range(a.limit + 4): both(f"limit:invalid key #{i + 1} stays 401", [("X-API-Key", "bad"), T("T2")])
both("limit:valid key unaffected by invalid attempts", [K1, T("T2")])
# concurrency: exactly `limit` may pass
def hit(url): return req(url, [K1, T("T9")])[0]
with ThreadPoolExecutor(20) as ex: cp = sorted(ex.map(hit, [a.py] * 20)); cg = sorted(ex.map(hit, [a.go] * 20))
results.append({"case": f"limit:20 concurrent -> {cp.count(200)} pass (py) / {cg.count(200)} pass (go), expect {a.limit}", "py": cp.count(200), "go": cg.count(200),
                "diffs": [] if cp.count(200) == cg.count(200) == a.limit and cp.count(429) == cg.count(429) else [f"py={cp} go={cg}"]})
if a.wait_reset:
    print("waiting 62 s for the window to reset..."); time.sleep(62)
    both("limit:after window reset k1/T1 passes again", [K1, T("T1")])
# --- CORS: what a browser would be told (headers and, for a preflight, the whole answer) ---
CORS_HEADERS = ("access-control-allow-origin", "access-control-allow-methods", "access-control-allow-headers", "access-control-max-age", "vary")
def cors(name, headers, method, path=PATH):
    out = []
    for url in (a.py, a.go):
        status, h, j = req(url, headers, path=path, method=method)
        out.append({"status": status, "body": j.get("__raw__") if method == "OPTIONS" else None, **{k: h.get(k) for k in CORS_HEADERS}})
    p, g = out
    results.append({"case": name, "py": p["status"], "go": g["status"], "diffs": [f"{k}: {p[k]!r} != {g[k]!r}" for k in p if p[k] != g[k]]})
ASK = ("Access-Control-Request-Method", "POST")
for origin in ("https://app.example.com", "https://evil.example", "null"):
    cors(f"cors:preflight from {origin}", [("Origin", origin), ASK, ("Access-Control-Request-Headers", "x-api-key,content-type")], "OPTIONS")
    cors(f"cors:request from {origin}", [("Origin", origin)], "GET", path="/api/v1/health")
cors("cors:preflight for a method outside the list", [("Origin", "https://app.example.com"), ("Access-Control-Request-Method", "TRACE")], "OPTIONS")
cors("cors:preflight asking for the private network", [("Origin", "https://app.example.com"), ASK, ("Access-Control-Request-Private-Network", "true")], "OPTIONS")
cors("cors:OPTIONS that is not a preflight", [("Origin", "https://app.example.com")], "OPTIONS")
cors("cors:no origin", [], "GET", path="/api/v1/health")
# Deliberate, documented deviations (reported, not hidden): Go's net/http trims optional whitespace around a header value
# (RFC 9110 5.5) before the handler sees it, so " k1 " is the key k1; the baseline's server keeps the spaces and answers 401.
KNOWN = {"auth:key with spaces"}
for r in results:
    if r["case"] in KNOWN and r["diffs"]: r["known_deviation"] = r["diffs"]; r["diffs"] = []; r["case"] += "  [KNOWN DEVIATION]"
bad = [r for r in results if r["diffs"]]
for r in results: print(("OK  " if not r["diffs"] else "DIFF"), f"{r['case']:70s} py={r['py']} go={r['go']} {'; '.join(r['diffs'])}")
print(f"\n{len(results) - len(bad)}/{len(results)} identical")
if a.out: json.dump({"mismatches": len(bad), "cases": results}, open(a.out, "w"), indent=1)
sys.exit(1 if bad else 0)
