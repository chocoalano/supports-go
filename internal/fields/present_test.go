package fields

// The body the baseline route returned for each corpus document (without the request id and the
// timings) against the body Go builds from its own outcome for the same pages.

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/ocr"
)

// orderedKeys are the member names of the JSON object, as written.
func orderedKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key.(string))
		var skipped json.RawMessage
		if err := decoder.Decode(&skipped); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

type bodyParts struct {
	Data json.RawMessage `json:"data"`
	Meta struct {
		FieldResults json.RawMessage `json:"field_results"`
		Document     DocumentMeta    `json:"document"`
	} `json:"meta"`
}

func TestPresentMatchesTheBaselineBody(t *testing.T) {
	settings, err := config.Load("ocr")
	if err != nil {
		t.Fatal(err)
	}
	failed := 0
	cases := loadReplayCases(t, "testdata/engine_cases.json.gz")
	for i := range cases {
		c := &cases[i]
		var want bodyParts
		if err := json.Unmarshal(c.Response, &want); err != nil {
			t.Fatal(err)
		}
		options, err := ParseOptions(c.Options)
		if err != nil {
			t.Fatal(err)
		}
		schema, err := ParseSchema(c.Schema, LimitsFromSettings(settings.OCR))
		if err != nil {
			t.Fatal(err)
		}
		doc := c.document()
		outcome, err := baselineEngine().Run(context.Background(), doc, schema, options, recordedAnswers(c).RunOpts)
		if err != nil {
			t.Fatal(err)
		}
		info := want.Meta.Document
		read := &ocr.Document{FileType: info.FileType, TotalPages: info.TotalPages, PageFrom: info.PageFrom,
			PageTo: info.PageTo, Engine: info.Engine, EngineVersion: info.EngineVersion}
		for method, count := range info.Methods {
			for range count {
				read.Pages = append(read.Pages, ocr.PageOut{Method: method})
			}
		}
		body, err := EncodeResponse(Present(Result{
			Schema: schema, Options: options, Document: read, Languages: info.Languages, Outcome: outcome,
			Characters: doc.CharacterCount(), Semantic: SemanticState(settings.OCR, nil, options, outcome),
		}, "the-request"))
		if err != nil {
			t.Fatal(err)
		}

		var got, expected map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(c.Response, &expected); err != nil {
			t.Fatal(err)
		}
		delete(got, "request_id")
		for _, key := range []string{"timings", "processing_time_ms"} {
			delete(got["meta"].(map[string]any), key)
		}
		var parts bodyParts
		if err := json.Unmarshal(body, &parts); err != nil {
			t.Fatal(err)
		}
		var data bytes.Buffer
		if err := json.Compact(&data, want.Data); err != nil {
			t.Fatal(err)
		}
		same := reflect.DeepEqual(got, expected) && data.String() == string(parts.Data) &&
			slices.Equal(orderedKeys(t, want.Meta.FieldResults), orderedKeys(t, parts.Meta.FieldResults))
		if !same {
			failed++
			if failed <= 3 {
				t.Errorf("%s:\nwant %.1500s\ngot  %.1500s", c.ID, c.Response, body)
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d bodies differ", failed, len(cases))
	}
}

// The baseline's float fields stay floats on the wire: a strictly typed client reads 1.0 and 1
// differently.
func TestFloatsAreWrittenAsFloats(t *testing.T) {
	one := 1.0
	page := 1
	result := &FieldResult{Path: "a", Status: Extracted, Page: &page, OCRConfidence: &one, MatchScore: &one,
		Box: &Box{X: 0, Y: 0.5, Width: 1, Height: 0.25}, Candidates: []CandidateInfo{{Page: 1, MatchScore: 0, Value: 2.0}}}
	body, err := json.Marshal(fieldOut(result, "detailed"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ocr_confidence":1.0`, `"match_score":1.0`, `"match_score":0.0`, `"value":2.0`,
		`"bounding_box":{"x":0.0,"y":0.5,"width":1.0,"height":0.25}`, `"page":1,`} {
		if !bytes.Contains(body, []byte(want)) {
			t.Errorf("no %s in %s", want, body)
		}
	}
	limits, err := json.Marshal(BuildCapabilities(config.OCRSettings{ExtractDeadline: 30 * time.Second}, SemanticMeta{}).Limits)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(limits, []byte(`"deadline_seconds":30.0`)) || !bytes.Contains(limits, []byte(`"fields":0,`)) {
		t.Errorf("limits: %s", limits)
	}
}
