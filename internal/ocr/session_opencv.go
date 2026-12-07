//go:build opencv

package ocr

import (
	"image"
	"image/color"
	"math"

	"gocv.io/x/gocv"
)

// cropForReread is the boxed region enlarged (cubic, as the baseline's OpenCV does it) and set in
// a paper frame; nil when the box, or the scale, leaves no pixel to read.
func cropForReread(gray *grayImage, box BoxOut, scale float64) (*grayImage, error) {
	piece := rereadRegion(gray, box)
	if piece == nil {
		return nil, nil
	}
	width := int(math.RoundToEven(float64(piece.W) * scale))
	height := int(math.RoundToEven(float64(piece.H) * scale))
	if min(width, height) < 1 {
		return nil, nil
	}
	if max(width, height) > maxImageSide {
		return nil, imageSideTooLong()
	}
	source, err := grayMat(piece)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	enlarged, framed := gocv.NewMat(), gocv.NewMat()
	defer enlarged.Close()
	defer framed.Close()
	if err := gocv.Resize(source, &enlarged, image.Pt(width, height), 0, 0, gocv.InterpolationCubic); err != nil {
		return nil, err
	}
	paper := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	if err := gocv.CopyMakeBorder(enlarged, &framed, rereadBorder, rereadBorder, rereadBorder, rereadBorder, gocv.BorderConstant, paper); err != nil {
		return nil, err
	}
	return &grayImage{W: framed.Cols(), H: framed.Rows(), Pix: framed.ToBytes()}, nil
}
