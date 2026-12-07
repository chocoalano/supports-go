//go:build opencv

// Skew, the baseline's estimate_skew and deskew with the same OpenCV (4.14) calls.
package ocr

import (
	"image"
	"image/color"
	"math"
	"runtime"
	"sort"
	"strconv"

	"gocv.io/x/gocv"
)

const (
	maxSkew     = 10.0 // degrees searched; further than this was photographed at an angle
	minSkew     = 0.4  // less than this is not worth a resampling
	minSkewGain = 2.0  // how much sharper the straightened rows of text must be
	minSkewPeak = 8.0  // and how far the best angle must stand out from the others
	minSkewSide = 8    // the short side of the shrunken copy
)

// visionAvailable: this build can read pictures.
const visionAvailable = true

// rotationMatrix is cv2.getRotationMatrix2D about (cx, cy), whose centre is a Point2f.
func rotationMatrix(cx, cy, angle float64) [6]float64 {
	radians := float64(angle * (math.Pi / 180))
	alpha, beta := math.Cos(radians), math.Sin(radians)
	cx, cy = float64(float32(cx)), float64(float32(cy))
	// The conversions keep the compiler from fusing a multiply into the add: OpenCV's results.
	return [6]float64{
		alpha, beta, float64((1-alpha)*cx) - float64(beta*cy),
		-beta, alpha, float64(beta*cx) + float64((1-alpha)*cy),
	}
}

func matrixMat(m [6]float64) gocv.Mat {
	mat := gocv.NewMatWithSize(2, 3, gocv.MatTypeCV64F)
	for i, v := range m {
		mat.SetDoubleAt(i/3, i%3, v)
	}
	return mat
}

func grayMat(g *grayImage) (gocv.Mat, error) {
	view, err := gocv.NewMatFromBytes(g.H, g.W, gocv.MatTypeCV8UC1, g.Pix)
	if err != nil {
		return gocv.Mat{}, err
	}
	defer view.Close()
	owned := view.Clone() // OpenCV's own memory, not a view of Go's
	runtime.KeepAlive(g)
	return owned, nil
}

func warp(src gocv.Mat, m [6]float64, w, h int, flags gocv.InterpolationFlags, paper uint8) (*grayImage, error) {
	matrix := matrixMat(m)
	defer matrix.Close()
	dst := gocv.NewMat()
	defer dst.Close()
	if err := gocv.WarpAffineWithParams(src, &dst, matrix, image.Pt(w, h), flags, gocv.BorderConstant, color.RGBA{B: paper}); err != nil {
		return nil, err
	}
	return &grayImage{W: w, H: h, Pix: dst.ToBytes()}, nil
}

// arange is numpy.arange for floats: start + i*delta with delta the second value less the first.
func arange(start, stop, step float64) []float64 {
	n := int(math.Ceil((stop - start) / step))
	delta := (start + step) - start
	out := make([]float64, max(n, 0))
	for i := range out {
		out[i] = start + float64(float64(i)*delta)
	}
	return out
}

// estimateSkew: degrees to turn the page counter-clockwise to level its lines of text, or 0.
// Text in rows leaves a projection of its ink onto the vertical axis with sharp ridges; tilt
// smears them. Searched on a shrunken copy, in two passes.
func estimateSkew(gray *grayImage) (float64, error) {
	if len(gray.Pix) == 0 {
		return 0, nil
	}
	scale := 800.0 / float64(max(gray.W, gray.H))
	if scale < 1 && float64(min(gray.W, gray.H))*scale < minSkewSide {
		return 0, nil
	}
	small, err := grayMat(gray)
	if err != nil {
		return 0, err
	}
	defer small.Close()
	if scale < 1 {
		shrunk := gocv.NewMat()
		if err := gocv.Resize(small, &shrunk, image.Point{}, scale, scale, gocv.InterpolationArea); err != nil {
			shrunk.Close()
			return 0, err
		}
		small.Close()
		small = shrunk
	}
	ink := gocv.NewMat()
	defer ink.Close()
	gocv.Threshold(small, &ink, 0, 255, gocv.ThresholdBinaryInv|gocv.ThresholdOtsu)
	pixels := ink.ToBytes()
	var total uint64
	for _, v := range pixels {
		total += uint64(v)
	}
	if len(pixels) == 0 || float64(total)/float64(len(pixels))/255.0 < 0.001 { // next to no ink
		return 0, nil
	}

	height, width := ink.Rows(), ink.Cols()
	var failed error
	sharpness := func(angle float64) float64 {
		turned, err := warp(ink, rotationMatrix(float64(width)/2, float64(height)/2, angle), width, height, gocv.InterpolationNearestNeighbor, 0)
		if err != nil {
			failed = err
			return 0
		}
		var previous, score float64
		for y := 0; y < height; y++ {
			var row float64
			for _, v := range turned.Pix[y*width : (y+1)*width] {
				row += float64(v)
			}
			if y > 0 {
				d := row - previous
				score += float64(d * d)
			}
			previous = row
		}
		return score
	}

	grid := arange(-maxSkew, maxSkew+0.01, 0.5)
	scores := make([]float64, len(grid))
	best := 0
	for i, angle := range grid {
		scores[i] = sharpness(angle)
		if scores[i] > scores[best] {
			best = i
		}
	}
	coarse := grid[best]
	level := sharpness(0)
	ordered := append([]float64(nil), scores...)
	sort.Float64s(ordered)
	median := ordered[len(ordered)/2]
	if len(ordered)%2 == 0 {
		median = (ordered[len(ordered)/2-1] + median) / 2
	}
	if failed != nil || level <= 0 || median <= 0 || math.Abs(coarse) >= maxSkew-0.5 ||
		scores[best]/level < minSkewGain || scores[best]/median < minSkewPeak {
		return 0, failed
	}

	fine, fineScore := 0.0, math.Inf(-1)
	for _, angle := range arange(coarse-0.5, coarse+0.51, 0.1) {
		if s := sharpness(angle); s > fineScore || (s == fineScore && math.Abs(angle) < math.Abs(fine)) {
			fine, fineScore = angle, s
		}
	}
	if failed != nil || math.Abs(fine) < minSkew {
		return 0, failed
	}
	return strconv.ParseFloat(strconv.FormatFloat(fine, 'f', 2, 64), 64)
}

// deskew returns the page with its text level and the matrix that takes its pixels back to the
// original, or the page unchanged and nil. The canvas grows to hold every corner; new area is
// paper white.
func deskew(gray *grayImage) (*grayImage, *[6]float64, error) {
	angle, err := estimateSkew(gray)
	if err != nil || angle == 0 {
		return gray, nil, err
	}
	width, height := float64(gray.W), float64(gray.H)
	m := rotationMatrix(width/2, height/2, angle)
	cos, sin := math.Abs(m[0]), math.Abs(m[1])
	newW := int(math.Ceil(float64(height*sin) + float64(width*cos)))
	newH := int(math.Ceil(float64(height*cos) + float64(width*sin)))
	m[2] += float64(newW)/2 - width/2
	m[5] += float64(newH)/2 - height/2

	src, err := grayMat(gray)
	if err != nil {
		return nil, nil, err
	}
	defer src.Close()
	level, err := warp(src, m, newW, newH, gocv.InterpolationCubic, 255)
	if err != nil {
		return nil, nil, err
	}

	// cv2.invertAffineTransform
	d := float64(m[0]*m[4]) - float64(m[1]*m[3])
	if d != 0 {
		d = 1 / d
	}
	a11, a22, a12, a21 := m[4]*d, m[0]*d, -m[1]*d, -m[3]*d
	inverse := [6]float64{a11, a12, float64(-a11*m[2]) - float64(a12*m[5]), a21, a22, float64(-a21*m[2]) - float64(a22*m[5])}
	return level, &inverse, nil
}
