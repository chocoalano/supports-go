package face

import (
	"encoding/binary"
	"testing"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

// A header may declare any size; the cap must not be defeated by the product not fitting.
func TestPixelCapSurvivesAbsurdDimensions(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR"), make([]byte, 13)...)
	binary.BigEndian.PutUint32(png[16:], 3_100_000_000)
	binary.BigEndian.PutUint32(png[20:], 3_100_000_000)
	s := &Service{Cfg: &config.Settings{Face: config.FaceSettings{ImageMaxPixels: 100_000_000, ImageTypes: []string{"*"}}}}
	_, err := s.DecodeImage(png, "The image") // no engine: reaching one would panic
	if e, ok := apperr.As(err); !ok || e.Code != "payload_too_large" {
		t.Fatalf("%v", err)
	}
}
