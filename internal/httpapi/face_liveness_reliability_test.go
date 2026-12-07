//go:build opencv

package httpapi

// Extended native Face video & Liveness reliability tests (real OpenCV models, real HTTP server).
// Preserves face_native_test.go untouched and adds full concurrency, cancellation, RSS stability,
// resource saturation (503 queue overflow + 429 rate limit), and graceful shutdown coverage for
// /api/v1/face/verify (video) and /api/v1/liveness/verify (video).
//
// Set FSA_RELIABILITY_OUT=/path/to/face_liveness_reliability.json to persist structured metrics.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type reliabilitySnapshot struct {
	RSSMB       float64 `json:"rss_mb"`
	Goroutines  int     `json:"goroutines"`
	OpenFDs     int     `json:"open_fds"`
	LiveMats    int     `json:"live_mats"` // -1 when built without -tags matprofile
	TempFiles   int     `json:"temp_files"`
	GoAllocMB   float64 `json:"go_alloc_mb"`
	CollectedAt string  `json:"collected_at"`
}

type latencySummary struct {
	Count int     `json:"count"`
	P50MS float64 `json:"p50_ms"`
	P95MS float64 `json:"p95_ms"`
	P99MS float64 `json:"p99_ms"`
	MaxMS float64 `json:"max_ms"`
}

type concurrencyMetric struct {
	Endpoint       string              `json:"endpoint"`
	Concurrency    int                 `json:"concurrency"`
	TotalRequests  int                 `json:"total_requests"`
	StatusCounts   map[string]int      `json:"status_counts"`
	Latencies      latencySummary      `json:"latencies"`
	GoroutineDelta int                 `json:"goroutine_delta"`
	FDDelta        int                 `json:"fd_delta"`
	MatDelta       *int                `json:"mat_delta"`
	TempFilesLeft  int                 `json:"temp_files_left"`
	Before         reliabilitySnapshot `json:"before"`
	After          reliabilitySnapshot `json:"after"`
	Passed         bool                `json:"passed"`
}

type cancellationMetric struct {
	FaceVideoCancelled int                 `json:"face_video_cancelled"`
	LivenessCancelled  int                 `json:"liveness_cancelled"`
	RecoveryFaceMS     float64             `json:"recovery_face_ms"`
	RecoveryLivenessMS float64             `json:"recovery_liveness_ms"`
	GoroutineDelta     int                 `json:"goroutine_delta"`
	FDDelta            int                 `json:"fd_delta"`
	MatDelta           *int                `json:"mat_delta"`
	TempFilesLeft      int                 `json:"temp_files_left"`
	Before             reliabilitySnapshot `json:"before"`
	After              reliabilitySnapshot `json:"after"`
	Passed             bool                `json:"passed"`
}

type memoryStabilityMetric struct {
	TotalRequests     int                   `json:"total_requests"`
	WarmupRequests    int                   `json:"warmup_requests"`
	SteadyRequests    int                   `json:"steady_requests"`
	FaceVideoRequests int                   `json:"face_video_requests"`
	LivenessRequests  int                   `json:"liveness_requests"`
	StatusCounts      map[string]int        `json:"status_counts"`
	Latencies         latencySummary        `json:"latencies"`
	RSSStartMB        float64               `json:"rss_start_mb"`
	RSSAfterWarmupMB  float64               `json:"rss_after_warmup_mb"`
	RSSEndMB          float64               `json:"rss_end_mb"`
	RSSPeakMB         float64               `json:"rss_peak_mb"`
	RSSSteadyDeltaMB  float64               `json:"rss_steady_delta_mb"`
	GoroutinesStart   int                   `json:"goroutines_start"`
	GoroutinesEnd     int                   `json:"goroutines_end"`
	GoroutineDelta    int                   `json:"goroutine_delta"`
	FDsStart          int                   `json:"fds_start"`
	FDsEnd            int                   `json:"fds_end"`
	FDDelta           int                   `json:"fd_delta"`
	MatDelta          *int                  `json:"mat_delta"`
	TempFilesLeft     int                   `json:"temp_files_left"`
	Checkpoints       []reliabilitySnapshot `json:"checkpoints"`
	Passed            bool                  `json:"passed"`
}

type saturationMetric struct {
	QueueOverflowStatusCounts map[string]int `json:"queue_overflow_status_counts"`
	QueueOverflowRetryAfterOK bool           `json:"queue_overflow_retry_after_ok"`
	RateLimitStatusCounts     map[string]int `json:"rate_limit_status_counts"`
	RateLimitRetryAfterOK     bool           `json:"rate_limit_retry_after_ok"`
	GoroutineDelta            int            `json:"goroutine_delta"`
	FDDelta                   int            `json:"fd_delta"`
	MatDelta                  *int           `json:"mat_delta"`
	TempFilesLeft             int            `json:"temp_files_left"`
	Passed                    bool           `json:"passed"`
}

type gracefulShutdownMetric struct {
	InFlightFaceVideo int            `json:"in_flight_face_video"`
	InFlightLiveness  int            `json:"in_flight_liveness"`
	StatusCounts      map[string]int `json:"status_counts"`
	ShutdownMS        float64        `json:"shutdown_ms"`
	Passed            bool           `json:"passed"`
}

type reliabilityEvidence struct {
	GeneratedAt      string                  `json:"generated_at"`
	GoVersion        string                  `json:"go_version"`
	OS               string                  `json:"os"`
	Arch             string                  `json:"arch"`
	MatProfileActive bool                    `json:"mat_profile_active"`
	Concurrency      []concurrencyMetric     `json:"concurrency"`
	MixedWorkload    *concurrencyMetric      `json:"mixed_workload,omitempty"`
	Cancellation     *cancellationMetric     `json:"cancellation,omitempty"`
	MemoryStability  *memoryStabilityMetric  `json:"memory_stability,omitempty"`
	Saturation       *saturationMetric       `json:"saturation,omitempty"`
	GracefulShutdown *gracefulShutdownMetric `json:"graceful_shutdown,omitempty"`
}

var (
	relMu     sync.Mutex
	relReport = reliabilityEvidence{
		GoVersion:        runtime.Version(),
		OS:               runtime.GOOS,
		Arch:             runtime.GOARCH,
		MatProfileActive: liveMats() >= 0,
	}
)

func flushReliabilityEvidence(t *testing.T) {
	t.Helper()
	out := os.Getenv("FSA_RELIABILITY_OUT")
	if out == "" {
		return
	}
	relMu.Lock()
	defer relMu.Unlock()
	relReport.GeneratedAt = time.Now().UTC().Format(time.RFC3339)
	relReport.MatProfileActive = liveMats() >= 0
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatalf("mkdir reliability out dir: %v", err)
	}
	b, err := json.MarshalIndent(relReport, "", "  ")
	if err != nil {
		t.Fatalf("marshal reliability report: %v", err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatalf("write reliability report: %v", err)
	}
}

func processRSSMB() float64 {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return -1
	}
	kb, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return -1
	}
	return math.Round(kb/1024.0*100) / 100
}

func takeSnapshot(tmpDir string) reliabilitySnapshot {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	ents, _ := os.ReadDir(tmpDir)
	return reliabilitySnapshot{
		RSSMB:       processRSSMB(),
		Goroutines:  runtime.NumGoroutine(),
		OpenFDs:     fdCount(),
		LiveMats:    liveMats(),
		TempFiles:   len(ents),
		GoAllocMB:   math.Round(float64(ms.Alloc)/(1024*1024)*100) / 100,
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

func matDeltaPtr(before, after int) *int {
	if before < 0 || after < 0 {
		return nil
	}
	d := after - before
	return &d
}

func summarizeLatencies(durs []time.Duration) latencySummary {
	if len(durs) == 0 {
		return latencySummary{}
	}
	cp := append([]time.Duration(nil), durs...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	pct := func(p float64) float64 {
		idx := int(math.Floor(p * float64(len(cp)-1)))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cp) {
			idx = len(cp) - 1
		}
		return math.Round(float64(cp[idx])/float64(time.Millisecond)*100) / 100
	}
	return latencySummary{
		Count: len(cp),
		P50MS: pct(0.50),
		P95MS: pct(0.95),
		P99MS: pct(0.99),
		MaxMS: math.Round(float64(cp[len(cp)-1])/float64(time.Millisecond)*100) / 100,
	}
}

func (e *nativeEnv) mintChallengeToken(t *testing.T) string {
	t.Helper()
	req, err := http.NewRequest("POST", e.url+"/api/v1/liveness/challenge", bytes.NewReader([]byte(`{"action_count":2}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", "secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("mint challenge: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("mint challenge status=%d body=%s", resp.StatusCode, string(body))
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode challenge: %v", err)
	}
	if out.Token == "" {
		t.Fatal("empty challenge token")
	}
	return out.Token
}

func (e *nativeEnv) verifyLiveness(token string) (*http.Request, error) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	_ = mw.WriteField("token", token)
	fw, _ := mw.CreatePart(partHeader("video", "liveness.avi", "video/x-msvideo"))
	_, _ = fw.Write(e.clip)
	_ = mw.Close()
	req, err := http.NewRequest("POST", e.url+"/api/v1/liveness/verify", &b)
	if err == nil {
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-API-Key", "secret")
	}
	return req, err
}

func statusMapString(m map[int]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[strconv.Itoa(k)] = v
	}
	return out
}

func TestNativeFaceVideoConcurrencyLevels(t *testing.T) {
	e := startNative(t, nil)
	for _, n := range []int{1, 4, 8, 16} {
		http.DefaultClient.CloseIdleConnections()
		time.Sleep(150 * time.Millisecond)
		before := takeSnapshot(e.tmp)
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			counts = map[int]int{}
			durs   = make([]time.Duration, 0, n)
		)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := e.verifyVideo()
				start := time.Now()
				resp, err := http.DefaultClient.Do(req)
				dur := time.Since(start)
				code := -1
				if err == nil {
					code = resp.StatusCode
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				mu.Lock()
				counts[code]++
				durs = append(durs, dur)
				mu.Unlock()
			}()
		}
		wg.Wait()
		if counts[200] != n {
			t.Fatalf("/face/verify x%d: unexpected statuses %v", n, counts)
		}
		settle(t, e, before.Goroutines, before.OpenFDs)
		after := takeSnapshot(e.tmp)
		m := concurrencyMetric{
			Endpoint:       "/api/v1/face/verify",
			Concurrency:    n,
			TotalRequests:  n,
			StatusCounts:   statusMapString(counts),
			Latencies:      summarizeLatencies(durs),
			GoroutineDelta: after.Goroutines - before.Goroutines,
			FDDelta:        after.OpenFDs - before.OpenFDs,
			MatDelta:       matDeltaPtr(before.LiveMats, after.LiveMats),
			TempFilesLeft:  after.TempFiles,
			Before:         before,
			After:          after,
			Passed:         true,
		}
		relMu.Lock()
		relReport.Concurrency = append(relReport.Concurrency, m)
		relMu.Unlock()
		t.Logf("/face/verify concurrency=%d all 200 p50=%.1fms p95=%.1fms gDelta=%d fdDelta=%d mats=%d->%d",
			n, m.Latencies.P50MS, m.Latencies.P95MS, m.GoroutineDelta, m.FDDelta, before.LiveMats, after.LiveMats)
	}
	flushReliabilityEvidence(t)
}

func TestNativeLivenessConcurrencyLevels(t *testing.T) {
	e := startNative(t, nil)
	token := e.mintChallengeToken(t)
	for _, n := range []int{1, 4, 8, 16} {
		http.DefaultClient.CloseIdleConnections()
		time.Sleep(150 * time.Millisecond)
		before := takeSnapshot(e.tmp)
		var (
			wg     sync.WaitGroup
			mu     sync.Mutex
			counts = map[int]int{}
			durs   = make([]time.Duration, 0, n)
		)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := e.verifyLiveness(token)
				start := time.Now()
				resp, err := http.DefaultClient.Do(req)
				dur := time.Since(start)
				code := -1
				if err == nil {
					code = resp.StatusCode
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				mu.Lock()
				counts[code]++
				durs = append(durs, dur)
				mu.Unlock()
			}()
		}
		wg.Wait()
		if counts[200] != n {
			t.Fatalf("/liveness/verify x%d: unexpected statuses %v", n, counts)
		}
		settle(t, e, before.Goroutines, before.OpenFDs)
		after := takeSnapshot(e.tmp)
		m := concurrencyMetric{
			Endpoint:       "/api/v1/liveness/verify",
			Concurrency:    n,
			TotalRequests:  n,
			StatusCounts:   statusMapString(counts),
			Latencies:      summarizeLatencies(durs),
			GoroutineDelta: after.Goroutines - before.Goroutines,
			FDDelta:        after.OpenFDs - before.OpenFDs,
			MatDelta:       matDeltaPtr(before.LiveMats, after.LiveMats),
			TempFilesLeft:  after.TempFiles,
			Before:         before,
			After:          after,
			Passed:         true,
		}
		relMu.Lock()
		relReport.Concurrency = append(relReport.Concurrency, m)
		relMu.Unlock()
		t.Logf("/liveness/verify concurrency=%d all 200 p50=%.1fms p95=%.1fms gDelta=%d fdDelta=%d mats=%d->%d",
			n, m.Latencies.P50MS, m.Latencies.P95MS, m.GoroutineDelta, m.FDDelta, before.LiveMats, after.LiveMats)
	}
	flushReliabilityEvidence(t)
}

func TestNativeLivenessMixedWorkload(t *testing.T) {
	e := startNative(t, nil)
	token := e.mintChallengeToken(t)
	http.DefaultClient.CloseIdleConnections()
	time.Sleep(150 * time.Millisecond)
	before := takeSnapshot(e.tmp)

	const total = 24 // 8 verify-image + 8 face/verify + 8 liveness/verify
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		counts = map[int]int{}
		durs   = make([]time.Duration, 0, total)
	)
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var req *http.Request
			switch i % 3 {
			case 0:
				req, _ = e.verifyImage()
			case 1:
				req, _ = e.verifyVideo()
			default:
				req, _ = e.verifyLiveness(token)
			}
			start := time.Now()
			resp, err := http.DefaultClient.Do(req)
			dur := time.Since(start)
			code := -1
			if err == nil {
				code = resp.StatusCode
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			mu.Lock()
			counts[code]++
			durs = append(durs, dur)
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	if counts[200] != total {
		t.Fatalf("mixed workload x%d: unexpected statuses %v", total, counts)
	}
	settle(t, e, before.Goroutines, before.OpenFDs)
	after := takeSnapshot(e.tmp)
	m := &concurrencyMetric{
		Endpoint:       "mixed(verify-image+face/verify+liveness/verify)",
		Concurrency:    total,
		TotalRequests:  total,
		StatusCounts:   statusMapString(counts),
		Latencies:      summarizeLatencies(durs),
		GoroutineDelta: after.Goroutines - before.Goroutines,
		FDDelta:        after.OpenFDs - before.OpenFDs,
		MatDelta:       matDeltaPtr(before.LiveMats, after.LiveMats),
		TempFilesLeft:  after.TempFiles,
		Before:         before,
		After:          after,
		Passed:         true,
	}
	relMu.Lock()
	relReport.MixedWorkload = m
	relMu.Unlock()
	t.Logf("mixed workload x%d all 200 p50=%.1fms p95=%.1fms gDelta=%d fdDelta=%d mats=%d->%d",
		total, m.Latencies.P50MS, m.Latencies.P95MS, m.GoroutineDelta, m.FDDelta, before.LiveMats, after.LiveMats)
	flushReliabilityEvidence(t)
}

func TestNativeLivenessAndFaceVideoCancellation(t *testing.T) {
	e := startNative(t, map[string]string{"FSA_MAX_CONCURRENT_INFERENCES": "1"})
	e.clip = mjpegClip(t, e.imgs[5:8], 60) // 180 frames so decode+inference takes noticeable time
	token := e.mintChallengeToken(t)
	http.DefaultClient.CloseIdleConnections()
	time.Sleep(150 * time.Millisecond)
	before := takeSnapshot(e.tmp)

	faceCancelled := 0
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(5+i*12)*time.Millisecond)
		req, _ := e.verifyVideo()
		resp, err := http.DefaultClient.Do(req.WithContext(ctx))
		if err != nil {
			faceCancelled++
		} else {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		cancel()
	}

	livenessCancelled := 0
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(5+i*12)*time.Millisecond)
		req, _ := e.verifyLiveness(token)
		resp, err := http.DefaultClient.Do(req.WithContext(ctx))
		if err != nil {
			livenessCancelled++
		} else {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		cancel()
	}

	time.Sleep(350 * time.Millisecond)

	// Verify admission slot is clean and unblocked for BOTH endpoints.
	e.clip = mjpegClip(t, e.imgs[5:8], 4)
	t0 := time.Now()
	reqF, _ := e.verifyVideo()
	respF, err := http.DefaultClient.Do(reqF)
	if err != nil || respF.StatusCode != 200 {
		t.Fatalf("face/verify failed after cancellations: err=%v resp=%v", err, respF)
	}
	_, _ = io.Copy(io.Discard, respF.Body)
	respF.Body.Close()
	recFace := time.Since(t0)

	t1 := time.Now()
	reqL, _ := e.verifyLiveness(token)
	respL, err := http.DefaultClient.Do(reqL)
	if err != nil || respL.StatusCode != 200 {
		t.Fatalf("liveness/verify failed after cancellations: err=%v resp=%v", err, respL)
	}
	_, _ = io.Copy(io.Discard, respL.Body)
	respL.Body.Close()
	recLive := time.Since(t1)

	if recFace > 10*time.Second || recLive > 10*time.Second {
		t.Fatalf("slot held too long after cancellations: face=%v liveness=%v", recFace, recLive)
	}

	settle(t, e, before.Goroutines, before.OpenFDs)
	after := takeSnapshot(e.tmp)

	cm := &cancellationMetric{
		FaceVideoCancelled: faceCancelled,
		LivenessCancelled:  livenessCancelled,
		RecoveryFaceMS:     math.Round(float64(recFace)/float64(time.Millisecond)*100) / 100,
		RecoveryLivenessMS: math.Round(float64(recLive)/float64(time.Millisecond)*100) / 100,
		GoroutineDelta:     after.Goroutines - before.Goroutines,
		FDDelta:            after.OpenFDs - before.OpenFDs,
		MatDelta:           matDeltaPtr(before.LiveMats, after.LiveMats),
		TempFilesLeft:      after.TempFiles,
		Before:             before,
		After:              after,
		Passed:             true,
	}
	relMu.Lock()
	relReport.Cancellation = cm
	relMu.Unlock()
	t.Logf("cancellation recovery OK: faceCancelled=%d liveCancelled=%d recFace=%.1fms recLive=%.1fms gDelta=%d fdDelta=%d mats=%d->%d tmp=%d",
		faceCancelled, livenessCancelled, cm.RecoveryFaceMS, cm.RecoveryLivenessMS, cm.GoroutineDelta, cm.FDDelta, before.LiveMats, after.LiveMats, after.TempFiles)
	flushReliabilityEvidence(t)
}

func TestNativeLivenessMemoryStability(t *testing.T) {
	e := startNative(t, nil)
	token := e.mintChallengeToken(t)
	http.DefaultClient.CloseIdleConnections()
	time.Sleep(150 * time.Millisecond)

	const (
		totalReq  = 50
		warmupReq = 10
	)
	startSnap := takeSnapshot(e.tmp)
	checkpoints := []reliabilitySnapshot{startSnap}
	var (
		counts   = map[int]int{}
		durs     = make([]time.Duration, 0, totalReq)
		faceN    = 0
		liveN    = 0
		peakRSS  = startSnap.RSSMB
		warmupMB = startSnap.RSSMB
	)

	for i := 0; i < totalReq; i++ {
		var req *http.Request
		if i%2 == 0 {
			req, _ = e.verifyVideo()
			faceN++
		} else {
			req, _ = e.verifyLiveness(token)
			liveN++
		}
		t0 := time.Now()
		resp, err := http.DefaultClient.Do(req)
		dur := time.Since(t0)
		code := -1
		if err == nil {
			code = resp.StatusCode
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		counts[code]++
		durs = append(durs, dur)
		if code != 200 {
			t.Fatalf("memory stability req %d got status %d (err=%v)", i, code, err)
		}
		if (i+1)%10 == 0 {
			snap := takeSnapshot(e.tmp)
			checkpoints = append(checkpoints, snap)
			if snap.RSSMB > peakRSS {
				peakRSS = snap.RSSMB
			}
			if i+1 == warmupReq {
				warmupMB = snap.RSSMB
			}
		}
	}

	settle(t, e, startSnap.Goroutines, startSnap.OpenFDs)
	endSnap := takeSnapshot(e.tmp)
	if endSnap.RSSMB > peakRSS {
		peakRSS = endSnap.RSSMB
	}
	steadyDelta := math.Round((endSnap.RSSMB-warmupMB)*100) / 100
	// Native OpenCV memory should stay flat after warmup (allow generous 80 MB ceiling for macOS malloc fragmentation under -race).
	if startSnap.RSSMB > 0 && steadyDelta > 80.0 {
		t.Fatalf("native RSS grew unexpectedly after warmup: warmup=%.2fMB end=%.2fMB delta=+%.2fMB", warmupMB, endSnap.RSSMB, steadyDelta)
	}

	mm := &memoryStabilityMetric{
		TotalRequests:     totalReq,
		WarmupRequests:    warmupReq,
		SteadyRequests:    totalReq - warmupReq,
		FaceVideoRequests: faceN,
		LivenessRequests:  liveN,
		StatusCounts:      statusMapString(counts),
		Latencies:         summarizeLatencies(durs),
		RSSStartMB:        startSnap.RSSMB,
		RSSAfterWarmupMB:  warmupMB,
		RSSEndMB:          endSnap.RSSMB,
		RSSPeakMB:         peakRSS,
		RSSSteadyDeltaMB:  steadyDelta,
		GoroutinesStart:   startSnap.Goroutines,
		GoroutinesEnd:     endSnap.Goroutines,
		GoroutineDelta:    endSnap.Goroutines - startSnap.Goroutines,
		FDsStart:          startSnap.OpenFDs,
		FDsEnd:            endSnap.OpenFDs,
		FDDelta:           endSnap.OpenFDs - startSnap.OpenFDs,
		MatDelta:          matDeltaPtr(startSnap.LiveMats, endSnap.LiveMats),
		TempFilesLeft:     endSnap.TempFiles,
		Checkpoints:       checkpoints,
		Passed:            true,
	}
	relMu.Lock()
	relReport.MemoryStability = mm
	relMu.Unlock()
	t.Logf("memory stability (%d reqs): rss start=%.1fMB warmup=%.1fMB end=%.1fMB peak=%.1fMB steadyDelta=%+.2fMB gDelta=%d fdDelta=%d mats=%d->%d",
		totalReq, mm.RSSStartMB, mm.RSSAfterWarmupMB, mm.RSSEndMB, mm.RSSPeakMB, mm.RSSSteadyDeltaMB, mm.GoroutineDelta, mm.FDDelta, startSnap.LiveMats, endSnap.LiveMats)
	flushReliabilityEvidence(t)
}

func TestNativeLivenessResourceSaturation(t *testing.T) {
	// 1) Admission queue overflow -> 503 with Retry-After on video + liveness traffic.
	e503 := startNative(t, map[string]string{
		"FSA_MAX_CONCURRENT_INFERENCES":       "1",
		"FSA_INFERENCE_QUEUE_TIMEOUT_SECONDS": "0.05",
	})
	e503.clip = mjpegClip(t, e503.imgs[5:8], 40)
	token503 := e503.mintChallengeToken(t)
	before := takeSnapshot(e503.tmp)

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		counts503 = map[int]int{}
		retry503  = true
	)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var req *http.Request
			if i%2 == 0 {
				req, _ = e503.verifyLiveness(token503)
			} else {
				req, _ = e503.verifyVideo()
			}
			resp, err := http.DefaultClient.Do(req)
			c := -1
			if err == nil {
				c = resp.StatusCode
				if c == 503 && resp.Header.Get("Retry-After") == "" {
					mu.Lock()
					retry503 = false
					mu.Unlock()
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			mu.Lock()
			counts503[c]++
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	if counts503[200] < 1 || counts503[503] < 1 || counts503[-1] > 0 || len(counts503) > 2 {
		t.Fatalf("queue overflow expected mix of 200 and 503 only, got %v", counts503)
	}
	if !retry503 {
		t.Fatal("503 response missing Retry-After header")
	}
	settle(t, e503, before.Goroutines, before.OpenFDs)
	after := takeSnapshot(e503.tmp)

	// 2) Rate-limit saturation -> 429 with Retry-After on liveness endpoint.
	e429 := startNative(t, map[string]string{"FSA_RATE_LIMIT_PER_MINUTE": "4"})
	token429 := e429.mintChallengeToken(t) // consumes 1 of 4 quota tokens
	counts429 := map[int]int{}
	retry429 := true
	for i := 0; i < 8; i++ {
		req, _ := e429.verifyLiveness(token429)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("rate-limit req %d error: %v", i, err)
		}
		counts429[resp.StatusCode]++
		if resp.StatusCode == 429 && resp.Header.Get("Retry-After") == "" {
			retry429 = false
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if counts429[200] != 3 || counts429[429] != 5 {
		t.Fatalf("rate-limit saturation expected 3x200 and 5x429, got %v", counts429)
	}
	if !retry429 {
		t.Fatal("429 response missing Retry-After header")
	}

	sm := &saturationMetric{
		QueueOverflowStatusCounts: statusMapString(counts503),
		QueueOverflowRetryAfterOK: retry503,
		RateLimitStatusCounts:     statusMapString(counts429),
		RateLimitRetryAfterOK:     retry429,
		GoroutineDelta:            after.Goroutines - before.Goroutines,
		FDDelta:                   after.OpenFDs - before.OpenFDs,
		MatDelta:                  matDeltaPtr(before.LiveMats, after.LiveMats),
		TempFilesLeft:             after.TempFiles,
		Passed:                    true,
	}
	relMu.Lock()
	relReport.Saturation = sm
	relMu.Unlock()
	t.Logf("saturation OK: queueOverflow=%v (Retry-After=%v) rateLimit=%v (Retry-After=%v)", counts503, retry503, counts429, retry429)
	flushReliabilityEvidence(t)
}

func TestNativeLivenessGracefulShutdown(t *testing.T) {
	e := startNative(t, nil)
	e.clip = mjpegClip(t, e.imgs[5:8], 30)
	token := e.mintChallengeToken(t)

	const (
		nFace = 2
		nLive = 2
	)
	results := make(chan int, nFace+nLive)
	for i := 0; i < nFace; i++ {
		go func() {
			req, _ := e.verifyVideo()
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- -1
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			results <- resp.StatusCode
		}()
	}
	for i := 0; i < nLive; i++ {
		go func() {
			req, _ := e.verifyLiveness(token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- -1
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			results <- resp.StatusCode
		}()
	}

	time.Sleep(150 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t0 := time.Now()
	if err := shutdownTestServer(ctx, e.srv); err != nil {
		t.Fatalf("graceful shutdown failed: %v", err)
	}
	shutDur := time.Since(t0)

	counts := map[int]int{}
	for i := 0; i < nFace+nLive; i++ {
		counts[<-results]++
	}
	if counts[200] != nFace+nLive {
		t.Fatalf("in-flight requests cut off during graceful shutdown: %v", counts)
	}

	gm := &gracefulShutdownMetric{
		InFlightFaceVideo: nFace,
		InFlightLiveness:  nLive,
		StatusCounts:      statusMapString(counts),
		ShutdownMS:        math.Round(float64(shutDur)/float64(time.Millisecond)*100) / 100,
		Passed:            true,
	}
	relMu.Lock()
	relReport.GracefulShutdown = gm
	relMu.Unlock()
	t.Logf("graceful shutdown completed in %.1fms with all %d in-flight video+liveness requests answered 200", gm.ShutdownMS, nFace+nLive)
	flushReliabilityEvidence(t)
}
