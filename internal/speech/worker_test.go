//go:build unix

package speech

// The process boundary, tested against a scripted stand-in for fsa-stt-helper: what is under
// test is how the parent treats a child that misbehaves, which the real one will not do on cue.

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
}

func fakeModel(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range []string{"model.bin", "tokenizer.json", "vocabulary.txt", "silero_vad_v6.onnx"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteModelManifest(dir, "test", "", "rev1"); err != nil {
		t.Fatal(err)
	}
	return dir
}

// wav is 0.1 s of silence.
func wav(t *testing.T) string {
	t.Helper()
	const n = 1600
	b := []byte("RIFF")
	b = binary.LittleEndian.AppendUint32(b, 36+2*n)
	b = append(b, "WAVEfmt "...)
	b = binary.LittleEndian.AppendUint32(b, 16)
	for _, v := range []uint16{1, 1} {
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	b = binary.LittleEndian.AppendUint32(b, 16000)
	b = binary.LittleEndian.AppendUint32(b, 32000)
	for _, v := range []uint16{2, 16} {
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, 2*n)
	b = append(b, make([]byte, 2*n)...)
	path := filepath.Join(t.TempDir(), "a")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func scripted(t *testing.T, body string) (*NativeSTT, string) {
	t.Helper()
	needsPOSIXShell(t)
	dir := t.TempDir()
	helper := filepath.Join(dir, "helper.sh")
	starts := filepath.Join(dir, "starts")
	script := fmt.Sprintf("#!/bin/sh\necho $$ >> %q\n%s\n", starts, body)
	if err := os.WriteFile(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	stt := NewNativeSTT(&config.STTSettings{
		Enabled: true, HelperBinary: helper, Model: fakeModel(t),
		FFmpegBinary: "ffmpeg", FFprobeBinary: "ffprobe", DecodeTimeout: 30 * time.Second,
		MaxAudioSecond: 10, LoadRetry: time.Minute,
	})
	t.Cleanup(stt.Close)
	return stt, starts
}

func started(t *testing.T, starts string) []int {
	t.Helper()
	raw, _ := os.ReadFile(starts)
	var pids []int
	for _, f := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, pid)
	}
	return pids
}

// answer reads one request (0.1 s of audio = 6400 bytes) and answers it, for ever.
const answer = `echo '{"event":"ready","ok":true}'
while IFS= read -r header; do
  id=$(printf '%s' "$header" | sed 's/.*"id":"\([^"]*\)".*/\1/')
  head -c 6400 >/dev/null
  printf '{"id":"%s","ok":true,"language":"id","language_probability":0.912345,"segments":[{"start":0,"end":1,"text":"satu"},{"start":1,"end":2,"text":""},{"start":2,"end":3,"text":"dua"}]}\n' "$id"
done`

func reasonOf(t *testing.T, err error) (code string, reason any) {
	t.Helper()
	e, ok := apperr.As(err)
	if !ok {
		t.Fatalf("not an apperr: %v", err)
	}
	return e.Code, e.Details["reason"]
}

func TestWorkerAnswersInItsOwnGroupAndIsRestartedAfterBeingKilled(t *testing.T) {
	requireFFmpeg(t)
	stt, starts := scripted(t, answer)
	audio := wav(t)

	got, err := stt.Transcribe(context.Background(), audio, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "satu dua" || got.Duration != 0.1 || got.Language == nil || got.LanguageP == nil || *got.LanguageP != 0.9123 {
		t.Fatalf("detected: %+v", got)
	}
	if got, err = stt.Transcribe(context.Background(), audio, "id", false); err != nil || got.LanguageP != nil || len(got.Segments) != 0 {
		t.Fatalf("given language: %+v %v", got, err)
	}

	pid := started(t, starts)[0]
	if pgid, err := syscall.Getpgid(pid); err != nil || pgid != pid {
		t.Fatalf("worker is not its own process group: pid=%d pgid=%d %v", pid, pgid, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := stt.Transcribe(context.Background(), audio, "", false); err != nil {
		t.Fatal(err)
	}
	if n := len(started(t, starts)); n != 2 {
		t.Fatalf("starts = %d, want 2", n)
	}
}

func TestWorkerThatDiesOnARequestIsNotAskedAgain(t *testing.T) {
	requireFFmpeg(t)
	stt, starts := scripted(t, `echo '{"event":"ready","ok":true}'
IFS= read -r header; head -c 6400 >/dev/null; exit 7`)
	_, err := stt.Transcribe(context.Background(), wav(t), "", false)
	if code, _ := reasonOf(t, err); code != "internal_error" {
		t.Fatalf("code = %s", code)
	}
	if n := len(started(t, starts)); n != 1 {
		t.Fatalf("the request was replayed: %d starts", n)
	}
}

func TestWorkerOversizedLineIsALoadFailureAndIsRemembered(t *testing.T) {
	requireFFmpeg(t)
	stt, starts := scripted(t, `printf '{"event":"ready","pad":"'; head -c 200000 /dev/zero | tr '\0' 'A'; printf '"}\n'; sleep 30`)
	for range 3 {
		code, reason := reasonOf(t, stt.WarmUp(context.Background()))
		if code != "speech_engine_unavailable" || reason != "engine_failed_to_load" {
			t.Fatalf("%s %v", code, reason)
		}
	}
	if n := len(started(t, starts)); n != 1 {
		t.Fatalf("a broken load was retried at once: %d starts", n)
	}
	if got := stt.Ready(); got != "engine_failed_to_load" {
		t.Fatalf("Ready = %q", got)
	}
}

func TestWorkerCancelKillsTheHelper(t *testing.T) {
	requireFFmpeg(t)
	stt, starts := scripted(t, `echo '{"event":"ready","ok":true}'; exec sleep 60`)
	if err := stt.WarmUp(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := stt.Transcribe(ctx, wav(t), "", false); err != context.DeadlineExceeded {
		t.Fatalf("err = %v", err)
	}
	if err := syscall.Kill(started(t, starts)[0], 0); err != syscall.ESRCH {
		t.Fatalf("helper still running: %v", err)
	}
}

func TestModelManifestRefusals(t *testing.T) {
	check := func(dir, pin string) string {
		reason, _ := checkModel(dir, pin, true)
		return reason
	}
	dir := fakeModel(t)
	if r := check(dir, "rev1"); r != "" {
		t.Fatalf("good model: %s", r)
	}
	if r := check(dir, "rev2"); r != "model_not_verified" {
		t.Fatalf("wrong pin: %q", r)
	}

	changed := fakeModel(t) // same size, other bytes
	if err := os.WriteFile(filepath.Join(changed, "model.bin"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := check(changed, ""); r != "model_not_verified" {
		t.Fatalf("changed file: %q", r)
	}

	extra := fakeModel(t)
	if err := os.WriteFile(filepath.Join(extra, "preprocessor_config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := check(extra, ""); r != "model_not_verified" {
		t.Fatalf("unlisted file: %q", r)
	}

	bare := fakeModel(t)
	if err := os.Remove(filepath.Join(bare, ManifestFile)); err != nil {
		t.Fatal(err)
	}
	if r := check(bare, ""); r != "model_not_verified" {
		t.Fatalf("no manifest: %q", r)
	}
	if err := os.Remove(filepath.Join(bare, "tokenizer.json")); err != nil {
		t.Fatal(err)
	}
	if r := check(bare, ""); r != "model_not_provisioned" {
		t.Fatalf("no tokenizer: %q", r)
	}
}
