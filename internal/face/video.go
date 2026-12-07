package face

import (
	"bytes"
	"encoding/binary"
)

// ContainerHeadBytes is how much of a file ContainerOf needs.
const ContainerHeadBytes = 12

var isoMediaBoxes = [][]byte{[]byte("ftyp"), []byte("moov"), []byte("mdat"), []byte("wide"), []byte("free"), []byte("skip")}

// ContainerOf says which supported container starts with these bytes ("" for none). The decoder is
// not asked: FFmpeg also takes HLS playlists, concat scripts and SDP files for media, and a clip
// that was one of those made the sampler read whatever path it named on this server.
func ContainerOf(head []byte) string {
	if len(head) < ContainerHeadBytes {
		return ""
	}
	if bytes.Equal(head[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return "matroska"
	}
	if bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("AVI ")) {
		return "avi"
	}
	// An ISO box starts with its size. A first byte over 8 would be a box above 150 MB, or text:
	// "<!--free-->" has "free" where a box has its type. Stricter than the baseline.
	size := binary.BigEndian.Uint32(head[:4])
	if head[0] > 8 || (size > 1 && size < 8) {
		return ""
	}
	for _, b := range isoMediaBoxes {
		if bytes.Equal(head[4:8], b) {
			return "iso_media"
		}
	}
	return ""
}

// EvenlySpaced reduces n indices to at most target, evenly spread across the clip.
func EvenlySpaced(n, target int) []int {
	if n <= target {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	}
	step := float64(n) / float64(target)
	out := make([]int, target)
	for i := range out {
		out[i] = min(n-1, int(float64(i)*step))
	}
	return out
}

// InitialStride is video.py::_initial_stride.
func InitialStride(totalFrames int, fps float64, target int) int {
	if totalFrames > 0 {
		return max(1, totalFrames/target)
	}
	if fps > 0 {
		return max(1, int(roundHalfEven(fps/4.0)))
	}
	return 5
}

func roundHalfEven(x float64) float64 {
	f := float64(int64(x))
	d := x - f
	switch {
	case d > 0.5 || (d == 0.5 && int64(f)%2 != 0):
		return f + 1
	}
	return f
}
