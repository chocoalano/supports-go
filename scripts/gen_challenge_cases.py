"""Tokens issued by the Python baseline, for internal/liveness's cross-runtime test, and (with
--verify TOKEN SECRET) the Python verdict on a token issued by Go. Run with the baseline's venv:

    ../supports/.venv/bin/python -I scripts/gen_challenge_cases.py ../supports
    ../supports/.venv/bin/python -I scripts/gen_challenge_cases.py ../supports --verify TOKEN SECRET
"""
import json, sys
sys.path.insert(0, sys.argv[1])
from app.core.config import Settings  # noqa: E402
from app.services.challenge import ChallengeService, _b64encode  # noqa: E402

SECRET = "cross-runtime-test-secret"

def svc(secret, ttl=10 * 365 * 86400, **kw):
    return ChallengeService(Settings(challenge_secret=secret, challenge_ttl_seconds=ttl, **kw))

if len(sys.argv) > 2 and sys.argv[2] == "--verify":
    try:
        c = svc(sys.argv[4]).verify_token(sys.argv[3])
        print(json.dumps({"ok": True, "cid": c.challenge_id, "actions": c.actions}))
    except Exception as e:  # noqa: BLE001
        print(json.dumps({"ok": False, "code": getattr(e, "code", type(e).__name__)}))
    sys.exit(0)

good, _ = None, None
c, good = svc(SECRET).issue()
_, expired = svc(SECRET, ttl=-5).issue()
_, other = svc("another-secret").issue()
head, sig = good.split(".")
cases = [
    {"name": "valid", "token": good, "ok": True, "cid": c.challenge_id, "actions": c.actions},
    {"name": "expired", "token": expired, "ok": False, "code": "challenge_expired"},
    {"name": "wrong_secret", "token": other, "ok": False, "code": "invalid_challenge"},
    {"name": "tampered_payload", "token": head[:-2] + ("AA" if head[-2:] != "AA" else "BB") + "." + sig, "ok": False, "code": "invalid_challenge"},
    {"name": "padded", "token": good.replace(".", "=."), "ok": False, "code": "invalid_challenge"},
    {"name": "no_dot", "token": head, "ok": False, "code": "invalid_challenge"},
    {"name": "trailing_newline", "token": good + "\n", "ok": False, "code": "invalid_challenge"},
]
json.dump({"secret": SECRET, "cases": cases}, open("fixtures/face/challenge_cases.json", "w"), indent=1)
print(len(cases), "cases")
