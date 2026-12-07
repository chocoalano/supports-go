// Port of app/services/ocr/imaging.py: a PNG into 8-bit gray, made as readable as it can be
// made without changing it. The pixels must be the baseline's, which are Pillow's: the engine's
// reading of a page follows them bit for bit. Skew is in skew_opencv.go.
package ocr

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
)

const (
	pngSignature = "\x89PNG\r\n\x1a\n"
	// A page whose darkest and lightest pixels are closer than this is stretched.
	lowContrastRange = 160
)

// grayImage is an upright 8-bit grayscale picture, rows without padding.
type grayImage struct {
	W, H int
	Pix  []byte
}

func newGray(w, h int) *grayImage { return &grayImage{W: w, H: h, Pix: make([]byte, w*h)} }

// sniff says "png" or "pdf" from the first bytes, or why not. The signature is the authority:
// neither the file name nor the declared Content-Type is read for this.
func sniff(head []byte) (string, error) {
	if bytes.HasPrefix(head, []byte(pngSignature)) {
		return "png", nil
	}
	if bytes.Contains(head[:min(len(head), 1024)], []byte("%PDF-")) {
		return "pdf", nil
	}
	for _, magic := range []string{"\xff\xd8\xff", "GIF8", "BM", "II*\x00", "MM\x00*"} {
		if bytes.HasPrefix(head, []byte(magic)) {
			return "", unsupportedMedia()
		}
	}
	if len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP" {
		return "", unsupportedMedia()
	}
	return "", invalidUpload("The upload is not a PNG or a PDF document.").With("supported", []string{"png", "pdf"})
}

// decodePNG reads a PNG as gray with transparency flattened onto white. The size is read from
// the header and checked before a pixel is decoded: a small file can declare gigapixels.
func decodePNG(data []byte, maxPixels int64) (*grayImage, error) {
	unreadable := decodeFailed("The PNG could not be read.")
	header, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || header.Width <= 0 || header.Height <= 0 {
		return nil, unreadable
	}
	if header.Height > 0 && int64(header.Width) > maxPixels/int64(header.Height) {
		return nil, tooLarge(fmt.Sprintf("The image is %d x %d pixels; the maximum is %d pixels.", header.Width, header.Height, maxPixels), "image_pixels").
			With("width", header.Width).With("height", header.Height).With("max", maxPixels)
	}
	picture, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, unreadable
	}
	// IHDR: signature (8), length and type (8), width, height, depth, colour type.
	plainGray := len(data) > 25 && data[25] == 0
	return flatten(picture, plainGray), nil
}

// luma is Pillow's convert("L").
func luma(r, g, b uint8) uint8 {
	return uint8((uint32(r)*19595 + uint32(g)*38470 + uint32(b)*7471 + 0x8000) >> 16)
}

// onWhite is one channel of Pillow's alpha_composite over opaque white.
func onWhite(value, alpha uint8) uint8 {
	if alpha == 0 {
		return 255
	}
	t := (uint32(value)*uint32(alpha) + 255*(255-uint32(alpha))) << 7
	t += 0x80 << 7
	return uint8((((t >> 8) + t) >> 8) >> 7)
}

func flatten(picture image.Image, plainGray bool) *grayImage {
	b := picture.Bounds()
	out := newGray(b.Dx(), b.Dy())
	each := func(at func(x, y int) uint8) {
		for y := 0; y < out.H; y++ {
			for x := 0; x < out.W; x++ {
				out.Pix[y*out.W+x] = at(b.Min.X+x, b.Min.Y+y)
			}
		}
	}
	composed := func(r, g, bl, a uint8) uint8 { return luma(onWhite(r, a), onWhite(g, a), onWhite(bl, a)) }

	// 16-bit grayscale: Pillow keeps the high byte, unless no value needs it; a transparency
	// colour of such a file is not applied.
	sixteen := func(value func(x, y int) uint16) {
		var highest uint16
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				highest = max(highest, value(x, y))
			}
		}
		shift := 0
		if highest > 255 {
			shift = 8
		}
		each(func(x, y int) uint8 { return uint8(value(x, y) >> shift) })
	}

	switch p := picture.(type) {
	case *image.Gray:
		each(func(x, y int) uint8 { return p.GrayAt(x, y).Y })
	case *image.Gray16:
		sixteen(func(x, y int) uint16 { return p.Gray16At(x, y).Y })
	case *image.RGBA: // the decoder's type for opaque 8-bit colour
		each(func(x, y int) uint8 { c := p.RGBAAt(x, y); return luma(c.R, c.G, c.B) })
	case *image.RGBA64:
		each(func(x, y int) uint8 { c := p.RGBA64At(x, y); return luma(uint8(c.R>>8), uint8(c.G>>8), uint8(c.B>>8)) })
	case *image.NRGBA:
		each(func(x, y int) uint8 { c := p.NRGBAAt(x, y); return composed(c.R, c.G, c.B, c.A) })
	case *image.NRGBA64:
		if plainGray {
			sixteen(func(x, y int) uint16 { return p.NRGBA64At(x, y).R })
			break
		}
		each(func(x, y int) uint8 {
			c := p.NRGBA64At(x, y)
			return composed(uint8(c.R>>8), uint8(c.G>>8), uint8(c.B>>8), uint8(c.A>>8))
		})
	case *image.Paletted:
		var table [256]uint8
		for i, entry := range p.Palette {
			if i < len(table) {
				c := color.NRGBAModel.Convert(entry).(color.NRGBA)
				table[i] = composed(c.R, c.G, c.B, c.A)
			}
		}
		each(func(x, y int) uint8 { return table[p.ColorIndexAt(x, y)] })
	default:
		each(func(x, y int) uint8 {
			c := color.NRGBAModel.Convert(p.At(x, y)).(color.NRGBA)
			return composed(c.R, c.G, c.B, c.A)
		})
	}
	return out
}

// prepare stretches a faded picture to the full range and leaves a normal one as it is.
func prepare(gray *grayImage) *grayImage {
	if len(gray.Pix) == 0 {
		return gray
	}
	low, high := gray.Pix[0], gray.Pix[0]
	for _, v := range gray.Pix {
		low, high = min(low, v), max(high, v)
	}
	if int(high)-int(low) >= lowContrastRange || high <= low {
		return gray
	}
	// In float32, as numpy computes it.
	gain := float32(255.0 / float64(int(high)-int(low)))
	var table [256]uint8
	for v := int(low); v <= int(high); v++ {
		stretched := float32((float32(v) - float32(low)) * gain)
		table[v] = uint8(math.Min(math.Max(math.RoundToEven(float64(stretched)), 0), 255))
	}
	out := newGray(gray.W, gray.H)
	for i, v := range gray.Pix {
		out.Pix[i] = table[v]
	}
	return out
}

// rotateClockwise turns a picture a quarter at a time: no interpolation, no pixel invented.
func rotateClockwise(gray *grayImage, degrees int) *grayImage {
	switch ((degrees % 360) + 360) % 360 {
	case 90:
		out := newGray(gray.H, gray.W)
		for y := 0; y < out.H; y++ {
			for x := 0; x < out.W; x++ {
				out.Pix[y*out.W+x] = gray.Pix[(gray.H-1-x)*gray.W+y]
			}
		}
		return out
	case 180:
		out := newGray(gray.W, gray.H)
		for i, v := range gray.Pix {
			out.Pix[len(out.Pix)-1-i] = v
		}
		return out
	case 270:
		out := newGray(gray.H, gray.W)
		for y := 0; y < out.H; y++ {
			for x := 0; x < out.W; x++ {
				out.Pix[y*out.W+x] = gray.Pix[x*gray.W+(gray.W-1-y)]
			}
		}
		return out
	}
	return gray
}

// encodePNG writes the picture handed to the engine: 8-bit gray, no resolution chunk.
func encodePNG(gray *grayImage) ([]byte, error) {
	var out bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&out, &image.Gray{Pix: gray.Pix, Stride: gray.W, Rect: image.Rect(0, 0, gray.W, gray.H)}); err != nil {
		return nil, engineFailed("The page could not be prepared for the OCR engine.")
	}
	return out.Bytes(), nil
}

// mapBack re-places words read on the straightened page onto the page as it was: each box's
// corners go through the inverse of the turn and the box becomes the rectangle holding them.
func mapBack(words []Word, inverse *[6]float64, width, height int) []Word {
	out := make([]Word, len(words))
	for i, w := range words {
		minX, minY := math.Inf(1), math.Inf(1)
		maxX, maxY := math.Inf(-1), math.Inf(-1)
		for _, c := range [4][2]int{{w.Left, w.Top}, {w.Left + w.W, w.Top}, {w.Left, w.Top + w.H}, {w.Left + w.W, w.Top + w.H}} {
			x := float64(float64(c[0])*inverse[0]) + float64(float64(c[1])*inverse[1]) + inverse[2]
			y := float64(float64(c[0])*inverse[3]) + float64(float64(c[1])*inverse[4]) + inverse[5]
			minX, minY, maxX, maxY = math.Min(minX, x), math.Min(minY, y), math.Max(maxX, x), math.Max(maxY, y)
		}
		left, top := max(int(math.Floor(minX)), 0), max(int(math.Floor(minY)), 0)
		right, bottom := min(int(math.Ceil(maxX)), width), min(int(math.Ceil(maxY)), height)
		w.Left, w.Top, w.W, w.H = left, top, max(right-left, 0), max(bottom-top, 0)
		out[i] = w
	}
	return out
}
