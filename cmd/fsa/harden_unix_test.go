//go:build unix

package main

import (
	"syscall"
	"testing"
)

// A core dump of this process would hold photos and keys.
func TestCoreDumpsAreOff(t *testing.T) {
	disableCoreDumps()
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &limit); err != nil || limit.Cur != 0 || limit.Max != 0 {
		t.Fatalf("%+v %v", limit, err)
	}
}
