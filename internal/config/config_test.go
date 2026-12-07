package config

import (
	"strings"
	"testing"
)

func env(m map[string]string) lookup {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestRoleDefaultsToFaceAndRejectsUnknown(t *testing.T) {
	s, err := LoadFrom(env(nil), "")
	if err != nil || s.Role != RoleFace || s.ListenAddr != "127.0.0.1:8001" {
		t.Fatalf("default role: %v %+v", err, s)
	}
	if _, err := LoadFrom(env(nil), "bogus"); err == nil {
		t.Fatal("bogus role must fail")
	}
}

// Values for a workload this role does not serve may be wrong without stopping the boot.
func TestOffRoleValuesCannotStopBoot(t *testing.T) {
	e := env(map[string]string{"FSA_STT_BEAM_SIZE": "abc", "FSA_OCR_MAX_PDF_PAGES": "0", "FSA_TTS_VOICE_ALIASES": "{"})
	if _, err := LoadFrom(e, "face"); err != nil {
		t.Fatalf("face must ignore speech/ocr typos: %v", err)
	}
	if _, err := LoadFrom(e, "speech"); err == nil {
		t.Fatal("speech must reject its own typos")
	}
	if _, err := LoadFrom(e, "ocr"); err == nil {
		t.Fatal("ocr must reject its own bad limits")
	}
}

func TestChallengeSecretIsOptionalLikePython(t *testing.T) {
	s, err := LoadFrom(env(nil), "face")
	if err != nil || s.Liveness.SecretSet {
		t.Fatalf("unset secret must boot (Python generates a random one): %v", err)
	}
}

func TestSecretsNeverInErrorsOrFormatting(t *testing.T) {
	_, err := LoadFrom(env(map[string]string{"FSA_API_KEYS": "[laravel:SUPERSECRET"}), "ocr")
	if err == nil || strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("error must exist and not leak key: %v", err)
	}
	_, err = LoadFrom(env(map[string]string{"FSA_API_KEYS": "a:SUPERSECRET,a:SUPERSECRET2"}), "ocr")
	if err == nil || strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("duplicate label error must not leak keys: %v", err)
	}
	if got := Secret("SUPERSECRET").String(); strings.Contains(got, "SUPERSECRET") {
		t.Fatal("secret must be redacted")
	}
}

func TestAPIKeyParsingMatchesPython(t *testing.T) {
	keys, malformed, err := ParseAPIKeys("bare, laravel:k1, :k2, empty:, ,second")
	if err != nil {
		t.Fatal(err)
	}
	want := []APIKey{{"default", "bare"}, {"laravel", "k1"}, {"key-2", "k2"}, {"default-4", "second"}}
	if len(keys) != len(want) {
		t.Fatalf("keys: %+v", keys)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys[%d]=%+v want %+v", i, keys[i], want[i])
		}
	}
	if len(malformed) != 1 || malformed[0] != "entry #4" { // by position, unlike the baseline's label
		t.Fatalf("malformed: %v", malformed)
	}
	keys, _, err = ParseAPIKeys(`["a:1","b:2"]`)
	if err != nil || len(keys) != 2 {
		t.Fatalf("json list: %v %v", keys, err)
	}
}

// The baseline's effective Face numbers under the default provider (FACE_OPENCV_DEFAULTS), not the
// PRD's legacy 0.38 prose.
func TestFaceDefaultsMatchOpenCVProvider(t *testing.T) {
	s, err := LoadFrom(env(nil), "face")
	if err != nil {
		t.Fatal(err)
	}
	f := s.Face
	if f.MatchThreshold != 0.35 || f.FrameThreshold != 0.35 || f.Band != 0.02 || f.MinMatchFloor != 0.285 ||
		f.MinMatchRatio != 0.6 || f.TopKRatio != 0.3 || f.TopKMinFrames != 3 || f.MinFramesFace != 3 || f.MinDetScore != 0.85 {
		t.Fatalf("face defaults drifted: %+v", f)
	}
	if len(s.Liveness.Actions) != 4 || s.Liveness.TTL.Seconds() != 120 {
		t.Fatalf("liveness defaults: %+v", s.Liveness)
	}
	// An explicit match threshold carries the frame threshold with it.
	s, _ = LoadFrom(env(map[string]string{"FSA_MATCH_THRESHOLD": "0.38"}), "face")
	if s.Face.FrameThreshold != 0.38 {
		t.Fatalf("frame threshold must follow explicit match threshold, got %v", s.Face.FrameThreshold)
	}
}

func TestLandmarkActionsRefusedUnderOpenCV(t *testing.T) {
	if _, err := LoadFrom(env(map[string]string{"FSA_CHALLENGE_ACTIONS": "turn_left,blink"}), "face"); err == nil {
		t.Fatal("blink must be refused for the OpenCV provider")
	}
}

func TestOCRProfileFillsOnlyUnsetValues(t *testing.T) {
	m := map[string]string{"FSA_OCR_PROFILE": "low_resource", "FSA_OCR_MAX_PDF_PAGES": "7"}
	s, err := LoadFrom(env(m), "ocr")
	if err != nil {
		t.Fatal(err)
	}
	o := s.OCR
	if o.MaxPDFPages != 7 || o.MaxOCRPages != 5 || !o.SingleSlot || o.Gate.MaxConcurrent != 1 || o.MaxUploadBytes != 8<<20 {
		t.Fatalf("profile: %+v", o)
	}
	if got := OCRProfileOverrides(env(m)); len(got) != 1 || got[0] != "FSA_OCR_MAX_PDF_PAGES" {
		t.Fatalf("overrides: %v", got)
	}
	if _, err := LoadFrom(env(map[string]string{"FSA_OCR_PROFILE": "low_resource"}), "all"); err == nil {
		t.Fatal("low_resource must refuse the all role")
	}
}

func TestSpeechDefaultsAndValidation(t *testing.T) {
	s, err := LoadFrom(env(nil), "speech")
	if err != nil || s.STT.Enabled || s.TTS.Enabled || s.TTS.Provider != "offline" || s.TTS.DefaultVoice != "default" || len(s.TTS.Aliases) != 5 {
		t.Fatalf("speech defaults: %v %+v", err, s.TTS)
	}
	if _, err := LoadFrom(env(map[string]string{"FSA_TTS_DEFAULT_RATE": "+999%"}), "speech"); err == nil {
		t.Fatal("out-of-range prosody must fail")
	}
	if _, err := LoadFrom(env(map[string]string{"FSA_TTS_DEFAULT_VOICE": "nope"}), "speech"); err == nil {
		t.Fatal("unknown default voice must fail")
	}
}

func TestOfflineTTSConfigExplicit(t *testing.T) {
	s, err := LoadFrom(env(map[string]string{
		"FSA_TTS_ENABLED":           "true",
		"FSA_TTS_PROVIDER":          "offline",
		"FSA_TTS_OFFLINE_MODEL_DIR": "/opt/models/tts",
		"FSA_TTS_OFFLINE_COMMAND":   "/opt/bin/fsa-tts-helper",
		"FSA_TTS_OFFLINE_THREADS":   "2",
	}), "speech")
	if err != nil {
		t.Fatalf("offline tts config failed: %v", err)
	}
	if s.TTS.Provider != "offline" || s.TTS.OfflineModelDir != "/opt/models/tts" ||
		s.TTS.OfflineCommand != "/opt/bin/fsa-tts-helper" || s.TTS.OfflineThreads != 2 {
		t.Fatalf("unexpected offline tts config: %+v", s.TTS)
	}
	if len(s.TTS.Aliases) != 5 {
		t.Fatalf("expected 5 default offline aliases (the baseline's three ids + en), got %d: %+v", len(s.TTS.Aliases), s.TTS.Aliases)
	}
	var hasID, hasEN bool
	for _, a := range s.TTS.Aliases {
		if strings.HasPrefix(a.Language, "id") {
			hasID = true
		}
		if strings.HasPrefix(a.Language, "en") {
			hasEN = true
		}
	}
	if !hasID || !hasEN {
		t.Fatalf("offline default aliases must cover both id and en: %+v", s.TTS.Aliases)
	}
	if _, err := LoadFrom(env(map[string]string{
		"FSA_TTS_PROVIDER":        "offline",
		"FSA_TTS_OFFLINE_THREADS": "-1",
	}), "speech"); err == nil {
		t.Fatal("negative offline threads must fail")
	}
	if _, err := LoadFrom(env(map[string]string{
		"FSA_TTS_PROVIDER":     "offline",
		"FSA_TTS_DEFAULT_RATE": "-80%",
	}), "speech"); err == nil {
		t.Fatal("rate below -50% must fail for offline provider")
	}
}
