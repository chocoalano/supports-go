package face

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"
)

type scoringCase struct {
	Settings struct {
		MatchThreshold      float64 `json:"match_threshold"`
		FrameMatchThreshold float64 `json:"frame_match_threshold"`
		MinMatchRatio       float64 `json:"min_match_ratio"`
		InconclusiveBand    float64 `json:"inconclusive_band"`
		TopKRatio           float64 `json:"top_k_ratio"`
		TopKMinFrames       int     `json:"top_k_min_frames"`
		MinFramesWithFace   int     `json:"min_frames_with_face"`
		ImageTopK           int     `json:"image_top_k_references"`
		MinReferenceMatches int     `json:"min_reference_matches"`
	}
	Sims []float64 `json:"sims"`
	Refs []float64 `json:"refs"`
	Clip struct {
		Score      float64  `json:"score"`
		Decision   string   `json:"decision"`
		Confidence float64  `json:"confidence"`
		Warnings   []string `json:"warnings"`
	}
	Image struct {
		Score      float64  `json:"score"`
		Matched    int      `json:"matched"`
		Decision   string   `json:"decision"`
		Confidence float64  `json:"confidence"`
		Warnings   []string `json:"warnings"`
	}
}

// Differential test: fixtures/face/scoring_cases.json was produced by the Python baseline's own
// VerificationService (scripts/gen_scoring_cases.py). Decisions and warnings must be identical;
// floating point sums tolerate 1e-12 (same IEEE operations in a different summation order at worst).
func TestScoringMatchesPythonBaseline(t *testing.T) {
	raw, err := os.ReadFile("../../fixtures/face/scoring_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []scoringCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	const eps = 1e-12
	for i, c := range cases {
		s := Scoring{
			MatchThreshold: c.Settings.MatchThreshold, FrameMatchThreshold: c.Settings.FrameMatchThreshold,
			MinMatchRatio: c.Settings.MinMatchRatio, InconclusiveBand: c.Settings.InconclusiveBand,
			TopKRatio: c.Settings.TopKRatio, TopKMinFrames: c.Settings.TopKMinFrames,
			MinFramesWithFace: c.Settings.MinFramesWithFace, ImageTopKReferences: c.Settings.ImageTopK,
			MinReferenceMatches: c.Settings.MinReferenceMatches,
		}
		score := s.AggregateFrames(c.Sims)
		matched := 0
		for _, x := range c.Sims {
			if x >= s.FrameMatchThreshold {
				matched++
			}
		}
		warns := []string{}
		d := s.DecideClip(score, len(c.Sims), len(c.Sims), matched, func(w string) { warns = append(warns, w) })
		if math.Abs(score-c.Clip.Score) > eps || string(d) != c.Clip.Decision ||
			math.Abs(s.Confidence(score, d)-c.Clip.Confidence) > eps || !reflect.DeepEqual(warns, nonNil(c.Clip.Warnings)) {
			t.Fatalf("clip case %d: go score=%v %s %v | python score=%v %s %v", i, score, d, warns, c.Clip.Score, c.Clip.Decision, c.Clip.Warnings)
		}
		iscore := s.AggregateReferences(c.Refs)
		im := 0
		for _, x := range c.Refs {
			if x >= s.FrameMatchThreshold {
				im++
			}
		}
		iw := []string{}
		id := s.DecideImage(iscore, im, func(w string) { iw = append(iw, w) })
		if im != c.Image.Matched || math.Abs(iscore-c.Image.Score) > eps || string(id) != c.Image.Decision ||
			math.Abs(s.Confidence(iscore, id)-c.Image.Confidence) > eps || !reflect.DeepEqual(iw, nonNil(c.Image.Warnings)) {
			t.Fatalf("image case %d: go %v %s %v | python %v %s %v", i, iscore, id, iw, c.Image.Score, c.Image.Decision, c.Image.Warnings)
		}
	}
	t.Logf("%d cases identical to the Python baseline", len(cases))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Boundary behaviour, stated explicitly: a score exactly at the threshold is inside the band when
// the band is on, and a match when it is off (>=).
func TestThresholdBoundary(t *testing.T) {
	s := Scoring{MatchThreshold: 0.35, FrameMatchThreshold: 0.35, MinMatchRatio: 0.6, InconclusiveBand: 0.02, TopKRatio: .3, TopKMinFrames: 3, MinFramesWithFace: 3}
	nop := func(string) {}
	if s.DecideClip(0.35, 10, 10, 10, nop) != Inconclusive {
		t.Fatal("at the threshold with a band is inconclusive")
	}
	s.InconclusiveBand = 0
	if s.DecideClip(0.35, 10, 10, 10, nop) != Match || s.DecideClip(0.3499999, 10, 10, 10, nop) != NoMatch {
		t.Fatal("band 0: >= threshold matches, below does not")
	}
}
