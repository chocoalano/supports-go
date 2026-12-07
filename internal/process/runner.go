// Package process runs native helpers (Tesseract, the PDFium worker, FFmpeg, face/STT helpers) as
// child processes that can be stopped.
//
// Why a process and not a binding: a process can be killed. When the client leaves or the
// deadline passes, the child's whole process group is killed and the child is reaped before Run
// returns - no orphan, no zombie - and a crash inside native code cannot take the API down. This
// is the Go port of the contract in app/services/ocr/tesseract.py (`_end`, `_kill_group`).
//
// Command lines are argument lists, never shell strings, and the child gets an explicit small
// environment: never this process's, which holds the API keys.
package process

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

var (
	// ErrOutputLimit: the child wrote more than Spec.MaxOutput. It has been killed and reaped.
	ErrOutputLimit = errors.New("process: output limit exceeded")
	// ErrNotFound: the executable does not exist or is not executable.
	ErrNotFound = errors.New("process: executable not found")
)

// KillWait is how long a killed child is waited for before the wait is given up.
const KillWait = 5 * time.Second

type Spec struct {
	// Path is resolved with exec.LookPath against the PATH in Env (or the parent's when Env is nil).
	Path string
	Args []string
	// Env is the child's whole environment. Nil means empty plus PATH, never the parent's.
	Env []string
	Dir string
	// Stdin is optional input; the child otherwise reads /dev/null.
	Stdin []byte
	// MaxOutput caps stdout and stderr each, in bytes. 0 means 8 MiB.
	MaxOutput int64
	// Timeout is a wall-clock bound on top of the context. 0 means none.
	Timeout time.Duration
}

type Result struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// SafeEnv builds a minimal child environment: PATH from the parent plus the extras given.
func SafeEnv(extra ...string) []string {
	return append([]string{"PATH=" + os.Getenv("PATH")}, extra...)
}

// Run starts the child, waits for it, and guarantees it is gone and collected on every way out.
// A non-zero exit is not an error (see Result.ExitCode); a start failure, a cancelled context, a
// timeout, or an output over the cap is.
func Run(ctx context.Context, s Spec) (*Result, error) {
	path, err := exec.LookPath(s.Path)
	if err != nil {
		return nil, fmt.Errorf("%w", ErrNotFound)
	}
	if s.Dir != "" && !filepath.IsAbs(path) { // else it would be looked for under Dir
		if path, err = filepath.Abs(path); err != nil {
			return nil, fmt.Errorf("%w", ErrNotFound)
		}
	}
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := s.MaxOutput
	if limit <= 0 {
		limit = 8 << 20
	}

	cmd := exec.Command(path, s.Args...) // not CommandContext: the kill below is ours, and kills the group
	cmd.Env = s.Env
	if cmd.Env == nil {
		cmd.Env = SafeEnv()
	}
	cmd.Dir = s.Dir
	if s.Stdin != nil {
		cmd.Stdin = bytes.NewReader(s.Stdin)
	}
	isolate(cmd)

	overflow := make(chan struct{}, 2)
	out, errw := &capped{limit: limit, over: overflow}, &capped{limit: limit, over: overflow}
	cmd.Stdout, cmd.Stderr = out, errw

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("process: start: %w", err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	var runErr error
	select {
	case werr := <-waited:
		kill(cmd) // anything the child left running in its group goes too
		var ee *exec.ExitError
		if werr != nil && !errors.As(werr, &ee) {
			runErr = fmt.Errorf("process: %w", werr)
		}
	case <-overflow:
		runErr = ErrOutputLimit
		stop(cmd, waited)
	case <-ctx.Done():
		runErr = ctx.Err()
		stop(cmd, waited)
	}
	if runErr == nil && (out.exceeded() || errw.exceeded()) {
		runErr = ErrOutputLimit
	}
	if runErr != nil {
		return nil, runErr
	}
	return &Result{ExitCode: cmd.ProcessState.ExitCode(), Stdout: out.Bytes(), Stderr: errw.Bytes()}, nil
}

// Isolate and KillGroup are Run's process-group handling, for a child that outlives one call
// (a persistent worker). Isolate before Start; KillGroup does not wait.
func Isolate(cmd *exec.Cmd)   { isolate(cmd) }
func KillGroup(cmd *exec.Cmd) { kill(cmd) }

// stop kills the child's whole group and waits (bounded) for the reaper goroutine.
func stop(cmd *exec.Cmd, waited <-chan error) {
	kill(cmd)
	select {
	case <-waited:
	case <-time.After(KillWait):
	}
}

// capped keeps at most limit bytes and signals once when more arrives.
type capped struct {
	buf   bytes.Buffer
	limit int64
	over  chan<- struct{}
	hit   bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.limit - int64(c.buf.Len()); int64(len(p)) > room {
		if !c.hit {
			c.hit = true
			select {
			case c.over <- struct{}{}:
			default:
			}
		}
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return 0, io.ErrShortWrite // the child gets EPIPE and is killed anyway
	}
	return c.buf.Write(p)
}

func (c *capped) Bytes() []byte  { return c.buf.Bytes() }
func (c *capped) exceeded() bool { return c.hit }
