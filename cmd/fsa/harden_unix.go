//go:build unix

package main

import "syscall"

// disableCoreDumps also covers the native helpers, which inherit the limit.
func disableCoreDumps() {
	_ = syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{})
}
