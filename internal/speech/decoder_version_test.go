package speech

import "testing"

func TestDecoderNote(t *testing.T) {
	for banner, ok := range map[string]bool{
		"ffmpeg version 8.1.4 Copyright":  true,
		"ffprobe version 8.1.5 Copyright": true,
		"ffmpeg version n8.1.4-3-gabc":    true,
		"ffmpeg version 8.1.1 Copyright":  false,
		"ffmpeg version 8.1 Copyright":    false,
		"ffmpeg version 9.1 Copyright":    false,
		"ffmpeg version 6.1.1-3ubuntu5":   false,
		"ffmpeg version N-12345-gdeadbee": false,
	} {
		if note := decoderNote(banner); (note == "") != ok {
			t.Errorf("%q: note=%q, want ok=%v", banner, note, ok)
		}
	}
}
