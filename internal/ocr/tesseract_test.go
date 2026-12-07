package ocr

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
)

func settings(t *testing.T) *config.OCRSettings {
	t.Helper()
	s, err := config.LoadFrom(func(k string) (string, bool) {
		return map[string]string{"FSA_OCR_ENABLED": "true", "FSA_OCR_DEFAULT_LANGUAGES": "eng", "FSA_OCR_ALLOWED_LANGUAGES": "eng", "FSA_OCR_TEMP_DIR": t.TempDir()}[k], k != ""
	}, "ocr")
	if err != nil {
		t.Fatal(err)
	}
	return &s.OCR
}

func TestParseTSV(t *testing.T) {
	const tsv = "level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext\n" +
		"4\t1\t1\t1\t1\t0\t5\t5\t90\t20\t-1\t\n" +
		"5\t1\t1\t1\t1\t1\t10\t20\t30\t15\t96.123456\tHello\n" +
		"5\t1\t1\t1\t1\t2\t45\t20\t300\t15\t-1\tWorld\n" + // box runs off the page, no confidence
		"5\t1\t1\t1\t2\t1\t10\t40\t30\t15\t80\t   \n" + // blank text: dropped
		"5\t1\t1\t1\t2\t2\tx\t40\t30\t15\t80\tBad\n" // unparsable geometry: dropped
	w := ParseTSV(tsv, 100, 60)
	if len(w) != 2 {
		t.Fatalf("words: %+v", w)
	}
	if w[0].Text != "Hello" || w[0].Confidence == nil || *w[0].Confidence != 0.9612 || w[0].Line != 1 {
		t.Fatalf("first: %+v", w[0])
	}
	if w[1].Confidence != nil || w[1].Left != 45 || w[1].W != 55 {
		t.Fatalf("second must have nil confidence and a clamped box: %+v", w[1])
	}
}

func TestReadyReportsMissingBinary(t *testing.T) {
	cfg := settings(t)
	cfg.TesseractBinary = "/definitely/not/tesseract"
	if rd := NewTesseract(cfg).engineReady(context.Background()); rd.Ready || rd.Reason != ReasonNotInstalled {
		t.Fatalf("got %+v", rd)
	}
}

func TestReadyAgainstRealTesseract(t *testing.T) {
	if _, err := exec.LookPath("tesseract"); err != nil {
		t.Skip("tesseract not installed")
	}
	cfg := settings(t)
	e := NewTesseract(cfg)
	ctx := context.Background()
	if v := e.Version(ctx); v == "unknown" || v == "" {
		t.Fatalf("version: %q", v)
	}
	if rd := e.engineReady(ctx); !rd.Ready {
		t.Skipf("eng not provisioned here: %+v", rd)
	}
	cfg.DefaultLangs = []string{"ind"} // not provisioned on a typical host
	e = NewTesseract(cfg)
	if langs, _, _ := e.InstalledLanguages(ctx); !langs["ind"] {
		if rd := e.engineReady(ctx); rd.Ready || rd.Reason != ReasonLangMissing {
			t.Fatalf("missing language must be reported by code: %+v", rd)
		}
	}
}

func TestRecognizeBlankPageHasNoWords(t *testing.T) {
	if _, err := exec.LookPath("tesseract"); err != nil {
		t.Skip("tesseract not installed")
	}
	cfg := settings(t)
	e := NewTesseract(cfg)
	if !e.engineReady(context.Background()).Ready {
		t.Skip("eng not provisioned")
	}
	blank := newGray(64, 32)
	for i := range blank.Pix {
		blank.Pix[i] = 255
	}
	words, err := e.recognize(context.Background(), blank, []string{"eng"}, 6)
	if err != nil || len(words) != 0 {
		t.Fatalf("%v %+v", err, words)
	}
	// the per-call directory is gone however the call ended
	if left, _ := filepath.Glob(filepath.Join(cfg.TempDir, workdirPrefix+"*")); len(left) != 0 {
		t.Fatalf("workdir leaked: %v", left)
	}
}

func TestRecognizeRefusesBadInputBeforeRunning(t *testing.T) {
	e := NewTesseract(settings(t))
	ctx := context.Background()
	for name, tc := range map[string]struct {
		gray *grayImage
		lang string
		psm  int
		code string
	}{
		"language": {newGray(10, 10), "eng; rm -rf", 6, "ocr_engine_failed"},
		"psm":      {newGray(10, 10), "eng", 11, "ocr_engine_failed"},
		"too long": {newGray(40000, 1), "eng", 6, "payload_too_large"},
	} {
		_, err := e.recognize(ctx, tc.gray, []string{tc.lang}, tc.psm)
		if got, ok := apperr.As(err); !ok || got.Code != tc.code {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestSweepOnlyRemovesOldPrefixedRealDirs(t *testing.T) {
	root := t.TempDir()
	old, fresh, other := filepath.Join(root, workdirPrefix+"old"), filepath.Join(root, workdirPrefix+"fresh"), filepath.Join(root, "keep")
	for _, d := range []string{old, fresh, other} {
		_ = os.Mkdir(d, 0o700)
	}
	past := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(old, past, past)
	_ = os.Chtimes(other, past, past)
	if n := SweepStaleWorkdirs(root, time.Hour); n != 1 {
		t.Fatalf("removed %d", n)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("old dir must be gone")
	}
	for _, d := range []string{fresh, other} {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("%s must stay", d)
		}
	}
}

func TestWorkdirProblem(t *testing.T) {
	if WorkdirProblem(t.TempDir()) != "" {
		t.Fatal("usable dir")
	}
	if WorkdirProblem("/definitely/not/here") != ReasonTempDir {
		t.Fatal("missing dir must be temp_dir_unusable")
	}
}

// A deployment that keeps its language data in its own directory: the proof that a language
// loads must be made against that directory, not against the engine's default one.
func TestReadyProvesLanguagesInTheConfiguredTessdata(t *testing.T) {
	dir, err := filepath.Abs("../../models/ocr/tessdata")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ind.traineddata")); err != nil {
		t.Skip("ind not provisioned in models/ocr/tessdata")
	}
	if _, err := exec.LookPath("tesseract"); err != nil {
		t.Skip("tesseract not installed")
	}
	cfg := settings(t)
	cfg.TessdataDir, cfg.DefaultLangs = dir, []string{"eng", "ind"}
	if rd := NewTesseract(cfg).engineReady(context.Background()); !rd.Ready || rd.Reason != "" {
		t.Fatalf("got %+v", rd)
	}
}
