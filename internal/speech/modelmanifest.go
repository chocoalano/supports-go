package speech

// model_manifest.json: what a provisioned STT model directory is supposed to hold. The same
// file, schema and checks as app/services/speech/model_manifest.py, so one directory serves
// either runtime. What it pins is *this copy*: a copy cut short, a file replaced or a quietly
// different revision is a refusal instead of a different transcript.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const ManifestFile = "model_manifest.json"

type manifestArtifact struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type modelManifest struct {
	Schema int     `json:"schema"`
	Model  *string `json:"model"`
	Source struct {
		Repository *string `json:"repository"`
		Revision   *string `json:"revision"`
	} `json:"source"`
	Artifacts map[string]manifestArtifact `json:"artifacts"`

	fingerprint string
}

func sha256Of(path string) (string, error) {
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

// modelFiles is everything the manifest speaks for: the regular files (links followed), but
// not itself and not hidden files.
func modelFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if name == ManifestFile || strings.HasPrefix(name, ".") {
			continue
		}
		if st, err := os.Stat(filepath.Join(dir, name)); err == nil && st.Mode().IsRegular() {
			names = append(names, name)
		}
	}
	return names, nil
}

// WriteModelManifest records dir as it is now. For provisioning: it reads every file.
func WriteModelManifest(dir, model, repository, revision string) error {
	optional := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	m := modelManifest{Schema: 1, Model: optional(model), Artifacts: map[string]manifestArtifact{}}
	m.Source.Repository, m.Source.Revision = optional(repository), optional(revision)
	names, err := modelFiles(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		digest, err := sha256Of(path)
		if err != nil {
			return err
		}
		m.Artifacts[name] = manifestArtifact{SHA256: digest, Size: st.Size()}
	}
	if len(m.Artifacts) == 0 {
		return errors.New("no model files")
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	// Replaced in one step: a reader never sees half a manifest.
	tmp := filepath.Join(dir, ManifestFile+".part")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, ManifestFile))
}

func readManifest(dir string) (*modelManifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return nil, err
	}
	var m modelManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if len(m.Artifacts) == 0 {
		return nil, errors.New("manifest lists nothing")
	}
	sum := sha256.Sum256(raw)
	m.fingerprint = hex.EncodeToString(sum[:])
	return &m, nil
}

// verified remembers directories whose contents were hashed in this process: hashing half a
// gigabyte takes seconds, so it is done once and later checks compare names and sizes.
var verified sync.Map // dir + "\x00" + manifest fingerprint -> struct{}

// checkModel returns "" or the reason code a caller may read, with the detail for the log.
// Names and sizes are compared every time; contents only with verifyContents.
func checkModel(dir, pinnedRevision string, verifyContents bool) (reason, detail string) {
	present := func(name string) bool {
		st, err := os.Stat(filepath.Join(dir, name))
		return err == nil && st.Mode().IsRegular() && st.Size() > 0
	}
	// tokenizer.json is required because without it the library fetches one from the hub.
	for _, name := range []string{"model.bin", "tokenizer.json"} {
		if !present(name) {
			return "model_not_provisioned", fmt.Sprintf("model directory %s has no %s", dir, name)
		}
	}
	if !present("vocabulary.json") && !present("vocabulary.txt") {
		return "model_not_provisioned", "model directory " + dir + " has no vocabulary"
	}
	m, err := readManifest(dir)
	if err != nil {
		return "model_not_verified", fmt.Sprintf("%s: no usable %s (%v); run fsa --write-stt-manifest for a model that is trusted", dir, ManifestFile, err)
	}
	if pinnedRevision != "" && (m.Source.Revision == nil || *m.Source.Revision != pinnedRevision) {
		return "model_not_verified", dir + ": not the pinned FSA_STT_MODEL_REVISION"
	}
	for name, a := range m.Artifacts {
		if name != filepath.Base(name) {
			return "model_not_verified", dir + ": manifest names a path"
		}
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil || st.Size() != a.Size {
			return "model_not_verified", fmt.Sprintf("%s: %s is not the size its manifest says", dir, name)
		}
	}
	names, err := modelFiles(dir)
	if err != nil {
		return "model_not_verified", dir + ": cannot be listed"
	}
	for _, name := range names {
		if _, ok := m.Artifacts[name]; !ok {
			return "model_not_verified", fmt.Sprintf("%s: %s is on disk and not in its manifest", dir, name)
		}
	}
	if verifyContents {
		key := dir + "\x00" + m.fingerprint
		if _, ok := verified.Load(key); !ok {
			for name, a := range m.Artifacts {
				if digest, err := sha256Of(filepath.Join(dir, name)); err != nil || digest != a.SHA256 {
					return "model_not_verified", fmt.Sprintf("%s: %s does not match its manifest", dir, name)
				}
			}
			verified.Store(key, struct{}{})
		}
	}
	return "", ""
}
