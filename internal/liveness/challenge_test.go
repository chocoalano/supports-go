package liveness

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/apperr"
)

func code(err error) string {
	if e, ok := apperr.As(err); ok {
		return e.Code
	}
	return ""
}

// Tokens issued by the Python baseline must verify (or be refused with the same code) in Go.
func TestVerifiesPythonIssuedTokens(t *testing.T) {
	raw, err := os.ReadFile("../../fixtures/face/challenge_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Secret string
		Cases  []struct {
			Name    string
			Token   string
			OK      bool
			Code    string
			Cid     string
			Actions []string
		}
	}
	_ = json.Unmarshal(raw, &f)
	s, _ := NewService(f.Secret, 120*time.Second, 2, []string{"turn_left", "turn_right", "look_up", "look_down"})
	for _, c := range f.Cases {
		got, err := s.Verify(c.Token)
		if c.OK {
			if err != nil || got.ID != c.Cid || strings.Join(got.Actions, ",") != strings.Join(c.Actions, ",") {
				t.Errorf("%s: want ok, got %v %v", c.Name, got, err)
			}
		} else if code(err) != c.Code {
			t.Errorf("%s: want %s, got %v", c.Name, c.Code, err)
		}
	}
}

// Tokens issued by Go must verify in the Python baseline. Needs the baseline checkout:
// FSA_PYTHON_BASELINE=../supports (its .venv is used); skipped otherwise, and said so.
func TestPythonVerifiesGoIssuedTokens(t *testing.T) {
	base := os.Getenv("FSA_PYTHON_BASELINE")
	if base == "" {
		t.Skip("FSA_PYTHON_BASELINE not set")
	}
	if !filepath.IsAbs(base) {
		base = filepath.Join("../..", base) // relative to the repo root
	}
	s, _ := NewService("cross-runtime-test-secret", 10*time.Minute, 2, []string{"turn_left", "turn_right", "look_up", "look_down", "open_mouth"})
	for i := 0; i < 20; i++ {
		c, token, err := s.Issue(0)
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(filepath.Join(base, ".venv/bin/python"), "-I", "../../scripts/gen_challenge_cases.py", base, "--verify", token, "cross-runtime-test-secret").Output()
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			OK      bool
			Cid     string
			Actions []string
		}
		_ = json.Unmarshal(out, &r)
		if !r.OK || r.Cid != c.ID || strings.Join(r.Actions, ",") != strings.Join(c.Actions, ",") {
			t.Fatalf("python refused a Go token: %s", out)
		}
	}
}

func TestIssueNeverDrawsTwoActionsOnOneAxis(t *testing.T) {
	s, _ := NewService("x", time.Minute, 2, []string{"turn_left", "turn_right", "look_up", "look_down", "open_mouth"})
	for i := 0; i < 500; i++ {
		c, _, _ := s.Issue(6) // clamps to the 3 axes available
		if len(c.Actions) != 3 {
			t.Fatalf("clamp: %v", c.Actions)
		}
		axes := map[string]bool{}
		for _, a := range c.Actions {
			if axes[ActionAxes[a]] {
				t.Fatalf("two actions on %s: %v", ActionAxes[a], c.Actions)
			}
			axes[ActionAxes[a]] = true
		}
	}
}

func TestRandomSecretWhenUnset(t *testing.T) {
	a, _ := NewService("", time.Minute, 2, []string{"turn_left"})
	b, _ := NewService("", time.Minute, 2, []string{"turn_left"})
	_, tok, _ := a.Issue(0)
	if !a.RandomGenerated {
		t.Fatal("must say the secret was generated")
	}
	if _, err := b.Verify(tok); code(err) != "invalid_challenge" {
		t.Fatal("two processes with generated secrets must not verify each other's tokens")
	}
}
