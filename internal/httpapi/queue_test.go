package httpapi

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func faceImageRequest(ctx context.Context, photoBytes int) *http.Request {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, name := range []string{"images", "images", "images", "images", "images", "image"} {
		part, _ := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="` + name + `"; filename="a.jpg"`}, "Content-Type": {"image/jpeg"}})
		_, _ = part.Write(bytes.Repeat([]byte{1}, photoBytes))
	}
	_ = w.Close()
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/face/verify-image", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("X-API-Key", "secret")
	return req
}

func busyServer(t *testing.T, extra map[string]string) http.Handler {
	t.Helper()
	env := map[string]string{"FSA_API_KEYS": "laravel:secret", "FSA_CHALLENGE_SECRET": "x",
		"FSA_MAX_CONCURRENT_INFERENCES": "1", "FSA_INFERENCE_QUEUE_TIMEOUT_SECONDS": "30"}
	for k, v := range extra {
		env[k] = v
	}
	h := newTestServer(t, env, "face")
	release, err := h.(*root).srv.faceGate.Acquire(context.Background()) // the one slot is taken
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return h
}

func answer(h http.Handler, req *http.Request) (*httptest.ResponseRecorder, time.Duration) {
	rec, start := httptest.NewRecorder(), time.Now()
	h.ServeHTTP(rec, req)
	return rec, time.Since(start)
}

func TestFaceQueueHasALength(t *testing.T) {
	h := busyServer(t, map[string]string{"FSA_FACE_MAX_QUEUED": "0"})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec, took := answer(h, faceImageRequest(ctx, 100))
	if rec.Code != 503 || code(t, rec) != "busy" || took > 5*time.Second {
		t.Fatalf("%d after %s: %s", rec.Code, took, rec.Body)
	}
}

// Photos waiting for a turn are held in memory, so their total is bounded as well as their number.
func TestPhotosWaitingAreBoundedInBytes(t *testing.T) {
	h := busyServer(t, map[string]string{"FSA_FACE_MAX_BUFFERED_BYTES": "100000"})
	waiting, stop := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		rec, _ := answer(h, faceImageRequest(waiting, 12000)) // about 73 kB: alone it fits
		done <- rec
	}()
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec, took := answer(h, faceImageRequest(ctx, 12000))
	if rec.Code != 503 || took > 5*time.Second || !strings.Contains(rec.Body.String(), `"busy"`) {
		t.Fatalf("second upload: %d after %s: %s", rec.Code, took, rec.Body)
	}
	stop()
	if first := <-done; first.Code != 499 {
		t.Fatalf("the first one was waiting for its turn: %d %s", first.Code, first.Body)
	}
}
