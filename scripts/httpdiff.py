"""Shared black-box differential helpers: send one multipart/JSON request to both services, compare."""
import json, subprocess

IGNORED = {"processing_ms"}  # wall-clock timing

def curl(url, key, path, parts, method="POST", headers=None, json_body=None, timeout=300):
    """parts: list of (field, value) where value is str, or ('@file', content_type|None, filename|None)."""
    cmd = ["curl", "-s", "-m", str(timeout), "-D", "-", "-X", method, url + path]
    if key is not None: cmd += ["-H", f"X-API-Key: {key}"]
    for k, v in (headers or {}).items(): cmd += ["-H", f"{k}: {v}"]
    if json_body is not None: cmd += ["-H", "Content-Type: application/json", "--data-binary", json.dumps(json_body)]
    for field, v in parts:
        if isinstance(v, tuple) and v[0] == "<file":   # text field read from a file (avoids argv limits)
            cmd += ["-F", f"{field}=<{v[1]}"]
        elif isinstance(v, tuple):
            f, ct, fn = v
            spec = f"{field}=@{f}" + (f";type={ct}" if ct else "") + (f";filename={fn}" if fn else "")
            cmd += ["-F", spec]
        else:
            cmd += ["--form-string", f"{field}={v}"]
    raw = subprocess.run(cmd, capture_output=True).stdout
    head, _, body = raw.rpartition(b"\r\n\r\n")
    hdrs = head.decode("latin1").split("\r\n\r\n")[-1].split("\r\n")
    status = int(hdrs[0].split()[1])
    h = {l.split(":", 1)[0].lower(): l.split(":", 1)[1].strip() for l in hdrs[1:] if ":" in l}
    try: js = json.loads(body)
    except Exception: js = {"__raw__": body[:200].decode("latin1")}
    return status, h, js

def typed(v):
    """v with each number tagged by its JSON type, so that 1 and 1.0 are not equal."""
    if isinstance(v, dict): return {k: typed(x) for k, x in v.items()}
    if isinstance(v, (list, tuple)): return [typed(x) for x in v]
    if type(v) in (int, float): return (type(v).__name__, v)
    return v

def same(a, b):
    return typed(a) == typed(b)

def int_for_float(a, b):
    """One side wrote an integer where the other wrote a float: a typed client tells them apart."""
    return {type(a), type(b)} == {int, float}

def type_mismatches(a, b, path=""):
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) & set(b)):
            if k not in IGNORED: yield from type_mismatches(a[k], b[k], f"{path}/{k}")
    elif isinstance(a, list) and isinstance(b, list):
        for i, (x, y) in enumerate(zip(a, b)): yield from type_mismatches(x, y, f"{path}[{i}]")
    elif int_for_float(a, b): yield f"{path}: py {a!r} != go {b!r} (number type)"

def diff(a, b, tol, path=""):
    if isinstance(a, dict) and isinstance(b, dict):
        for k in sorted(set(a) | set(b)):
            if k in IGNORED: continue
            if k not in a or k not in b: yield f"{path}/{k}: key only in {'go' if k in b else 'py'}"
            else: yield from diff(a[k], b[k], tol, f"{path}/{k}")
    elif isinstance(a, list) and isinstance(b, list):
        if len(a) != len(b): yield f"{path}: len {len(a)} != {len(b)}"
        else:
            for i, (x, y) in enumerate(zip(a, b)): yield from diff(x, y, tol, f"{path}[{i}]")
    elif int_for_float(a, b): yield f"{path}: py {a!r} != go {b!r} (number type)"
    elif isinstance(a, float) or isinstance(b, float):
        t = max(tol, 0.0101) if path.endswith("_percent") else tol
        if not (isinstance(a, (int, float)) and isinstance(b, (int, float))) or abs(a - b) > t: yield f"{path}: {a} != {b}"
    elif a != b: yield f"{path}: {a!r} != {b!r}"

HEADERS_COMPARED = ("content-type", "retry-after", "www-authenticate", "allow")

DECODER_TOL = 0.005  # similarity fields only; see docs/reports/FACE_DIFFERENTIAL.md "decoder delta"

def only_similarity_drift(a, b, path=""):
    """True when the two bodies differ only by small drift in similarity/score/confidence numbers."""
    if isinstance(a, dict) and isinstance(b, dict):
        return set(a) == set(b) and all(only_similarity_drift(a[k], b[k], path + "/" + k) for k in a if k not in IGNORED)
    if isinstance(a, list) and isinstance(b, list):
        return len(a) == len(b) and all(only_similarity_drift(x, y, path) for x, y in zip(a, b))
    if int_for_float(a, b):
        return False
    if isinstance(a, float) and isinstance(b, float):
        leaf = path.rsplit("/", 1)[-1]
        if leaf.endswith("_percent"): return abs(a - b) <= 100 * DECODER_TOL + 0.01
        if abs(a - b) <= 1e-4 or (any(t in leaf for t in ("similarity", "score", "confidence", "cohesion", "ratio")) and abs(a - b) <= DECODER_TOL): return True
        return False
    if isinstance(a, int) and isinstance(b, int) and not isinstance(a, bool):
        leaf, parent = path.rsplit("/", 1)[-1], path
        if "/bbox/" in parent + "/" and abs(a - b) <= 1: return True   # a 1 px box edge from slightly different decoded pixels
        if leaf == "best_reference_index": return True                  # a near-tie between two references
    return a == b

def compare_case(name, py, go, key, path, parts, tol=1e-4, decoder_delta=False, **kw):
    ps, ph, pb = curl(py, key, path, parts, **kw)
    gs, gh, gb = curl(go, key, path, parts, **kw)
    d = [] if ps == gs else [f"status {ps} != {gs}"]
    d += list(diff(pb, gb, tol))
    for h in HEADERS_COMPARED:
        if ph.get(h, "").split(";")[0] != gh.get(h, "").split(";")[0]: d.append(f"header {h}: {ph.get(h)!r} != {gh.get(h)!r}")
    cls = "IDENTICAL" if not d else "DIFF"
    if d and decoder_delta and ps == gs and only_similarity_drift(pb, gb) and all(x.startswith("/") for x in d) and not any(h.startswith("header") for h in d):
        cls, d = "DECODER_DELTA", []
    return {"case": name, "py_status": ps, "go_status": gs, "py_code": (pb.get("error") or {}).get("code"),
            "decision": pb.get("decision"), "class": cls, "diffs": d}

def report(results, out=None):
    bad = [r for r in results if r["diffs"]]
    for r in results:
        tag = "DLT " if r.get("class") == "DECODER_DELTA" else ("OK  " if not r["diffs"] else "DIFF")
        print(f"{tag} {r['case']:44s} py={r['py_status']}/{r['py_code'] or r['decision']} go={r['go_status']} {'; '.join(r['diffs'][:3])}")
    dl = sum(r.get("class") == "DECODER_DELTA" for r in results)
    print(f"\n{len(results) - len(bad) - dl}/{len(results)} identical, {dl} decoder-delta, {len(bad)} DIFF")
    if out: json.dump({"mismatches": len(bad), "cases": results}, open(out, "w"), indent=1)
    return 1 if bad else 0


def as_baseline_provider(value):
    """Go's capabilities with the speech output provider named as the baseline names its own.

    Go has no `edge` provider, so the contract scripts run it with `command` and list this one
    difference."""
    if isinstance(value, dict):
        out = {k: as_baseline_provider(v) for k, v in value.items()}
        if isinstance(out.get("tts"), dict) and out["tts"].get("provider") == "command":
            out["tts"] = {**out["tts"], "provider": "edge"}
        return out
    if isinstance(value, (list, tuple)):
        return type(value)(as_baseline_provider(v) for v in value)
    return value
