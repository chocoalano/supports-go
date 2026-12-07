// Package version holds build metadata, injected with -ldflags.
package version

import (
	"runtime"
)

var (
	Version = "1.0.0"
	Commit  = "unknown"
	Date    = "unknown"
)

type Manifest struct {
	Version         string            `json:"version"`
	Commit          string            `json:"commit"`
	BuildDate       string            `json:"build_date"`
	GoVersion       string            `json:"go_version"`
	OS              string            `json:"target_os"`
	Architecture    string            `json:"target_architecture"`
	BuildTags       []string          `json:"build_tags"`
	NativeLibraries map[string]string `json:"native_libraries"`
	Capabilities    []string          `json:"capabilities"`
}

func Current(buildTags []string, face bool, native map[string]string) Manifest {
	caps := []string{"health", "auth", "docs", "speech-api", "ocr-api"}
	if face {
		caps = append(caps, "face-opencv", "liveness")
	}
	return Manifest{Version: Version, Commit: Commit, BuildDate: Date, GoVersion: runtime.Version(), OS: runtime.GOOS, Architecture: runtime.GOARCH, BuildTags: buildTags, NativeLibraries: native, Capabilities: caps}
}
