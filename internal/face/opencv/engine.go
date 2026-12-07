//go:build opencv

// Package opencv is the production Face engine (ADR-0001): OpenCV's FaceDetectorYN (YuNet) and
// FaceRecognizerSF (SFace) through gocv, the same calls the Python baseline makes through cv2, so
// scores are comparable. Built only with `-tags opencv` and cgo; the API binary without the tag
// serves face.Unavailable.
package opencv

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"gocv.io/x/gocv"

	"github.com/esas/supports-go/internal/config"
	"github.com/esas/supports-go/internal/face"
	"github.com/esas/supports-go/internal/liveness"
)

// Pinned files and their digests: face_models.py (YUNET, SFACE) at the OpenCV Zoo revision recorded
// in the model manifest. A file that differs in size or digest is not run.
var modelFiles = []struct {
	Role, Name, SHA256 string
	Size               int64
}{
	{"detector", "face_detection_yunet_2023mar.onnx", "8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4", 232_589},
	{"recognizer", "face_recognition_sface_2021dec.onnx", "0ba9fbfa01b5270c96627c4ef784da859931e02f04419c829e83484087c34e79", 38_696_353},
}

const (
	ModelID           = "yunet-2023mar+sface-2021dec"
	EmbeddingDim      = 128
	keypointMargin    = 0.35
	minEmbeddingNorm  = 1e-6
	failedLoadRecheck = 30 * time.Second
	// LicenseAck is the fixed sentence an operator sets in FSA_FACE_MODEL_LICENSE_ACK to run weights
	// whose commercial terms are unverified. It records a decision; it does not license the weights.
	LicenseAck = ModelID + ":training-data-terms-unverified-i-accept-the-risk"
	detSize    = 640 // FSA_DET_SIZE default
)

// Engine serialises every call into the native models (the baseline holds one lock around them).
type Engine struct {
	cfg *config.FaceSettings

	loadMu    sync.Mutex
	callMu    sync.Mutex
	detector  *gocv.FaceDetectorYN
	recog     *gocv.FaceRecognizerSF
	refusedAt time.Time
	refused   error
}

func New(cfg *config.FaceSettings) *Engine { return &Engine{cfg: cfg} }

func (e *Engine) Name() string { return ModelID }

func (e *Engine) Loaded() bool {
	e.loadMu.Lock()
	defer e.loadMu.Unlock()
	return e.detector != nil && e.recog != nil
}

// Problems lists every reason the engine cannot load, all at once (an operator told only the first
// provisions one file, restarts, and is told the second).
func (e *Engine) Problems() []string {
	var p []string
	if e.cfg.LicenseAck != LicenseAck {
		p = append(p, "license_ack_missing")
	}
	if e.cfg.ModelDir == "" {
		return append(p, "model_dir_not_set")
	}
	if st, err := os.Stat(e.cfg.ModelDir); err != nil || !st.IsDir() {
		return append(p, "model_dir_missing")
	}
	for _, m := range modelFiles {
		path := filepath.Join(e.cfg.ModelDir, m.Name)
		st, err := os.Stat(path)
		switch {
		case err != nil || !st.Mode().IsRegular():
			p = append(p, m.Role+"_file_missing")
		case st.Size() != m.Size:
			p = append(p, m.Role+"_size_mismatch")
		default:
			if sum, err := sha256File(path); err != nil || sum != m.SHA256 {
				p = append(p, m.Role+"_checksum_mismatch")
			}
		}
	}
	return p
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (e *Engine) Load() error {
	e.loadMu.Lock()
	defer e.loadMu.Unlock()
	if e.detector != nil && e.recog != nil {
		return nil
	}
	if e.refused != nil && time.Since(e.refusedAt) < failedLoadRecheck {
		return e.refused
	}
	err := e.load()
	if err != nil {
		e.refused, e.refusedAt = err, time.Now()
		return err
	}
	e.refused = nil
	return nil
}

func (e *Engine) load() error {
	if problems := e.Problems(); len(problems) > 0 {
		return face.EngineUnavailable("The face engine cannot load: "+problems[0]+".", problems[0]).With("reasons", problems)
	}
	if e.cfg.EngineThreads > 0 {
		gocv.SetNumThreads(e.cfg.EngineThreads)
	}
	det := gocv.NewFaceDetectorYNWithParams(filepath.Join(e.cfg.ModelDir, modelFiles[0].Name), "", image.Pt(320, 320),
		float32(e.cfg.MinDetScore), float32(e.cfg.YuNetNMS), e.cfg.YuNetTopK, 0, 0)
	rec := gocv.NewFaceRecognizerSF(filepath.Join(e.cfg.ModelDir, modelFiles[1].Name), "")
	// Self test: both models answer, and the embedding is what the rest of the service expects.
	blank := gocv.NewMatWithSize(64, 64, gocv.MatTypeCV8UC3)
	det.SetInputSize(image.Pt(64, 64))
	faces := gocv.NewMat()
	det.Detect(blank, &faces)
	faces.Close()
	blank.Close()
	zero := gocv.NewMatWithSize(112, 112, gocv.MatTypeCV8UC3)
	feat := gocv.NewMat()
	rec.Feature(zero, &feat)
	n := feat.Rows() * feat.Cols()
	finite := true
	for i := 0; i < n && n == EmbeddingDim; i++ {
		v := float64(feat.GetFloatAt(0, i))
		finite = finite && !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	feat.Close()
	zero.Close()
	if n != EmbeddingDim || !finite {
		det.Close()
		rec.Close()
		return face.EngineUnavailable("The recognition model does not give the embedding this service expects.", "embedding_shape_mismatch").With("size", n)
	}
	e.detector, e.recog = &det, &rec
	return nil
}

// Close releases the native models.
func (e *Engine) Close() {
	e.loadMu.Lock()
	defer e.loadMu.Unlock()
	e.callMu.Lock()
	defer e.callMu.Unlock()
	if e.detector != nil {
		e.detector.Close()
		e.detector = nil
	}
	if e.recog != nil {
		e.recog.Close()
		e.recog = nil
	}
}

type mat struct{ m gocv.Mat }

func (x *mat) Width() int  { return x.m.Cols() }
func (x *mat) Height() int { return x.m.Rows() }
func (x *mat) Close()      { _ = x.m.Close() }

func asMat(i face.Image) gocv.Mat { return i.(*mat).m }

// NewImage wraps a gocv Mat as a face.Image (used by the sampler; the wrapper owns the Mat).
func NewImage(m gocv.Mat) face.Image { return &mat{m: m} }

// downscale shrinks so the longest side is at most maxSide (INTER_AREA), like media.downscale.
func downscale(src gocv.Mat, maxSide int) (gocv.Mat, bool) {
	h, w := src.Rows(), src.Cols()
	longest := max(h, w)
	if maxSide <= 0 || longest <= maxSide {
		return src, false
	}
	scale := float64(maxSide) / float64(longest)
	dst := gocv.NewMat()
	if err := gocv.Resize(src, &dst, image.Pt(max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))), 0, 0, gocv.InterpolationArea); err != nil {
		dst.Close()
		return src, false
	}
	return dst, true
}

func (e *Engine) Decode(payload []byte, maxSide int) (face.Image, bool) {
	m, err := gocv.IMDecode(payload, gocv.IMReadColor)
	if err != nil || m.Empty() {
		_ = m.Close()
		return nil, false
	}
	small, resized := downscale(m, maxSide)
	if resized {
		_ = m.Close()
	}
	return &mat{m: small}, true
}

// Downscale exposes the shared resize to the sampler.
func Downscale(src gocv.Mat, maxSide int) gocv.Mat {
	out, resized := downscale(src, maxSide)
	if resized {
		_ = src.Close()
	}
	return out
}

func (e *Engine) EncodeJPEG(img face.Image, maxSide, quality int) string {
	small, resized := downscale(asMat(img), maxSide)
	if resized {
		defer small.Close()
	}
	buf, err := gocv.IMEncodeWithParams(gocv.JPEGFileExt, small, []int{gocv.IMWriteJpegQuality, quality})
	if err != nil {
		return ""
	}
	defer buf.Close()
	return base64.StdEncoding.EncodeToString(buf.GetBytes())
}

func (e *Engine) Detect(img face.Image) ([]face.Face, error) {
	if err := e.Load(); err != nil {
		return nil, err
	}
	src := asMat(img)
	if src.Empty() || src.Channels() != 3 {
		return nil, nil
	}
	h, w := src.Rows(), src.Cols()
	scale := math.Min(1.0, float64(detSize)/float64(max(h, w)))
	small, resized := src, false
	if scale < 1.0 {
		small = gocv.NewMat()
		if err := gocv.Resize(src, &small, image.Pt(max(1, int(math.RoundToEven(float64(w)*scale))), max(1, int(math.RoundToEven(float64(h)*scale)))), 0, 0, gocv.InterpolationArea); err != nil {
			small.Close()
			return nil, face.EngineUnavailable("Failed to initialise the face engine.", "model_incompatible_runtime")
		}
		resized = true
		defer small.Close()
	}
	_ = resized

	e.callMu.Lock()
	defer e.callMu.Unlock()
	if e.detector == nil || e.recog == nil {
		return nil, face.EngineUnavailable("The face engine was closed.", "engine_closed")
	}
	e.detector.SetInputSize(image.Pt(small.Cols(), small.Rows()))
	rows := gocv.NewMat()
	defer rows.Close()
	e.detector.Detect(small, &rows)
	if rows.Empty() {
		return nil, nil
	}
	var faces []face.Face
	for r := 0; r < rows.Rows(); r++ {
		row := make([]float64, 15)
		for c := range row {
			row[c] = float64(rows.GetFloatAt(r, c))
		}
		for c := 0; c < 14; c++ { // _to_original: coordinates back to the unscaled image
			row[c] /= scale
		}
		if f, ok := e.embed(src, row, w, h); ok {
			faces = append(faces, f)
		}
	}
	sort.SliceStable(faces, func(i, j int) bool { return faces[i].Area() > faces[j].Area() })
	return faces, nil
}

func (e *Engine) embed(src gocv.Mat, row []float64, w, h int) (face.Face, bool) {
	for _, v := range row {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return face.Face{}, false
		}
	}
	x1, y1 := max(0, int(math.RoundToEven(row[0]))), max(0, int(math.RoundToEven(row[1])))
	x2, y2 := min(w, int(math.RoundToEven(row[0]+row[2]))), min(h, int(math.RoundToEven(row[1]+row[3])))
	if x2-x1 <= 0 || y2-y1 <= 0 || min(x2-x1, y2-y1) < e.cfg.MinFacePixels {
		return face.Face{}, false
	}
	var kp liveness.Keypoints
	mx, my := keypointMargin*float64(x2-x1), keypointMargin*float64(y2-y1)
	for i := 0; i < 5; i++ {
		px, py := float64(float32(row[4+2*i])), float64(float32(row[5+2*i]))
		if px < float64(x1)-mx || px > float64(x2)+mx || py < float64(y1)-my || py > float64(y2)+my {
			return face.Face{}, false
		}
		kp[i] = liveness.Point{X: px, Y: py}
	}
	// The detection row is handed to alignCrop as float32, from the original pixels.
	data := make([]float32, 15)
	for i, v := range row {
		data[i] = float32(v)
	}
	box, err := gocv.NewMatFromBytes(1, 15, gocv.MatTypeCV32F, float32Bytes(data))
	if err != nil {
		return face.Face{}, false
	}
	defer box.Close()
	aligned := gocv.NewMat()
	defer aligned.Close()
	e.recog.AlignCrop(src, box, &aligned)
	feat := gocv.NewMat()
	defer feat.Close()
	e.recog.Feature(aligned, &feat)
	if feat.Rows()*feat.Cols() != EmbeddingDim {
		return face.Face{}, false
	}
	emb := make([]float32, EmbeddingDim)
	var norm float64
	for i := range emb {
		v := feat.GetFloatAt(0, i)
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return face.Face{}, false
		}
		emb[i] = v
		norm += float64(v) * float64(v)
	}
	if math.Sqrt(norm) < minEmbeddingNorm {
		return face.Face{}, false
	}
	return face.Face{Embedding: face.Normalise(emb), BBox: [4]int{x1, y1, x2, y2}, DetScore: float64(float32(row[14])), Keypoints: kp}, true
}

var _ = fmt.Sprintf
