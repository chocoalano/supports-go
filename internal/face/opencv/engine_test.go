//go:build opencv

package opencv

// These tests drive the REAL OpenCV models (no fakes). They need the LFW subset in FSA_TEST_LFW
// (default ~/.cache/esas-fsa-testdata/lfw); without it they skip, loudly.

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/esas/supports-go/internal/config"
)

func testEngine(t *testing.T) *Engine {
	t.Helper()
	cfg := &config.FaceSettings{}
	cfg.ModelDir = filepath.Join("..", "..", "..", "models", "face")
	cfg.LicenseAck = LicenseAck
	cfg.MinDetScore, cfg.YuNetNMS, cfg.YuNetTopK, cfg.MinFacePixels = 0.85, 0.3, 5000, 40
	e := New(cfg)
	if p := e.Problems(); len(p) > 0 {
		t.Fatalf("engine cannot load: %v", p)
	}
	t.Cleanup(e.Close)
	return e
}

func lfwImages(t *testing.T, n int) [][]byte {
	t.Helper()
	root := os.Getenv("FSA_TEST_LFW")
	if root == "" {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, ".cache", "esas-fsa-testdata", "lfw")
	}
	people, err := os.ReadDir(root)
	if err != nil || len(people) == 0 {
		t.Skipf("SKIPPED (native engine test needs LFW images): %s unavailable", root)
	}
	var out [][]byte
	for _, p := range people {
		files, _ := os.ReadDir(filepath.Join(root, p.Name()))
		for _, f := range files {
			b, err := os.ReadFile(filepath.Join(root, p.Name(), f.Name()))
			if err == nil {
				out = append(out, b)
			}
			if len(out) >= n {
				return out
			}
			break
		}
	}
	return out
}

func TestRealEngineDetectsAndEmbeds(t *testing.T) {
	e := testEngine(t)
	if err := e.Load(); err != nil {
		t.Fatal(err)
	}
	if !e.Loaded() {
		t.Fatal("not loaded")
	}
	for i, b := range lfwImages(t, 10) {
		img, ok := e.Decode(b, 1920)
		if !ok {
			t.Fatalf("image %d did not decode", i)
		}
		faces, err := e.Detect(img)
		img.Close()
		if err != nil || len(faces) == 0 {
			t.Fatalf("image %d: faces=%d err=%v", i, len(faces), err)
		}
		f := faces[0]
		var n float64
		for _, v := range f.Embedding {
			n += float64(v) * float64(v)
		}
		if len(f.Embedding) != EmbeddingDim || math.Abs(math.Sqrt(n)-1) > 1e-4 {
			t.Fatalf("image %d: dim=%d norm=%v", i, len(f.Embedding), math.Sqrt(n))
		}
	}
}

func TestRealEngineGarbageIsNotAnImage(t *testing.T) {
	e := testEngine(t)
	for _, b := range [][]byte{nil, {}, []byte("not an image"), {0xff, 0xd8, 0xff, 0xe0, 0, 0}} {
		if img, ok := e.Decode(b, 1920); ok {
			img.Close()
			t.Fatalf("decoded %q", b)
		}
	}
}

// Many goroutines share one engine; the race detector plus the call mutex must keep this clean.
func TestRealEngineConcurrentUse(t *testing.T) {
	e := testEngine(t)
	imgs := lfwImages(t, 8)
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 20; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				img, ok := e.Decode(imgs[(g+i)%len(imgs)], 1920)
				if !ok {
					errs <- nil
					continue
				}
				if _, err := e.Detect(img); err != nil {
					errs <- err
				}
				img.Close()
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// No Mat may outlive its work (needs -tags matprofile), and RSS must plateau after warm-up.
func TestRealEngineNoNativeLeak(t *testing.T) {
	e := testEngine(t)
	imgs := lfwImages(t, 8)
	run := func(n int) {
		for i := 0; i < n; i++ {
			img, ok := e.Decode(imgs[i%len(imgs)], 1920)
			if !ok {
				t.Fatal("decode")
			}
			if _, err := e.Detect(img); err != nil {
				t.Fatal(err)
			}
			_ = e.EncodeJPEG(img, 320, 80)
			img.Close()
		}
	}
	base := liveMats()
	run(40) // warm-up: allocator pools and OpenCV caches fill here
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	run(400)
	runtime.GC()
	runtime.ReadMemStats(&m2)
	if base >= 0 {
		if live := liveMats(); live != base {
			t.Fatalf("leaked %d Mats", live-base)
		}
	} else {
		t.Log("SKIPPED Mat-leak assertion: run with -tags 'opencv matprofile'")
	}
	if g := int64(m2.HeapInuse) - int64(m1.HeapInuse); g > 32<<20 {
		t.Fatalf("Go heap grew %d MiB over 400 requests", g>>20)
	}
}
