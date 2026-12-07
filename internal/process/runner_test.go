//go:build !windows

package process

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestRunCapturesOutputAndExitCode(t *testing.T) {
	r, err := Run(context.Background(), Spec{Path: "sh", Args: []string{"-c", "printf out; printf err >&2; exit 3"}})
	if err != nil || r.ExitCode != 3 || string(r.Stdout) != "out" || string(r.Stderr) != "err" {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestEnvironmentIsNotInherited(t *testing.T) {
	t.Setenv("FSA_API_KEYS", "laravel:SUPERSECRET")
	r, err := Run(context.Background(), Spec{Path: "sh", Args: []string{"-c", "printf %s \"$FSA_API_KEYS\""}})
	if err != nil || len(r.Stdout) != 0 {
		t.Fatalf("child saw parent's secret: %v %q", err, r.Stdout)
	}
}

func TestStdin(t *testing.T) {
	r, err := Run(context.Background(), Spec{Path: "cat", Stdin: []byte("hello")})
	if err != nil || string(r.Stdout) != "hello" {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestMissingExecutable(t *testing.T) {
	if _, err := Run(context.Background(), Spec{Path: "/definitely/not/here"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestTimeoutKillsWholeGroupAndReaps(t *testing.T) {
	dir := t.TempDir()
	pidFile := dir + "/pid"
	start := time.Now()
	_, err := Run(context.Background(), Spec{
		Path: "sh", Args: []string{"-c", "sleep 60 & echo $! > " + pidFile + "; wait"},
		Timeout: 300 * time.Millisecond,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline, got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("kill took too long")
	}
	raw := readFile(t, pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(raw))
	if pid == 0 {
		t.Fatalf("no grandchild pid: %q", raw)
	}
	deadline := time.Now().Add(2 * time.Second)
	for alive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if alive(pid) {
		t.Fatalf("grandchild %d survived the group kill", pid)
	}
}

func TestContextCancelKillsChild(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := Run(ctx, Spec{Path: "sleep", Args: []string{"60"}})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 3*time.Second {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
}

func TestOutputCapKillsChild(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(), Spec{Path: "yes", MaxOutput: 1024, Timeout: 10 * time.Second})
	if !errors.Is(err, ErrOutputLimit) || time.Since(start) > 5*time.Second {
		t.Fatalf("got %v after %v", err, time.Since(start))
	}
}

func TestAlreadyCancelledStartsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, Spec{Path: "true"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
