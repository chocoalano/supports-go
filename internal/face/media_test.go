package face

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
)

func TestImageHeaderInspectionMatchesPythonBaseline(t *testing.T) {
	raw, err := os.ReadFile("../../fixtures/face/media_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name string
		B64  string
		Type *string
		Dims []int
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		data, _ := base64.StdEncoding.DecodeString(c.B64)
		wantType := ""
		if c.Type != nil {
			wantType = *c.Type
		}
		if got := SniffedImageType(data); got != wantType {
			t.Errorf("%s: type %q want %q", c.Name, got, wantType)
		}
		w, h, ok := ImageDimensions(data)
		if ok != (c.Dims != nil) || (ok && (w != c.Dims[0] || h != c.Dims[1])) {
			t.Errorf("%s: dims %d,%d,%v want %v", c.Name, w, h, ok, c.Dims)
		}
	}
	t.Logf("%d header cases identical to the Python baseline", len(cases))
}
