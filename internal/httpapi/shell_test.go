package httpapi

import (
	"runtime"
	"testing"
)

// The fake helpers some tests start are shell scripts, which Windows cannot execute.
func needsPOSIXShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("SKIPPED on Windows: the fake helper of this test is a shell script")
	}
}
