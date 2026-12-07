package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// baselineRoutes reads the routes the Python baseline mounts for a role from the exported OpenAPI
// (contract/, M0-04): "METHOD /path" with the API prefix left on.
func baselineRoutes(t *testing.T, file string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../../contract/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for path, ops := range doc.Paths {
		for m := range ops {
			out[strings.ToUpper(m)+" "+path] = true
		}
	}
	return out
}

// Every route the baseline mounts for a role is mounted here (anything but 404/405), and every
// baseline route of another role is a 404: the role is enforced by the router, not only by nginx.
func TestRoutesMatchPythonBaselinePerRole(t *testing.T) {
	all := baselineRoutes(t, "openapi-python.json")
	for _, role := range []string{"face", "speech", "ocr"} {
		mine := baselineRoutes(t, "openapi-python-"+role+".json")
		h := newTestServer(t, map[string]string{"FSA_API_KEYS": "a:k"}, role)
		for route := range all {
			method, path, _ := strings.Cut(route, " ")
			req := httptest.NewRequest(method, path, strings.NewReader(""))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if mine[route] && (rec.Code == 404 || rec.Code == 405) {
				t.Errorf("%s: %s is in the baseline but answers %d", role, route, rec.Code)
			}
			if !mine[route] && rec.Code != 404 {
				t.Errorf("%s: %s is not served by this role but answers %d", role, route, rec.Code)
			}
		}
	}
}

// The probes need no key and keep the baseline's shapes (HealthResponse, SpeechReadiness, OcrReadiness).
func TestProbeSchemasMatchBaseline(t *testing.T) {
	raw, _ := os.ReadFile("../../contract/openapi-python.json")
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Required   []string                   `json:"required"`
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	check := func(schema, path, role string) {
		h := newTestServer(t, map[string]string{"FSA_API_KEYS": "a:k", "FSA_OCR_ENABLED": "true", "FSA_STT_ENABLED": "true"}, role)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		var got map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		def := doc.Components.Schemas[schema]
		for _, f := range def.Required {
			if _, ok := got[f]; !ok {
				t.Errorf("%s: required field %q missing from %s", path, f, rec.Body)
			}
		}
		for f := range got {
			if _, ok := def.Properties[f]; !ok {
				t.Errorf("%s: field %q is not in %s", path, f, schema)
			}
		}
	}
	check("HealthResponse", "/api/v1/health", "face")
	check("SpeechReadiness", "/api/v1/speech/ready", "speech")
	check("OcrReadiness", "/api/v1/ocr/ready", "ocr")
}
