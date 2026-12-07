package httpapi

import (
	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/fields"
	"github.com/esas/supports-go/internal/openapi"
)

// The operation descriptions below are the single description of each route: registration and the
// generated OpenAPI document both read from them, so they cannot drift.

func f64(v float64) *float64 { return &v }

var (
	rUnauthorized = openapi.Resp{Status: 401, Doc: "Missing or unrecognised API key"}
	rRate         = openapi.Resp{Status: 429, Doc: "Too many requests for this key"}
	rTooLarge     = openapi.Resp{Status: 413, Doc: "Upload too large"}
	rMedia        = openapi.Resp{Status: 415, Doc: "Unsupported media type"}
	rValidation   = openapi.Resp{Status: 422, Doc: "Validation Error"}
	rEngine       = openapi.Resp{Status: 503, Doc: "Face engine unavailable"}
	rBadUpload    = openapi.Resp{Status: 422, Doc: "Bad upload or no usable face", Type: openapi.T[openapi.ErrorResponse]()}
	rBadVideo     = openapi.Resp{Status: 422, Doc: "Video could not be read", Type: openapi.T[openapi.ErrorResponse]()}
)

func ok(t any) openapi.Resp {
	return openapi.Resp{Status: 200, Doc: "Successful Response", Type: reflectTypeOf(t)}
}

// refused is a documented failure answered with the service's error envelope, whatever its status.
func refused(status int, doc string) openapi.Resp {
	return openapi.Resp{Status: status, Doc: doc, Type: openapi.T[openapi.ErrorResponse]()}
}

func healthOp() openapi.Op {
	return openapi.Op{Name: "health", Method: "GET", Path: "/health", Summary: "Service health", Tags: []string{"health"},
		Responses: []openapi.Resp{ok(healthResponse{})}}
}

func faceOps() []openapi.Op {
	verifyResp := func(extra ...openapi.Resp) []openapi.Resp {
		return append([]openapi.Resp{ok(face.VerificationResponse{})}, extra...)
	}
	return []openapi.Op{
		{Name: "verify_face", Method: "POST", Path: "/face/verify", Summary: "Measure how similar the faces in a video are to 5 reference photos", Tags: []string{"face"}, Guarded: true,
			Form: []openapi.Field{
				{Name: "images", Kind: "files", Required: true}, {Name: "video", Kind: "file", Required: true},
				{Name: "match_threshold", Kind: "number", Nullable: true, Min: f64(-1), Max: f64(1)},
				{Name: "min_match_ratio", Kind: "number", Nullable: true, Min: f64(0), Max: f64(1)},
				{Name: "include_best_frame", Kind: "boolean", Default: false},
				{Name: "challenge_token", Kind: "string", Nullable: true},
			},
			Responses: verifyResp(openapi.Resp{Status: 400, Doc: "Challenge token invalid or expired"}, rUnauthorized, rTooLarge, rMedia, rBadUpload, rRate, rEngine)},
		{Name: "verify_face_image", Method: "POST", Path: "/face/verify-image", Summary: "Measure how similar one captured photo is to 5 reference photos", Tags: []string{"face"}, Guarded: true,
			Form: []openapi.Field{
				{Name: "images", Kind: "files", Required: true}, {Name: "image", Kind: "file", Required: true},
				{Name: "match_threshold", Kind: "number", Nullable: true, Min: f64(-1), Max: f64(1)},
				{Name: "include_capture", Kind: "boolean", Default: false},
			},
			Responses: []openapi.Resp{ok(face.ImageVerificationResponse{}), rUnauthorized, rTooLarge, rMedia, rBadUpload, rRate, rEngine}},
		{Name: "create_challenge", Method: "POST", Path: "/liveness/challenge", Summary: "Issue a random, signed set of actions for the person to perform", Tags: []string{"liveness"}, Guarded: true,
			Description: "Nothing is stored: the actions and the expiry are signed into the token.", JSONBody: openapi.T[challengeRequest](), BodyOptional: true,
			Responses: []openapi.Resp{ok(challengeResponse{}), {Status: 400, Doc: "No actions configured"}, rUnauthorized, rValidation, rRate}},
		{Name: "verify_liveness", Method: "POST", Path: "/liveness/verify", Summary: "Check that the recording performs the challenge actions, in order", Tags: []string{"liveness"}, Guarded: true,
			Form:      []openapi.Field{{Name: "token", Kind: "string", Required: true}, {Name: "video", Kind: "file", Required: true}},
			Responses: []openapi.Resp{ok(face.LivenessResponse{}), {Status: 400, Doc: "Token invalid or expired"}, rUnauthorized, rTooLarge, rMedia, rBadVideo, rRate, rEngine}},
	}
}

// pendingOps are routes that are registered but not implemented yet; the document says so.
func pendingSpeechOps() []openapi.Op {
	return []openapi.Op{
		{Name: "transcribe", Method: "POST", Path: "/speech/transcribe", Summary: "Transcribe a recording to text", Tags: []string{"speech"}, Guarded: true, FormEncoding: "application/x-www-form-urlencoded", FormName: "TranscribeForm", FormClosed: true, Form: []openapi.Field{{Name: "audio", Kind: "file", Required: true}, {Name: "language", Kind: "string", Nullable: true}, {Name: "include_segments", Kind: "boolean", Default: false}}, Responses: []openapi.Resp{ok(transcriptionResponse{}), rUnauthorized, rTooLarge, rMedia, {Status: 422, Doc: "Invalid audio or language", Type: openapi.T[openapi.ErrorResponse]()}, rRate, rEngine}},
		{Name: "synthesize", Method: "POST", Path: "/speech/synthesize", Summary: "Speak a text, as MP3", Tags: []string{"speech"}, Guarded: true, JSONBody: openapi.T[SynthesizeRequest](), Responses: []openapi.Resp{{Status: 200, Doc: "The speech, as MP3.", ContentType: "audio/mpeg"}, rUnauthorized, rTooLarge, {Status: 422, Doc: "Invalid text, rate, volume or voice", Type: openapi.T[openapi.ErrorResponse]()}, rRate, {Status: 502, Doc: "The speech provider failed"}, {Status: 503, Doc: "Text-to-speech disabled or unavailable"}, {Status: 504, Doc: "The speech provider timed out"}}},
		{Name: "voices", Method: "GET", Path: "/speech/voices", Summary: "The voices a caller may ask for", Tags: []string{"speech"}, Guarded: true, Responses: []openapi.Resp{ok(voicesResponse{}), rUnauthorized, rValidation, rRate, {Status: 503, Doc: "Text-to-speech unavailable"}}},
		{Name: "capabilities", Method: "GET", Path: "/speech/capabilities", Summary: "What this service accepts and returns", Tags: []string{"speech"}, Guarded: true, Responses: []openapi.Resp{ok(speechCapabilities{}), rUnauthorized, rValidation, rRate}},
		{Name: "ready", Method: "GET", Path: "/speech/ready", Summary: "Whether speech could be served right now", Tags: []string{"speech"}, Responses: []openapi.Resp{ok(speechReadiness{}), {Status: 503, Doc: "Not ready", Type: reflectTypeOf(speechReadiness{})}}},
	}
}

func ocrOps() []openapi.Op {
	return []openapi.Op{
		{Name: "extract", Method: "POST", Path: "/ocr/extract", Summary: "Read the text of a PNG or PDF document", Tags: []string{"ocr"}, Guarded: true, FormEncoding: "application/x-www-form-urlencoded", FormName: "OcrExtractForm", FormClosed: true,
			Form: []openapi.Field{
				{Name: "file", Kind: "file", Required: true, Doc: "A PNG image or a PDF. What it is is decided from its first bytes and by decoding it - not by its name and not by the Content-Type sent with it."},
				{Name: "detail", Kind: "string", Default: "line", Enum: []string{"page", "line", "word"}, Doc: "`page`: page text only (`lines` is empty). `line`: lines with text, confidence and box. `word`: the same, each line carrying its `words`."},
				{Name: "languages", Kind: "string", Nullable: true, Doc: "Tesseract language codes, comma or `+` separated. Omitted: the configured default."},
				{Name: "mode", Kind: "string", Default: "auto", Enum: []string{"auto", "native", "ocr"}, Doc: "PDF only. `auto` uses native text where sufficient and OCR otherwise; `native` uses only the text layer; `ocr` renders every page."},
				{Name: "page_from", Kind: "integer", Nullable: true, Min: f64(1), Doc: "First page, counting from 1."},
				{Name: "page_to", Kind: "integer", Nullable: true, Min: f64(1), Doc: "Last page, inclusive."},
			},
			Responses: []openapi.Resp{
				ok(ocrResponse{}),
				{Status: 401, Doc: "Missing or unrecognised API key"}, {Status: 413, Doc: "Too large"}, {Status: 415, Doc: "Not a PNG or a PDF"},
				{Status: 422, Doc: "Invalid document or request", Type: openapi.T[openapi.ErrorResponse]()}, {Status: 429, Doc: "Too many requests for this key"},
				{Status: 499, Doc: "The client disconnected"}, {Status: 500, Doc: "The OCR engine failed on this document"},
				{Status: 503, Doc: "OCR disabled or unavailable"}, {Status: 504, Doc: "The processing deadline was exceeded"},
			},
		},
		{Name: "extract_fields", Method: "POST", Path: "/ocr/extract-fields", Summary: "Read a PNG or PDF into the fields a schema asks for", Tags: []string{"ocr"}, Guarded: true,
			Description: "Stateless: the document and the schema are used for this request and forgotten.\n\nEvery value in `data` is text that was on the page, re-derived from the text `meta` cites\nfor it. A field the document does not name is `null` and `not_found`; two plausible\nreadings are `null` and `ambiguous`; the same label saying two things is `conflict`.\nNothing is defaulted or guessed.",
			FormName:    "ExtractFieldsForm", FormEncoding: "application/x-www-form-urlencoded", FormClosed: true,
			Form: []openapi.Field{
				{Name: "file", Kind: "file", Required: true, Doc: "A PNG image or a PDF, as for `/ocr/extract`."},
				{Name: "schema", Kind: "string", Required: true, Doc: "The fields wanted, as a JSON object: `{\"name\": \"string\", \"umur\": \"int\"}`, or with descriptors `{\"name\": {\"type\": \"string\", \"aliases\": [...]}}`. Nested objects and arrays are written as nested objects and one-element lists. The vocabulary is fixed and documented; anything else is refused with 422."},
				{Name: "languages", Kind: "string", Nullable: true, Doc: "As for `/ocr/extract`."},
				{Name: "options", Kind: "string", Nullable: true, Doc: "A JSON object: `evidence` (`minimal`, `standard`, `detailed`), `semantic` (`auto`, `off`, `required`), `date_order` (`dmy`, `mdy`), `number_style` (`id`, `en`), `reference_date` (`YYYY-MM-DD`)."},
				{Name: "page_from", Kind: "integer", Nullable: true, Min: f64(1)},
				{Name: "page_to", Kind: "integer", Nullable: true, Min: f64(1)},
			},
			Responses: []openapi.Resp{
				ok(fields.FieldsResponse{}),
				refused(401, "Missing or unrecognised API key"), refused(413, "Too large (upload, pages, text, output)"),
				refused(415, "Not a PNG or a PDF"),
				refused(422, "`invalid_schema` or `invalid_options` (with `details.reason` and `details.path`), an unreadable document, or a parameter outside its contract"),
				refused(429, "Too many requests for this key"), refused(499, "The client disconnected"),
				refused(500, "The OCR engine failed on this document"),
				refused(503, "OCR disabled or unavailable, `ocr_semantic_unavailable` when `semantic: required` cannot be met, or the queue is full (`busy`, `Retry-After`)"),
				refused(504, "The processing deadline was exceeded"),
			},
		},
		{Name: "capabilities", Method: "GET", Path: "/ocr/extract-fields/capabilities", Summary: "What `extract-fields` accepts, from configuration alone", Tags: []string{"ocr"}, Guarded: true,
			Responses: []openapi.Resp{
				ok(fields.FieldsCapabilities{}),
				refused(401, "Missing or unrecognised API key"), {Status: 422, Doc: "Validation Error"},
				refused(429, "Too many requests for this key"),
			},
		},
		{Name: "ready", Method: "GET", Path: "/ocr/ready", Summary: "Whether OCR could read a document right now", Tags: []string{"ocr"}, Responses: []openapi.Resp{ok(ocrReadiness{}), {Status: 503, Doc: "Not ready", Type: reflectTypeOf(ocrReadiness{})}}},
	}
}

// description is the role-dependent text of `info.description`, as the baseline composes it.
func description(cfg *config.Settings) string {
	var parts []string
	if cfg.Role.Serves(config.RoleFace) {
		parts = append(parts, faceDescription)
	}
	if cfg.Role.Serves(config.RoleSpeech) {
		parts = append(parts, speechDescription)
	}
	if cfg.Role.Serves(config.RoleOCR) {
		parts = append(parts, ocrDescription)
	}
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "\n\n"
		}
		out += p
	}
	return out
}
