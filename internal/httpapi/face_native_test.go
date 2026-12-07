//go:build opencv

package httpapi

// Reliability tests of the REAL Face stack (OpenCV models, real HTTP server, real files). No fakes.
// They need the LFW subset (FSA_TEST_LFW or ~/.cache/esas-fsa-testdata/lfw) and skip, loudly, without it.

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"gocv.io/x/gocv"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face/opencv"
	"github.com/esas/supports-go/internal/liveness"
)

func lfwPerson(t *testing.T, n int) [][]byte {
	t.Helper()
	root := os.Getenv("FSA_TEST_LFW")
	if root == "" {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, ".cache", "esas-fsa-testdata", "lfw")
	}
	dir := filepath.Join(root, "George_W_Bush")
	files, err := os.ReadDir(dir)
	if err != nil || len(files) < n {
		t.Skipf("SKIPPED (native Face reliability test needs LFW images): %s unavailable", dir)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
	var out [][]byte
	for _, f := range files[:n] {
		b, _ := os.ReadFile(filepath.Join(dir, f.Name()))
		out = append(out, b)
	}
	return out
}

// mjpegClip writes a real video file (MJPG/AVI) from stills, `repeat` times over.
func mjpegClip(t *testing.T, stills [][]byte, repeat int) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "clip.avi")
	w, err := gocv.VideoWriterFile(path, "MJPG", 8, 250, 250, true)
	if err != nil {
		t.Skipf("SKIPPED: cannot write test video: %v", err)
	}
	for r := 0; r < repeat; r++ {
		for _, s := range stills {
			m, _ := gocv.IMDecode(s, gocv.IMReadColor)
			small := gocv.NewMat()
			_ = gocv.Resize(m, &small, image.Pt(250, 250), 0, 0, gocv.InterpolationLinear)
			_ = w.Write(small)
			small.Close()
			m.Close()
		}
	}
	w.Close()
	b, _ := os.ReadFile(path)
	return b
}

type nativeEnv struct {
	url      string
	srv      *httptest.Server
	tmp      string
	imgs     [][]byte
	clip     []byte
	close    func()
	baseMats int
}

func startNative(t *testing.T, extra map[string]string) *nativeEnv {
	t.Helper()
	imgs := lfwPerson(t, 8)
	tmp := t.TempDir() // every upload temp file must land (and be removed) here
	t.Setenv("TMPDIR", tmp)
	env := map[string]string{"FSA_API_KEYS": "k:secret", "FSA_CHALLENGE_SECRET": "x", "FSA_RATE_LIMIT_PER_MINUTE": "0",
		"FSA_FACE_MODEL_DIR": filepath.Join("..", "..", "models", "face"), "FSA_FACE_MODEL_LICENSE_ACK": opencv.LicenseAck}
	for k, v := range extra {
		env[k] = v
	}
	cfg, err := config.LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "face")
	if err != nil {
		t.Fatal(err)
	}
	eng := opencv.New(&cfg.Face)
	if err := eng.Load(); err != nil {
		t.Fatalf("real engine did not load: %v", err)
	}
	ch, _ := liveness.NewService("x", cfg.Liveness.TTL, cfg.Liveness.ActionCount, cfg.Liveness.Actions)
	h := New(Deps{Settings: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Face: eng, Sampler: opencv.NewSampler(&cfg.Face), Challenges: ch})
	// The development sandbox may deny IPv6 loopback. Bind the native regression
	// server explicitly to IPv4 so the required -tags opencv suite exercises the
	// real HTTP/native stack instead of failing during test setup.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("native regression server IPv4 listen: %v", err)
	}
	srv := &httptest.Server{Config: &http.Server{Handler: h}, Listener: ln}
	srv.Start()
	e := &nativeEnv{baseMats: liveMats(), url: srv.URL, srv: srv, tmp: tmp, imgs: imgs, clip: mjpegClip(t, imgs[5:8], 4)}
	e.close = func() { srv.Close(); eng.Close() }
	t.Cleanup(e.close)
	return e
}

func (e *nativeEnv) verifyImage() (*http.Request, error) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for i := 0; i < 5; i++ {
		fw, _ := mw.CreatePart(partHeader("images", fmt.Sprintf("r%d.jpg", i), "image/jpeg"))
		fw.Write(e.imgs[i])
	}
	fw, _ := mw.CreatePart(partHeader("image", "c.jpg", "image/jpeg"))
	fw.Write(e.imgs[5])
	mw.Close()
	req, err := http.NewRequest("POST", e.url+"/api/v1/face/verify-image", &b)
	if err == nil {
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-API-Key", "secret")
	}
	return req, err
}

func (e *nativeEnv) verifyVideo() (*http.Request, error) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for i := 0; i < 5; i++ {
		fw, _ := mw.CreatePart(partHeader("images", fmt.Sprintf("r%d.jpg", i), "image/jpeg"))
		fw.Write(e.imgs[i])
	}
	fw, _ := mw.CreatePart(partHeader("video", "v.avi", "video/x-msvideo"))
	fw.Write(e.clip)
	mw.Close()
	req, err := http.NewRequest("POST", e.url+"/api/v1/face/verify", &b)
	if err == nil {
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-API-Key", "secret")
	}
	return req, err
}

func partHeader(field, filename, ct string) map[string][]string {
	return map[string][]string{"Content-Disposition": {fmt.Sprintf(`form-data; name=%q; filename=%q`, field, filename)}, "Content-Type": {ct}}
}

func fdCount() int {
	ents, _ := os.ReadDir("/dev/fd")
	return len(ents)
}

func settle(t *testing.T, e *nativeEnv, baseG, baseFD int) {
	t.Helper()
	if m := liveMats(); m >= 0 && m != e.baseMats {
		t.Fatalf("native Mat leak: %d live Mats, %d at start", m, e.baseMats)
	}
	http.DefaultClient.CloseIdleConnections()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseG+2 && fdCount() <= baseFD+2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if g := runtime.NumGoroutine(); g > baseG+2 {
		buf := make([]byte, 1<<16)
		t.Fatalf("goroutine leak: %d -> %d\n%s", baseG, g, buf[:runtime.Stack(buf, true)])
	}
	if f := fdCount(); f > baseFD+2 {
		t.Fatalf("file descriptor leak: %d -> %d", baseFD, f)
	}
	if ents, _ := os.ReadDir(e.tmp); len(ents) > 0 {
		var names []string
		for _, x := range ents {
			names = append(names, x.Name())
		}
		t.Fatalf("temporary files left behind: %v", names)
	}
}

func TestNativeFaceConcurrencyLevels(t *testing.T) {
	e := startNative(t, nil)
	for _, kind := range []string{"image", "video"} {
		for _, n := range []int{1, 3, 5, 10, 20} {
			http.DefaultClient.CloseIdleConnections()
			time.Sleep(200 * time.Millisecond)
			baseG, baseFD := runtime.NumGoroutine(), fdCount()
			var wg sync.WaitGroup
			codes := make([]int, n)
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					var req *http.Request
					if kind == "image" {
						req, _ = e.verifyImage()
					} else {
						req, _ = e.verifyVideo()
					}
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						codes[i] = -1
						return
					}
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					codes[i] = resp.StatusCode
				}(i)
			}
			wg.Wait()
			for i, c := range codes {
				if c != 200 {
					t.Fatalf("%s x%d: request %d got %d", kind, n, i, c)
				}
			}
			settle(t, e, baseG, baseFD)
			t.Logf("%s concurrency %d: all 200, no goroutine/fd/temp-file leak", kind, n)
		}
	}
}

// The client walks away mid-request: the slot is freed, nothing is left behind, and the server keeps serving.
func TestNativeFaceClientCancellation(t *testing.T) {
	e := startNative(t, map[string]string{"FSA_MAX_CONCURRENT_INFERENCES": "1"})
	e.clip = mjpegClip(t, e.imgs[5:8], 60) // longer clip: decoding+scoring takes noticeable time
	baseG, baseFD := runtime.NumGoroutine(), fdCount()
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(5+i*15)*time.Millisecond)
		req, _ := e.verifyVideo()
		resp, err := http.DefaultClient.Do(req.WithContext(ctx))
		if err == nil {
			resp.Body.Close()
		}
		cancel()
	}
	time.Sleep(300 * time.Millisecond)
	req, _ := e.verifyImage() // the single slot must be free again
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("server did not recover after client cancellations: %v %v", err, resp)
	}
	resp.Body.Close()
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("slot was held after cancel: next request took %v", d)
	}
	settle(t, e, baseG, baseFD)
}

// Overload: one slot, a short queue timeout, many requests -> the surplus is refused 503 busy quickly with Retry-After.
func TestNativeFaceBackpressure(t *testing.T) {
	e := startNative(t, map[string]string{"FSA_MAX_CONCURRENT_INFERENCES": "1", "FSA_INFERENCE_QUEUE_TIMEOUT_SECONDS": "0.05"})
	e.clip = mjpegClip(t, e.imgs[5:8], 40)
	var wg sync.WaitGroup
	var mu sync.Mutex
	counts := map[int]int{}
	retryAfter := true
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := e.verifyVideo()
			resp, err := http.DefaultClient.Do(req)
			c := -1
			if err == nil {
				c = resp.StatusCode
				if c == 503 && resp.Header.Get("Retry-After") == "" {
					mu.Lock()
					retryAfter = false
					mu.Unlock()
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			mu.Lock()
			counts[c]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	t.Logf("status counts under overload: %v", counts)
	if counts[200] < 1 || counts[503] < 1 || counts[-1] > 0 || len(counts) > 2 {
		t.Fatalf("expected some 200 and some 503, nothing else: %v", counts)
	}
	if !retryAfter {
		t.Fatal("503 busy without Retry-After")
	}
}

// Graceful shutdown: an in-flight request completes after Shutdown begins.
func TestNativeFaceGracefulShutdown(t *testing.T) {
	e := startNative(t, nil)
	e.clip = mjpegClip(t, e.imgs[5:8], 30)
	done := make(chan int, 1)
	go func() {
		req, _ := e.verifyVideo()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- -1
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	time.Sleep(150 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	if err := shutdownTestServer(ctx, e.srv); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if c := <-done; c != 200 {
		t.Fatalf("in-flight request was cut off by shutdown: %d", c)
	}
	t.Logf("graceful shutdown completed in %v with the in-flight request answered 200", time.Since(start))
	if strings.Contains(e.url, "never") {
		t.Fatal()
	}
}

func shutdownTestServer(ctx context.Context, s *httptest.Server) error {
	s.Config.SetKeepAlivesEnabled(false)
	err := s.Config.Shutdown(ctx)
	s.Close()
	return err
}
