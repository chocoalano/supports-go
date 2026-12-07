package httpapi

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/esas/supports-go/internal/apperr"
)

// A parsed upload. Data is held in memory (images) or Path names a private temp file (video).
// TooLarge/Empty are recorded rather than raised, so the handler can report them in the order the
// baseline does (content type, then size/emptiness, per file in turn).
type upload struct {
	Filename    string
	HasFilename bool
	ContentType string
	Data        []byte
	Path        string
	Size        int64
	TooLarge    bool
	NotFile     bool // the part carried no filename parameter at all: Starlette reads it as text
}

type form struct {
	Fields map[string]string
	Files  map[string][]*upload
	Order  []string // part names as first seen, files and fields alike
	// Strays are files sent under a name no handler reads as one: name -> file name.
	Strays map[string]string
}

func (f *form) seen(name string) {
	for _, n := range f.Order {
		if n == name {
			return
		}
	}
	if len(f.Order) < 64 {
		f.Order = append(f.Order, name)
	}
}

func (f *form) cleanup() {
	// Photos do not stay in memory longer than the request.
	for _, us := range f.Files {
		for _, u := range us {
			clear(u.Data)
		}
	}
	for _, us := range f.Files {
		for _, u := range us {
			if u.Path != "" {
				_ = os.Remove(u.Path)
			}
		}
	}
}

// maxFieldBytes is Starlette's max_part_size for a non-file part, maxFormParts its max_files and
// max_fields. maxAllFieldBytes is ours: no endpoint has text fields that come near it.
const (
	maxFieldBytes    = 1024 * 1024
	maxAllFieldBytes = 2 * maxFieldBytes
	maxFormParts     = 1000
)

// multiFile is the one field that takes several files. Of any other, only the last is bound, so
// only the last is kept: repeating it cannot pile up temp files or memory.
const multiFile = "images"

func tooMany(kind string) error {
	return &detailError{Status: http.StatusBadRequest, Msg: fmt.Sprintf("Too many %s. Maximum number of %s is %d.", kind, kind, maxFormParts)}
}

func (f *form) addFile(name string, u *upload) {
	if name != multiFile {
		for _, old := range f.Files[name] {
			if old.Path != "" {
				_ = os.Remove(old.Path)
			}
		}
		f.Files[name] = f.Files[name][:0]
	}
	f.Files[name] = append(f.Files[name], u)
}

// maxNameRunes bounds an upload's name, which is only ever echoed back: nothing is stored under it.
const maxNameRunes = 255

// cleanName drops control characters and cuts what is left.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	if r := []rune(name); len(r) > maxNameRunes {
		return string(r[:maxNameRunes])
	}
	return name
}

// parseForm streams a multipart body. Parts named in memFiles are kept in memory up to their
// limit; parts named in diskFiles go to a private temp file (mode 0600, name chosen here, nothing of
// the upload's own name used) up to theirs. Over the limit the rest of the part is drained and
// discarded and TooLarge is set. Other file parts are drained; other fields are kept (bounded).
func parseForm(r *http.Request, memFiles map[string]int64, diskFiles map[string]int64, tmpDir string) (result *form, _ error) {
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err == nil && mt == "application/x-www-form-urlencoded" {
		if err := r.ParseForm(); err != nil {
			return nil, apperr.New(http.StatusUnprocessableEntity, "invalid_request", "The form body could not be read.")
		}
		f := &form{Fields: map[string]string{}, Files: map[string][]*upload{}}
		for k, values := range r.PostForm {
			f.seen(k)
			if len(values) > 0 {
				f.Fields[k] = values[len(values)-1]
			}
		}
		return f, nil
	}
	if err != nil || !strings.HasPrefix(mt, "multipart/") || params["boundary"] == "" {
		return &form{Fields: map[string]string{}, Files: map[string][]*upload{}}, nil // fields will be "missing"
	}
	f := &form{Fields: map[string]string{}, Files: map[string][]*upload{}, Strays: map[string]string{}}
	defer func() { // an error or a panic leaves no temp file behind
		if result == nil {
			f.cleanup()
		}
	}()
	var files, fields, fieldBytes int
	mr := multipart.NewReader(r.Body, params["boundary"])
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return f, nil
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				return nil, apperr.PayloadTooLarge("upload")
			}
			return nil, apperr.New(http.StatusUnprocessableEntity, "invalid_request", "The multipart body could not be read.")
		}
		name := part.FormName()
		f.seen(name)
		// As Starlette: a part is a file when its disposition names one, whatever its type.
		_, disposition, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		_, named := disposition["filename"]
		if named {
			if files++; files > maxFormParts {
				return nil, tooMany("files")
			}
		} else if fields++; fields > maxFormParts {
			return nil, tooMany("fields")
		}
		if !named && memFiles[name] == 0 && diskFiles[name] == 0 {
			b, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1)) // a plain field
			if err != nil {
				return nil, mapBodyErr(err)
			}
			if len(b) > maxFieldBytes {
				return nil, &detailError{Status: http.StatusBadRequest, Msg: "Part exceeded maximum size of 1024KB."}
			}
			if fieldBytes += len(b); fieldBytes > maxAllFieldBytes {
				return nil, &detailError{Status: http.StatusBadRequest, Msg: "Form fields are too large."}
			}
			f.Fields[name] = string(b)
			continue
		}
		u := &upload{Filename: cleanName(part.FileName()), HasFilename: part.FileName() != "", ContentType: part.Header.Get("Content-Type")}
		u.NotFile = !named
		if lim, ok := memFiles[name]; ok {
			b, err := io.ReadAll(io.LimitReader(part, lim+1))
			if err != nil {
				return nil, mapBodyErr(err)
			}
			if int64(len(b)) > lim {
				u.TooLarge, u.Size = true, lim+1
				if _, err := io.Copy(io.Discard, part); err != nil {
					return nil, mapBodyErr(err)
				}
			} else {
				u.Data, u.Size = b, int64(len(b))
			}
			f.addFile(name, u)
		} else if lim, ok := diskFiles[name]; ok {
			tmp, err := os.CreateTemp(tmpDir, uploadPattern)
			if err != nil {
				return nil, apperr.Internal()
			}
			u.Path = tmp.Name()
			f.addFile(name, u) // from here cleanup owns the file
			n, err := io.Copy(tmp, io.LimitReader(part, lim+1))
			_ = tmp.Close()
			if err != nil {
				return nil, mapBodyErr(err)
			}
			u.Size = n
			if n > lim {
				u.TooLarge = true
				_ = os.Remove(u.Path)
				u.Path = ""
				if _, err := io.Copy(io.Discard, part); err != nil {
					return nil, mapBodyErr(err)
				}
			}
		} else {
			if len(f.Strays) < 64 {
				f.Strays[name] = cleanName(part.FileName())
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(part, 1<<20))
		}
	}
}

func mapBodyErr(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return apperr.PayloadTooLarge("upload")
	}
	return err // client went away mid-upload: the connection is gone, nobody reads the answer
}

// --- FastAPI-compatible request validation (HTTP 422 {"detail": [...]}) -----------------------

type fieldError struct {
	Type  string         `json:"type"`
	Loc   []any          `json:"loc"`
	Msg   string         `json:"msg"`
	Input any            `json:"input"`
	Ctx   map[string]any `json:"ctx,omitempty"`
}

func missing(field string) fieldError {
	return fieldError{Type: "missing", Loc: []any{"body", field}, Msg: "Field required", Input: nil}
}

func writeValidation(w http.ResponseWriter, errs []fieldError) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": errs})
}

// optFloat reads an optional float form field with bounds, like `float | None = Form(ge, le)`.
func optFloat(f *form, name string, lo, hi float64) (*float64, *fieldError) {
	raw, ok := f.Fields[name]
	if !ok || raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil {
		return nil, &fieldError{Type: "float_parsing", Loc: []any{"body", name}, Msg: "Input should be a valid number, unable to parse string as a number", Input: raw}
	}
	// "Not within" rather than "beyond", so that NaN is refused; the upper bound first, as pydantic does.
	if !(v <= hi) {
		return nil, &fieldError{Type: "less_than_equal", Loc: []any{"body", name}, Msg: "Input should be less than or equal to " + pyNum(hi), Input: raw, Ctx: map[string]any{"le": hi}}
	}
	if !(v >= lo) {
		return nil, &fieldError{Type: "greater_than_equal", Loc: []any{"body", name}, Msg: "Input should be greater than or equal to " + pyNum(lo), Input: raw, Ctx: map[string]any{"ge": lo}}
	}
	return &v, nil
}

func pyNum(v float64) string {
	if v == float64(int64(v)) {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// boolField reads a bool form field with a default, like `bool = Form(False)`.
func boolField(f *form, name string, def bool) (bool, *fieldError) {
	raw, ok := f.Fields[name]
	if !ok || raw == "" {
		return def, nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "on", "t", "true", "y", "yes":
		return true, nil
	case "0", "off", "f", "false", "n", "no":
		return false, nil
	}
	return def, &fieldError{Type: "bool_parsing", Loc: []any{"body", name}, Msg: "Input should be a valid boolean, unable to interpret input", Input: raw}
}
