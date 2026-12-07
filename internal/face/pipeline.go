package face

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/liveness"
)

// Service is app/services/verification.py::VerificationService. It owns no concurrency policy:
// the caller holds an admission slot while calling it, and cancels via ctx (checked between
// frames and between stages; a native call in flight is allowed to finish and its result dropped).
type Service struct {
	Engine  Engine
	Sampler Sampler
	Cfg     *config.Settings
}

// ReferenceUpload is one reference photo as received.
type ReferenceUpload struct {
	Index    int
	Filename *string
	Payload  []byte
}

type reference struct {
	index int
	face  Face
}

func (s *Service) scoring(ov Overrides) Scoring {
	f := &s.Cfg.Face
	// face_guard.FlooredVerificationService: a request below the provider's floor is judged AT the floor,
	// never refused, and the response reports the threshold actually used.
	if ov.MatchThreshold != nil && *ov.MatchThreshold < f.MinMatchFloor {
		ov.MatchThreshold = fptr(f.MinMatchFloor)
	}
	return Scoring{
		MatchThreshold: f.MatchThreshold, FrameMatchThreshold: f.FrameThreshold, MinMatchRatio: f.MinMatchRatio,
		InconclusiveBand: f.Band, TopKRatio: f.TopKRatio, TopKMinFrames: f.TopKMinFrames,
		MinFramesWithFace: f.MinFramesFace, ImageTopKReferences: f.ImageTopK, MinReferenceMatches: f.MinRefMatches,
	}.WithOverrides(ov.MatchThreshold, ov.MinMatchRatio)
}

// Overrides are the per-request thresholds a caller may send (only these two decide the verdict).
type Overrides struct{ MatchThreshold, MinMatchRatio *float64 }

func fptr(v float64) *float64 { return &v }
func iptr(v int) *int         { return &v }

func bbox(f Face) *BoundingBox {
	return &BoundingBox{X: f.BBox[0], Y: f.BBox[1], Width: max(0, f.BBox[2]-f.BBox[0]), Height: max(0, f.BBox[3]-f.BBox[1])}
}

// DecodeImage is media.decode_image: type allow-list by sniffed content, header-only pixel cap, then
// the engine's decoder, downscaled.
func (s *Service) DecodeImage(payload []byte, label string) (Image, error) {
	f := &s.Cfg.Face
	kind := SniffedImageType(payload)
	if kind == "" {
		return nil, InvalidUpload(label + " is not a recognisable image file.")
	}
	if !allows(f.ImageTypes, kind) {
		return nil, UnsupportedMedia(fmt.Sprintf("%s is an %s file, which is not an accepted image type.", label, kind)).
			With("content_type", kind).With("allowed", f.ImageTypes)
	}
	if f.ImageMaxPixels > 0 {
		w, h, ok := ImageDimensions(payload)
		if !ok {
			return nil, InvalidUpload(label + " could not be decoded as an image.")
		}
		if int64(w) > f.ImageMaxPixels/int64(h) { // not w*h, which may not fit; both are positive
			return nil, PayloadTooLarge(fmt.Sprintf("%s is %d x %d pixels; the maximum is %d pixels.", label, w, h, f.ImageMaxPixels)).
				With("width", w).With("height", h).With("max_pixels", f.ImageMaxPixels)
		}
	}
	img, ok := s.Engine.Decode(payload, f.ImageMaxSide)
	if !ok {
		return nil, InvalidUpload(label + " could not be decoded as an image.")
	}
	return img, nil
}

func allows(list []string, kind string) bool {
	for _, a := range list {
		if a == "*" || equalFold(a, kind) {
			return true
		}
	}
	return false
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 32
		}
		if 'A' <= y && y <= 'Z' {
			y += 32
		}
		if x != y {
			return false
		}
	}
	return true
}

func (s *Service) embedReferences(ctx context.Context, refs []ReferenceUpload) ([]reference, []ReferenceImageReport, error) {
	var accepted []reference
	var reports []ReferenceImageReport
	for _, u := range refs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		label := fmt.Sprintf("Reference image #%d", u.Index+1)
		img, err := s.DecodeImage(u.Payload, label)
		if err != nil {
			return nil, nil, err
		}
		faces, err := s.Engine.Detect(img)
		img.Close()
		if err != nil {
			return nil, nil, err
		}
		if len(faces) == 0 {
			reports = append(reports, ReferenceImageReport{Index: u.Index, Filename: u.Filename, SkipReason: sptr("no_face_detected")})
			continue
		}
		face := faces[0]
		rep := ReferenceImageReport{Index: u.Index, Filename: u.Filename, FaceDetected: true, DetectionScore: fptr(Round(face.DetScore, 4)), BBox: bbox(face)}
		if len(faces) > 1 {
			rep.SkipReason = sptr("multiple_faces_largest_used")
		}
		reports = append(reports, rep)
		accepted = append(accepted, reference{index: u.Index, face: face})
	}
	return accepted, reports, nil
}

func sptr(v string) *string { return &v }

// referencePhase is the half shared by clip and still: embed, refuse when too few are usable,
// cohesion, warnings.
func (s *Service) referencePhase(ctx context.Context, refs []ReferenceUpload) (accepted []reference, reports []ReferenceImageReport, cohesion *float64, consistent bool, warnings []string, err error) {
	accepted, reports, err = s.embedReferences(ctx, refs)
	if err != nil {
		return
	}
	need := s.Cfg.Face.MinRefImages
	if len(accepted) < need {
		imgs := make([]ReferenceImageReport, len(reports))
		copy(imgs, reports)
		err = ReferenceFacesUnusable(fmt.Sprintf("Not enough reference photos contain a usable face (%d/%d accepted).", len(accepted), need)).
			With("accepted", len(accepted)).With("required", need).With("images", imgs)
		return
	}
	cohesion = s.applyCohesion(accepted, reports)
	consistent = cohesion == nil || *cohesion >= s.Cfg.Face.CohesionThresh
	if !consistent {
		warnings = append(warnings, fmt.Sprintf("The reference photos do not look like the same person (cohesion %.2f < %.2f).", *cohesion, s.Cfg.Face.CohesionThresh))
	}
	if len(accepted) < len(refs) {
		warnings = append(warnings, fmt.Sprintf("%d reference photo(s) were skipped; see reference.images for the reason.", len(refs)-len(accepted)))
	}
	return
}

// applyCohesion: mean pairwise similarity between accepted references, written back per image
// (similarity_to_group = mean over the other references).
func (s *Service) applyCohesion(acc []reference, reports []ReferenceImageReport) *float64 {
	n := len(acc)
	if n < 2 {
		return nil
	}
	var total float64
	by := indexReports(reports)
	for i := 0; i < n; i++ {
		var sum float64
		for j := 0; j < n; j++ {
			if i == j {
				continue
			}
			sum += dot32(acc[i].face.Embedding, acc[j].face.Embedding)
		}
		by[acc[i].index].SimilarityToGroup = fptr(Round(sum/float64(n-1), 4))
		total += sum
	}
	c := total / float64(n*(n-1))
	return &c
}

func indexReports(r []ReferenceImageReport) map[int]*ReferenceImageReport {
	m := map[int]*ReferenceImageReport{}
	for i := range r {
		m[r[i].Index] = &r[i]
	}
	return m
}

// dot32 mirrors numpy float32 matmul followed by clip to [-1, 1] and float().
func dot32(a, b []float32) float64 {
	var s float32
	for i := range a {
		s += a[i] * b[i]
	}
	return math.Max(-1, math.Min(1, float64(s)))
}

// closestFace picks the face closest to any reference (not the biggest): a bystander must not
// sink the score. Returns the face position and its similarity row.
func closestFace(faces []Face, refs []reference) (int, []float64) {
	rows := make([][]float64, len(faces))
	best, bestVal := 0, math.Inf(-1)
	for i, f := range faces {
		row := make([]float64, len(refs))
		mx := math.Inf(-1)
		for j, r := range refs {
			row[j] = dot32(f.Embedding, r.face.Embedding)
			mx = math.Max(mx, row[j])
		}
		rows[i] = row
		if mx > bestVal { // np.argmax: first maximum wins
			best, bestVal = i, mx
		}
	}
	return best, rows[best]
}

func argmax(row []float64) int {
	k := 0
	for i, v := range row {
		if v > row[k] {
			k = i
		}
	}
	return k
}

// VerifyClip is VerificationService._run.
func (s *Service) VerifyClip(ctx context.Context, refs []ReferenceUpload, videoPath string, ov Overrides, challenge *liveness.Challenge, includeBest bool) (*VerificationResponse, error) {
	started := time.Now()
	sc := s.scoring(ov)
	accepted, reports, cohesion, consistent, warnings, err := s.referencePhase(ctx, refs)
	if err != nil {
		return nil, err
	}
	maxFrames := 0
	if challenge != nil {
		maxFrames = s.Cfg.Liveness.MaxSampledFrames
	}
	sampled, err := s.Sampler.Sample(ctx, videoPath, maxFrames)
	if err != nil {
		return nil, err
	}
	defer sampled.Close()

	frameReports, simRows, multi, metrics, err := s.scoreFrames(ctx, sampled.Frames, accepted, sc)
	if err != nil {
		return nil, err
	}
	if sampled.Truncated {
		warnings = append(warnings, truncationWarning(sampled, s.Cfg.Face.MaxDecodedFrames))
	}
	if multi > 0 {
		warnings = append(warnings, fmt.Sprintf("More than one face appeared in %d sampled frame(s); the closest match was used for each frame.", multi))
	}
	s.perReferenceStats(accepted, reports, simRows)

	video, score, decision, confidence := s.decideClip(sampled, frameReports, sc, &warnings)
	if includeBest && video.BestFrame != nil {
		for _, fr := range sampled.Frames {
			if fr.Index == video.BestFrame.FrameIndex {
				if enc := s.Engine.EncodeJPEG(fr.Image, s.Cfg.Face.BestFrameSide, s.Cfg.Face.BestFrameQuality); enc != "" {
					b := *video.BestFrame
					b.ImageBase64 = &enc
					video.BestFrame = &b
				}
				break
			}
		}
	}

	var live *liveness.Outcome
	if challenge != nil {
		an := s.analyzer()
		cid := challenge.ID
		out := an.Analyze(metrics, challenge.Actions, len(frameReports), &cid)
		live = &out
		warnings = append(warnings, out.Warnings...)
		if !out.Live {
			var failed []string
			for _, a := range out.Actions {
				if !a.Performed {
					failed = append(failed, a.Action)
				}
			}
			warnings = append(warnings, "Liveness challenge failed; actions not observed: "+join(failed, ", ")+".")
			if n := s.framesLeftOut(frameReports); n > 0 {
				warnings = append(warnings, fmt.Sprintf("%d frame(s) showed a face that did not match the reference photos and were not used for the liveness check: the actions have to be performed by the person being verified, facing the camera closely enough to be recognised.", n))
			}
		}
	}
	if warnings == nil {
		warnings = []string{}
	}
	f := &s.Cfg.Face
	return &VerificationResponse{
		Passed: decision == Match && (live == nil || live.Live), Match: decision == Match, Decision: decision,
		Score: Round(score, 4), ScorePercent: Round(math.Max(0, score)*100, 2), Confidence: Round(confidence, 4),
		Thresholds: Thresholds{MatchThreshold: sc.MatchThreshold, FrameMatchThreshold: sc.FrameMatchThreshold, MinMatchRatio: sc.MinMatchRatio, InconclusiveBand: f.Band},
		Reference: ReferenceReport{Submitted: len(refs), Accepted: len(accepted), Rejected: len(refs) - len(accepted),
			Cohesion: roundPtr(cohesion, 4), Consistent: consistent, Images: reports},
		Video: video, Liveness: live, Warnings: warnings, Model: s.Engine.Name(), ProcessingMS: int(time.Since(started).Milliseconds()),
	}, nil
}

func join(a []string, sep string) string {
	out := ""
	for i, x := range a {
		if i > 0 {
			out += sep
		}
		out += x
	}
	return out
}

func roundPtr(v *float64, places int) *float64 {
	if v == nil {
		return nil
	}
	return fptr(Round(*v, places))
}

func (s *Service) analyzer() liveness.Analyzer {
	l := &s.Cfg.Liveness
	return liveness.Analyzer{T: liveness.Thresholds{MinFramesWithFace: l.MinFramesWithFace, YawDelta: l.YawDelta, PitchDelta: l.PitchDelta, BlinkRatio: l.BlinkRatio, MouthDelta: l.MouthDelta}}
}

func (s *Service) scoreFrames(ctx context.Context, frames []SampledFrame, acc []reference, sc Scoring) ([]FrameReport, [][]float64, int, []liveness.FaceMetrics, error) {
	var reports []FrameReport
	var rows [][]float64
	var metrics []liveness.FaceMetrics
	multi := 0
	for _, fr := range frames {
		if err := ctx.Err(); err != nil {
			return nil, nil, 0, nil, err
		}
		faces, err := s.Engine.Detect(fr.Image)
		if err != nil {
			return nil, nil, 0, nil, err
		}
		if len(faces) == 0 {
			reports = append(reports, FrameReport{FrameIndex: fr.Index, TimestampSeconds: fr.Timestamp})
			continue
		}
		if len(faces) > 1 {
			multi++
		}
		pos, row := closestFace(faces, acc)
		best := argmax(row)
		sim := row[best]
		matched := sim >= sc.FrameMatchThreshold
		if matched || !s.Cfg.Liveness.RequireMatchFrames {
			if m := liveness.MetricsFromKeypoints(faces[pos].Keypoints, fr.Index, fr.Timestamp); m != nil {
				metrics = append(metrics, *m)
			}
		}
		rows = append(rows, row)
		reports = append(reports, FrameReport{FrameIndex: fr.Index, TimestampSeconds: fr.Timestamp, FaceDetected: true,
			DetectionScore: fptr(Round(faces[pos].DetScore, 4)), BBox: bbox(faces[pos]), Similarity: fptr(Round(sim, 4)),
			Matched: matched, BestReferenceIndex: iptr(best)})
	}
	return reports, rows, multi, metrics, nil
}

func (s *Service) framesLeftOut(r []FrameReport) int {
	if !s.Cfg.Liveness.RequireMatchFrames {
		return 0
	}
	n := 0
	for _, f := range r {
		if f.FaceDetected && !f.Matched {
			n++
		}
	}
	return n
}

func (s *Service) perReferenceStats(acc []reference, reports []ReferenceImageReport, rows [][]float64) {
	if len(rows) == 0 {
		return
	}
	by := indexReports(reports)
	for pos, ref := range acc {
		mx, sum := math.Inf(-1), 0.0
		for _, row := range rows {
			mx = math.Max(mx, row[pos])
			sum += row[pos]
		}
		by[ref.index].BestVideoSimilarity = fptr(Round(mx, 4))
		by[ref.index].MeanVideoSimilarity = fptr(Round(sum/float64(len(rows)), 4))
	}
}

func simOf(r FrameReport) float64 {
	if r.Similarity == nil {
		return -1
	}
	return *r.Similarity
}

func (s *Service) decideClip(sv *SampledVideo, frames []FrameReport, sc Scoring, warnings *[]string) (VideoReport, float64, Decision, float64) {
	var withFace []FrameReport
	var sims []float64
	matched := 0
	var best *FrameReport
	for _, f := range frames {
		if !f.FaceDetected {
			continue
		}
		withFace = append(withFace, f)
		sims = append(sims, simOf(f))
		if f.Matched {
			matched++
		}
	}
	for i := range withFace { // max(): first of equal maxima wins
		if best == nil || simOf(withFace[i]) > simOf(*best) {
			best = &withFace[i]
		}
	}
	ratio := 0.0
	if len(withFace) > 0 {
		ratio = float64(matched) / float64(len(withFace))
	}
	score := sc.AggregateFrames(sims)
	decision := sc.DecideClip(score, len(withFace), len(frames), matched, func(w string) { *warnings = append(*warnings, w) })

	v := VideoReport{DurationSeconds: sv.Duration, TotalFrames: sv.Total, FramesSampled: len(frames), FramesWithFace: len(withFace),
		FramesMatched: matched, MatchRatio: Round(ratio, 4), Frames: frames}
	if v.Frames == nil {
		v.Frames = []FrameReport{}
	}
	if sv.FPS != nil {
		v.FPS = fptr(Round(*sv.FPS, 2))
	}
	if best != nil {
		b := *best
		v.BestFrame = &b
	}
	return v, score, decision, sc.Confidence(score, decision)
}

func truncationWarning(sv *SampledVideo, limit int) string {
	secs := ""
	if sv.FPS != nil && *sv.FPS > 0 {
		secs = fmt.Sprintf(" (about %.0fs)", float64(limit) / *sv.FPS)
	}
	return fmt.Sprintf("Only the first %d frames%s of the clip were examined: it is longer than the decode limit (FSA_MAX_DECODED_FRAMES=%d). Anything that happens after that point was never looked at.", limit, secs, limit)
}

// VerifyImage is VerificationService._run_image.
func (s *Service) VerifyImage(ctx context.Context, refs []ReferenceUpload, capture []byte, ov Overrides, includeCapture bool) (*ImageVerificationResponse, error) {
	started := time.Now()
	sc := s.scoring(ov)
	accepted, reports, cohesion, consistent, warnings, err := s.referencePhase(ctx, refs)
	if err != nil {
		return nil, err
	}
	img, err := s.DecodeImage(capture, "Capture")
	if err != nil {
		return nil, err
	}
	defer img.Close()
	faces, err := s.Engine.Detect(img)
	if err != nil {
		return nil, err
	}
	f := &s.Cfg.Face
	if len(faces) == 0 {
		return nil, NoFaceDetected("No usable face was found in the capture.").With("min_det_score", f.MinDetScore).With("min_face_pixels", f.MinFacePixels)
	}
	pos, row := closestFace(faces, accepted)
	face := faces[pos]
	if len(faces) > 1 {
		warnings = append(warnings, fmt.Sprintf("%d faces appeared in the capture; the closest match was used. Ask for a picture with nobody else in frame.", len(faces)))
	}
	bestRef := argmax(row)
	bestSim := row[bestRef]
	matchedRefs := 0
	for _, v := range row {
		if v >= sc.FrameMatchThreshold {
			matchedRefs++
		}
	}
	by := indexReports(reports)
	for p, ref := range accepted {
		by[ref.index].CaptureSimilarity = fptr(Round(row[p], 4))
	}
	score := sc.AggregateReferences(row)
	decision := sc.DecideImage(score, matchedRefs, func(w string) { warnings = append(warnings, w) })

	capRep := CaptureReport{FaceDetected: true, FacesFound: len(faces), DetectionScore: fptr(Round(face.DetScore, 4)), BBox: bbox(face),
		FacePixels: iptr(face.ShortestSide()), Similarity: fptr(Round(bestSim, 4)), Matched: bestSim >= sc.FrameMatchThreshold,
		BestReferenceIndex: iptr(bestRef), MatchedReferences: matchedRefs}
	if includeCapture {
		if enc := s.Engine.EncodeJPEG(img, f.BestFrameSide, f.BestFrameQuality); enc != "" {
			capRep.ImageBase64 = &enc
		}
	}
	if warnings == nil {
		warnings = []string{}
	}
	return &ImageVerificationResponse{
		Passed: decision == Match, Match: decision == Match, Decision: decision, Score: Round(score, 4),
		ScorePercent: Round(math.Max(0, score)*100, 2), Confidence: Round(sc.Confidence(score, decision), 4),
		Thresholds: ImageThresholds{MatchThreshold: sc.MatchThreshold, ReferenceMatchThreshold: sc.FrameMatchThreshold,
			MinReferenceMatches: sc.MinReferenceMatches, TopKReferences: sc.ImageTopKReferences, InconclusiveBand: sc.InconclusiveBand},
		Reference: ReferenceReport{Submitted: len(refs), Accepted: len(accepted), Rejected: len(refs) - len(accepted),
			Cohesion: roundPtr(cohesion, 4), Consistent: consistent, Images: reports},
		Capture: capRep, Warnings: warnings, Model: s.Engine.Name(), ProcessingMS: int(time.Since(started).Milliseconds()),
	}, nil
}

// LivenessResponse is LivenessResponse: the outcome plus processing_ms.
type LivenessResponse struct {
	liveness.Outcome
	ProcessingMS int `json:"processing_ms"`
}

// OpenAPIName: the route's response model; it embeds LivenessReport but is its own schema.
func (LivenessResponse) OpenAPIName() string { return "LivenessResponse" }

// VerifyLiveness is LivenessService._run: no reference photos, so the largest face of each frame
// is the one measured.
func (s *Service) VerifyLiveness(ctx context.Context, ch liveness.Challenge, videoPath string) (*LivenessResponse, error) {
	started := time.Now()
	sampled, err := s.Sampler.Sample(ctx, videoPath, s.Cfg.Liveness.MaxSampledFrames)
	if err != nil {
		return nil, err
	}
	defer sampled.Close()
	var metrics []liveness.FaceMetrics
	for _, fr := range sampled.Frames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		faces, err := s.Engine.Detect(fr.Image)
		if err != nil {
			return nil, err
		}
		if len(faces) == 0 {
			continue
		}
		if m := liveness.MetricsFromKeypoints(faces[0].Keypoints, fr.Index, fr.Timestamp); m != nil {
			metrics = append(metrics, *m)
		}
	}
	cid := ch.ID
	out := s.analyzer().Analyze(metrics, ch.Actions, len(sampled.Frames), &cid)
	if sampled.Truncated {
		out.Warnings = append(out.Warnings, truncationWarning(sampled, s.Cfg.Face.MaxDecodedFrames))
	}
	return &LivenessResponse{Outcome: out, ProcessingMS: int(time.Since(started).Milliseconds())}, nil
}
