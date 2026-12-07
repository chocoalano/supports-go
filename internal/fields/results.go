package fields

import "time"

// Field status constants. Port of app/services/ocr/fields/results.py.
const (
	Extracted     = "extracted"
	Derived       = "derived"
	NotFound      = "not_found"
	Ambiguous     = "ambiguous"
	Conflict      = "conflict"
	Invalid       = "invalid"
	LowConfidence = "low_confidence"

	StatusCompleted      = "completed"
	StatusPartial        = "partial"
	StatusNoMatch        = "no_match"
	StatusReviewRequired = "review_required"
)

// Resolved and Flagged mirror Python's RESOLVED and FLAGGED status sets.
var (
	Resolved = map[string]bool{
		Extracted: true,
		Derived:   true,
	}
	Flagged = map[string]bool{
		Ambiguous:     true,
		Conflict:      true,
		Invalid:       true,
		LowConfidence: true,
	}
)

// CandidateInfo describes one candidate location a value could have come from.
// Port of app/services/ocr/fields/results.py:CandidateInfo.
type CandidateInfo struct {
	Page       int
	SourceText string
	MatchScore float64
	Value      any
	Reason     *string
}

// FieldResult is the extraction result for one requested schema field path.
// Port of app/services/ocr/fields/results.py:FieldResult.
type FieldResult struct {
	Path          string
	Status        string
	Value         any
	Reason        *string
	Page          *int
	SourceText    *string
	Refs          []Ref
	Box           *Box
	OCRConfidence *float64
	MatchScore    *float64
	Basis         *string
	Steps         []string
	SourceFields  []string
	ReferenceDate *time.Time
	Candidates    []CandidateInfo
	Required      bool
}

// ReviewRequired reports whether the field was not resolved (extracted or derived).
func (r FieldResult) ReviewRequired() bool {
	return !Resolved[r.Status]
}

// OverallStatusOpts holds optional keyword arguments for OverallStatus.
type OverallStatusOpts struct {
	// CoverageComplete defaults to true when nil.
	CoverageComplete *bool
}

// OverallStatus computes the request-level extraction status.
// Precedence: any flagged field -> "review_required"; else no resolved field -> "no_match";
// else incomplete coverage or any not_found -> "partial"; else "completed".
// Port of app/services/ocr/fields/results.py:overall_status.
func OverallStatus(results []FieldResult, opts ...OverallStatusOpts) string {
	coverageComplete := true
	if len(opts) > 0 && opts[0].CoverageComplete != nil {
		coverageComplete = *opts[0].CoverageComplete
	}
	hasFlagged := false
	hasResolved := false
	hasNotFound := false
	for _, r := range results {
		if Flagged[r.Status] {
			hasFlagged = true
		}
		if Resolved[r.Status] {
			hasResolved = true
		}
		if r.Status == NotFound {
			hasNotFound = true
		}
	}
	if hasFlagged {
		return StatusReviewRequired
	}
	if !hasResolved {
		return StatusNoMatch
	}
	if !coverageComplete || hasNotFound {
		return StatusPartial
	}
	return StatusCompleted
}
