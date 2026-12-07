package fields

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type patternCheckCase struct {
	Text  string  `json:"text"`
	Match bool    `json:"match"`
	Error *string `json:"error"`
}

type patternAcceptedCase struct {
	Pattern    string             `json:"pattern"`
	MinWidth   int                `json:"min_width"`
	StateCount int                `json:"state_count"`
	Checks     []patternCheckCase `json:"checks"`
}

type patternRandomCase struct {
	Pattern    string             `json:"pattern"`
	Refused    *string            `json:"refused"`
	MinWidth   int                `json:"min_width"`
	StateCount int                `json:"state_count"`
	Checks     []patternCheckCase `json:"checks"`
}

type patternRefusedCase struct {
	Pattern string `json:"pattern"`
	Reason  string `json:"reason"`
}

type patternBoundaryCase struct {
	Pattern string  `json:"pattern"`
	Text    string  `json:"text"`
	Match   bool    `json:"match"`
	Error   *string `json:"error"`
}

type patternsFixture struct {
	Accepted   []patternAcceptedCase `json:"accepted"`
	Random     []patternRandomCase   `json:"random"`
	Refused    []patternRefusedCase  `json:"refused"`
	Boundaries []patternBoundaryCase `json:"boundaries"`
}

func loadPatternsFixture(t *testing.T) patternsFixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "patterns_cases.json"))
	if err != nil {
		t.Fatalf("read patterns_cases.json: %v", err)
	}
	var fix patternsFixture
	if err := json.Unmarshal(raw, &fix); err != nil {
		t.Fatalf("unmarshal patterns_cases.json: %v", err)
	}
	return fix
}

func TestPatternsDifferentialAccepted(t *testing.T) {
	fix := loadPatternsFixture(t)
	totalChecks := 0
	for _, tc := range fix.Accepted {
		cp, err := CompilePattern(tc.Pattern)
		if err != nil {
			t.Errorf("CompilePattern(%q) failed: %v (expected accepted)", tc.Pattern, err)
			continue
		}
		if cp.MinWidth != tc.MinWidth {
			t.Errorf("CompilePattern(%q).MinWidth = %d, want %d", tc.Pattern, cp.MinWidth, tc.MinWidth)
		}
		if cp.StateCount() != tc.StateCount {
			t.Errorf("CompilePattern(%q).StateCount() = %d, want %d", tc.Pattern, cp.StateCount(), tc.StateCount)
		}
		for _, chk := range tc.Checks {
			totalChecks++
			got, ferr := cp.Fullmatch(chk.Text)
			if chk.Error != nil {
				if ferr == nil {
					t.Errorf("pattern=%q text=%q: expected error %q, got nil", tc.Pattern, chk.Text, *chk.Error)
					continue
				}
				ptc, ok := ferr.(*PatternTooCostly)
				if !ok || ptc.Reason != *chk.Error {
					t.Errorf("pattern=%q text=%q: got err %v, want PatternTooCostly(%q)", tc.Pattern, chk.Text, ferr, *chk.Error)
				}
				continue
			}
			if ferr != nil {
				t.Errorf("pattern=%q text=%q: unexpected error %v", tc.Pattern, chk.Text, ferr)
				continue
			}
			if got != chk.Match {
				t.Errorf("pattern=%q text=%q: Fullmatch = %v, want %v", tc.Pattern, chk.Text, got, chk.Match)
			}
		}
	}
	if totalChecks < 1000 {
		t.Fatalf("expected many differential checks, got %d", totalChecks)
	}
}

func TestPatternsDifferentialRandom(t *testing.T) {
	fix := loadPatternsFixture(t)
	for _, tc := range fix.Random {
		cp, err := CompilePattern(tc.Pattern)
		if tc.Refused != nil {
			if err == nil {
				t.Errorf("CompilePattern(%q) succeeded, want refused %q", tc.Pattern, *tc.Refused)
				continue
			}
			pr, ok := err.(*PatternRefused)
			if !ok || pr.Reason != *tc.Refused {
				t.Errorf("CompilePattern(%q) err=%v, want PatternRefused(%q)", tc.Pattern, err, *tc.Refused)
			}
			continue
		}
		if err != nil {
			t.Errorf("CompilePattern(%q) failed: %v, want accepted", tc.Pattern, err)
			continue
		}
		if cp.MinWidth != tc.MinWidth {
			t.Errorf("CompilePattern(%q).MinWidth = %d, want %d", tc.Pattern, cp.MinWidth, tc.MinWidth)
		}
		if cp.StateCount() != tc.StateCount {
			t.Errorf("CompilePattern(%q).StateCount() = %d, want %d", tc.Pattern, cp.StateCount(), tc.StateCount)
		}
		for _, chk := range tc.Checks {
			got, ferr := cp.Fullmatch(chk.Text)
			if ferr != nil {
				t.Errorf("random pattern=%q text=%q: unexpected error %v", tc.Pattern, chk.Text, ferr)
				continue
			}
			if got != chk.Match {
				t.Errorf("random pattern=%q text=%q: Fullmatch = %v, want %v", tc.Pattern, chk.Text, got, chk.Match)
			}
		}
	}
}

func TestPatternsDifferentialRefused(t *testing.T) {
	fix := loadPatternsFixture(t)
	for _, tc := range fix.Refused {
		cp, err := CompilePattern(tc.Pattern)
		if err == nil {
			t.Errorf("CompilePattern(%q) accepted (states=%d), want PatternRefused(%q)", tc.Pattern, cp.StateCount(), tc.Reason)
			continue
		}
		pr, ok := err.(*PatternRefused)
		if !ok {
			t.Errorf("CompilePattern(%q) returned non-PatternRefused err %T: %v", tc.Pattern, err, err)
			continue
		}
		if pr.Reason != tc.Reason {
			t.Errorf("CompilePattern(%q) reason = %q, want %q", tc.Pattern, pr.Reason, tc.Reason)
		}
	}
}

func TestPatternsDifferentialBoundaries(t *testing.T) {
	fix := loadPatternsFixture(t)
	for _, bc := range fix.Boundaries {
		cp, err := CompilePattern(bc.Pattern)
		if err != nil {
			t.Fatalf("CompilePattern(%q) failed: %v", bc.Pattern, err)
		}
		start := time.Now()
		got, ferr := cp.Fullmatch(bc.Text)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("boundary pattern=%q took %v (> 1s)", bc.Pattern, elapsed)
		}
		if bc.Error != nil {
			ptc, ok := ferr.(*PatternTooCostly)
			if !ok || ptc.Reason != *bc.Error {
				t.Errorf("boundary pattern=%q len=%d: got err %v, want PatternTooCostly(%q)", bc.Pattern, len([]rune(bc.Text)), ferr, *bc.Error)
			}
			continue
		}
		if ferr != nil {
			t.Errorf("boundary pattern=%q: unexpected error %v", bc.Pattern, ferr)
			continue
		}
		if got != bc.Match {
			t.Errorf("boundary pattern=%q: got %v, want %v", bc.Pattern, got, bc.Match)
		}
	}
}

func TestPatternsPerformanceBounds(t *testing.T) {
	// Exponential backtracking shape for backtracking engines: n=60.
	for _, n := range []int{32, 60} {
		pat := strings.Repeat("a?", n) + strings.Repeat("a", n)
		cp, err := CompilePattern(pat)
		if err != nil {
			t.Fatalf("CompilePattern(n=%d): %v", n, err)
		}
		start := time.Now()
		ok1, err1 := cp.Fullmatch(strings.Repeat("a", n))
		ok2, err2 := cp.Fullmatch(strings.Repeat("a", n-1))
		if time.Since(start) > time.Second {
			t.Fatalf("n=%d took too long", n)
		}
		if err1 != nil || !ok1 || err2 != nil || ok2 {
			t.Fatalf("n=%d unexpected results: (%v,%v) (%v,%v)", n, ok1, err1, ok2, err2)
		}
	}

	// Worst accepted pattern (~1981 states > 0.95 * MaxStates) on longest text.
	cp, err := CompilePattern(strings.Repeat("a{0,99}", 10))
	if err != nil {
		t.Fatalf("worst pattern failed to compile: %v", err)
	}
	if float64(cp.StateCount()) <= 0.95*float64(MaxStates) {
		t.Fatalf("expected > 0.95 * MaxStates states, got %d", cp.StateCount())
	}
	start := time.Now()
	ok1, err1 := cp.Fullmatch(strings.Repeat("a", MaxText))
	ok2, err2 := cp.Fullmatch(strings.Repeat("a", MaxText-1) + "b")
	if time.Since(start) > 3*time.Second {
		t.Fatalf("worst accepted pattern took > 3s")
	}
	if err1 != nil || !ok1 || err2 != nil || ok2 {
		t.Fatalf("worst pattern unexpected results: (%v,%v) (%v,%v)", ok1, err1, ok2, err2)
	}
}

func TestPatternsConcurrentFullmatch(t *testing.T) {
	cp, err := CompilePattern(`(?i)^[A-Z0-9]{4}-[A-Z0-9]{4}$`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				ok, err := cp.Fullmatch("ab12-CD34")
				if err != nil || !ok {
					t.Errorf("expected match, got (%v, %v)", ok, err)
				}
				ok, err = cp.Fullmatch("ab12-CD345")
				if err != nil || ok {
					t.Errorf("expected non-match, got (%v, %v)", ok, err)
				}
			}
		}()
	}
	wg.Wait()
}
