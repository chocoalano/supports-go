//go:build !opencv

package main

const compiledFaceTag = false

func nativeLibraries() map[string]string { return map[string]string{} }
