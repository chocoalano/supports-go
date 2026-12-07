package httpapi

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"unicode/utf8"
)

// A file name is echoed back in answers; it is cut and cleaned, otherwise left as sent.
func TestUploadNamesAreCleanedAndCut(t *testing.T) {
	for sent, want := range map[string]string{
		`filename="ünï cødé \"x\".jpg"`:                 `ünï cødé "x".jpg`,
		`filename*=utf-8''a%01b%7F%0D%0A.jpg`:           "ab.jpg", // control characters can only arrive encoded
		`filename="` + strings.Repeat("é", 300) + `.j"`: strings.Repeat("é", 255),
	} {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		part, _ := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="image"; ` + sent}})
		_, _ = part.Write([]byte("x"))
		_ = w.Close()
		req := httptest.NewRequest("POST", "/", &body)
		req.Header.Set("Content-Type", w.FormDataContentType())
		f, err := parseForm(req, map[string]int64{"image": 10}, nil, "")
		if err != nil || len(f.Files["image"]) != 1 {
			t.Fatalf("%q: %v", sent, err)
		}
		if got := f.Files["image"][0].Filename; got != want || utf8.RuneCountInString(got) > 255 {
			t.Errorf("%q became %q, want %q", sent, got, want)
		}
	}
}
