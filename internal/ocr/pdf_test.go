// The parent's side of the PDF worker: what a worker says is not believed unless it is the
// protocol, and a worker never outlives its request. The workers here are shell scripts.
package ocr

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

func fakeWorker(t *testing.T, body string) (*config.OCRSettings, string) {
	t.Helper()
	dir := t.TempDir()
	worker := filepath.Join(dir, "worker")
	if err := os.WriteFile(worker, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	document := filepath.Join(dir, "document.pdf")
	if err := os.WriteFile(document, []byte("%PDF-1.7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := settings(t)
	cfg.PDFWorkerCommand = []string{worker}
	return cfg, document
}

func wantError(t *testing.T, err error, status int, code string, details map[string]string) {
	t.Helper()
	e, ok := apperr.As(err)
	if !ok || e.Status != status || e.Code != code {
		t.Fatalf("got %v, want %d %s", err, status, code)
	}
	for k, v := range details {
		if got, _ := e.Details[k].(string); got != v {
			t.Fatalf("details[%q] = %v, want %q", k, e.Details[k], v)
		}
	}
}

func TestPDFWorkerIsNotBelieved(t *testing.T) {
	const ask = "read line\n"
	for name, c := range map[string]struct {
		body    string
		status  int
		code    string
		details map[string]string
	}{
		"not json":          {ask + "echo 'Segmentation fault'\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_worker_protocol"}},
		"dies unanswered":   {ask + "exit 139\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_parser_failed"}},
		"no frame length":   {ask + `echo '{"ok":true,"result":{"pages":1}}'` + "\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_worker_protocol"}},
		"frame not asked":   {ask + `echo '{"ok":true,"binary":999999999999,"result":{"pages":1}}'` + "\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_worker_protocol"}},
		"frame cut short":   {ask + `echo '{"ok":true,"binary":100,"result":{"pages":1}}'` + "\nprintf abc\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_parser_failed"}},
		"negative pages":    {ask + `echo '{"ok":true,"binary":0,"result":{"pages":-1}}'` + "\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_worker_protocol"}},
		"endless header":    {ask + "head -c 2097152 /dev/zero | tr '\\0' a\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_worker_protocol"}},
		"password":          {ask + `echo '{"ok":false,"binary":0,"error":"password"}'` + "\n", 422, "pdf_password_protected", nil},
		"undecodable":       {ask + `echo '{"ok":false,"binary":0,"error":"decode"}'` + "\n", 422, "document_decode_failed", nil},
		"unknown complaint": {ask + `echo '{"ok":false,"binary":0,"error":"/etc/passwd"}'` + "\n", 422, "document_decode_failed", map[string]string{"reason": "pdf_parser_failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, document := fakeWorker(t, c.body)
			ctx, cancel := WithDeadline(context.Background(), 20*time.Second)
			defer cancel()
			d, err := openPDF(ctx, cfg, document)
			if err == nil {
				d.Close()
				t.Fatal("opened")
			}
			wantError(t, err, c.status, c.code, c.details)
		})
	}
}

func TestPDFWorkerFrameLimit(t *testing.T) {
	cfg, document := fakeWorker(t, `read line
echo '{"ok":true,"binary":0,"result":{"pages":1}}'
read line
echo '{"ok":true,"binary":2097152,"result":{}}'
exec sleep 30
`)
	cfg.PDFMaxFrameMB = 1
	d, err := openPDF(context.Background(), cfg, document)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, err = d.native(0)
	wantError(t, err, 413, "payload_too_large", map[string]string{"limit": "pdf_frame_bytes"})
}

// gone reports whether the process whose pid is in file has ended.
func gone(t *testing.T, file string) bool {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("the worker never started its child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
	}
	return false
}

func TestPDFWorkerDoesNotOutliveItsRequest(t *testing.T) {
	for name, c := range map[string]struct {
		deadline time.Duration
		leave    bool // the client goes away
		status   int
		code     string
	}{
		"time up":     {500 * time.Millisecond, false, 504, "processing_timeout"},
		"client gone": {20 * time.Second, true, 499, "client_disconnected"},
	} {
		t.Run(name, func(t *testing.T) {
			child := filepath.Join(t.TempDir(), "child.pid")
			cfg, document := fakeWorker(t, "sleep 60 &\necho $! > '"+child+"'\nwait\n")
			ctx, cancel := WithDeadline(context.Background(), c.deadline)
			defer cancel()
			if c.leave {
				time.AfterFunc(500*time.Millisecond, cancel)
			}
			started := time.Now()
			_, err := openPDF(ctx, cfg, document)
			wantError(t, err, c.status, c.code, nil)
			if took := time.Since(started); took > 5*time.Second {
				t.Fatalf("took %v", took)
			}
			if !gone(t, child) {
				t.Fatal("the worker's own child is still running")
			}
		})
	}
}

func TestPDFWorkerSeesNoSecrets(t *testing.T) {
	t.Setenv("FSA_API_KEYS", "tenant:topsecret")
	seen := filepath.Join(t.TempDir(), "env")
	cfg, document := fakeWorker(t, "env > '"+seen+"'\n")
	if d, err := openPDF(context.Background(), cfg, document); err == nil {
		d.Close()
	}
	env, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(env), "topsecret") || strings.Contains(string(env), "FSA_") {
		t.Fatalf("the worker inherited our settings:\n%s", env)
	}
}

// S2-06: a page the engine cannot read for its length is a 413, not a 500.
func TestRecognizeRefusesAPageTooLongForTheEngine(t *testing.T) {
	_, err := NewTesseract(settings(t)).recognize(context.Background(), &grayImage{W: maxImageSide + 1, H: 1, Pix: make([]byte, maxImageSide+1)}, []string{"eng"}, 3)
	wantError(t, err, 413, "payload_too_large", map[string]string{"limit": "image_side_pixels"})
}
