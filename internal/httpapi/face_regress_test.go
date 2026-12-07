package httpapi

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
)

// Regressions found by the Python-vs-Go differential suites (docs/reports/FACE_DIFFERENTIAL.md).

func TestPydanticInt(t *testing.T) {
	cases := []struct {
		raw  string
		want int
		typ  string
	}{
		{"2", 2, ""}, {"2.0", 2, ""}, {`"2"`, 2, ""}, {`"  3 "`, 3, ""}, {`"2.0"`, 2, ""}, {"true", 1, ""}, {"false", 0, ""},
		{"2.5", 0, "int_from_float"}, {`"x"`, 0, "int_parsing"}, {"[]", 0, "int_type"}, {"{}", 0, "int_type"},
	}
	for _, c := range cases {
		n, fe := pydanticInt(c.raw, []any{"body", "action_count"})
		if c.typ == "" && (fe != nil || n != c.want) {
			t.Errorf("%s: got %d %+v, want %d", c.raw, n, fe, c.want)
		}
		if c.typ != "" && (fe == nil || fe.Type != c.typ) {
			t.Errorf("%s: got %+v, want type %s", c.raw, fe, c.typ)
		}
	}
}

func multipartReq(t *testing.T, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	_ = mw.Close()
	h := newTestServer(t, base, "face")
	req := httptest.NewRequest("POST", "/api/v1/liveness/verify", &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-API-Key", "secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// A plain form field over 1 MiB is Starlette's 400 {"detail": "..."}, never silently truncated.
func TestOversizedFormFieldIsRefusedNotTruncated(t *testing.T) {
	rec := multipartReq(t, map[string]string{"token": strings.Repeat("A", 1<<20+10)})
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Part exceeded maximum size of 1024KB.") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if rec := multipartReq(t, map[string]string{"token": strings.Repeat("A", 900000)}); rec.Code != 422 {
		t.Fatalf("900 KB field should reach field validation (missing video): %d %s", rec.Code, rec.Body)
	}
}
