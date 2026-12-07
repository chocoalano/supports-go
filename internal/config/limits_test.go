package config

import (
	"strings"
	"testing"
)

func TestFaceLimitsMustBeUsable(t *testing.T) {
	for name, value := range map[string]string{
		"FSA_MAX_IMAGE_BYTES": "0", "FSA_MAX_VIDEO_BYTES": "-1", "FSA_IMAGE_MAX_PIXELS": "-1", "FSA_FRAME_MAX_PIXELS": "-1",
		"FSA_MAX_DECODED_FRAMES": "0", "FSA_MAX_VIDEO_SECONDS": "NaN", "FSA_CHALLENGE_TTL_SECONDS": "86401",
	} {
		_, err := LoadFrom(func(k string) (string, bool) { return value, k == name }, "face")
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s=%s: %v", name, value, err)
		}
	}
}
