package face

import (
	"bytes"
	"encoding/binary"
)

// Header-only image inspection, ported from app/services/media.py: no pixel is decoded or
// allocated, which is what lets decoding refuse a picture it would not survive.

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// SniffedImageType is the media type the bytes start like, or "" when it is no format we read.
func SniffedImageType(p []byte) string {
	if len(p) >= 12 && bytes.Equal(p[:4], []byte("RIFF")) && bytes.Equal(p[8:12], []byte("WEBP")) {
		return "image/webp"
	}
	switch {
	case bytes.HasPrefix(p, []byte("\xff\xd8\xff")):
		return "image/jpeg"
	case bytes.HasPrefix(p, pngSig):
		return "image/png"
	case bytes.HasPrefix(p, []byte("BM")):
		return "image/bmp"
	case bytes.HasPrefix(p, []byte("GIF8")):
		return "image/gif"
	}
	return ""
}

// ImageDimensions is width and height as the header declares them; ok is false when unreadable.
func ImageDimensions(p []byte) (w, h int, ok bool) {
	for _, read := range []func([]byte) (int, int, bool){pngSize, jpegSize, gifSize, bmpSize, webpSize} {
		if w, h, ok := read(p); ok {
			if w > 0 && h > 0 {
				return w, h, true
			}
			return 0, 0, false
		}
	}
	return 0, 0, false
}

func pngSize(p []byte) (int, int, bool) {
	if len(p) < 24 || !bytes.Equal(p[:8], pngSig) || !bytes.Equal(p[12:16], []byte("IHDR")) {
		return 0, 0, false
	}
	return int(binary.BigEndian.Uint32(p[16:20])), int(binary.BigEndian.Uint32(p[20:24])), true
}

func gifSize(p []byte) (int, int, bool) {
	if len(p) < 10 || !bytes.Equal(p[:4], []byte("GIF8")) {
		return 0, 0, false
	}
	return int(binary.LittleEndian.Uint16(p[6:8])), int(binary.LittleEndian.Uint16(p[8:10])), true
}

func bmpSize(p []byte) (int, int, bool) {
	if len(p) < 26 || !bytes.HasPrefix(p, []byte("BM")) {
		return 0, 0, false
	}
	if binary.LittleEndian.Uint32(p[14:18]) == 12 { // OS/2 header: 16-bit fields
		return int(binary.LittleEndian.Uint16(p[18:20])), int(binary.LittleEndian.Uint16(p[20:22])), true
	}
	w, h := int(int32(binary.LittleEndian.Uint32(p[18:22]))), int(int32(binary.LittleEndian.Uint32(p[22:26])))
	return abs(w), abs(h), true // a negative height only says the rows are stored top-down
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func webpSize(p []byte) (int, int, bool) {
	if len(p) < 30 || !bytes.Equal(p[:4], []byte("RIFF")) || !bytes.Equal(p[8:12], []byte("WEBP")) {
		return 0, 0, false
	}
	switch string(p[12:16]) {
	case "VP8 ":
		if !bytes.Equal(p[23:26], []byte("\x9d\x01\x2a")) {
			return 0, 0, false
		}
		return int(binary.LittleEndian.Uint16(p[26:28]) & 0x3FFF), int(binary.LittleEndian.Uint16(p[28:30]) & 0x3FFF), true
	case "VP8L":
		if p[20] != 0x2F {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(p[21:25])
		return int(bits&0x3FFF) + 1, int((bits>>14)&0x3FFF) + 1, true
	case "VP8X":
		w := int(p[24]) | int(p[25])<<8 | int(p[26])<<16
		h := int(p[27]) | int(p[28])<<8 | int(p[29])<<16
		return w + 1, h + 1, true
	}
	return 0, 0, false
}

func jpegSize(p []byte) (int, int, bool) {
	if !bytes.HasPrefix(p, []byte("\xff\xd8\xff")) {
		return 0, 0, false
	}
	// Walked segment by segment, never searched for: a camera's APP1 holds a whole second JPEG whose
	// size marker is not the picture's.
	pos, end := 2, len(p)
	for pos+4 <= end {
		if p[pos] != 0xFF {
			pos++
			continue
		}
		marker := p[pos+1]
		if marker == 0xFF {
			pos++
			continue
		}
		if marker == 0x00 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8) {
			pos += 2
			continue
		}
		if marker == 0xD9 || marker == 0xDA {
			return 0, 0, false
		}
		length := int(binary.BigEndian.Uint16(p[pos+2 : pos+4]))
		if marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC {
			if pos+9 > end {
				return 0, 0, false
			}
			return int(binary.BigEndian.Uint16(p[pos+7 : pos+9])), int(binary.BigEndian.Uint16(p[pos+5 : pos+7])), true
		}
		pos += 2 + length
	}
	return 0, 0, false
}
