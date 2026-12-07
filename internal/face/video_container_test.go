package face

import "testing"

// Security finding S2-04: text formats FFmpeg would follow must not pass as a container.
func TestContainerOfRefusesText(t *testing.T) {
	for _, head := range []string{
		"<!--free-->\n<MPD/>", "<!--skip-->\n#EXTM3U", "\n<!-free......", "#EXTfree....", "<?x free....",
		"\x00\x00\x00\x03ftypisom", // a box cannot be smaller than its own header
	} {
		if got := ContainerOf([]byte(head)); got != "" {
			t.Errorf("ContainerOf(%q) = %q, want none", head, got)
		}
	}
	for _, head := range []string{
		"\x00\x00\x00\x18ftypmp42", "\x00\x00\x00\x08wide\x00\x00\x00\x00", "\x01\x40\x00\x00mdat\x00\x00\x00\x00",
		"\x00\x00\x00\x01mdat\x00\x00\x00\x00", "\x00\x00\x00\x00mdat\x00\x00\x00\x00",
	} {
		if got := ContainerOf([]byte(head)); got != "iso_media" {
			t.Errorf("ContainerOf(%q) = %q, want iso_media", head, got)
		}
	}
}
