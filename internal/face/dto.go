package face

import "github.com/esas/supports-go/internal/liveness"

// DTOs are the baseline's response models (contract/openapi-python.json). Optional values are
// pointers and serialise as null, as FastAPI does (no exclude_none anywhere in the baseline).

type BoundingBox struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type FrameReport struct {
	FrameIndex         int          `json:"frame_index"`
	TimestampSeconds   *float64     `json:"timestamp_seconds"`
	FaceDetected       bool         `json:"face_detected"`
	DetectionScore     *float64     `json:"detection_score"`
	BBox               *BoundingBox `json:"bbox"`
	Similarity         *float64     `json:"similarity"`
	Matched            bool         `json:"matched" oa:"default=false"`
	BestReferenceIndex *int         `json:"best_reference_index"`
	ImageBase64        *string      `json:"image_base64"`
}

type ReferenceImageReport struct {
	Index               int          `json:"index"`
	Filename            *string      `json:"filename"`
	FaceDetected        bool         `json:"face_detected"`
	DetectionScore      *float64     `json:"detection_score"`
	BBox                *BoundingBox `json:"bbox"`
	SkipReason          *string      `json:"skip_reason"`
	SimilarityToGroup   *float64     `json:"similarity_to_group"`
	BestVideoSimilarity *float64     `json:"best_video_similarity"`
	MeanVideoSimilarity *float64     `json:"mean_video_similarity"`
	CaptureSimilarity   *float64     `json:"capture_similarity"`
}

type ReferenceReport struct {
	Submitted  int                    `json:"submitted"`
	Accepted   int                    `json:"accepted"`
	Rejected   int                    `json:"rejected"`
	Cohesion   *float64               `json:"cohesion"`
	Consistent bool                   `json:"consistent"`
	Images     []ReferenceImageReport `json:"images"`
}

type VideoReport struct {
	DurationSeconds *float64      `json:"duration_seconds"`
	FPS             *float64      `json:"fps"`
	TotalFrames     *int          `json:"total_frames"`
	FramesSampled   int           `json:"frames_sampled"`
	FramesWithFace  int           `json:"frames_with_face"`
	FramesMatched   int           `json:"frames_matched"`
	MatchRatio      float64       `json:"match_ratio"`
	BestFrame       *FrameReport  `json:"best_frame"`
	Frames          []FrameReport `json:"frames"`
}

type Thresholds struct {
	MatchThreshold      float64 `json:"match_threshold"`
	FrameMatchThreshold float64 `json:"frame_match_threshold"`
	MinMatchRatio       float64 `json:"min_match_ratio"`
	InconclusiveBand    float64 `json:"inconclusive_band"`
}

type ImageThresholds struct {
	MatchThreshold          float64 `json:"match_threshold"`
	ReferenceMatchThreshold float64 `json:"reference_match_threshold"`
	MinReferenceMatches     int     `json:"min_reference_matches"`
	TopKReferences          int     `json:"top_k_references"`
	InconclusiveBand        float64 `json:"inconclusive_band"`
}

type CaptureReport struct {
	FaceDetected       bool         `json:"face_detected"`
	FacesFound         int          `json:"faces_found" oa:"default=0"`
	DetectionScore     *float64     `json:"detection_score"`
	BBox               *BoundingBox `json:"bbox"`
	FacePixels         *int         `json:"face_pixels"`
	Similarity         *float64     `json:"similarity"`
	Matched            bool         `json:"matched" oa:"default=false"`
	BestReferenceIndex *int         `json:"best_reference_index"`
	MatchedReferences  int          `json:"matched_references" oa:"default=0"`
	ImageBase64        *string      `json:"image_base64"`
}

type VerificationResponse struct {
	Passed       bool              `json:"passed"`
	Match        bool              `json:"match"`
	Decision     Decision          `json:"decision"`
	Score        float64           `json:"score"`
	ScorePercent float64           `json:"score_percent"`
	Confidence   float64           `json:"confidence"`
	Thresholds   Thresholds        `json:"thresholds"`
	Reference    ReferenceReport   `json:"reference"`
	Video        VideoReport       `json:"video"`
	Liveness     *liveness.Outcome `json:"liveness"`
	Warnings     []string          `json:"warnings" oa:"optional"`
	Model        string            `json:"model"`
	ProcessingMS int               `json:"processing_ms"`
}

type ImageVerificationResponse struct {
	Passed       bool            `json:"passed"`
	Match        bool            `json:"match"`
	Decision     Decision        `json:"decision"`
	Score        float64         `json:"score"`
	ScorePercent float64         `json:"score_percent"`
	Confidence   float64         `json:"confidence"`
	Thresholds   ImageThresholds `json:"thresholds"`
	Reference    ReferenceReport `json:"reference"`
	Capture      CaptureReport   `json:"capture"`
	Warnings     []string        `json:"warnings" oa:"optional"`
	Model        string          `json:"model"`
	ProcessingMS int             `json:"processing_ms"`
}
