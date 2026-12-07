//go:build opencv && matprofile

package opencv

import "gocv.io/x/gocv"

// liveMats is the number of gocv Mats created and not yet closed (gocv's matprofile instrumentation).
func liveMats() int { return gocv.MatProfile.Count() }
