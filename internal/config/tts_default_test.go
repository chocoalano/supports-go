package config

import (
	"strings"
	"testing"
	"time"
)

// Speech output runs on this host: a paid service is not an option. The offline model keeps
// the baseline's voice ids and labels.
func TestTTSDefaultsToTheOfflineModel(t *testing.T) {
	load := func(env map[string]string) *Settings {
		t.Helper()
		s, err := LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "speech")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := load(map[string]string{"FSA_API_KEYS": "t:s", "FSA_TTS_ENABLED": "true"})
	if s.TTS.Provider != "offline" {
		t.Fatalf("provider = %q", s.TTS.Provider)
	}
	want := []VoiceAlias{
		{"default", "supertonic-m1-id", "Bahasa Indonesia - Default", "id-ID", "male"},
		{"id_male", "supertonic-m1-id", "Bahasa Indonesia - Pria", "id-ID", "male"},
		{"id_female", "supertonic-f3-id", "Bahasa Indonesia - Wanita", "id-ID", "female"},
		{"en_female", "supertonic-f3-en", "English (US) - Female", "en-US", "female"},
		{"en_male", "supertonic-m1-en", "English (US) - Male", "en-US", "male"},
	}
	if len(s.TTS.Aliases) != len(want) {
		t.Fatalf("aliases = %+v", s.TTS.Aliases)
	}
	for i := range want {
		if s.TTS.Aliases[i] != want[i] {
			t.Errorf("alias %d = %+v, want %+v", i, s.TTS.Aliases[i], want[i])
		}
	}
	// A 3000 character request took about 45 s to synthesise on the reference host.
	if s.TTS.Timeout != 90*time.Second {
		t.Errorf("offline timeout = %s", s.TTS.Timeout)
	}
	// Four such requests at once each took about 105 s there; two took 55 s.
	if s.TTS.Gate.MaxConcurrent != 2 {
		t.Errorf("offline concurrency = %d", s.TTS.Gate.MaxConcurrent)
	}
	explicit := load(map[string]string{"FSA_API_KEYS": "t:s", "FSA_TTS_TIMEOUT_SECONDS": "30", "FSA_TTS_MAX_CONCURRENT": "4"})
	if explicit.TTS.Timeout != 30*time.Second || explicit.TTS.Gate.MaxConcurrent != 4 {
		t.Errorf("explicit settings = %s, %d", explicit.TTS.Timeout, explicit.TTS.Gate.MaxConcurrent)
	}
}

// The baseline's edge provider used Microsoft's service through an unofficial route, which is
// not something this project may do. The setting is refused, not silently replaced.
func TestTTSRefusesTheEdgeProvider(t *testing.T) {
	env := map[string]string{"FSA_API_KEYS": "t:s", "FSA_TTS_PROVIDER": "edge"}
	_, err := LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "speech")
	if err == nil || !strings.Contains(err.Error(), "FSA_TTS_PROVIDER") {
		t.Fatalf("err = %v", err)
	}
}
