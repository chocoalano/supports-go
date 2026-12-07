//go:build !opencv

package ocr

// A build without OpenCV cannot straighten a page, and a reading without that step is not the
// baseline's reading: the service says it cannot read documents instead of reading them worse.
const visionAvailable = false

func cropForReread(*grayImage, BoxOut, float64) (*grayImage, error) {
	return nil, unavailable("The image library is not installed on this server.", "image_library_not_installed")
}

func deskew(gray *grayImage) (*grayImage, *[6]float64, error) {
	return nil, nil, unavailable("The image library is not installed on this server.", "image_library_not_installed")
}
