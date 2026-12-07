// Package liveness: stateless signed challenges and the clip analyser.
//
// Tokens are cross-runtime compatible with the Python baseline (app/services/challenge.py): the
// same `base64url(payload).base64url(hmac_sha256(secret, payload))` format, canonical base64 only,
// so a token issued by either runtime verifies on the other during the dual-run period.
package liveness

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/esas/supports-go/internal/apperr"
)

// ActionCatalogue: action code -> instruction shown to the person (baseline text, in order).
var ActionCatalogue = map[string]string{
	"turn_left":  "Tolehkan kepala ke kiri Anda, tahan sebentar, lalu kembali menghadap kamera.",
	"turn_right": "Tolehkan kepala ke kanan Anda, tahan sebentar, lalu kembali menghadap kamera.",
	"look_up":    "Angkat dagu ke atas sebentar, lalu kembali menghadap kamera.",
	"look_down":  "Tundukkan kepala sebentar, lalu kembali menghadap kamera.",
	"open_mouth": "Buka mulut lebar-lebar sebentar, lalu tutup kembali.",
	"blink":      "Pejamkan kedua mata sekitar satu detik, lalu buka lagi.",
}

// ActionAxes: one challenge never draws two actions on the same axis (the analyser's baseline is
// the clip median, which two opposite actions on one axis would drag between them).
var ActionAxes = map[string]string{
	"turn_left": "yaw", "turn_right": "yaw", "look_up": "pitch", "look_down": "pitch",
	"open_mouth": "mouth", "blink": "eye",
}

var tokenRE = regexp.MustCompile(`^([A-Za-z0-9_-]+)\.([A-Za-z0-9_-]+)$`)

type Challenge struct {
	ID        string
	Actions   []string
	IssuedAt  int64
	ExpiresAt int64
}

type Service struct {
	secret      []byte
	ttl         time.Duration
	actionCount int
	pool        []string // configured actions, in the configured order
	now         func() time.Time
	// RandomGenerated is true when no secret was configured (tokens then die with the process).
	RandomGenerated bool

	singleUse  bool
	minActions int
	mu         sync.Mutex
	spent      map[string]int64 // challenge id -> expiry, while singleUse
}

// maxSpent bounds the memory of used challenges; a full table refuses rather than forgets.
const maxSpent = 100_000

// Harden turns on what the baseline does not do: a challenge accepted only once (per process),
// and a floor under the number of actions a client may ask for.
func (s *Service) Harden(singleUse bool, minActions int) *Service {
	s.singleUse, s.minActions = singleUse, minActions
	s.spent = map[string]int64{}
	return s
}

// Spend records the use of a verified challenge, and refuses a second one while single use is on.
func (s *Service) Spend(c Challenge) error {
	if !s.singleUse {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().Unix()
	if _, used := s.spent[c.ID]; used {
		return tokenErr("The challenge has already been used; request a new one.")
	}
	for id, expires := range s.spent {
		if expires <= now {
			delete(s.spent, id)
		}
	}
	if len(s.spent) >= maxSpent {
		return tokenErr("Too many challenges are in use; try again shortly.")
	}
	s.spent[c.ID] = c.ExpiresAt
	return nil
}

// NewService: an empty secret generates a random one (the baseline does, and warns).
func NewService(secret string, ttl time.Duration, actionCount int, actions []string) (*Service, error) {
	s := &Service{ttl: ttl, actionCount: actionCount, now: time.Now}
	if secret == "" {
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		secret, s.RandomGenerated = b64(b), true
	}
	s.secret = []byte(secret)
	for _, a := range actions { // available_actions: configured, minus anything not in the catalogue
		if _, ok := ActionCatalogue[a]; ok {
			s.pool = append(s.pool, a)
		}
	}
	return s, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// b64decode accepts only the canonical spelling of its content (no padding, no spare bits), so one
// signed challenge has exactly one valid token string.
func b64decode(v string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(v)
	if err != nil || b64(raw) != v {
		return nil, fmt.Errorf("not canonical")
	}
	return raw, nil
}

func randBelow(n int) int {
	v, _ := rand.Int(rand.Reader, big.NewInt(int64(n)))
	return int(v.Int64())
}

// Issue draws an ordered set of actions, at most one per axis; the requested count (0 = default) is
// clamped to the number of distinct axes in the pool.
func (s *Service) Issue(actionCount int) (Challenge, string, error) {
	if len(s.pool) == 0 {
		return Challenge{}, "", tokenErr("No liveness actions are configured.")
	}
	count := actionCount
	if count == 0 {
		count = s.actionCount
	}
	axes := map[string]bool{}
	for _, a := range s.pool {
		axes[ActionAxes[a]] = true
	}
	count = max(1, min(max(count, s.minActions), len(axes)))

	remaining := append([]string(nil), s.pool...)
	var actions []string
	for i := 0; i < count; i++ {
		k := randBelow(len(remaining))
		drawn := remaining[k]
		remaining = append(remaining[:k:k], remaining[k+1:]...)
		actions = append(actions, drawn)
		var keep []string
		for _, a := range remaining {
			if ActionAxes[a] != ActionAxes[drawn] {
				keep = append(keep, a)
			}
		}
		remaining = keep
	}
	idb := make([]byte, 16)
	_, _ = rand.Read(idb)
	now := s.now().Unix()
	c := Challenge{ID: b64(idb), Actions: actions, IssuedAt: now, ExpiresAt: now + int64(s.ttl.Seconds())}
	return c, s.encode(c), nil
}

type payload struct { // field order = sorted keys, as json.dumps(sort_keys=True) writes them
	Act []string `json:"act"`
	Cid string   `json:"cid"`
	Exp int64    `json:"exp"`
	Iat int64    `json:"iat"`
}

func (s *Service) encode(c Challenge) string {
	p, _ := json.Marshal(payload{Act: c.Actions, Cid: c.ID, Exp: c.ExpiresAt, Iat: c.IssuedAt})
	mac := hmac.New(sha256.New, s.secret)
	mac.Write(p)
	return b64(p) + "." + b64(mac.Sum(nil))
}

func tokenErr(msg string) *apperr.Error {
	return apperr.New(400, "invalid_challenge", msg)
}

// Verify decodes a token, or refuses it: malformed, wrong signature, bad payload, expired, or
// asking for an unknown action.
func (s *Service) Verify(token string) (Challenge, error) {
	m := tokenRE.FindStringSubmatch(token)
	if m == nil {
		return Challenge{}, tokenErr("The challenge token is malformed.")
	}
	p, err1 := b64decode(m[1])
	sig, err2 := b64decode(m[2])
	if err1 != nil || err2 != nil {
		return Challenge{}, tokenErr("The challenge token is malformed.")
	}
	mac := hmac.New(sha256.New, s.secret)
	mac.Write(p)
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return Challenge{}, tokenErr("The challenge token signature does not match.")
	}
	var raw struct {
		Act []any `json:"act"`
		Cid any   `json:"cid"`
		Exp any   `json:"exp"`
		Iat any   `json:"iat"`
	}
	bad := tokenErr("The challenge token payload is invalid.")
	if json.Unmarshal(p, &raw) != nil || raw.Act == nil || raw.Cid == nil {
		return Challenge{}, bad
	}
	exp, ok1 := toInt(raw.Exp)
	iat, ok2 := toInt(raw.Iat)
	if !ok1 || !ok2 {
		return Challenge{}, bad
	}
	c := Challenge{ID: fmt.Sprint(raw.Cid), IssuedAt: iat, ExpiresAt: exp}
	for _, a := range raw.Act {
		c.Actions = append(c.Actions, fmt.Sprint(a))
	}
	if c.ExpiresAt <= s.now().Unix() {
		return Challenge{}, apperr.New(400, "challenge_expired", "The challenge has expired; request a new one.").With("challenge_id", c.ID)
	}
	var unknown []string
	for _, a := range c.Actions {
		if _, ok := ActionCatalogue[a]; !ok {
			unknown = append(unknown, a)
		}
	}
	if len(unknown) > 0 {
		return Challenge{}, tokenErr("The challenge token asks for unknown actions.").With("actions", unknown)
	}
	return c, nil
}

// toInt is Python's int(x) for a JSON number or numeric string; infinities and NaN are refused.
func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) > 1<<62 {
			return 0, false
		}
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	}
	return 0, false
}
