package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/speech"
)

type transcriptionResponse struct {
	Text                string              `json:"text"`
	DurationSeconds     float64             `json:"duration_seconds"`
	Language            *string             `json:"language" oa:"optional"`
	LanguageProbability *float64            `json:"language_probability" oa:"optional"`
	Segments            []transcriptSegment `json:"segments" oa:"optional"`
	ProcessingMS        int                 `json:"processing_ms"`
}

func (transcriptionResponse) OpenAPIName() string { return "TranscriptionResponse" }

type SynthesizeRequest struct {
	Text   string  `json:"text"`
	Voice  *string `json:"voice"`
	Rate   *string `json:"rate"`
	Volume *string `json:"volume"`
}

func (SynthesizeRequest) OpenAPIName() string { return "SynthesizeRequest" }

func (SynthesizeRequest) OpenAPISchema() map[string]any {
	return map[string]any{
		"type": "object", "title": "SynthesizeRequest", "additionalProperties": false,
		"required": []string{"text"}, "properties": map[string]any{
			"text":   map[string]any{"type": "string"},
			"voice":  map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
			"rate":   map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
			"volume": map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
		},
	}
}

type transcriptSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

func (transcriptSegment) OpenAPIName() string { return "TranscriptSegmentReport" }

type speechCapabilities struct {
	STT sttCapabilities `json:"stt"`
	TTS ttsCapabilities `json:"tts"`
}

func (speechCapabilities) OpenAPIName() string { return "SpeechCapabilitiesResponse" }

type sttCapabilities struct {
	Enabled             bool     `json:"enabled"`
	Provider            string   `json:"provider"`
	Model               string   `json:"model"`
	SupportedContainers []string `json:"supported_containers"`
	AllowedContentTypes []string `json:"allowed_content_types"`
	MaxAudioBytes       int64    `json:"max_audio_bytes"`
	MaxAudioSeconds     float64  `json:"max_audio_seconds"`
	DefaultLanguage     *string  `json:"default_language" oa:"required"`
	AllowedLanguages    []string `json:"allowed_languages"`
}

func (sttCapabilities) OpenAPIName() string { return "SttCapabilities" }

type percentRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (percentRange) OpenAPIName() string { return "PercentRange" }

type ttsCapabilities struct {
	Enabled        bool         `json:"enabled"`
	Provider       string       `json:"provider"`
	MediaType      string       `json:"media_type"`
	DefaultVoice   string       `json:"default_voice"`
	Voices         []string     `json:"voices"`
	MaxTextChars   int          `json:"max_text_chars"`
	Rate           percentRange `json:"rate"`
	Volume         percentRange `json:"volume"`
	TimeoutSeconds float64      `json:"timeout_seconds"`
}

func (ttsCapabilities) OpenAPIName() string { return "TtsCapabilities" }

type voiceReport struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Language string `json:"language"`
	Gender   string `json:"gender"`
}

func (voiceReport) OpenAPIName() string { return "VoiceReport" }

type voicesResponse struct {
	DefaultVoice string        `json:"default_voice"`
	Voices       []voiceReport `json:"voices"`
}

func (voicesResponse) OpenAPIName() string { return "VoicesResponse" }

// languageCodeRE is app/services/speech/stt.py LANGUAGE_CODE.
var languageCodeRE = regexp.MustCompile(`^[a-z]{2,3}$`)

// transcribe follows the baseline's order: disabled, form, language, declared type, size,
// then - holding the STT slot - decode, engine, and what may be said about the answer.
func (s *server) transcribe(w http.ResponseWriter, r *http.Request) {
	cfg := &s.Settings.STT
	if s.STT == nil || !cfg.Enabled {
		writeError(w, apperr.New(http.StatusServiceUnavailable, "stt_disabled", "Speech-to-text is disabled on this service."))
		return
	}
	// Streamed to disk, never held in memory.
	f, err := parseForm(r, nil, map[string]int64{"audio": cfg.MaxAudioBytes}, "")
	if err != nil {
		writeError(w, err)
		return
	}
	defer f.cleanup()
	audio, include, invalid, err := transcribeForm(f)
	if err != nil {
		writeError(w, err)
		return
	}
	if len(invalid) > 0 {
		writeValidation(w, invalid)
		return
	}

	language := strings.ToLower(strings.TrimSpace(f.Fields["language"]))
	if language != "" && !languageCodeRE.MatchString(language) {
		writeError(w, apperr.InvalidRequest("language must be an ISO 639 code such as 'id' or 'en'.").With("field", "language"))
		return
	}
	if language == "" {
		language = cfg.DefaultLang
	}
	if err := ensureLanguageAllowed(cfg, language); err != nil {
		writeError(w, err)
		return
	}
	if err := s.checkUpload(audio, cfg.AudioTypes, cfg.MaxAudioBytes, "Audio"); err != nil {
		writeError(w, err)
		return
	}
	// No suffix: FFmpeg takes a file name's extension as a hint about what is in it.
	if bare := strings.TrimSuffix(audio.Path, ".bin"); os.Rename(audio.Path, bare) == nil {
		audio.Path = bare
	}

	started := time.Now()
	release, err := s.sttGate.Acquire(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	defer release()
	// A helper that stopped answering must not hold the slot for ever.
	ctx, cancel := context.WithTimeout(r.Context(), cfg.Deadline)
	defer cancel()
	tr, err := s.STT.Transcribe(ctx, audio.Path, language, include)
	release()
	if errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
		writeError(w, apperr.New(http.StatusGatewayTimeout, "speech_timeout", "Transcription took too long and was stopped."))
		return
	}
	if err != nil {
		writeError(w, speechError(err))
		return
	}
	// Nothing was asked for, so nothing was checked before inference. The allow-list still
	// means what it says about what comes back.
	if language == "" && tr.Language != nil {
		if err := ensureLanguageAllowed(cfg, *tr.Language); err != nil {
			writeError(w, err)
			return
		}
	}
	resp := transcriptionResponse{Text: tr.Text, DurationSeconds: tr.Duration, Language: tr.Language, LanguageProbability: tr.LanguageP, Segments: []transcriptSegment{}, ProcessingMS: int(time.Since(started).Milliseconds())}
	if include {
		for _, seg := range tr.Segments {
			resp.Segments = append(resp.Segments, transcriptSegment{Start: seg.Start, End: seg.End, Text: seg.Text})
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// transcribeForm is the baseline's TranscribeForm (extra="forbid"): errors are collected in
// field order - audio, include_segments, then whatever should not be there.
func transcribeForm(f *form) (audio *upload, include bool, invalid []fieldError, err error) {
	rawInclude, sentInclude := f.Fields["include_segments"]
	var text *string // "audio" sent as a text field
	if files := f.Files["audio"]; len(files) > 0 {
		audio = last(files)
		if audio.NotFile {
			if audio.TooLarge || audio.Size > maxFieldBytes {
				return nil, false, nil, &detailError{Status: http.StatusBadRequest, Msg: "Part exceeded maximum size of 1024KB."}
			}
			b, err := os.ReadFile(audio.Path)
			if err != nil {
				return nil, false, nil, apperr.Internal()
			}
			v := string(b)
			text = &v
		}
	} else if v, ok := f.Fields["audio"]; ok { // urlencoded
		text = &v
	}
	switch {
	case text != nil:
		invalid = append(invalid, fieldError{Type: "value_error", Loc: []any{"body", "audio"},
			Msg: "Value error, Expected UploadFile, received: <class 'str'>", Input: *text, Ctx: map[string]any{"error": map[string]any{}}})
	case audio == nil:
		sent := map[string]any{"include_segments": false}
		for name, v := range f.Fields {
			sent[name] = v
		}
		e := missing("audio")
		e.Input = sent
		invalid = append(invalid, e)
	}
	// A file where text belongs. The baseline echoes its file object here; the name is enough.
	asFile := func(name, kind, msg string) bool {
		filename, ok := f.Strays[name]
		if ok {
			invalid = append(invalid, fieldError{Type: kind, Loc: []any{"body", name}, Msg: msg, Input: map[string]any{"filename": filename}})
		}
		return ok
	}
	asFile("language", "string_type", "Input should be a valid string")
	if !asFile("include_segments", "bool_type", "Input should be a valid boolean") && sentInclude {
		switch strings.ToLower(rawInclude) { // pydantic does not trim
		case "1", "on", "t", "true", "y", "yes":
			include = true
		case "0", "off", "f", "false", "n", "no":
		default:
			invalid = append(invalid, fieldError{Type: "bool_parsing", Loc: []any{"body", "include_segments"},
				Msg: "Input should be a valid boolean, unable to interpret input", Input: rawInclude})
		}
	}
	for _, name := range f.Order {
		if name == "audio" || name == "language" || name == "include_segments" {
			continue
		}
		var input any
		if v, ok := f.Fields[name]; ok {
			input = v
		} else if filename, ok := f.Strays[name]; ok {
			input = map[string]any{"filename": filename}
		}
		invalid = append(invalid, fieldError{Type: "extra_forbidden", Loc: []any{"body", name}, Msg: "Extra inputs are not permitted", Input: input})
	}
	return audio, include, invalid, nil
}

func ensureLanguageAllowed(cfg *config.STTSettings, language string) error {
	if language == "" || len(cfg.AllowedLangs) == 0 || slices.Contains(cfg.AllowedLangs, language) {
		return nil
	}
	return apperr.New(http.StatusUnprocessableEntity, "language_not_supported",
		"Language '"+language+"' is not supported by this service.").With("language", language).With("allowed", cfg.AllowedLangs)
}

// synthesizeRoute reads the body before the key is looked at, as the baseline does.
func (s *server) synthesizeRoute() http.HandlerFunc {
	// Ours: the baseline takes a body of any size and then counts the characters.
	limit := max(int64(s.Settings.TTS.MaxTextChars)*6+64<<10, 1<<20)
	return func(w http.ResponseWriter, r *http.Request) {
		body, ok := readJSONRequest(w, r, limit)
		if !ok {
			return
		}
		s.guarded(0, func(w http.ResponseWriter, r *http.Request) { s.synthesize(w, r, body) })(w, r)
	}
}

// synthesizeForm is SynthesizeRequest (extra="forbid"): errors in field order, then what should
// not be there in the order it was sent.
func synthesizeForm(body jsonBody) (req SynthesizeRequest, invalid []fieldError) {
	if !body.present {
		return req, []fieldError{{Type: "missing", Loc: []any{"body"}, Msg: "Field required", Input: nil}}
	}
	object, ok := body.value.(*jsonObject)
	if !ok {
		return req, []fieldError{{Type: "model_attributes_type", Loc: []any{"body"},
			Msg: "Input should be a valid dictionary or object to extract fields from", Input: body.value}}
	}
	text := func(name string, optional bool) *string {
		value, sent := object.values[name]
		switch v := value.(type) {
		case string:
			return &v
		case nil:
			if optional {
				return nil
			}
		}
		if !sent {
			invalid = append(invalid, fieldError{Type: "missing", Loc: []any{"body", name}, Msg: "Field required", Input: object})
		} else {
			invalid = append(invalid, fieldError{Type: "string_type", Loc: []any{"body", name}, Msg: "Input should be a valid string", Input: value})
		}
		return nil
	}
	if v := text("text", false); v != nil {
		req.Text = *v
	}
	req.Voice, req.Rate, req.Volume = text("voice", true), text("rate", true), text("volume", true)
	for _, name := range object.keys {
		if name != "text" && name != "voice" && name != "rate" && name != "volume" {
			invalid = append(invalid, fieldError{Type: "extra_forbidden", Loc: []any{"body", name}, Msg: "Extra inputs are not permitted", Input: object.values[name]})
		}
	}
	return req, invalid
}

func (s *server) synthesize(w http.ResponseWriter, r *http.Request, body jsonBody) {
	if s.TTS == nil || !s.Settings.TTS.Enabled {
		writeError(w, ttsDisabled())
		return
	}
	req, invalid := synthesizeForm(body)
	if len(invalid) > 0 {
		writeValidation(w, invalid)
		return
	}
	prepared, err := speech.PrepareSynthesis(&s.Settings.TTS, req.Text, req.Voice, req.Rate, req.Volume)
	if err != nil {
		writeError(w, err)
		return
	}
	release, err := s.ttsGate.Acquire(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	defer release()
	audio, cause, err := speech.CollectSynthesis(r.Context(), s.TTS, &s.Settings.TTS, prepared)
	release() // the slot is for the provider, not for a slow reader
	if err != nil {
		if cause != nil {
			s.Log.Warn("TTS provider failed", "provider", s.Settings.TTS.Provider, "error", cause)
		}
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Content-Disposition", `inline; filename="speech.mp3"`)
	w.Header().Set("X-Speech-Voice", prepared.Alias)
	w.Header().Set("Content-Length", fmt.Sprint(len(audio)))
	send(w, http.StatusOK, audio)
}

func ttsDisabled() error {
	return apperr.New(http.StatusServiceUnavailable, "tts_disabled", "Text-to-speech is disabled on this service.")
}

func (s *server) speechVoices(w http.ResponseWriter, r *http.Request) {
	if !s.Settings.TTS.Enabled {
		writeError(w, ttsDisabled())
		return
	}
	if s.TTS == nil {
		writeError(w, ttsDisabled())
		return
	}
	out := voicesResponse{DefaultVoice: s.Settings.TTS.DefaultVoice, Voices: []voiceReport{}}
	for _, v := range s.Settings.TTS.Aliases {
		out.Voices = append(out.Voices, voiceReport{ID: v.ID, Label: v.Label, Language: v.Language, Gender: v.Gender})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) speechCapabilities(w http.ResponseWriter, r *http.Request) {
	var lang *string
	if s.Settings.STT.DefaultLang != "" {
		v := s.Settings.STT.DefaultLang
		lang = &v
	}
	voices := []string{}
	for _, v := range s.Settings.TTS.Aliases {
		voices = append(voices, v.ID)
	}
	rateMin, rateMax := speech.TTSRateRange(s.Settings.TTS.Provider)
	volMin, volMax := speech.TTSVolumeRange(s.Settings.TTS.Provider)
	writeJSON(w, http.StatusOK, speechCapabilities{STT: sttCapabilities{Enabled: s.Settings.STT.Enabled, Provider: s.Settings.STT.Provider, Model: s.Settings.STT.Model, SupportedContainers: speech.SupportedContainers(), AllowedContentTypes: s.Settings.STT.AudioTypes, MaxAudioBytes: s.Settings.STT.MaxAudioBytes, MaxAudioSeconds: s.Settings.STT.MaxAudioSecond, DefaultLanguage: lang, AllowedLanguages: append([]string{}, s.Settings.STT.AllowedLangs...)}, TTS: ttsCapabilities{Enabled: s.Settings.TTS.Enabled, Provider: s.Settings.TTS.Provider, MediaType: "audio/mpeg", DefaultVoice: s.Settings.TTS.DefaultVoice, Voices: voices, MaxTextChars: s.Settings.TTS.MaxTextChars, Rate: percentRange{rateMin, rateMax}, Volume: percentRange{volMin, volMax}, TimeoutSeconds: s.Settings.TTS.Timeout.Seconds()}})
}

// speechError words what transcription returns: its refusals arrive already worded
// (*apperr.Error); what is left is the deadline, the client leaving, and the unexpected.
func speechError(err error) error {
	if _, ok := apperr.As(err); ok {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return apperr.New(http.StatusGatewayTimeout, "speech_provider_timeout", "The speech provider timed out.")
	}
	if errors.Is(err, context.Canceled) {
		return apperr.ClientDisconnected()
	}
	return apperr.Internal()
}
