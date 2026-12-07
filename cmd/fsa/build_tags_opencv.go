//go:build opencv

package main

const compiledFaceTag = true

func nativeLibraries() map[string]string {
	return map[string]string{"opencv": "4.x (pkg-config opencv4)"}
}
