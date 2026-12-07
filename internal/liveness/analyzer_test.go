package liveness

import (
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"
)

type lcase struct {
	Keypoints      [][][]float64 `json:"keypoints"`
	Actions        []string      `json:"actions"`
	MinFrames      int           `json:"min_frames"`
	YawDelta       float64       `json:"yaw_delta"`
	PitchDelta     float64       `json:"pitch_delta"`
	MetricsPresent []bool        `json:"metrics_present"`
	Expected       Outcome       `json:"expected"`
}

// Differential test against the Python baseline's metrics_from_face + LivenessAnalyzer on the same
// five-keypoint sequences. Keypoints are float32 on both sides, so the inputs are bit-identical.
func TestAnalyzerMatchesPythonBaseline(t *testing.T) {
	raw, err := os.ReadFile("../../fixtures/face/liveness_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []lcase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	live := 0
	for ci, c := range cases {
		var metrics []FaceMetrics
		for i, frame := range c.Keypoints {
			var k Keypoints
			for j, p := range frame {
				k[j] = Point{float64(float32(p[0])), float64(float32(p[1]))}
			}
			ts := math.Round(float64(i)/10*1000) / 1000
			m := MetricsFromKeypoints(k, i, &ts)
			if (m != nil) != c.MetricsPresent[i] {
				t.Fatalf("case %d frame %d: metrics presence differs from Python", ci, i)
			}
			if m != nil {
				metrics = append(metrics, *m)
			}
		}
		cid := "cid"
		got := Analyzer{T: Thresholds{MinFramesWithFace: c.MinFrames, YawDelta: c.YawDelta, PitchDelta: c.PitchDelta}}.
			Analyze(metrics, c.Actions, len(c.Keypoints), &cid)
		want := c.Expected
		if got.Live != want.Live || got.FramesWithFace != want.FramesWithFace || math.Abs(got.MovementScore-want.MovementScore) > 1e-4 ||
			!reflect.DeepEqual(got.Warnings, want.Warnings) || len(got.Actions) != len(want.Actions) {
			t.Fatalf("case %d: go %+v\npython %+v", ci, got, want)
		}
		for i := range got.Actions {
			g, w := got.Actions[i], want.Actions[i]
			if g.Performed != w.Performed || !reflect.DeepEqual(g.Reason, w.Reason) || !reflect.DeepEqual(g.FrameIndex, w.FrameIndex) ||
				!near(g.Measured, w.Measured) || !near(g.Baseline, w.Baseline) || !reflect.DeepEqual(g.DetectedAt, w.DetectedAt) {
				t.Fatalf("case %d action %d: go %+v python %+v", ci, i, g, w)
			}
		}
		if got.Live {
			live++
		}
	}
	t.Logf("%d cases identical to the Python baseline (%d live)", len(cases), live)
}

func near(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return math.Abs(*a-*b) <= 1e-4
}
