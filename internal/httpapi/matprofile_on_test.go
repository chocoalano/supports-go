//go:build opencv && matprofile

package httpapi

import "gocv.io/x/gocv"

func liveMats() int { return gocv.MatProfile.Count() }
