// The service around a provider, with what the baseline answers (scripts/diff_tts_contract.py
// compares the two over HTTP). The providers here are test doubles.
package speech

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

type doubleTTS func(ctx context.Context) ([]byte, error)

func (doubleTTS) Ready() string { return "" }

func (d doubleTTS) Synthesize(ctx context.Context, _, _, _, _ string) (io.Reader, error) {
	b, err := d(ctx)
	return bytes.NewReader(b), err
}

func ttsSettings() *config.TTSSettings {
	return &config.TTSSettings{Provider: "command", DefaultVoice: "default", DefaultRate: "+0%", DefaultVolume: "+0%",
		MaxTextChars: 10, MaxOutput: 8, Timeout: 100 * time.Millisecond,
		Aliases: []config.VoiceAlias{{ID: "default", ProviderVoice: "id-ID-ArdiNeural"}}}
}

func TestPrepareSynthesisReadsFieldsAsTheBaselineDoes(t *testing.T) {
	rate, volume, blank := " +007% ", "-١%", "  "
	s, err := PrepareSynthesis(ttsSettings(), "\u001c hi \u001d", &blank, &rate, &volume)
	if err != nil || s != (Synthesis{Alias: "default", Text: "hi", Voice: "id-ID-ArdiNeural", Rate: "+7%", Volume: "-1%"}) {
		t.Fatalf("%+v, %v", s, err)
	}
	for text, code := range map[string]string{" \u001e ": "invalid_request", strings.Repeat("é", 11): "payload_too_large"} {
		_, err := PrepareSynthesis(ttsSettings(), text, nil, nil, nil)
		if e, ok := apperr.As(err); !ok || e.Code != code {
			t.Fatalf("%q: %v", text, err)
		}
	}
}

func TestCollectSynthesisAnswersForTheProvider(t *testing.T) {
	gives := func(b string, err error) doubleTTS {
		return func(context.Context) ([]byte, error) { return []byte(b), err }
	}
	for name, c := range map[string]struct {
		provider      doubleTTS
		code, message string
	}{
		"audio":     {gives("\xff\xf3ok", nil), "", ""},
		"tagged":    {gives("ID3ok", nil), "", ""},
		"nothing":   {gives("", nil), "speech_provider_failed", "The speech provider returned no audio."},
		"not mp3":   {gives("RIFF", nil), "speech_provider_failed", "The speech provider returned something other than MP3."},
		"failure":   {gives("", ErrTTSProvider), "speech_provider_failed", "The speech provider failed to synthesise the audio."},
		"too much":  {gives("\xff\xf3 too long", nil), "tts_output_too_large", "The speech provider produced more audio than this service returns."},
		"says much": {gives("", ErrTTSTooLarge), "tts_output_too_large", "The speech provider produced more audio than this service returns."},
		"own limit": {gives("", ErrTTSTimeout), "speech_provider_timeout", "The speech provider did not answer in time."},
		"silent": {func(ctx context.Context) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() },
			"speech_provider_timeout", "The speech provider did not answer in time."},
	} {
		audio, _, err := CollectSynthesis(context.Background(), c.provider, ttsSettings(), Synthesis{Text: "hi"})
		if c.code == "" {
			if err != nil || len(audio) == 0 {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if e, ok := apperr.As(err); !ok || e.Code != c.code || e.Message != c.message || audio != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	gone, leave := context.WithCancel(context.Background())
	leave()
	_, _, err := CollectSynthesis(gone, gives("", context.Canceled), ttsSettings(), Synthesis{Text: "hi"})
	if e, ok := apperr.As(err); !ok || e.Status != 499 {
		t.Errorf("client gone: %v", err)
	}
}
