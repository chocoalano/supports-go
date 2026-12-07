// Port of app/services/speech/tts.py: what a caller can get wrong, and what a provider can do to
// us, handled once whichever provider it is. Nothing is returned until all of it is in hand.
package speech

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

// Synthesis is one validated request. Voice is the provider's name for the alias.
type Synthesis struct {
	Alias                     string
	Text, Voice, Rate, Volume string
}

// pyStrip is str.strip(): Unicode spaces and the four information separators.
func pyStrip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) })
}

// PrepareSynthesis checks a request completely, before a slot or a socket is spent. A nil or
// blank voice, rate or volume is the configured default.
func PrepareSynthesis(cfg *config.TTSSettings, text string, voice, rate, volume *string) (Synthesis, error) {
	invalid := func(msg, field string) *apperr.Error {
		return apperr.New(http.StatusUnprocessableEntity, "invalid_request", msg).With("field", field)
	}
	chosen := func(value *string, fallback string) string {
		if value != nil {
			if v := pyStrip(*value); v != "" {
				return v
			}
		}
		return fallback
	}

	spoken := pyStrip(text)
	if spoken == "" {
		return Synthesis{}, invalid("text must not be empty.", "text")
	}
	if n := utf8.RuneCountInString(spoken); n > cfg.MaxTextChars {
		return Synthesis{}, apperr.New(http.StatusRequestEntityTooLarge, "payload_too_large",
			fmt.Sprintf("text exceeds the maximum of %d characters.", cfg.MaxTextChars)).
			With("field", "text").With("max_chars", cfg.MaxTextChars).With("chars", n)
	}

	name := chosen(voice, cfg.DefaultVoice)
	var out Synthesis
	available := make([]string, len(cfg.Aliases))
	for i, a := range cfg.Aliases {
		available[i] = a.ID
		if a.ID == name {
			out = Synthesis{Alias: a.ID, Text: spoken, Voice: a.ProviderVoice}
		}
	}
	if out.Alias == "" {
		if r := []rune(name); len(r) > 64 {
			name = string(r[:64])
		}
		return Synthesis{}, apperr.New(http.StatusUnprocessableEntity, "voice_not_available", "That voice is not available.").
			With("voice", name).With("available", available)
	}

	prosody := func(field string, value *string, fallback string, low, high int) (string, error) {
		n, ok := ParseProsodyPercent(chosen(value, fallback), low, high)
		if !ok {
			return "", invalid(fmt.Sprintf("%s must look like '+10%%' or '-25%%', between %+d%% and %+d%%.", field, low, high), field).
				With("min", low).With("max", high)
		}
		return fmt.Sprintf("%+d%%", n), nil
	}
	var err error
	low, high := TTSRateRange(cfg.Provider)
	if out.Rate, err = prosody("rate", rate, cfg.DefaultRate, low, high); err != nil {
		return Synthesis{}, err
	}
	low, high = TTSVolumeRange(cfg.Provider)
	if out.Volume, err = prosody("volume", volume, cfg.DefaultVolume, low, high); err != nil {
		return Synthesis{}, err
	}
	return out, nil
}

// CollectSynthesis runs the provider within the time and size allowed and returns MP3 or an
// *apperr.Error. cause is the provider's own error, for the log: it holds none of the text.
func CollectSynthesis(ctx context.Context, provider TextToSpeech, cfg *config.TTSSettings, s Synthesis) (audio []byte, cause, err error) {
	failed := func(msg string) *apperr.Error {
		return apperr.New(http.StatusBadGateway, "speech_provider_failed", msg)
	}
	timedOut := func() *apperr.Error {
		return apperr.New(http.StatusGatewayTimeout, "speech_provider_timeout", "The speech provider did not answer in time.")
	}
	tooLarge := apperr.New(http.StatusBadGateway, "tts_output_too_large", "The speech provider produced more audio than this service returns.").
		With("max_bytes", cfg.MaxOutput)

	bounded, cancel := context.WithTimeout(ctx, ttsDeadline(cfg.Timeout))
	defer cancel()
	reader, cause := provider.Synthesize(bounded, s.Text, s.Voice, s.Rate, s.Volume)
	if cause == nil {
		audio, cause = io.ReadAll(io.LimitReader(reader, cfg.MaxOutput+1))
	}
	switch {
	case ctx.Err() != nil:
		return nil, cause, apperr.ClientDisconnected()
	case errors.Is(bounded.Err(), context.DeadlineExceeded):
		return nil, cause, timedOut().With("timeout_seconds", cfg.Timeout.Seconds())
	case errors.Is(cause, ErrTTSNotReady):
		reason := provider.Ready()
		if reason == "" {
			reason = "engine_not_installed"
		}
		return nil, cause, apperr.New(http.StatusServiceUnavailable, "speech_engine_unavailable",
			"The text-to-speech engine is not installed on this server.").With("reason", reason)
	case errors.Is(cause, ErrTTSTooLarge), cause == nil && int64(len(audio)) > cfg.MaxOutput:
		return nil, cause, tooLarge
	case errors.Is(cause, ErrTTSTimeout):
		return nil, cause, timedOut()
	case cause != nil:
		return nil, cause, failed("The speech provider failed to synthesise the audio.")
	case len(audio) == 0:
		return nil, nil, failed("The speech provider returned no audio.")
	case !LooksLikeMP3(audio):
		return nil, nil, failed("The speech provider returned something other than MP3.")
	}
	return audio, nil, nil
}
