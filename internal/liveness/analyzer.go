package liveness

import (
	"fmt"
	"math"
	"sort"
)

// The OpenCV provider (YuNet) gives five keypoints and no 68-point landmarks, so only the head-pose
// actions (turn_left/right, look_up/down) are measurable; blink/open_mouth report
// "landmarks_unavailable", exactly like the baseline's five-keypoint path. Port of
// app/services/liveness.py.

// MinFrameSine / MinFrameAspect: the eye line and the eye-to-mouth line must span a frame.
const (
	MinFrameSine   = 0.25
	MinFrameAspect = 0.2
)

type Point struct{ X, Y float64 }

// Keypoints are YuNet's five points: first eye (image left), second eye, nose, two mouth corners.
type Keypoints [5]Point

// FaceMetrics are the numbers a frame contributes. EyeRatio/MouthRatio are nil on the keypoint path.
type FaceMetrics struct {
	FrameIndex int
	Timestamp  *float64
	Yaw, Pitch float64
	EyeRatio   *float64
	MouthRatio *float64
}

// MetricsFromKeypoints reduces one detected face to the pose numbers, or nil when the points do not
// span a frame to read anything in.
func MetricsFromKeypoints(k Keypoints, frameIndex int, timestamp *float64) *FaceMetrics {
	mouth := Point{(k[3].X + k[4].X) / 2, (k[3].Y + k[4].Y) / 2}
	along, down, ok := noseInFaceFrame(k[0], k[1], mouth, k[2])
	if !ok {
		return nil
	}
	return &FaceMetrics{FrameIndex: frameIndex, Timestamp: timestamp, Yaw: along, Pitch: down}
}

// noseInFaceFrame solves nose - midpoint = along*eye_line + down*mouth_line.
func noseInFaceFrame(first, second, mouth, nose Point) (along, down float64, ok bool) {
	eyeLine := Point{second.X - first.X, second.Y - first.Y}
	mid := Point{(first.X + second.X) / 2, (first.Y + second.Y) / 2}
	mouthLine := Point{mouth.X - mid.X, mouth.Y - mid.Y}
	offset := Point{nose.X - mid.X, nose.Y - mid.Y}

	eyeDist := math.Hypot(eyeLine.X, eyeLine.Y)
	height := math.Hypot(mouthLine.X, mouthLine.Y)
	if math.Min(eyeDist, height) < 1e-3 {
		return 0, 0, false
	}
	if math.Min(eyeDist, height) < MinFrameAspect*math.Max(eyeDist, height) {
		return 0, 0, false
	}
	spanned := eyeLine.X*mouthLine.Y - eyeLine.Y*mouthLine.X
	if math.Abs(spanned) < MinFrameSine*eyeDist*height {
		return 0, 0, false
	}
	along = (offset.X*mouthLine.Y - offset.Y*mouthLine.X) / spanned
	down = (eyeLine.X*offset.Y - eyeLine.Y*offset.X) / spanned
	return along, down, true
}

type Thresholds struct {
	MinFramesWithFace int
	YawDelta          float64
	PitchDelta        float64
	BlinkRatio        float64
	MouthDelta        float64
}

type ActionOutcome struct {
	Action      string   `json:"action"`
	Instruction string   `json:"instruction"`
	Performed   bool     `json:"performed"`
	DetectedAt  *float64 `json:"detected_at_seconds"`
	FrameIndex  *int     `json:"frame_index"`
	Measured    *float64 `json:"measured"`
	Baseline    *float64 `json:"baseline"`
	Reason      *string  `json:"reason"`
}

type Outcome struct {
	Live           bool            `json:"live"`
	ChallengeID    *string         `json:"challenge_id"`
	Actions        []ActionOutcome `json:"actions"`
	FramesSampled  int             `json:"frames_sampled"`
	FramesWithFace int             `json:"frames_with_face"`
	MovementScore  float64         `json:"movement_score"`
	Warnings       []string        `json:"warnings" oa:"optional"`
}

type Analyzer struct{ T Thresholds }

func ptr[T any](v T) *T { return &v }

func round(x float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.RoundToEven(x*p) / p
}

// Analyze turns a series of FaceMetrics into a per-action verdict. Order is enforced by scanning
// forward from the frame of the previous hit.
func (a Analyzer) Analyze(metrics []FaceMetrics, actions []string, framesSampled int, challengeID *string) Outcome {
	warnings := []string{}
	if len(metrics) < a.T.MinFramesWithFace {
		warnings = append(warnings, fmt.Sprintf("Only %d of %d sampled frames contained a usable face (minimum %d). Ask for a longer, better-lit recording.",
			len(metrics), framesSampled, a.T.MinFramesWithFace))
		out := []ActionOutcome{}
		for _, act := range actions {
			out = append(out, ActionOutcome{Action: act, Instruction: ActionCatalogue[act], Reason: ptr("not_enough_frames")})
		}
		return Outcome{Live: false, ChallengeID: challengeID, Actions: out, FramesSampled: framesSampled, FramesWithFace: len(metrics), Warnings: warnings}
	}
	yaw, pitch := make([]float64, len(metrics)), make([]float64, len(metrics))
	for i, m := range metrics {
		yaw[i], pitch[i] = m.Yaw, m.Pitch
	}
	base := map[string]*float64{"yaw": ptr(median(yaw)), "pitch": ptr(median(pitch)), "eye": nil, "mouth": nil}
	movement := 0.0
	if len(metrics) >= 2 {
		movement = pstdev(yaw) + pstdev(pitch)
	}
	if movement < 0.01 {
		warnings = append(warnings, "The face barely moves across the clip, which is what a photo held up to the camera looks like.")
	}
	cursor := 0
	outcomes := []ActionOutcome{}
	for _, act := range actions {
		o := a.find(act, metrics, base, cursor)
		outcomes = append(outcomes, o)
		if o.Performed && o.FrameIndex != nil {
			for pos, m := range metrics {
				if m.FrameIndex == *o.FrameIndex {
					cursor = pos
					break
				}
			}
			cursor++
		}
	}
	for _, o := range outcomes {
		if o.Reason != nil && *o.Reason == "landmarks_unavailable" {
			warnings = append(warnings, "Blink and mouth checks need 68-point landmarks, and the face engine gave none. With the InsightFace engine, enable FSA_ENABLE_LANDMARKS. An engine that gives five keypoints cannot measure these actions at all: leave blink and open_mouth out of FSA_CHALLENGE_ACTIONS.")
			break
		}
	}
	live := len(outcomes) > 0
	for _, o := range outcomes {
		live = live && o.Performed
	}
	return Outcome{Live: live, ChallengeID: challengeID, Actions: outcomes, FramesSampled: framesSampled,
		FramesWithFace: len(metrics), MovementScore: round(movement, 4), Warnings: warnings}
}

func (a Analyzer) find(action string, metrics []FaceMetrics, base map[string]*float64, start int) ActionOutcome {
	instr := ActionCatalogue[action]
	rest := metrics[min(start, len(metrics)):]
	switch action {
	case "turn_left", "turn_right":
		sign := 1.0
		if action == "turn_right" {
			sign = -1
		}
		b := *base["yaw"]
		return scan(action, instr, rest, &b, func(m FaceMetrics) *float64 { return &m.Yaw },
			func(v float64) bool { return sign*(v-b) >= a.T.YawDelta })
	case "look_up", "look_down":
		sign := 1.0
		if action == "look_up" {
			sign = -1
		}
		b := *base["pitch"]
		return scan(action, instr, rest, &b, func(m FaceMetrics) *float64 { return &m.Pitch },
			func(v float64) bool { return sign*(v-b) >= a.T.PitchDelta })
	case "open_mouth", "blink":
		// No 68-point landmarks from the five-keypoint engine: baseline is None -> unavailable.
		return ActionOutcome{Action: action, Instruction: instr, Reason: ptr("landmarks_unavailable")}
	}
	return ActionOutcome{Action: action, Instruction: instr, Reason: ptr("unsupported_action")}
}

func scan(action, instr string, metrics []FaceMetrics, baseline *float64, value func(FaceMetrics) *float64, ok func(float64) bool) ActionOutcome {
	var bestV *float64
	for _, m := range metrics {
		v := value(m)
		if v == nil {
			continue
		}
		if ok(*v) {
			fi := m.FrameIndex
			return ActionOutcome{Action: action, Instruction: instr, Performed: true, DetectedAt: m.Timestamp, FrameIndex: &fi,
				Measured: ptr(round(*v, 4)), Baseline: ptr(round(*baseline, 4))}
		}
		if bestV == nil || math.Abs(*v-*baseline) > math.Abs(*bestV-*baseline) {
			bestV = v
		}
	}
	o := ActionOutcome{Action: action, Instruction: instr, Baseline: ptr(round(*baseline, 4)), Reason: ptr("not_detected")}
	if bestV != nil {
		o.Measured = ptr(round(*bestV, 4))
	}
	return o
}

func median(v []float64) float64 {
	c := append([]float64(nil), v...)
	sort.Float64s(c)
	n := len(c)
	if n%2 == 1 {
		return c[n/2]
	}
	return (c[n/2-1] + c[n/2]) / 2
}

func pstdev(v []float64) float64 {
	var mean float64
	for _, x := range v {
		mean += x
	}
	mean /= float64(len(v))
	var ss float64
	for _, x := range v {
		ss += (x - mean) * (x - mean)
	}
	return math.Sqrt(ss / float64(len(v)))
}

// OpenAPIName: the baseline publishes these as LivenessReport and ActionResult.
func (Outcome) OpenAPIName() string       { return "LivenessReport" }
func (ActionOutcome) OpenAPIName() string { return "ActionResult" }
