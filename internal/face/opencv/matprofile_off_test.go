//go:build opencv && !matprofile

package opencv

// liveMats is -1 without `-tags matprofile`: the Mat leak assertions then report themselves as skipped.
func liveMats() int { return -1 }
