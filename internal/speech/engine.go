// Package speech defines STT/TTS provider interfaces. Provider voice ids never leave this package.
package speech

import (
	"context"
	"io"
)

type Segment struct {
	Start, End float64
	Text       string
}

type Transcript struct {
	Text      string
	Language  *string
	LanguageP *float64
	Duration  float64
	Segments  []Segment
}

type SpeechToText interface {
	Ready() string
	Transcribe(ctx context.Context, audioPath, language string, segments bool) (*Transcript, error)
}

type TextToSpeech interface {
	Ready() string
	Synthesize(ctx context.Context, text, voiceAlias, rate, volume string) (io.Reader, error)
}
