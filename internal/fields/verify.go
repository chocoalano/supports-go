package fields

import (
	"reflect"
	"strings"
)

// Port of app/services/ocr/fields/verify.py: the one gate every value passes. It must be
// re-derivable from the text that is on the page.

type evidence struct {
	refs       []Ref
	text       string
	page       int
	box        *Box
	confidence *float64
}

// readEvidence returns the text the spans point at, or a reason code.
func readEvidence(doc *DocumentModel, refs []Ref) (*evidence, string) {
	if len(refs) == 0 {
		return nil, "evidence_not_found"
	}
	texts := make([]string, 0, len(refs))
	for _, ref := range refs {
		text, ok := doc.TextOf(ref)
		if !ok {
			return nil, "evidence_not_found"
		}
		texts = append(texts, text)
	}
	for _, ref := range refs {
		if ref.Page != refs[0].Page {
			return nil, "evidence_spans_pages"
		}
	}

	var box *Box
	var figures []float64
	for _, ref := range refs {
		if found := doc.BoxOf(ref); found != nil {
			if box == nil {
				b := *found
				box = &b
			} else {
				u := box.Union(*found)
				box = &u
			}
		}
		if figure := doc.ConfidenceOf(ref); figure != nil {
			figures = append(figures, *figure)
		}
	}
	var confidence *float64
	if len(figures) > 0 {
		c := pyRound(pySum(figures)/float64(len(figures)), 4)
		confidence = &c
	}
	return &evidence{refs: refs, text: strings.Join(texts, " "), page: refs[0].Page, box: box, confidence: confidence}, ""
}

func verifyClaim(doc *DocumentModel, spec *FieldSpec, refs []Ref, claimed any, ctx Context) (*evidence, string) {
	ev, reason := readEvidence(doc, refs)
	if ev == nil {
		return nil, reason
	}
	again, err := Normalize(spec, ev.text, ctx)
	if err != nil {
		return nil, "value_not_in_evidence"
	}
	if !sameValue(again.Value, claimed) {
		return nil, "value_not_in_evidence"
	}
	return ev, ""
}

// sameValue is Python's `a == b and type(a) is type(b)`.
func sameValue(a, b any) bool {
	return reflect.TypeOf(a) == reflect.TypeOf(b) && ValuesEqual(a, b)
}
