package pyjson

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"
)

// Expected literals are what pydantic_core 2.46.5 `to_json` writes, which is what the baseline's
// response models go through.
func TestFloatsAreWrittenAsTheBaselineWritesThem(t *testing.T) {
	for value, want := range map[float64]string{
		0: "0.0", 1: "1.0", -1: "-1.0", 100: "100.0", 0.1: "0.1", 0.0001: "0.0001",
		1e-5: "0.00001", -1.5e-5: "-0.000015", 1.2345e-5: "0.000012345",
		9.999e-6: "9.999e-6", 1e-6: "1e-6", 1e-7: "1e-7", 5e-324: "5e-324",
		1e15: "1000000000000000.0", 1e16: "1e+16", 1.5e16: "1.5e+16", 1e100: "1e+100",
		123456789012345.6: "123456789012345.6",
	} {
		got, err := Marshal(value)
		if err != nil || string(got) != want {
			t.Errorf("Marshal(%g) = %s, %v; want %s", value, got, err, want)
		}
	}
	if got, err := Marshal(math.Copysign(0, -1)); err != nil || string(got) != "-0.0" {
		t.Errorf("negative zero = %s, %v", got, err)
	}
}

type inner struct {
	Score float64 `json:"score"`
}

type wrapper struct {
	inner
	Ratio   *float64           `json:"ratio"`
	Missing *float64           `json:"missing"`
	Skipped float64            `json:"skipped,omitempty"`
	Count   int                `json:"count"`
	List    []float64          `json:"list"`
	Named   map[string]float64 `json:"named"`
	Any     map[string]any     `json:"any"`
	Hidden  float64            `json:"-"`
	private float64
}

func TestFloatsKeepTheirPointInsideContainers(t *testing.T) {
	two := 2.0
	got, err := Marshal(wrapper{
		inner: inner{Score: 1}, Ratio: &two, Count: 3, List: []float64{1, 0.5},
		Named: map[string]float64{"b": 2, "a": 1}, Any: map[string]any{"f": 4.0, "i": 4, "s": "x"},
		Hidden: 9, private: 9,
	})
	want := `{"score":1.0,"ratio":2.0,"missing":null,"count":3,"list":[1.0,0.5],` +
		`"named":{"a":1.0,"b":2.0},"any":{"f":4.0,"i":4,"s":"x"}}`
	if err != nil || string(got) != want {
		t.Errorf("got  %s, %v\nwant %s", got, err, want)
	}
}

type ownEncoding struct{}

func (ownEncoding) MarshalJSON() ([]byte, error) { return []byte(`{ "own": 1 }`), nil }

type pointerEncoding struct{ hidden int }

func (*pointerEncoding) MarshalJSON() ([]byte, error) { return []byte(`"pointer"`), nil }

// Everything that is not a float is written as encoding/json writes it without HTML escaping.
func TestOtherValuesMatchTheStandardEncoder(t *testing.T) {
	type record struct {
		Text    string          `json:"text"`
		Flag    bool            `json:"flag,omitempty"`
		Empty   []string        `json:"empty"`
		Nil     []string        `json:"nil"`
		NilMap  map[string]int  `json:"nil_map"`
		Omitted []string        `json:"omitted,omitempty"`
		Bytes   []byte          `json:"bytes"`
		Raw     json.RawMessage `json:"raw"`
		Number  json.Number     `json:"number"`
		Own     ownEncoding     `json:"own"`
		Pointer *pointerEncoding
		NilPtr  *pointerEncoding
		Any     any
		Array   [2]uint8
		ByCode  map[int]string
	}
	value := record{
		Text: "<a href='x'>&é ", Empty: []string{}, Bytes: []byte("hi"), Raw: json.RawMessage(`[1, 1.50]`),
		Number: "1.50", Pointer: &pointerEncoding{}, Any: []any{nil, "x", 7}, Array: [2]uint8{1, 2},
		ByCode: map[int]string{10: "a", 9: "b"},
	}
	var want bytes.Buffer
	encoder := json.NewEncoder(&want)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		t.Fatal(err)
	}
	got, err := Marshal(value)
	if err != nil || string(got)+"\n" != want.String() {
		t.Errorf("got  %s, %v\nwant %s", got, err, want.String())
	}
}

func TestNumbersJSONCannotHoldAreRefused(t *testing.T) {
	for _, value := range []any{math.NaN(), []float64{math.Inf(1)}, map[string]any{"x": math.Inf(-1)}} {
		if got, err := Marshal(value); err == nil {
			t.Errorf("Marshal(%v) = %s, want an error", value, got)
		}
	}
}
