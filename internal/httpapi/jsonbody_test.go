package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestPythonJSONMatchesTheBaseline(t *testing.T) {
	raw, err := os.ReadFile("testdata/json_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Body, Value, Error string
		Pos                int
		Unreadable         bool
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatal(err)
	}
	for _, c := range cases {
		body, err := base64.StdEncoding.DecodeString(c.Body)
		if err != nil {
			t.Fatal(err)
		}
		value, bad, readable := pyJSON(body)
		switch {
		case c.Unreadable:
			if readable {
				t.Errorf("%q: read, the baseline cannot", body)
			}
		case c.Error != "":
			if !readable || bad == nil || bad.msg != c.Error || bad.pos != c.Pos {
				t.Errorf("%q: got %+v (readable %v), want %q at %d", body, bad, readable, c.Error, c.Pos)
			}
		default:
			if !readable || bad != nil {
				t.Errorf("%q: refused %+v, the baseline reads it", body, bad)
				continue
			}
			got, err := json.Marshal(value)
			if err != nil {
				t.Errorf("%q: %v", body, err)
				continue
			}
			var a, b any
			// NaN and the infinities are Python's, not JSON's: written here as null.
			if json.Unmarshal([]byte(c.Value), &b) != nil {
				continue
			}
			if err := json.Unmarshal(got, &a); err != nil || !reflect.DeepEqual(a, b) {
				t.Errorf("%q: got %s, want %s", body, got, c.Value)
			}
		}
	}
}
