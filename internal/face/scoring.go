package face

import (
	"math"
	"sort"
)

// Decision values are the baseline's `Decision` enum.
type Decision string

// OpenAPIEnum publishes the allowed values to the generated API document.
func (Decision) OpenAPIEnum() []string { return []string{"match", "no_match", "inconclusive"} }

const (
	Match        Decision = "match"
	NoMatch      Decision = "no_match"
	Inconclusive Decision = "inconclusive"
)

// Scoring carries exactly the settings the baseline's VerificationService reads for a verdict,
// with the same meaning (app/services/verification.py). Per-request overrides (match_threshold,
// min_match_ratio) are applied by WithOverrides, which keeps the frame threshold following the
// match threshold like ThresholdOverrides.as_update.
type Scoring struct {
	MatchThreshold      float64
	FrameMatchThreshold float64
	MinMatchRatio       float64
	InconclusiveBand    float64
	TopKRatio           float64
	TopKMinFrames       int
	MinFramesWithFace   int
	ImageTopKReferences int
	MinReferenceMatches int
}

func (s Scoring) WithOverrides(matchThreshold, minMatchRatio *float64) Scoring {
	if matchThreshold != nil {
		s.MatchThreshold = *matchThreshold
		s.FrameMatchThreshold = *matchThreshold
	}
	if minMatchRatio != nil {
		s.MinMatchRatio = *minMatchRatio
	}
	return s
}

// TooCloseToCall: within the band of the threshold on either side. A band of 0 turns it off.
func (s Scoring) TooCloseToCall(score float64) bool {
	return s.InconclusiveBand > 0 && math.Abs(score-s.MatchThreshold) <= s.InconclusiveBand
}

// AggregateFrames is the mean of the best K frame similarities, K = max(top_k_min_frames,
// ceil(top_k_ratio * n)) capped at n.
func (s Scoring) AggregateFrames(similarities []float64) float64 {
	if len(similarities) == 0 {
		return 0
	}
	k := max(s.TopKMinFrames, int(math.Ceil(s.TopKRatio*float64(len(similarities)))))
	k = min(k, len(similarities))
	return meanOfBest(similarities, k)
}

// AggregateReferences is the mean of the best image_top_k_references similarities of a still.
func (s Scoring) AggregateReferences(similarities []float64) float64 {
	if len(similarities) == 0 {
		return 0
	}
	k := max(1, min(s.ImageTopKReferences, len(similarities)))
	return meanOfBest(similarities, k)
}

func meanOfBest(v []float64, k int) float64 {
	c := append([]float64(nil), v...)
	sort.Sort(sort.Reverse(sort.Float64Slice(c)))
	sum := 0.0
	for _, x := range c[:k] {
		sum += x
	}
	return sum / float64(k)
}

// Confidence: a logistic of the distance from the threshold; for an inconclusive verdict certainty
// collapses to 0 exactly at the threshold.
func (s Scoring) Confidence(score float64, d Decision) float64 {
	p := 1.0 / (1.0 + math.Exp(-12.0*(score-s.MatchThreshold)))
	switch d {
	case Match:
		return p
	case NoMatch:
		return 1.0 - p
	}
	return math.Abs(2.0*p - 1.0)
}

// DecideClip is VerificationService._decide: framesWithFace/matched/ratio in, verdict out. warn is
// called with the baseline's wording when it adds one.
func (s Scoring) DecideClip(score float64, framesWithFace, framesSampled, framesMatched int, warn func(string)) Decision {
	ratio := 0.0
	if framesWithFace > 0 {
		ratio = float64(framesMatched) / float64(framesWithFace)
	}
	switch {
	case framesWithFace < s.MinFramesWithFace:
		warn(sprintf("Only %d of %d sampled frames contained a face (minimum %d). Ask the user to re-record with the face centred and well lit.",
			framesWithFace, framesSampled, s.MinFramesWithFace))
		return Inconclusive
	case s.TooCloseToCall(score):
		return Inconclusive
	case score >= s.MatchThreshold && ratio >= s.MinMatchRatio:
		return Match
	case score >= s.MatchThreshold:
		warn(sprintf("Only %s of the frames matched (minimum %s); the person may have left the frame.",
			pyPercent(ratio), pyPercent(s.MinMatchRatio)))
		return Inconclusive
	}
	return NoMatch
}

// DecideImage is VerificationService._decide_image.
func (s Scoring) DecideImage(score float64, matchedReferences int, warn func(string)) Decision {
	switch {
	case s.TooCloseToCall(score):
		return Inconclusive
	case score >= s.MatchThreshold && matchedReferences >= s.MinReferenceMatches:
		return Match
	case score >= s.MatchThreshold:
		warn(sprintf("Only %d reference photo(s) matched individually (minimum %d); the capture may be at an unusual angle or badly lit.",
			matchedReferences, s.MinReferenceMatches))
		return Inconclusive
	}
	return NoMatch
}

// Cosine is the similarity of two L2-normalised embeddings, clipped to [-1, 1].
func Cosine(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return math.Max(-1, math.Min(1, dot))
}

// Normalise returns v / |v| (v itself when the norm is zero).
func Normalise(v []float32) []float32 {
	var n float64
	for _, x := range v {
		n += float64(x) * float64(x)
	}
	n = math.Sqrt(n)
	if n == 0 {
		return v
	}
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / n)
	}
	return out
}

// Round matches Python's round(x, n) closely enough for response fields: round half to even on the
// decimal representation is what Python does; strconv gives the correctly-rounded decimal.
func Round(x float64, places int) float64 { return roundDecimal(x, places) }
