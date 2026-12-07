package ocr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/esas/supports-go/internal/apperr"
	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/process"
)

// Port of app/services/ocr/tesseract.py. Stable reason codes are the baseline's.
const (
	ReasonNotInstalled   = "engine_not_installed"
	ReasonFailedToRun    = "engine_failed_to_run"
	ReasonLangMissing    = "language_data_missing"
	ReasonLangUnreadable = "language_data_unreadable"
	ReasonLangNotLoad    = "language_data_not_loadable"
	ReasonTempDir        = "temp_dir_unusable"
	ReasonOSDMissing     = "orientation_data_missing"
	ReasonOSDNotLoadable = "orientation_data_not_loadable"
)

const (
	maxImageSide      = 32_767 // Tesseract keeps coordinates in 16 bits
	languageCache     = 30 * time.Second
	loadProofKeep     = 5 * time.Minute
	loadProofTimeout  = 30 * time.Second
	versionTimeout    = 10 * time.Second
	listLangsTimeout  = 15 * time.Second
	workdirPrefix     = "fsa-ocr-" // same prefix as the baseline: the boot sweep recognises it
	maxEngineOutBytes = 64 << 20
)

var (
	languageRE  = regexp.MustCompile(`^[a-z]{3}(?:_[a-z]{2,8})?$`)
	versionRE   = regexp.MustCompile(`(\d+\.\d+(?:\.\d+)?\S*)`)
	headerDirRE = regexp.MustCompile(`"(.+)"`)
)

// Word is one recognised word, in pixels of the image it came from. Confidence is nil when
// Tesseract gave none (-1).
type Word struct {
	Text              string
	Confidence        *float64 // 0..1
	Left, Top, W, H   int
	Block, Para, Line int
}

type Tesseract struct {
	cfg *config.OCRSettings

	asking  sync.Mutex // one probe at a time; the rest find the answer cached
	mu      sync.Mutex
	version string
	langs   map[string]bool
	langsAt time.Time
	dataDir string
	proofs  map[string]proof
}

type proof struct {
	sig    string
	at     time.Time
	loaded bool
}

func NewTesseract(cfg *config.OCRSettings) *Tesseract {
	return &Tesseract{cfg: cfg, proofs: map[string]proof{}}
}

func (t *Tesseract) Name() string { return "tesseract" }

func (t *Tesseract) env() []string {
	n := strconv.Itoa(t.cfg.EngineThreads)
	// One OpenMP thread per page by default: concurrency comes from requests, which the gate bounds.
	return process.SafeEnv("LC_ALL=C", "OMP_THREAD_LIMIT="+n, "OMP_NUM_THREADS="+n)
}

func (t *Tesseract) tessdata() []string {
	if t.cfg.TessdataDir == "" {
		return nil
	}
	dir, err := filepath.Abs(t.cfg.TessdataDir) // the child works in a directory of its own
	if err != nil {
		dir = t.cfg.TessdataDir
	}
	return []string{"--tessdata-dir", dir}
}

func (t *Tesseract) Version(ctx context.Context) string {
	t.mu.Lock()
	v := t.version
	t.mu.Unlock()
	if v != "" {
		return v
	}
	t.asking.Lock()
	defer t.asking.Unlock()
	res, err := process.Run(ctx, process.Spec{Path: t.cfg.TesseractBinary, Args: []string{"--version"}, Env: t.env(), Timeout: versionTimeout})
	v = "unknown"
	if err == nil {
		first, _, _ := strings.Cut(string(append(res.Stdout, res.Stderr...)), "\n")
		if m := versionRE.FindString(first); m != "" {
			v = m
		}
	}
	t.mu.Lock()
	t.version = v
	t.mu.Unlock()
	return v
}

// reason maps a process error to the stable readiness code.
func reason(err error) string {
	if errors.Is(err, process.ErrNotFound) {
		return ReasonNotInstalled
	}
	return ReasonFailedToRun
}

// InstalledLanguages asks `--list-langs`, cached briefly so a freshly provisioned language is seen.
func (t *Tesseract) InstalledLanguages(ctx context.Context) (map[string]bool, string, error) {
	t.mu.Lock()
	if t.langs != nil && time.Since(t.langsAt) < languageCache {
		l := t.langs
		t.mu.Unlock()
		return l, "", nil
	}
	t.mu.Unlock()
	t.asking.Lock()
	defer t.asking.Unlock()
	return t.askLanguages(ctx)
}

// installed is InstalledLanguages for a request: the refusal a caller is given when the engine
// cannot be asked.
func (t *Tesseract) installed(ctx context.Context) (map[string]bool, error) {
	languages, why, err := t.InstalledLanguages(ctx)
	switch {
	case err == nil:
		return languages, nil
	case ctx.Err() != nil:
		return nil, checkpoint(ctx)
	case why == ReasonNotInstalled:
		return nil, unavailable("The OCR engine is not installed on this server.", why)
	}
	return nil, unavailable("The OCR engine could not be started.", why)
}

func (t *Tesseract) askLanguages(ctx context.Context) (map[string]bool, string, error) {
	args := append([]string{"--list-langs"}, t.tessdata()...)
	res, err := process.Run(ctx, process.Spec{Path: t.cfg.TesseractBinary, Args: args, Env: t.env(), Timeout: listLangsTimeout})
	if err != nil {
		return nil, reason(err), err
	}
	if res.ExitCode != 0 {
		return nil, ReasonFailedToRun, errors.New("ocr: --list-langs failed")
	}
	lines := strings.Split(strings.TrimSpace(string(res.Stdout)), "\n")
	dir := ""
	if len(lines) > 0 {
		if m := headerDirRE.FindStringSubmatch(lines[0]); m != nil {
			dir = m[1]
		}
	}
	langs := map[string]bool{}
	for _, l := range lines[min(1, len(lines)):] {
		if l = strings.TrimSpace(l); languageRE.MatchString(l) {
			langs[l] = true
		}
	}
	t.mu.Lock()
	t.langs, t.langsAt, t.dataDir = langs, time.Now(), dir
	t.mu.Unlock()
	return langs, "", nil
}

// Ready reports whether a document could be read now - not whether files with the right names
// exist: each default language is asked to load once, and again only when its file changes.
func (t *Tesseract) Ready(ctx context.Context) Readiness {
	if !visionAvailable {
		return Readiness{Reason: "image_library_not_installed"}
	}
	if _, err := pdfWorkerCommand(t.cfg); err != nil {
		return Readiness{Reason: "pdf_reader_not_installed"}
	}
	return t.engineReady(ctx)
}

// engineReady is the part of Ready that asks about Tesseract and its working directory.
func (t *Tesseract) engineReady(ctx context.Context) Readiness {
	if problem := WorkdirProblem(t.cfg.TempDir); problem != "" {
		return Readiness{Reason: problem}
	}
	installed, why, err := t.InstalledLanguages(ctx)
	if err != nil {
		return Readiness{Reason: why}
	}
	wanted := append([]string(nil), t.cfg.DefaultLangs...)
	sort.Strings(wanted)
	for _, c := range wanted {
		if !installed[c] {
			return Readiness{Reason: ReasonLangMissing}
		}
	}
	for _, c := range wanted {
		if t.unreadable(c) {
			return Readiness{Reason: ReasonLangUnreadable}
		}
	}
	for _, c := range wanted {
		if p := t.loadProblem(ctx, c); p != "" {
			return Readiness{Reason: p}
		}
	}
	return Readiness{Ready: true, Reason: t.orientationProblem(ctx, installed)}
}

func (t *Tesseract) orientationProblem(ctx context.Context, installed map[string]bool) string {
	if !t.cfg.AutoRotate {
		return ""
	}
	if !installed["osd"] {
		return ReasonOSDMissing
	}
	if t.unreadable("osd") || t.loadProblem(ctx, "osd") != "" {
		return ReasonOSDNotLoadable
	}
	return ""
}

func (t *Tesseract) dataFile(code string) string {
	dir := t.cfg.TessdataDir
	if dir == "" {
		t.mu.Lock()
		dir = t.dataDir
		t.mu.Unlock()
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, code+".traineddata")
}

func (t *Tesseract) unreadable(code string) bool {
	f := t.dataFile(code)
	if f == "" {
		return false
	}
	if st, err := os.Stat(f); err != nil || !st.Mode().IsRegular() {
		return false
	}
	h, err := os.Open(f)
	if err != nil {
		return true
	}
	_ = h.Close()
	return false
}

func (t *Tesseract) loadProblem(ctx context.Context, code string) string {
	if !languageRE.MatchString(code) {
		return ReasonLangNotLoad
	}
	sig := ""
	if st, err := os.Stat(t.dataFile(code)); err == nil {
		sig = fmt.Sprintf("%d/%d", st.Size(), st.ModTime().UnixNano())
	}
	t.mu.Lock()
	known, ok := t.proofs[code]
	t.mu.Unlock()
	if ok && known.sig == sig {
		age := time.Since(known.at)
		kept := sig != "" || age < loadProofKeep
		if (known.loaded && kept) || (!known.loaded && age < languageCache) {
			if known.loaded {
				return ""
			}
			return ReasonLangNotLoad
		}
	}
	res, err := t.run(ctx, append([]string{"-l", code, "--psm", "6"}, t.tessdata()...), blankPNG(), loadProofTimeout)
	if err != nil {
		if e, ok := apperr.As(err); ok && e.Details["reason"] != nil {
			return fmt.Sprint(e.Details["reason"])
		}
		return ReasonFailedToRun // it did not answer: that is not a verdict on the data
	}
	loaded := res.ExitCode == 0 && !loadFailure(string(res.Stderr))
	t.mu.Lock()
	t.proofs[code] = proof{sig: sig, at: time.Now(), loaded: loaded}
	t.mu.Unlock()
	if loaded {
		return ""
	}
	return ReasonLangNotLoad
}

// segmentation modes this service uses: a page (3), a block (6), one line (7), one word (8).
var segmentationModes = map[int]bool{3: true, 6: true, 7: true, 8: true}

// recognize reads an upright picture. langs were validated against the allow-list and are
// checked again here; psm is from the list above, never text from a caller.
func (t *Tesseract) recognize(ctx context.Context, gray *grayImage, langs []string, psm int) ([]Word, error) {
	for _, l := range langs {
		if !languageRE.MatchString(l) {
			return nil, engineFailed("Invalid language code.")
		}
	}
	if !segmentationModes[psm] {
		return nil, engineFailed("Invalid segmentation mode.")
	}
	if max(gray.W, gray.H) > maxImageSide {
		return nil, imageSideTooLong()
	}
	picture, err := encodePNG(gray)
	if err != nil {
		return nil, err
	}
	// `-c tessedit_create_tsv=1` and not the `tsv` config: that is a file under tessdata/configs,
	// which a directory holding only language data does not have.
	args := append([]string{"-l", strings.Join(langs, "+"), "--psm", strconv.Itoa(psm)}, t.tessdata()...)
	res, err := t.run(ctx, append(args, "-c", "tessedit_create_tsv=1"), picture, 0)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		text := string(res.Stderr)
		switch {
		case loadFailure(text):
			t.mu.Lock()
			t.langs = nil // what a request found out beats what was proved before it
			t.proofs = map[string]proof{}
			t.mu.Unlock()
			return nil, languageDataMissing()
		case strings.Contains(text, "Image too large"):
			return nil, imageSideTooLong()
		}
		// What Tesseract says can quote the document: none of it is kept.
		return nil, engineFailed("The OCR engine could not read this document.")
	}
	return ParseTSV(strings.ToValidUTF8(string(res.Stdout), "\uFFFD"), gray.W, gray.H), nil
}

const minOrientationConfidence = 2.0 // Tesseract's own guidance

var (
	rotateRE     = regexp.MustCompile(`(?m)^Rotate:\s*(\d+)`)
	confidenceRE = regexp.MustCompile(`(?m)^Orientation confidence:\s*([\d.]+)`)
)

// detectRotation is how many degrees clockwise turn the picture upright, 0 when it cannot tell.
func (t *Tesseract) detectRotation(ctx context.Context, gray *grayImage) (int, error) {
	if max(gray.W, gray.H) > maxImageSide {
		return 0, nil // the reading that follows says why
	}
	picture, err := encodePNG(gray)
	if err != nil {
		return 0, err
	}
	res, err := t.run(ctx, append([]string{"--psm", "0", "-l", "osd"}, t.tessdata()...), picture, 0)
	if err != nil {
		return 0, err
	}
	if res.ExitCode != 0 {
		return 0, nil // "too few characters" is how a page without text answers
	}
	rotate, confidence := rotateRE.FindSubmatch(res.Stdout), confidenceRE.FindSubmatch(res.Stdout)
	if rotate == nil || confidence == nil {
		return 0, nil
	}
	degrees, err1 := strconv.Atoi(string(rotate[1]))
	figure, err2 := strconv.ParseFloat(string(confidence[1]), 64)
	degrees %= 360
	if err1 != nil || err2 != nil || degrees%90 != 0 || figure < minOrientationConfidence {
		return 0, nil
	}
	return degrees, nil
}

// run puts the picture in a private directory of this call's own and deletes it however the
// call ends. Errors are the caller-facing ones.
func (t *Tesseract) run(ctx context.Context, opts []string, payload []byte, timeout time.Duration) (*process.Result, error) {
	unusable := unavailable("The OCR working directory cannot be used on this server.", ReasonTempDir)
	dir, err := PrivateDir(t.cfg.TempDir, "page-")
	if err != nil {
		return nil, unusable
	}
	defer os.RemoveAll(dir)
	pic := filepath.Join(dir, "page.png")
	if err := os.WriteFile(pic, payload, 0o600); err != nil {
		return nil, unusable
	}
	res, err := process.Run(ctx, process.Spec{
		Path: t.cfg.TesseractBinary, Args: append([]string{pic, "stdout"}, opts...), Dir: dir,
		Env: t.env(), Timeout: timeout, MaxOutput: maxEngineOutBytes,
	})
	switch {
	case err == nil:
		return res, nil
	case ctx.Err() != nil:
		return nil, checkpoint(ctx)
	case errors.Is(err, process.ErrNotFound):
		return nil, unavailable("The OCR engine is not installed on this server.", ReasonNotInstalled)
	case errors.Is(err, process.ErrOutputLimit):
		return nil, engineFailed("The OCR engine could not read this document.")
	}
	return nil, unavailable("The OCR engine could not be started.", ReasonFailedToRun)
}

func loadFailure(stderr string) bool {
	return strings.Contains(stderr, "Failed loading language") || strings.Contains(stderr, "Error opening data file")
}

// ParseTSV reads Tesseract's TSV: only word rows (level 5) with printable text, in the order given
// (reading order). Confidence 0-100 becomes 0-1 rounded to 4 places, -1 becomes nil; boxes outside
// the picture are clamped, not trusted.
func ParseTSV(tsv string, pageW, pageH int) []Word {
	var words []Word
	rows := strings.Split(tsv, "\n")
	for _, row := range rows[min(1, len(rows)):] {
		c := strings.Split(strings.TrimRight(row, "\r"), "\t")
		if len(c) < 12 || c[0] != "5" {
			continue
		}
		text := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return -1
		}, c[11]))
		if text == "" {
			continue
		}
		var n [8]int
		ok := true
		for i, col := range []int{2, 3, 4, 6, 7, 8, 9} {
			v, err := strconv.Atoi(c[col])
			if err != nil {
				ok = false
				break
			}
			n[i] = v
		}
		fig, ferr := strconv.ParseFloat(c[10], 64)
		if !ok || ferr != nil {
			continue
		}
		var conf *float64
		if fig >= 0 && fig <= 100 {
			v := round(fig/100, 4)
			conf = &v
		}
		left, top := clamp(n[3], 0, pageW), clamp(n[4], 0, pageH)
		w, h := clamp(n[5], 0, pageW-left), clamp(n[6], 0, pageH-top)
		words = append(words, Word{Text: text, Confidence: conf, Left: left, Top: top, W: w, H: h, Block: n[0], Para: n[1], Line: n[2]})
	}
	return words
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

// blankPNG is a small white picture: what a language is asked to "read" to prove that it loads.
func blankPNG() []byte {
	img := image.NewGray(image.Rect(0, 0, 64, 32))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

// PrivateDir makes a new directory only this user can enter, under dir ("" = the system's). The
// real path is used, links followed: Tesseract's image library rewrites a /tmp path on macOS.
func PrivateDir(dir, kind string) (string, error) {
	if dir == "" {
		dir = os.TempDir()
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errors.New("ocr: " + ReasonTempDir)
	}
	d, err := os.MkdirTemp(root, workdirPrefix+kind)
	if err != nil {
		return "", errors.New("ocr: " + ReasonTempDir)
	}
	return d, nil
}

// WorkdirProblem is "temp_dir_unusable" when a request could not make its working directory.
// Found out by making one and removing it: permission bits do not say what a read-only mount or a
// sandbox will refuse.
func WorkdirProblem(dir string) string {
	d, err := PrivateDir(dir, "probe-")
	if err != nil {
		return ReasonTempDir
	}
	_ = os.RemoveAll(d)
	return ""
}

// StaleWorkdirAge is how long a directory must be untouched before the boot sweep may remove it
// (STALE_WORKDIR_SECONDS in the baseline), so a sibling process's live directory is never taken.
const StaleWorkdirAge = 3600 * time.Second

// SweepStaleWorkdirs removes directories a killed process left behind: real directories only (a
// link is never followed), named with this service's prefix, untouched for olderThan. Returns how
// many were removed.
func SweepStaleWorkdirs(dir string, olderThan time.Duration) int {
	if dir == "" {
		dir = os.TempDir()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-olderThan)
	n := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), workdirPrefix) || e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			n++
		}
	}
	return n
}
