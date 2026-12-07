package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/liveness"
)

// Face and Liveness handlers: ports of app/api/routes/verify.py and liveness.py. The order in
// which a request is refused is the baseline's: request-shape validation (422 detail), reference
// count, challenge token, then per-file content type, size and emptiness, then the engine.

func (s *server) faceService() *face.Service {
	return &face.Service{Engine: s.Face, Sampler: s.Sampler, Cfg: s.Settings}
}

// readImage applies ensure_content_type then read_upload to one in-memory upload.
func (s *server) checkUpload(u *upload, allowed []string, limit int64, label string) error {
	if ct := strings.ToLower(strings.TrimSpace(strings.SplitN(u.ContentType, ";", 2)[0])); ct != "" && !anyAllowed(allowed, ct) {
		return apperr.New(http.StatusUnsupportedMediaType, "unsupported_media_type", fmt.Sprintf("%s has unsupported content type '%s'.", label, ct)).
			With("filename", filenameDetail(u)).With("allowed", allowed)
	}
	if u.TooLarge {
		return apperr.PayloadTooLargeFor(fmt.Sprintf("%s exceeds the maximum size of %d bytes.", label, limit)).
			With("filename", filenameDetail(u)).With("max_bytes", limit)
	}
	if u.Size == 0 {
		return apperr.New(http.StatusUnprocessableEntity, "invalid_upload", label+" is empty.").With("filename", filenameDetail(u))
	}
	return nil
}

func anyAllowed(allowed []string, ct string) bool {
	for _, a := range allowed {
		if a == "*" || strings.EqualFold(a, ct) {
			return true
		}
	}
	return false
}

func filenameDetail(u *upload) any {
	if !u.HasFilename {
		return nil
	}
	return u.Filename
}

func (s *server) references(f *form) ([]face.ReferenceUpload, error) {
	fc := &s.Settings.Face
	var out []face.ReferenceUpload
	for i, u := range f.Files["images"] {
		label := fmt.Sprintf("Reference image #%d", i+1)
		if err := s.checkUpload(u, fc.ImageTypes, fc.MaxImageBytes, label); err != nil {
			return nil, err
		}
		ru := face.ReferenceUpload{Index: i, Payload: u.Data}
		if u.HasFilename {
			name := u.Filename
			ru.Filename = &name
		}
		out = append(out, ru)
	}
	return out, nil
}

func (s *server) ensureImageCount(n int) error {
	fc := &s.Settings.Face
	if fc.MinRefImages <= n && n <= fc.MaxRefImages {
		return nil
	}
	expected := fmt.Sprintf("between %d and %d", fc.MinRefImages, fc.MaxRefImages)
	if fc.MinRefImages == fc.MaxRefImages {
		expected = fmt.Sprintf("exactly %d", fc.MinRefImages)
	}
	return apperr.New(http.StatusUnprocessableEntity, "invalid_upload", fmt.Sprintf("Expected %s reference images, got %d.", expected, n)).
		With("received", n).With("min", fc.MinRefImages).With("max", fc.MaxRefImages)
}

func (s *server) verifyFace(w http.ResponseWriter, r *http.Request) {
	fc := &s.Settings.Face
	f, err := parseForm(r, map[string]int64{"images": fc.MaxImageBytes}, map[string]int64{"video": fc.MaxVideoBytes}, "")
	if err != nil {
		writeError(w, err)
		return
	}
	defer f.cleanup()

	var verrs []fieldError
	if len(f.Files["images"]) == 0 {
		verrs = append(verrs, missing("images"))
	}
	if len(f.Files["video"]) == 0 {
		verrs = append(verrs, missing("video"))
	}
	mt, e1 := optFloat(f, "match_threshold", -1, 1)
	mr, e2 := optFloat(f, "min_match_ratio", 0, 1)
	best, e3 := boolField(f, "include_best_frame", false)
	for _, e := range []*fieldError{e1, e2, e3} {
		if e != nil {
			verrs = append(verrs, *e)
		}
	}
	if len(verrs) > 0 {
		writeValidation(w, verrs)
		return
	}

	if err := s.ensureImageCount(len(f.Files["images"])); err != nil {
		writeError(w, err)
		return
	}
	var challenge *liveness.Challenge
	if tok, ok := f.Fields["challenge_token"]; ok {
		if tok == "" {
			writeError(w, apperr.New(400, "invalid_challenge", "The challenge token is empty. Send the token from /liveness/challenge, or leave the field out for a check without liveness."))
			return
		}
		c, err := s.Challenges.Verify(tok)
		if err != nil {
			writeError(w, err)
			return
		}
		challenge = &c
	}
	refs, err := s.references(f)
	if err != nil {
		writeError(w, err)
		return
	}
	video := last(f.Files["video"])
	if err := s.checkUpload(video, fc.VideoTypes, fc.MaxVideoBytes, "Video"); err != nil {
		writeError(w, err)
		return
	}

	release, err := s.faceGate.Acquire(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	defer release()
	if challenge != nil {
		if err := s.Challenges.Spend(*challenge); err != nil {
			writeError(w, err)
			return
		}
	}
	res, err := s.faceService().VerifyClip(r.Context(), refs, video.Path, face.Overrides{MatchThreshold: mt, MinMatchRatio: mr}, challenge, best)
	release() // the slot is for inference, not for a slow reader
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) verifyFaceImage(w http.ResponseWriter, r *http.Request) {
	fc := &s.Settings.Face
	f, err := parseForm(r, map[string]int64{"images": fc.MaxImageBytes, "image": fc.MaxImageBytes}, nil, "")
	if err != nil {
		writeError(w, err)
		return
	}
	defer f.cleanup()
	var verrs []fieldError
	if len(f.Files["images"]) == 0 {
		verrs = append(verrs, missing("images"))
	}
	if len(f.Files["image"]) == 0 {
		verrs = append(verrs, missing("image"))
	}
	mt, e1 := optFloat(f, "match_threshold", -1, 1)
	incl, e2 := boolField(f, "include_capture", false)
	for _, e := range []*fieldError{e1, e2} {
		if e != nil {
			verrs = append(verrs, *e)
		}
	}
	if len(verrs) > 0 {
		writeValidation(w, verrs)
		return
	}
	if err := s.ensureImageCount(len(f.Files["images"])); err != nil {
		writeError(w, err)
		return
	}
	refs, err := s.references(f)
	if err != nil {
		writeError(w, err)
		return
	}
	capture := last(f.Files["image"])
	if err := s.checkUpload(capture, fc.ImageTypes, fc.MaxImageBytes, "Capture"); err != nil {
		writeError(w, err)
		return
	}
	release, err := s.faceGate.Acquire(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	defer release()
	res, err := s.faceService().VerifyImage(r.Context(), refs, capture.Data, face.Overrides{MatchThreshold: mt}, incl)
	release() // the slot is for inference, not for a slow reader
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type challengeAction struct {
	Action      string `json:"action"`
	Instruction string `json:"instruction"`
}

type challengeResponse struct {
	ChallengeID string            `json:"challenge_id"`
	Token       string            `json:"token"`
	Actions     []challengeAction `json:"actions"`
	IssuedAt    int64             `json:"issued_at"`
	ExpiresAt   int64             `json:"expires_at"`
	TTLSeconds  int64             `json:"ttl_seconds"`
}

func (s *server) livenessChallenge(w http.ResponseWriter, r *http.Request) {
	count := 0
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if len(strings.TrimSpace(string(body))) > 0 {
		var req struct {
			ActionCount json.RawMessage `json:"action_count"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeValidation(w, []fieldError{{Type: "json_invalid", Loc: []any{"body"}, Msg: "JSON decode error", Input: nil}})
			return
		}
		if raw := strings.TrimSpace(string(req.ActionCount)); raw != "" && raw != "null" {
			n, fe := pydanticInt(raw, []any{"body", "action_count"})
			if fe == nil && n < 1 {
				fe = &fieldError{Type: "greater_than_equal", Loc: []any{"body", "action_count"}, Msg: "Input should be greater than or equal to 1", Input: json.RawMessage(raw), Ctx: map[string]any{"ge": 1}}
			}
			if fe == nil && n > 6 {
				fe = &fieldError{Type: "less_than_equal", Loc: []any{"body", "action_count"}, Msg: "Input should be less than or equal to 6", Input: json.RawMessage(raw), Ctx: map[string]any{"le": 6}}
			}
			if fe != nil {
				writeValidation(w, []fieldError{*fe})
				return
			}
			count = n
		}
	}
	c, token, err := s.Challenges.Issue(count)
	if err != nil {
		writeError(w, err)
		return
	}
	resp := challengeResponse{ChallengeID: c.ID, Token: token, IssuedAt: c.IssuedAt, ExpiresAt: c.ExpiresAt, Actions: []challengeAction{}}
	for _, a := range c.Actions {
		resp.Actions = append(resp.Actions, challengeAction{Action: a, Instruction: liveness.ActionCatalogue[a]})
	}
	resp.TTLSeconds = max(0, c.ExpiresAt-time.Now().Unix())
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) livenessVerify(w http.ResponseWriter, r *http.Request) {
	fc := &s.Settings.Face
	f, err := parseForm(r, nil, map[string]int64{"video": fc.MaxVideoBytes}, "")
	if err != nil {
		writeError(w, err)
		return
	}
	defer f.cleanup()
	var verrs []fieldError
	token, hasToken := f.Fields["token"]
	if !hasToken || token == "" {
		verrs = append(verrs, missing("token"))
	}
	if len(f.Files["video"]) == 0 {
		verrs = append(verrs, missing("video"))
	}
	if len(verrs) > 0 {
		writeValidation(w, verrs)
		return
	}
	started := time.Now()
	ch, err := s.Challenges.Verify(token)
	if err != nil {
		writeError(w, err)
		return
	}
	video := last(f.Files["video"])
	if err := s.checkUpload(video, fc.VideoTypes, fc.MaxVideoBytes, "Video"); err != nil {
		writeError(w, err)
		return
	}
	release, err := s.faceGate.Acquire(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	defer release()
	if err := s.Challenges.Spend(ch); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.faceService().VerifyLiveness(r.Context(), ch, video.Path)
	release() // the slot is for inference, not for a slow reader
	if err != nil {
		writeError(w, err)
		return
	}
	res.ProcessingMS = int(time.Since(started).Milliseconds())
	writeJSON(w, http.StatusOK, res)
}

// last is the value FastAPI binds to a single-file parameter when the field is repeated: the last one.
func last(us []*upload) *upload { return us[len(us)-1] }

// pydanticInt mirrors pydantic v2 lax `int` parsing of one JSON value: an integer, an integral float
// (2.0), or a numeric string ("2") are accepted; everything else is refused with pydantic's own type and text.
func pydanticInt(raw string, loc []any) (int, *fieldError) {
	in := json.RawMessage(raw)
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return 0, &fieldError{Type: "int_type", Loc: loc, Msg: "Input should be a valid integer", Input: in}
	}
	switch x := v.(type) {
	case bool: // pydantic lax mode reads true/false as 1/0
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		if x != math.Trunc(x) || math.IsInf(x, 0) {
			return 0, &fieldError{Type: "int_from_float", Loc: loc, Msg: "Input should be a valid integer, got a number with a fractional part", Input: in}
		}
		return int(x), nil
	case string:
		t := strings.TrimSpace(x)
		if n, err := strconv.Atoi(t); err == nil {
			return n, nil
		}
		if f, err := strconv.ParseFloat(t, 64); err == nil && f == math.Trunc(f) && !math.IsInf(f, 0) {
			return int(f), nil
		}
		return 0, &fieldError{Type: "int_parsing", Loc: loc, Msg: "Input should be a valid integer, unable to parse string as an integer", Input: in}
	}
	return 0, &fieldError{Type: "int_type", Loc: loc, Msg: "Input should be a valid integer", Input: in}
}
