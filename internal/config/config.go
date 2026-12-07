// Package config parses FSA_* environment settings with role-aware validation.
//
// Names, defaults and validation mirror the Python baseline (app/core/config.py, commit
// 106b0a4). Anything that deliberately differs is marked "Go-only".
package config

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Role string

const (
	RoleFace   Role = "face"
	RoleSpeech Role = "speech"
	RoleOCR    Role = "ocr"
	RoleAll    Role = "all"
)

func (r Role) Serves(w Role) bool { return r == RoleAll || r == w }

type APIKey struct {
	Label string
	Key   Secret
}

// Secret hides its value from fmt/log output.
type Secret string

func (Secret) String() string   { return "[redacted]" }
func (Secret) GoString() string { return "[redacted]" }

// MarshalText keeps secrets out of JSON, which includes the structured log.
func (Secret) MarshalText() ([]byte, error) { return []byte("[redacted]"), nil }

// Gate is one admission gate's sizing. QueueDepth is how many may wait for a slot; QueueTimeout
// <= 0 waits as long as it takes.
type Gate struct {
	MaxConcurrent int
	QueueDepth    int
	QueueTimeout  time.Duration
}

type VoiceAlias struct {
	ID            string `json:"id"`
	ProviderVoice string `json:"provider_voice"`
	Label         string `json:"label"`
	Language      string `json:"language"`
	Gender        string `json:"gender"`
}

type FaceSettings struct {
	Provider       string // opencv_sface (only one the Go runtime will serve)
	ModelDir       string // FSA_FACE_MODEL_DIR
	LicenseAck     string
	MinDetScore    float64
	MinFacePixels  int
	YuNetNMS       float64
	YuNetTopK      int
	EngineThreads  int
	WarmUp         bool
	MinMatchFloor  float64 // FSA_MIN_MATCH_THRESHOLD
	MatchThreshold float64
	FrameThreshold float64
	MinMatchRatio  float64
	TopKRatio      float64
	TopKMinFrames  int
	MinFramesFace  int
	Band           float64
	ImageTopK      int
	MinRefMatches  int
	MinRefImages   int
	MaxRefImages   int
	CohesionThresh float64

	MaxImageBytes  int64
	ImageMaxSide   int
	ImageMaxPixels int64
	ImageTypes     []string
	MaxVideoBytes  int64
	VideoTypes     []string

	MaxSampledFrames int
	MaxDecodedFrames int
	MaxVideoSeconds  float64
	FrameMaxSide     int
	FrameMaxPixels   int64
	DecodeBudget     time.Duration
	BestFrameSide    int
	BestFrameQuality int

	Gate Gate
	// MaxBufferedBytes bounds the uploads held by requests that are waiting or running.
	MaxBufferedBytes int64
}

type LivenessSettings struct {
	Secret             Secret
	SecretSet          bool
	TTL                time.Duration
	ActionCount        int
	SingleUse          bool
	MinActionCount     int
	Actions            []string
	MaxSampledFrames   int
	MinFramesWithFace  int
	YawDelta           float64
	PitchDelta         float64
	BlinkRatio         float64
	MouthDelta         float64
	RequireMatchFrames bool
}

type STTSettings struct {
	Enabled        bool
	Provider       string
	HelperBinary   string
	Model          string
	ModelRoot      string
	VADModel       string
	FFmpegBinary   string
	FFprobeBinary  string
	DecodeTimeout  time.Duration
	Deadline       time.Duration // decode and inference of one request
	ModelRevision  string
	Device         string
	ComputeType    string
	CPUThreads     int
	BeamSize       int
	VADFilter      bool
	DefaultLang    string
	AllowedLangs   []string
	WarmUp         bool
	LoadRetry      time.Duration
	Gate           Gate
	MaxAudioBytes  int64
	MaxAudioSecond float64
	AudioTypes     []string
}

type TTSSettings struct {
	Enabled         bool
	Provider        string
	Endpoint        string
	Command         string
	OfflineModelDir string
	OfflineCommand  string
	OfflineThreads  int
	FFmpegBinary    string
	DefaultVoice    string
	Aliases         []VoiceAlias
	DefaultRate     string
	DefaultVolume   string
	MaxTextChars    int
	MaxOutput       int64
	Timeout         time.Duration
	Gate            Gate
}

type OCRSettings struct {
	Enabled          bool
	Engine           string
	Profile          string
	TesseractBinary  string
	TessdataDir      string
	DefaultLangs     []string
	AllowedLangs     []string
	MaxUploadBytes   int64
	MaxPDFPages      int
	MaxImagePixels   int64
	MaxPagePixels    int64
	MaxCumPixels     int64
	RenderDPI        int
	MinRenderDPI     int // 0 = unset (effective: RenderDPI)
	MaxResponseBytes int64
	Gate             Gate
	Deadline         time.Duration
	EngineThreads    int
	TempDir          string
	NativeMinChars   int
	AutoRotate       bool
	MaxOCRPages      int
	SingleSlot       bool

	SchemaMaxBytes      int64
	SchemaMaxFields     int
	SchemaMaxDepth      int
	SchemaMaxArrayItems int
	SchemaMaxDeriveDeps int
	SchemaMaxNameLen    int
	SchemaMaxDescLen    int
	SchemaMaxAliases    int
	ExtractMaxChars     int
	ExtractMaxOutput    int64
	ExtractGate         Gate
	ExtractDeadline     time.Duration
	SemanticEnabled     bool
	SemanticModelDir    string
	SemanticMaxTexts    int
	SemanticThreads     int
	SemanticAcceptAlone bool
	PDFIsolation        string // process|off
	PDFWorkerMemoryMB   int
	PDFWorkerCPUSeconds int
	PDFMaxFrameMB       int
	PDFWorkerCommand    []string
	VerifyRetry         bool
	VerifyMaxRereads    int
	VerifyConfidence    float64
	VerifyScope         string
	GlyphCheck          string
	VerifyMaxScale      float64
}

// EffectiveMinRenderDPI: what was set, else the render DPI.
func (o *OCRSettings) EffectiveMinRenderDPI() int {
	if o.MinRenderDPI > 0 {
		return o.MinRenderDPI
	}
	return o.RenderDPI
}

// MaxRequestBytes is the coarse early body door for the OCR routes: the upload, the schema, and
// multipart framing (Python app/api/admission.py).
func (o *OCRSettings) MaxRequestBytes() int64 {
	return o.MaxUploadBytes + o.SchemaMaxBytes + 64*1024
}

type Settings struct {
	AppName     string
	AppVersion  string // FSA_APP_VERSION: the version the API document and /health report
	Debug       bool
	APIPrefix   string
	Role        Role
	LogLevel    string
	CORSOrigins []string

	// Go-only switches (the baseline always serves them): turn the browser playground and the interactive API
	// documentation off in production. Both default to on, as in the baseline.
	EnableDemo bool // FSA_ENABLE_DEMO: `/` and `/demo` (Face role only)
	EnableDocs bool // FSA_ENABLE_DOCS: `/docs`, `/redoc`, `/openapi.json` (every role)

	// ListenAddr and ShutdownTimeout are Go-only (Python is started by uvicorn/systemd flags).
	ListenAddr      string
	ShutdownTimeout time.Duration

	APIKeys            []APIKey
	MalformedKeys      []string // positions only, for the boot log
	RateLimitPerMinute int
	// CallerRateLimit counts a key across its tenants; 0 is off, as in the baseline.
	CallerRateLimit int

	Face     FaceSettings
	Liveness LivenessSettings
	STT      STTSettings
	TTS      TTSSettings
	OCR      OCRSettings
}

// MaxFaceRequestBytes bounds a /face/verify body: one clip plus the reference photos and framing.
func (s *Settings) MaxFaceRequestBytes() int64 {
	f := &s.Face
	return f.MaxVideoBytes + int64(f.MaxRefImages)*f.MaxImageBytes + 1<<20
}

// MaxFaceImageRequestBytes bounds a /face/verify-image body.
func (s *Settings) MaxFaceImageRequestBytes() int64 {
	f := &s.Face
	return int64(f.MaxRefImages+1)*f.MaxImageBytes + 1<<20
}

var defaultPorts = map[Role]string{RoleFace: "127.0.0.1:8001", RoleSpeech: "127.0.0.1:8002", RoleOCR: "127.0.0.1:8003", RoleAll: "127.0.0.1:8000"}

// ocrLowResource mirrors OCR_LOW_RESOURCE: applied only to settings the operator did not give.
var ocrLowResource = map[string]string{
	"FSA_OCR_MAX_CONCURRENT": "1", "FSA_OCR_MAX_QUEUED": "2",
	"FSA_OCR_EXTRACT_MAX_CONCURRENT": "1", "FSA_OCR_EXTRACT_MAX_QUEUED": "2",
	"FSA_OCR_SINGLE_SLOT": "true", "FSA_OCR_QUEUE_TIMEOUT_SECONDS": "15",
	"FSA_OCR_PROCESSING_DEADLINE_SECONDS": "120", "FSA_OCR_EXTRACT_DEADLINE_SECONDS": "60",
	"FSA_OCR_ENGINE_THREADS": "1", "FSA_OCR_SEMANTIC_THREADS": "1",
	"FSA_OCR_MAX_UPLOAD_BYTES": strconv.Itoa(8 << 20), "FSA_OCR_MAX_PDF_PAGES": "20",
	"FSA_OCR_MAX_OCR_PAGES": "5", "FSA_OCR_MAX_IMAGE_PIXELS": "12000000",
	"FSA_OCR_MAX_RENDERED_PAGE_PIXELS": "9000000", "FSA_OCR_MAX_CUMULATIVE_RENDERED_PIXELS": "30000000",
	"FSA_OCR_MAX_RESPONSE_BYTES": strconv.Itoa(2 << 20), "FSA_OCR_RENDER_DPI": "200",
	"FSA_OCR_MIN_RENDER_DPI": "150", "FSA_OCR_VERIFY_MAX_SCALE": "1.5",
	"FSA_OCR_SCHEMA_MAX_FIELDS": "100", "FSA_OCR_SCHEMA_MAX_DEPTH": "5",
	"FSA_OCR_SCHEMA_MAX_BYTES": strconv.Itoa(64 << 10), "FSA_OCR_SCHEMA_MAX_ARRAY_ITEMS": "100",
	"FSA_OCR_SEMANTIC_ENABLED": "false", "FSA_OCR_GLYPH_CHECK": "suggest",
	"FSA_OCR_PDF_WORKER_MEMORY_MB": "1024", "FSA_OCR_PDF_MAX_FRAME_MB": "32",
}

// Load reads settings from the process environment. roleOverride (from --role) wins over FSA_RUNTIME_ROLE.
func Load(roleOverride string) (*Settings, error) {
	return LoadFrom(os.LookupEnv, roleOverride)
}

type lookup func(string) (string, bool)

// ConfigError never carries a value, only variable names and reasons.
type ConfigError struct{ Problems []string }

func (e *ConfigError) Error() string {
	return "invalid configuration: " + strings.Join(e.Problems, "; ")
}

// OCRProfileOverrides names profile settings that were given explicitly and differ from it.
func OCRProfileOverrides(env lookup) []string {
	if v, _ := env("FSA_OCR_PROFILE"); strings.TrimSpace(v) != "low_resource" {
		return nil
	}
	var out []string
	for name, want := range ocrLowResource {
		if v, ok := env(name); ok && strings.TrimSpace(v) != "" && strings.TrimSpace(v) != want {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func LoadFrom(env lookup, roleOverride string) (*Settings, error) {
	roleStr := "face" // Python default: FSA_RUNTIME_ROLE=face
	if v, ok := env("FSA_RUNTIME_ROLE"); ok && strings.TrimSpace(v) != "" {
		roleStr = strings.TrimSpace(v)
	}
	if roleOverride != "" {
		roleStr = roleOverride
	}
	role := Role(strings.ToLower(roleStr))
	var problems []string
	switch role {
	case RoleFace, RoleSpeech, RoleOCR, RoleAll:
	default:
		return nil, &ConfigError{[]string{"FSA_RUNTIME_ROLE: must be one of face|speech|ocr|all"}}
	}

	// profile fills only what the operator left unset.
	profile := map[string]string{}
	if v, _ := env("FSA_OCR_PROFILE"); strings.TrimSpace(v) == "low_resource" {
		profile = ocrLowResource
	}
	// provider defaults (FACE_OPENCV_DEFAULTS) are the baseline for every Face value below.
	s := &Settings{Role: role}

	// core parser: errors always count.
	core := &parser{env: env, profile: profile}
	s.AppName = core.str("FSA_APP_NAME", "Face Similarity API")
	s.AppVersion = core.str("FSA_APP_VERSION", "0.1.0")
	s.Debug = core.boolean("FSA_DEBUG", false)
	s.APIPrefix = strings.TrimRight(core.str("FSA_API_PREFIX", "/api/v1"), "/")
	s.LogLevel = strings.ToLower(core.str("FSA_LOG_LEVEL", "info"))
	s.CORSOrigins = core.list("FSA_CORS_ORIGINS", []string{"*"})
	s.EnableDemo = core.boolean("FSA_ENABLE_DEMO", true)
	s.EnableDocs = core.boolean("FSA_ENABLE_DOCS", true)
	s.RateLimitPerMinute = core.integer("FSA_RATE_LIMIT_PER_MINUTE", 60)
	s.CallerRateLimit = core.integer("FSA_CALLER_RATE_LIMIT_PER_MINUTE", 0)
	s.ListenAddr = core.str("FSA_LISTEN_ADDR", defaultPorts[role])
	s.ShutdownTimeout = core.seconds("FSA_SHUTDOWN_TIMEOUT_SECONDS", 120)

	keys, malformed, err := ParseAPIKeys(core.str("FSA_API_KEYS", ""))
	if err != nil {
		core.fail("FSA_API_KEYS", err.Error())
	}
	s.APIKeys, s.MalformedKeys = keys, malformed

	// Workload parsers: a value this role does not serve may be wrong without stopping the boot
	// (Python `_speech_values_matter_only_where_speech_is_served`).
	face := &parser{env: env, profile: profile, off: !role.Serves(RoleFace)}
	speech := &parser{env: env, profile: profile, off: !role.Serves(RoleSpeech)}
	ocr := &parser{env: env, profile: profile, off: !role.Serves(RoleOCR)}

	loadFace(s, face)
	loadSpeech(s, speech)
	loadOCR(s, ocr)

	problems = append(problems, core.errs...)
	if role.Serves(RoleFace) {
		problems = append(problems, face.errs...)
		problems = append(problems, faceProblems(s)...)
	}
	if role.Serves(RoleSpeech) {
		problems = append(problems, speech.errs...)
		problems = append(problems, speechProblems(s)...)
	}
	if role.Serves(RoleOCR) {
		problems = append(problems, ocr.errs...)
		problems = append(problems, ocrProblems(s, env)...)
	}
	if s.RateLimitPerMinute < 0 {
		problems = append(problems, "FSA_RATE_LIMIT_PER_MINUTE: must be >= 0")
	}
	if s.CallerRateLimit < 0 {
		problems = append(problems, "FSA_CALLER_RATE_LIMIT_PER_MINUTE: must be >= 0")
	}
	if s.Debug && len(s.APIKeys) == 0 && !loopbackOnly(s.ListenAddr) {
		problems = append(problems, "FSA_DEBUG=true without FSA_API_KEYS needs a loopback FSA_LISTEN_ADDR: nothing would be checked")
	}
	if dup := duplicateLabels(s.APIKeys); len(dup) > 0 {
		problems = append(problems, "FSA_API_KEYS: more than one key for label(s) "+strings.Join(dup, ", "))
	}
	if len(problems) > 0 {
		return nil, &ConfigError{problems}
	}
	return s, nil
}

func loadFace(s *Settings, p *parser) {
	f := &s.Face
	f.Provider = p.enum("FSA_FACE_PROVIDER", "opencv_sface", "opencv_sface", "insightface")
	opencv := f.Provider == "opencv_sface"
	// FACE_OPENCV_DEFAULTS: the provider's own numbers, replaced only by an explicit value.
	detDef, matchDef, bandDef, floorDef := 0.55, 0.38, 0.03, -1.0
	actions := []string{"turn_left", "turn_right", "look_up", "look_down", "open_mouth"}
	if opencv {
		detDef, matchDef, bandDef, floorDef = 0.85, 0.35, 0.02, 0.285
		actions = []string{"turn_left", "turn_right", "look_up", "look_down"}
	}
	f.ModelDir = p.str("FSA_FACE_MODEL_DIR", "")
	f.LicenseAck = p.str("FSA_FACE_MODEL_LICENSE_ACK", "")
	f.MinDetScore = p.float("FSA_MIN_DET_SCORE", detDef)
	f.MinFacePixels = p.integer("FSA_MIN_FACE_PIXELS", 40)
	f.YuNetNMS = p.float("FSA_YUNET_NMS_THRESHOLD", 0.3)
	f.YuNetTopK = p.integer("FSA_YUNET_TOP_K", 50)
	f.EngineThreads = p.integer("FSA_FACE_ENGINE_THREADS", 0)
	f.WarmUp = p.boolean("FSA_WARM_UP_ON_STARTUP", true)
	f.MinMatchFloor = p.float("FSA_MIN_MATCH_THRESHOLD", floorDef)
	f.MatchThreshold = p.float("FSA_MATCH_THRESHOLD", matchDef)
	// The frame threshold follows an explicit match threshold when not given itself.
	frameDef := matchDef
	if opencv && p.has("FSA_MATCH_THRESHOLD") {
		frameDef = f.MatchThreshold
	}
	f.FrameThreshold = p.float("FSA_FRAME_MATCH_THRESHOLD", frameDef)
	f.MinMatchRatio = p.float("FSA_MIN_MATCH_RATIO", 0.6)
	f.TopKRatio = p.float("FSA_TOP_K_RATIO", 0.3)
	f.TopKMinFrames = p.integer("FSA_TOP_K_MIN_FRAMES", 3)
	f.MinFramesFace = p.integer("FSA_MIN_FRAMES_WITH_FACE", 3)
	f.Band = p.float("FSA_INCONCLUSIVE_BAND", bandDef)
	f.ImageTopK = p.integer("FSA_IMAGE_TOP_K_REFERENCES", 3)
	f.MinRefMatches = p.integer("FSA_MIN_REFERENCE_MATCHES", 3)
	f.MinRefImages = p.integer("FSA_MIN_REFERENCE_IMAGES", 5)
	f.MaxRefImages = p.integer("FSA_MAX_REFERENCE_IMAGES", 5)
	f.CohesionThresh = p.float("FSA_REFERENCE_COHESION_THRESHOLD", 0.35)
	f.MaxImageBytes = p.bytes("FSA_MAX_IMAGE_BYTES", 8<<20)
	f.ImageMaxSide = p.integer("FSA_IMAGE_MAX_SIDE", 1600)
	f.ImageMaxPixels = p.bytes("FSA_IMAGE_MAX_PIXELS", 100_000_000)
	f.ImageTypes = p.list("FSA_ALLOWED_IMAGE_TYPES", []string{"image/jpeg", "image/png", "image/webp", "image/bmp"})
	f.MaxVideoBytes = p.bytes("FSA_MAX_VIDEO_BYTES", 64<<20)
	f.VideoTypes = p.list("FSA_ALLOWED_VIDEO_TYPES", []string{"video/mp4", "video/webm", "video/quicktime", "video/x-matroska", "video/x-msvideo", "video/3gpp"})
	f.MaxSampledFrames = p.integer("FSA_MAX_SAMPLED_FRAMES", 24)
	f.MaxDecodedFrames = p.integer("FSA_MAX_DECODED_FRAMES", 1800)
	f.MaxVideoSeconds = p.float("FSA_MAX_VIDEO_SECONDS", 60)
	f.FrameMaxSide = p.integer("FSA_FRAME_MAX_SIDE", 1280)
	f.FrameMaxPixels = p.bytes("FSA_FRAME_MAX_PIXELS", 10_000_000)
	f.DecodeBudget = p.seconds("FSA_VIDEO_DECODE_BUDGET_SECONDS", 20)
	f.BestFrameSide = p.integer("FSA_BEST_FRAME_MAX_SIDE", 640)
	f.BestFrameQuality = p.integer("FSA_BEST_FRAME_QUALITY", 85)
	f.Gate = Gate{
		MaxConcurrent: p.integer("FSA_MAX_CONCURRENT_INFERENCES", 2),
		// The baseline bounds only the wait. The length is wide enough for a clock-in burst.
		QueueDepth:   p.integer("FSA_FACE_MAX_QUEUED", 200),
		QueueTimeout: p.seconds("FSA_INFERENCE_QUEUE_TIMEOUT_SECONDS", 20),
	}
	f.MaxBufferedBytes = p.bytes("FSA_FACE_MAX_BUFFERED_BYTES", 256<<20)

	l := &s.Liveness
	secret, set := p.raw("FSA_CHALLENGE_SECRET")
	l.Secret, l.SecretSet = Secret(secret), set
	l.TTL = p.seconds("FSA_CHALLENGE_TTL_SECONDS", 120)
	l.ActionCount = p.integer("FSA_CHALLENGE_ACTION_COUNT", 2)
	// Off by default, as in the baseline; the server configuration turns them on.
	l.SingleUse = p.boolean("FSA_CHALLENGE_SINGLE_USE", false)
	l.MinActionCount = p.integer("FSA_CHALLENGE_MIN_ACTION_COUNT", 1)
	l.Actions = p.list("FSA_CHALLENGE_ACTIONS", actions)
	l.MaxSampledFrames = p.integer("FSA_LIVENESS_MAX_SAMPLED_FRAMES", 60)
	l.MinFramesWithFace = p.integer("FSA_LIVENESS_MIN_FRAMES_WITH_FACE", 8)
	l.YawDelta = p.float("FSA_LIVENESS_YAW_DELTA", 0.30)
	l.PitchDelta = p.float("FSA_LIVENESS_PITCH_DELTA", 0.22)
	l.BlinkRatio = p.float("FSA_LIVENESS_BLINK_RATIO", 0.7)
	l.MouthDelta = p.float("FSA_LIVENESS_MOUTH_DELTA", 0.12)
	l.RequireMatchFrames = p.boolean("FSA_LIVENESS_REQUIRE_MATCHING_FRAMES", true)
}

func loadSpeech(s *Settings, p *parser) {
	t := &s.STT
	t.Enabled = p.boolean("FSA_STT_ENABLED", false)
	t.Provider = p.enum("FSA_STT_PROVIDER", "faster_whisper", "faster_whisper")
	t.HelperBinary = p.str("FSA_STT_HELPER_BINARY", "fsa-stt-helper")
	t.Model = p.str("FSA_STT_MODEL", "small")
	t.ModelRoot = p.str("FSA_STT_MODEL_ROOT", "")
	t.VADModel = p.str("FSA_STT_VAD_MODEL", "")
	t.FFmpegBinary = p.str("FSA_FFMPEG_BINARY", "ffmpeg")
	t.FFprobeBinary = p.str("FSA_FFPROBE_BINARY", "ffprobe")
	t.DecodeTimeout = p.seconds("FSA_STT_DECODE_TIMEOUT_SECONDS", 60)
	t.ModelRevision = p.str("FSA_STT_MODEL_REVISION", "")
	t.Device = p.str("FSA_STT_DEVICE", "cpu")
	t.ComputeType = p.str("FSA_STT_COMPUTE_TYPE", "int8")
	t.CPUThreads = p.integer("FSA_STT_CPU_THREADS", 0)
	t.BeamSize = p.integer("FSA_STT_BEAM_SIZE", 1)
	t.VADFilter = p.boolean("FSA_STT_VAD_FILTER", true)
	t.DefaultLang = p.str("FSA_STT_DEFAULT_LANGUAGE", "")
	t.AllowedLangs = p.list("FSA_STT_ALLOWED_LANGUAGES", nil)
	t.WarmUp = p.boolean("FSA_STT_WARM_UP_ON_STARTUP", false)
	t.LoadRetry = p.seconds("FSA_STT_LOAD_RETRY_SECONDS", 30)
	t.Gate = Gate{
		MaxConcurrent: p.integer("FSA_STT_MAX_CONCURRENT", 1),
		QueueDepth:    p.integer("FSA_STT_MAX_QUEUED", 16),
		QueueTimeout:  p.seconds("FSA_STT_QUEUE_TIMEOUT_SECONDS", 60),
	}
	t.MaxAudioBytes = p.bytes("FSA_STT_MAX_AUDIO_BYTES", 25<<20)
	t.MaxAudioSecond = p.float("FSA_STT_MAX_AUDIO_SECONDS", 300)
	// Generous: a hang guard, not a service level. Twice the longest audio, at least two minutes.
	t.Deadline = p.seconds("FSA_STT_PROCESSING_DEADLINE_SECONDS", max(120, 2*t.MaxAudioSecond))
	t.AudioTypes = p.list("FSA_STT_ALLOWED_AUDIO_TYPES", []string{
		"audio/wav", "audio/x-wav", "audio/wave", "audio/mpeg", "audio/mp3", "audio/mp4", "audio/m4a",
		"audio/x-m4a", "audio/aac", "audio/ogg", "audio/opus", "audio/webm", "audio/flac",
		"audio/x-flac", "audio/3gpp", "audio/x-aac", "video/webm", "video/mp4", "video/3gpp",
		"application/octet-stream"})

	v := &s.TTS
	v.Enabled = p.boolean("FSA_TTS_ENABLED", false)
	// The baseline's only provider is edge, which no longer answers this client; the
	// default here is the local model, which needs no account and costs nothing.
	v.Provider = p.enum("FSA_TTS_PROVIDER", "offline", "edge", "offline", "command", "http")
	v.Endpoint = p.str("FSA_TTS_ENDPOINT", "")
	v.Command = p.str("FSA_TTS_COMMAND", "")
	v.OfflineModelDir = p.str("FSA_TTS_OFFLINE_MODEL_DIR", "")
	v.OfflineCommand = p.str("FSA_TTS_OFFLINE_COMMAND", "fsa-tts-helper")
	v.OfflineThreads = p.integer("FSA_TTS_OFFLINE_THREADS", 0)
	v.FFmpegBinary = p.str("FSA_FFMPEG_BINARY", "ffmpeg")
	v.DefaultVoice = p.str("FSA_TTS_DEFAULT_VOICE", "default")
	v.Aliases = []VoiceAlias{
		{"default", "id-ID-ArdiNeural", "Bahasa Indonesia - Default", "id-ID", "male"},
		{"id_male", "id-ID-ArdiNeural", "Bahasa Indonesia - Pria", "id-ID", "male"},
		{"id_female", "id-ID-GadisNeural", "Bahasa Indonesia - Wanita", "id-ID", "female"},
	}
	if v.Provider == "offline" {
		v.Aliases = []VoiceAlias{
			{"default", "supertonic-m1-id", "Bahasa Indonesia - Default", "id-ID", "male"},
			{"id_male", "supertonic-m1-id", "Bahasa Indonesia - Pria", "id-ID", "male"},
			{"id_female", "supertonic-f3-id", "Bahasa Indonesia - Wanita", "id-ID", "female"},
			{"en_female", "supertonic-f3-en", "English (US) - Female", "en-US", "female"},
			{"en_male", "supertonic-m1-en", "English (US) - Male", "en-US", "male"},
		}
	}
	if raw, ok := p.raw("FSA_TTS_VOICE_ALIASES"); ok {
		var aliases []VoiceAlias
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&aliases); err != nil {
			p.fail("FSA_TTS_VOICE_ALIASES", "must be a JSON list of {id, provider_voice, label, language, gender}")
		} else {
			v.Aliases = aliases
		}
	}
	v.DefaultRate = p.str("FSA_TTS_DEFAULT_RATE", "+0%")
	v.DefaultVolume = p.str("FSA_TTS_DEFAULT_VOLUME", "+0%")
	v.MaxTextChars = p.integer("FSA_TTS_MAX_TEXT_CHARS", 3000)
	v.MaxOutput = p.bytes("FSA_TTS_MAX_OUTPUT_BYTES", 10<<20)
	timeout := 30.0
	if v.Provider == "offline" {
		timeout = 90 // synthesis runs on this host: 3000 characters take about 45 s
	}
	v.Timeout = p.seconds("FSA_TTS_TIMEOUT_SECONDS", timeout)
	concurrent := 4
	if v.Provider == "offline" {
		concurrent = 2 // more than this and long requests outlast the deadline
	}
	v.Gate = Gate{
		MaxConcurrent: p.integer("FSA_TTS_MAX_CONCURRENT", concurrent),
		QueueDepth:    p.integer("FSA_TTS_MAX_QUEUED", 16),
		QueueTimeout:  p.seconds("FSA_TTS_QUEUE_TIMEOUT_SECONDS", 20),
	}
}

func loadOCR(s *Settings, p *parser) {
	o := &s.OCR
	o.Enabled = p.boolean("FSA_OCR_ENABLED", false)
	o.Engine = p.enum("FSA_OCR_ENGINE", "tesseract", "tesseract")
	o.Profile = p.enum("FSA_OCR_PROFILE", "default", "default", "low_resource")
	o.TesseractBinary = p.str("FSA_OCR_TESSERACT_BINARY", "tesseract")
	o.TessdataDir = p.str("FSA_OCR_TESSDATA_DIR", "")
	o.DefaultLangs = p.list("FSA_OCR_DEFAULT_LANGUAGES", []string{"ind", "eng"})
	o.AllowedLangs = p.list("FSA_OCR_ALLOWED_LANGUAGES", []string{"ind", "eng"})
	o.MaxUploadBytes = p.bytes("FSA_OCR_MAX_UPLOAD_BYTES", 20<<20)
	o.MaxPDFPages = p.integer("FSA_OCR_MAX_PDF_PAGES", 30)
	o.MaxImagePixels = p.bytes("FSA_OCR_MAX_IMAGE_PIXELS", 40_000_000)
	o.MaxPagePixels = p.bytes("FSA_OCR_MAX_RENDERED_PAGE_PIXELS", 20_000_000)
	o.MaxCumPixels = p.bytes("FSA_OCR_MAX_CUMULATIVE_RENDERED_PIXELS", 200_000_000)
	o.RenderDPI = p.integer("FSA_OCR_RENDER_DPI", 300)
	o.MinRenderDPI = p.integer("FSA_OCR_MIN_RENDER_DPI", 0)
	o.MaxResponseBytes = p.bytes("FSA_OCR_MAX_RESPONSE_BYTES", 8<<20)
	o.Gate = Gate{
		MaxConcurrent: p.integer("FSA_OCR_MAX_CONCURRENT", 2),
		QueueDepth:    p.integer("FSA_OCR_MAX_QUEUED", 4),
		QueueTimeout:  p.seconds("FSA_OCR_QUEUE_TIMEOUT_SECONDS", 15),
	}
	o.Deadline = p.seconds("FSA_OCR_PROCESSING_DEADLINE_SECONDS", 90)
	o.EngineThreads = p.integer("FSA_OCR_ENGINE_THREADS", 1)
	o.TempDir = p.str("FSA_OCR_TEMP_DIR", "")
	o.NativeMinChars = p.integer("FSA_OCR_NATIVE_MIN_CHARS", 20)
	o.AutoRotate = p.boolean("FSA_OCR_AUTO_ROTATE", true)
	o.MaxOCRPages = p.integer("FSA_OCR_MAX_OCR_PAGES", 30)
	o.SingleSlot = p.boolean("FSA_OCR_SINGLE_SLOT", false)

	o.SchemaMaxBytes = p.bytes("FSA_OCR_SCHEMA_MAX_BYTES", 32<<10)
	o.SchemaMaxFields = p.integer("FSA_OCR_SCHEMA_MAX_FIELDS", 200)
	o.SchemaMaxDepth = p.integer("FSA_OCR_SCHEMA_MAX_DEPTH", 4)
	o.SchemaMaxArrayItems = p.integer("FSA_OCR_SCHEMA_MAX_ARRAY_ITEMS", 200)
	o.SchemaMaxDeriveDeps = p.integer("FSA_OCR_SCHEMA_MAX_DERIVE_DEPENDENCIES", 8)
	o.SchemaMaxNameLen = p.integer("FSA_OCR_SCHEMA_MAX_NAME_LENGTH", 64)
	o.SchemaMaxDescLen = p.integer("FSA_OCR_SCHEMA_MAX_DESCRIPTION_LENGTH", 500)
	o.SchemaMaxAliases = p.integer("FSA_OCR_SCHEMA_MAX_ALIASES", 10)
	o.ExtractMaxChars = p.integer("FSA_OCR_EXTRACT_MAX_CHARS", 200_000)
	o.ExtractMaxOutput = p.bytes("FSA_OCR_EXTRACT_MAX_OUTPUT_BYTES", 2<<20)
	o.ExtractGate = Gate{
		MaxConcurrent: p.integer("FSA_OCR_EXTRACT_MAX_CONCURRENT", 1),
		QueueDepth:    p.integer("FSA_OCR_EXTRACT_MAX_QUEUED", 4),
		QueueTimeout:  o.Gate.QueueTimeout, // Python reuses ocr_queue_timeout_seconds
	}
	o.ExtractDeadline = p.seconds("FSA_OCR_EXTRACT_DEADLINE_SECONDS", 30)
	o.SemanticEnabled = p.boolean("FSA_OCR_SEMANTIC_ENABLED", false)
	o.SemanticModelDir = p.str("FSA_OCR_SEMANTIC_MODEL_DIR", "")
	o.SemanticMaxTexts = p.integer("FSA_OCR_SEMANTIC_MAX_TEXTS", 4000)
	o.SemanticThreads = p.integer("FSA_OCR_SEMANTIC_THREADS", 1)
	o.SemanticAcceptAlone = p.boolean("FSA_OCR_SEMANTIC_ACCEPT_ALONE", false)
	o.PDFIsolation = p.enum("FSA_OCR_PDF_ISOLATION", "process", "process", "off")
	o.PDFWorkerMemoryMB = p.integer("FSA_OCR_PDF_WORKER_MEMORY_MB", 2048)
	o.PDFWorkerCPUSeconds = p.integer("FSA_OCR_PDF_WORKER_CPU_SECONDS", 0)
	o.PDFMaxFrameMB = p.integer("FSA_OCR_PDF_MAX_FRAME_MB", 128)
	o.PDFWorkerCommand = p.list("FSA_OCR_PDF_WORKER_COMMAND", nil)
	o.VerifyRetry = p.boolean("FSA_OCR_VERIFY_RETRY", true)
	o.VerifyMaxRereads = p.integer("FSA_OCR_VERIFY_MAX_REREADS", 12)
	o.VerifyConfidence = p.float("FSA_OCR_VERIFY_CONFIDENCE", 0.85)
	o.VerifyScope = p.enum("FSA_OCR_VERIFY_SCOPE", "critical", "critical", "all")
	o.GlyphCheck = p.enum("FSA_OCR_GLYPH_CHECK", "suggest", "off", "suggest", "correct")
	o.VerifyMaxScale = p.float("FSA_OCR_VERIFY_MAX_SCALE", 3.0)
}

// ParseAPIKeys parses FSA_API_KEYS as Python does: "label:key,label2:key2", a bare "key" is
// labelled "default" (then "default-<position>"), an empty label is "key-<position>", or a JSON
// list of such strings. Entries without a usable key are dropped and reported by position only.
// Errors never include key values.
func ParseAPIKeys(raw string) (keys []APIKey, malformed []string, err error) {
	raw = strings.TrimSpace(raw)
	var entries []string
	if strings.HasPrefix(raw, "[") {
		if json.Unmarshal([]byte(raw), &entries) != nil {
			return nil, nil, fmt.Errorf("starts with '[' but is not a JSON list of strings")
		}
	} else {
		entries = splitList(raw)
	}
	for i, e := range entries {
		label, key, sep := strings.Cut(e, ":")
		label, key = strings.TrimSpace(label), strings.TrimSpace(key)
		if !sep {
			key = label
			label = "default"
			if i > 0 {
				label = fmt.Sprintf("default-%d", i)
			}
		} else if label == "" {
			label = fmt.Sprintf("key-%d", i)
		}
		if key == "" {
			// By position: what stands where the label goes may be a pasted key.
			malformed = append(malformed, fmt.Sprintf("entry #%d", i+1))
			continue
		}
		keys = append(keys, APIKey{Label: label, Key: Secret(key)})
	}
	return keys, malformed, nil
}

func duplicateLabels(keys []APIKey) []string {
	seen, dup := map[string]bool{}, []string{}
	for _, k := range keys {
		if seen[k.Label] {
			dup = append(dup, k.Label)
		}
		seen[k.Label] = true
	}
	return dup
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// --- validation (names env vars, never values) -------------------------------------------------

var (
	landmarkActions = map[string]bool{"open_mouth": true, "blink": true}
	langCode        = regexp.MustCompile(`^[a-z]{2,3}$`)
	commitRE        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	voiceAliasID    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	providerVoice   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.,()-]{0,127}$`)
	edgeVoice       = regexp.MustCompile(`^(?:[a-z]{2,}-[A-Z]{2,}-[A-Za-z0-9-]*Neural|Microsoft Server Speech Text to Speech Voice \([A-Za-z0-9-]+, ?[A-Za-z0-9-]+\))$`)
	prosodyRE       = regexp.MustCompile(`^[+-]\d{1,3}%$`)
	ocrLangRE       = regexp.MustCompile(`^[a-z]{3}(?:_[a-z]{2,8})?$`)
	sttDevices      = []string{"cpu", "cuda", "auto"}
	sttCompute      = []string{"default", "auto", "int8", "int8_float32", "int8_float16", "int8_bfloat16", "int16", "float16", "bfloat16", "float32"}
	voiceGenders    = []string{"male", "female", "neutral"}
)

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func finitePos(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 }

func prosodyOK(v string) bool {
	return prosodyInRange(v, -100, 100)
}

func prosodyInRange(v string, minVal, maxVal int) bool {
	if !prosodyRE.MatchString(v) {
		return false
	}
	n, err := strconv.Atoi(v[:len(v)-1])
	return err == nil && n >= minVal && n <= maxVal
}

func faceProblems(s *Settings) []string {
	var p []string
	f := &s.Face
	if f.Provider != "opencv_sface" {
		p = append(p, "FSA_FACE_PROVIDER: the Go runtime serves opencv_sface only (legacy insightface is not ported)")
	}
	var wanted []string
	for _, a := range s.Liveness.Actions {
		if landmarkActions[a] {
			wanted = append(wanted, a)
		}
	}
	if len(wanted) > 0 && f.Provider == "opencv_sface" {
		sort.Strings(wanted)
		p = append(p, "FSA_CHALLENGE_ACTIONS has "+strings.Join(wanted, ", ")+", which need 68-point landmarks; the OpenCV provider gives five keypoints")
	}
	if f.Gate.MaxConcurrent < 1 {
		p = append(p, "FSA_MAX_CONCURRENT_INFERENCES must be 1 or more")
	}
	if n := s.Liveness.MinActionCount; n < 1 || n > 6 {
		p = append(p, "FSA_CHALLENGE_MIN_ACTION_COUNT must be between 1 and 6")
	}
	// The size of a whole request is a multiple of these; a gigabyte each keeps it in range.
	for name, n := range map[string]int64{"FSA_MAX_IMAGE_BYTES": f.MaxImageBytes, "FSA_MAX_VIDEO_BYTES": f.MaxVideoBytes} {
		if n <= 0 || n > 1<<30 {
			p = append(p, name+" must be more than 0 and at most 1073741824")
		}
	}
	for name, n := range map[string]int64{"FSA_IMAGE_MAX_PIXELS": f.ImageMaxPixels, "FSA_FRAME_MAX_PIXELS": f.FrameMaxPixels} {
		if n < 0 {
			p = append(p, name+" must be 0 or more")
		}
	}
	if f.MaxDecodedFrames < 1 || !finitePos(f.MaxVideoSeconds) {
		p = append(p, "FSA_MAX_DECODED_FRAMES and FSA_MAX_VIDEO_SECONDS must be more than 0")
	}
	if ttl := s.Liveness.TTL; ttl <= 0 || ttl > 24*time.Hour {
		p = append(p, "FSA_CHALLENGE_TTL_SECONDS must be more than 0 and at most 86400")
	}
	if f.Gate.QueueDepth < 0 || f.MaxBufferedBytes <= 0 {
		p = append(p, "FSA_FACE_MAX_QUEUED must be 0 or more, FSA_FACE_MAX_BUFFERED_BYTES more than 0")
	}
	return p
}

func speechProblems(s *Settings) []string {
	var p []string
	t, v := &s.STT, &s.TTS
	for name, val := range map[string]float64{
		"FSA_STT_MAX_AUDIO_BYTES": float64(t.MaxAudioBytes), "FSA_STT_MAX_AUDIO_SECONDS": t.MaxAudioSecond,
		"FSA_STT_BEAM_SIZE": float64(t.BeamSize), "FSA_TTS_MAX_TEXT_CHARS": float64(v.MaxTextChars),
		"FSA_TTS_MAX_OUTPUT_BYTES": float64(v.MaxOutput), "FSA_TTS_TIMEOUT_SECONDS": v.Timeout.Seconds(),
	} {
		if !finitePos(val) {
			p = append(p, name+" must be a finite number greater than 0")
		}
	}
	if t.Gate.QueueDepth < 0 || v.Gate.QueueDepth < 0 {
		p = append(p, "FSA_STT_MAX_QUEUED and FSA_TTS_MAX_QUEUED must be 0 or more")
	}
	if t.Gate.MaxConcurrent < 1 {
		p = append(p, "FSA_STT_MAX_CONCURRENT must be 1 or more")
	}
	if v.Gate.MaxConcurrent < 1 {
		p = append(p, "FSA_TTS_MAX_CONCURRENT must be 1 or more")
	}
	if t.CPUThreads < 0 {
		p = append(p, "FSA_STT_CPU_THREADS must be 0 (the library's default) or more")
	}
	if v.OfflineThreads < 0 {
		p = append(p, "FSA_TTS_OFFLINE_THREADS must be 0 (the library's default) or more")
	}
	if !contains(sttDevices, t.Device) {
		p = append(p, "FSA_STT_DEVICE must be one of "+strings.Join(sttDevices, ", "))
	}
	if !contains(sttCompute, t.ComputeType) {
		p = append(p, "FSA_STT_COMPUTE_TYPE must be one of "+strings.Join(sttCompute, ", "))
	}
	if strings.TrimSpace(t.Model) == "" {
		p = append(p, "FSA_STT_MODEL must name a model or the absolute path of one")
	}
	if t.ModelRevision != "" && !commitRE.MatchString(t.ModelRevision) {
		p = append(p, "FSA_STT_MODEL_REVISION must be a full 40-character commit hash")
	}
	if len(t.AudioTypes) == 0 {
		p = append(p, "FSA_STT_ALLOWED_AUDIO_TYPES must list at least one content type, or * for any")
	}
	for _, c := range t.AllowedLangs {
		if !langCode.MatchString(c) {
			p = append(p, "FSA_STT_ALLOWED_LANGUAGES holds a code that is not a lowercase ISO 639 code")
			break
		}
	}
	if d := t.DefaultLang; d != "" {
		switch {
		case !langCode.MatchString(d):
			p = append(p, "FSA_STT_DEFAULT_LANGUAGE must be a lowercase ISO 639 code")
		case len(t.AllowedLangs) > 0 && !contains(t.AllowedLangs, d):
			p = append(p, "FSA_STT_DEFAULT_LANGUAGE is not in FSA_STT_ALLOWED_LANGUAGES")
		case strings.HasSuffix(strings.TrimSpace(t.Model), ".en") && d != "en":
			p = append(p, "FSA_STT_MODEL is English-only but FSA_STT_DEFAULT_LANGUAGE is not en")
		}
	}
	if v.Provider == "offline" {
		if !prosodyInRange(v.DefaultRate, -50, 100) {
			p = append(p, "FSA_TTS_DEFAULT_RATE must look like +0% and lie in -50..100 for the offline provider")
		}
	} else if !prosodyOK(v.DefaultRate) {
		p = append(p, "FSA_TTS_DEFAULT_RATE must look like +0% and lie in -100..100")
	}
	if !prosodyOK(v.DefaultVolume) {
		p = append(p, "FSA_TTS_DEFAULT_VOLUME must look like +0% and lie in -100..100")
	}
	if len(v.Aliases) == 0 {
		p = append(p, "FSA_TTS_VOICE_ALIASES must define at least one voice")
	}
	seen := map[string]bool{}
	for _, a := range v.Aliases {
		if !voiceAliasID.MatchString(a.ID) {
			p = append(p, fmt.Sprintf("voice alias id %q must be lowercase letters, digits, '_' or '-'", a.ID))
		}
		if seen[a.ID] {
			p = append(p, fmt.Sprintf("voice alias id %q is defined twice", a.ID))
		}
		seen[a.ID] = true
		switch {
		case strings.TrimSpace(a.ProviderVoice) == "":
			p = append(p, fmt.Sprintf("voice alias %q has no provider_voice", a.ID))
		case !providerVoice.MatchString(a.ProviderVoice):
			p = append(p, fmt.Sprintf("voice alias %q: provider_voice holds characters that are not part of a voice name", a.ID))
		case v.Provider == "edge" && !edgeVoice.MatchString(a.ProviderVoice):
			p = append(p, fmt.Sprintf("voice alias %q: provider_voice is not a voice name the edge provider accepts", a.ID))
		}
		if strings.TrimSpace(a.Label) == "" || strings.TrimSpace(a.Language) == "" {
			p = append(p, fmt.Sprintf("voice alias %q needs a label and a language", a.ID))
		}
		if !contains(voiceGenders, a.Gender) {
			p = append(p, fmt.Sprintf("voice alias %q gender must be one of %s", a.ID, strings.Join(voiceGenders, ", ")))
		}
	}
	if len(v.Aliases) > 0 && !seen[v.DefaultVoice] {
		p = append(p, "FSA_TTS_DEFAULT_VOICE is not an id in FSA_TTS_VOICE_ALIASES")
	}
	return p
}

func ocrProblems(s *Settings, env lookup) []string {
	var p []string
	o := &s.OCR
	pos := map[string]float64{
		"FSA_OCR_MAX_UPLOAD_BYTES": float64(o.MaxUploadBytes), "FSA_OCR_MAX_PDF_PAGES": float64(o.MaxPDFPages),
		"FSA_OCR_MAX_IMAGE_PIXELS": float64(o.MaxImagePixels), "FSA_OCR_MAX_RENDERED_PAGE_PIXELS": float64(o.MaxPagePixels),
		"FSA_OCR_MAX_CUMULATIVE_RENDERED_PIXELS": float64(o.MaxCumPixels), "FSA_OCR_RENDER_DPI": float64(o.RenderDPI),
		"FSA_OCR_MAX_OCR_PAGES": float64(o.MaxOCRPages), "FSA_OCR_VERIFY_MAX_SCALE": o.VerifyMaxScale,
		"FSA_OCR_MAX_RESPONSE_BYTES": float64(o.MaxResponseBytes), "FSA_OCR_MAX_CONCURRENT": float64(o.Gate.MaxConcurrent),
		"FSA_OCR_MAX_QUEUED": float64(o.Gate.QueueDepth), "FSA_OCR_QUEUE_TIMEOUT_SECONDS": o.Gate.QueueTimeout.Seconds(),
		"FSA_OCR_PROCESSING_DEADLINE_SECONDS": o.Deadline.Seconds(), "FSA_OCR_ENGINE_THREADS": float64(o.EngineThreads),
		"FSA_OCR_SCHEMA_MAX_BYTES": float64(o.SchemaMaxBytes), "FSA_OCR_SCHEMA_MAX_FIELDS": float64(o.SchemaMaxFields),
		"FSA_OCR_SCHEMA_MAX_DEPTH": float64(o.SchemaMaxDepth), "FSA_OCR_SCHEMA_MAX_ARRAY_ITEMS": float64(o.SchemaMaxArrayItems),
		"FSA_OCR_SCHEMA_MAX_DERIVE_DEPENDENCIES": float64(o.SchemaMaxDeriveDeps), "FSA_OCR_SCHEMA_MAX_NAME_LENGTH": float64(o.SchemaMaxNameLen),
		"FSA_OCR_SCHEMA_MAX_DESCRIPTION_LENGTH": float64(o.SchemaMaxDescLen), "FSA_OCR_SCHEMA_MAX_ALIASES": float64(o.SchemaMaxAliases),
		"FSA_OCR_EXTRACT_MAX_CHARS": float64(o.ExtractMaxChars), "FSA_OCR_EXTRACT_MAX_OUTPUT_BYTES": float64(o.ExtractMaxOutput),
		"FSA_OCR_EXTRACT_MAX_CONCURRENT": float64(o.ExtractGate.MaxConcurrent), "FSA_OCR_EXTRACT_MAX_QUEUED": float64(o.ExtractGate.QueueDepth),
		"FSA_OCR_EXTRACT_DEADLINE_SECONDS": o.ExtractDeadline.Seconds(), "FSA_OCR_VERIFY_MAX_REREADS": float64(o.VerifyMaxRereads),
		"FSA_OCR_PDF_WORKER_MEMORY_MB": float64(o.PDFWorkerMemoryMB), "FSA_OCR_PDF_MAX_FRAME_MB": float64(o.PDFMaxFrameMB),
		"FSA_OCR_SEMANTIC_MAX_TEXTS": float64(o.SemanticMaxTexts), "FSA_OCR_SEMANTIC_THREADS": float64(o.SemanticThreads),
	}
	names := make([]string, 0, len(pos))
	for n := range pos {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names { // no "0 means unlimited": these bound work on a foreign document
		if !finitePos(pos[n]) {
			p = append(p, n+" must be a finite number greater than 0")
		}
	}
	if o.MinRenderDPI < 0 {
		p = append(p, "FSA_OCR_MIN_RENDER_DPI must be greater than 0")
	} else if o.MinRenderDPI > o.RenderDPI {
		p = append(p, "FSA_OCR_MIN_RENDER_DPI must not exceed FSA_OCR_RENDER_DPI")
	}
	if o.Profile == "low_resource" {
		if s.Role == RoleAll {
			p = append(p, "FSA_OCR_PROFILE=low_resource needs FSA_RUNTIME_ROLE=ocr: the all role loads Face and Speech beside OCR")
		}
	}
	if o.NativeMinChars < 0 {
		p = append(p, "FSA_OCR_NATIVE_MIN_CHARS must be 0 or more")
	}
	if strings.TrimSpace(o.TesseractBinary) == "" {
		p = append(p, "FSA_OCR_TESSERACT_BINARY must not be empty")
	}
	for name, codes := range map[string][]string{"FSA_OCR_DEFAULT_LANGUAGES": o.DefaultLangs, "FSA_OCR_ALLOWED_LANGUAGES": o.AllowedLangs} {
		if len(codes) == 0 {
			p = append(p, name+" must name at least one language")
		}
		for _, c := range codes {
			if !ocrLangRE.MatchString(c) {
				p = append(p, name+" holds a value that is not a Tesseract language code")
				break
			}
		}
	}
	for _, c := range o.DefaultLangs {
		if !contains(o.AllowedLangs, c) {
			p = append(p, "FSA_OCR_DEFAULT_LANGUAGES is not in FSA_OCR_ALLOWED_LANGUAGES")
			break
		}
	}
	sort.Strings(p)
	return p
}

// --- env parsing -------------------------------------------------------------------------------

type parser struct {
	env     lookup
	profile map[string]string // low_resource defaults: used when the operator gave nothing
	off     bool              // role does not serve this workload: errors are discarded
	errs    []string
}

func (p *parser) fail(name, msg string) {
	if !p.off {
		p.errs = append(p.errs, name+": "+msg)
	}
}

func (p *parser) has(name string) bool { _, ok := p.raw(name); return ok }

func (p *parser) raw(name string) (string, bool) {
	v, ok := p.env(name)
	v = strings.TrimSpace(v)
	if ok && v != "" {
		return v, true
	}
	if pv, ok := p.profile[name]; ok {
		return pv, true
	}
	return "", false
}

func (p *parser) str(name, def string) string {
	if v, ok := p.raw(name); ok {
		return v
	}
	return def
}

func (p *parser) enum(name, def string, allowed ...string) string {
	v, ok := p.raw(name)
	if !ok {
		return def
	}
	if !contains(allowed, v) {
		p.fail(name, "must be one of "+strings.Join(allowed, "|"))
		return def
	}
	return v
}

func (p *parser) boolean(name string, def bool) bool {
	v, ok := p.raw(name)
	if !ok {
		return def
	}
	switch strings.ToLower(v) {
	case "1", "true", "yes", "on", "t", "y":
		return true
	case "0", "false", "no", "off", "f", "n":
		return false
	}
	p.fail(name, "must be a boolean")
	return def
}

func (p *parser) integer(name string, def int) int {
	v, ok := p.raw(name)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		p.fail(name, "must be an integer")
		return def
	}
	return n
}

func (p *parser) bytes(name string, def int64) int64 {
	v, ok := p.raw(name)
	if !ok {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		p.fail(name, "must be an integer")
		return def
	}
	return n
}

func (p *parser) float(name string, def float64) float64 {
	v, ok := p.raw(name)
	if !ok {
		return def
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		p.fail(name, "must be a finite number")
		return def
	}
	return n
}

func (p *parser) seconds(name string, def float64) time.Duration {
	return time.Duration(p.float(name, def) * float64(time.Second))
}

// list reads CSV or a JSON list of strings (Python `_split_csv`).
func (p *parser) list(name string, def []string) []string {
	v, ok := p.raw(name)
	if !ok {
		return def
	}
	if strings.HasPrefix(v, "[") {
		var out []string
		if json.Unmarshal([]byte(v), &out) != nil {
			p.fail(name, "must be a comma-separated list or a JSON list of strings")
			return def
		}
		return out
	}
	return splitList(v)
}
