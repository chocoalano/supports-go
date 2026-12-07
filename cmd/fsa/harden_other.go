//go:build !unix

package main

// Windows writes no core file unless error reporting is configured to.
func disableCoreDumps() {}
