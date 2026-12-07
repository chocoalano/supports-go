package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func multipartRequest(t *testing.T, build func(*multipart.Writer)) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	build(mw)
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

// Security findings S2-02/S3-02: repeated parts must not pile up temp files.
func TestParseFormKeepsOneFilePerSingleField(t *testing.T) {
	dir := t.TempDir()
	req := multipartRequest(t, func(mw *multipart.Writer) {
		for i := range 20 {
			w, _ := mw.CreateFormFile("video", "v.mp4")
			_, _ = w.Write([]byte{byte(i)})
			w, _ = mw.CreateFormFile("images", "r.jpg")
			_, _ = w.Write([]byte{byte(i)})
		}
	})
	f, err := parseForm(req, map[string]int64{"images": 10}, map[string]int64{"video": 10}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(must(os.ReadDir(dir))); n != 1 || len(f.Files["video"]) != 1 || len(f.Files["images"]) != 20 {
		t.Fatalf("temp files=%d video=%d images=%d", n, len(f.Files["video"]), len(f.Files["images"]))
	}
	if b, _ := os.ReadFile(last(f.Files["video"]).Path); len(b) != 1 || b[0] != 19 {
		t.Fatalf("the last video is the one bound, got %v", b)
	}
	f.cleanup()
	if n := len(must(os.ReadDir(dir))); n != 0 {
		t.Fatalf("%d temp files after cleanup", n)
	}
}

func TestParseFormPartLimitsLeaveNothingBehind(t *testing.T) {
	for name, tc := range map[string]struct {
		build func(*multipart.Writer)
		want  string
	}{
		"files": {func(mw *multipart.Writer) {
			for range maxFormParts + 1 {
				_, _ = mw.CreateFormFile("video", "v")
			}
		}, "Too many files. Maximum number of files is 1000."},
		"fields": {func(mw *multipart.Writer) {
			w, _ := mw.CreateFormFile("video", "v")
			_, _ = w.Write([]byte("x"))
			for range maxFormParts + 1 {
				_ = mw.WriteField("a", "")
			}
		}, "Too many fields. Maximum number of fields is 1000."},
		"field bytes": {func(mw *multipart.Writer) {
			for _, n := range []string{"a", "b", "c"} {
				_ = mw.WriteField(n, string(make([]byte, maxFieldBytes)))
			}
		}, "Form fields are too large."},
	} {
		dir := t.TempDir()
		_, err := parseForm(multipartRequest(t, tc.build), nil, map[string]int64{"video": 10}, dir)
		var de *detailError
		if !errors.As(err, &de) || de.Msg != tc.want || de.Status != http.StatusBadRequest {
			t.Errorf("%s: err = %v", name, err)
		}
		if n := len(must(os.ReadDir(dir))); n != 0 {
			t.Errorf("%s: %d temp files left", name, n)
		}
	}
}

// Security finding S1-10/S2-10.
func TestNaNThresholdIsRefused(t *testing.T) {
	_, e := optFloat(&form{Fields: map[string]string{"match_threshold": "NaN"}}, "match_threshold", -1, 1)
	if e == nil || e.Type != "less_than_equal" { // the baseline's answer
		t.Fatalf("e = %+v", e)
	}
	rec := httptest.NewRecorder()
	writeJSON(rec, http.StatusOK, map[string]float64{"x": math.NaN()})
	var body map[string]any
	if rec.Code != http.StatusInternalServerError || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
