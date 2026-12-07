package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func load(env map[string]string, role string) (*Settings, error) {
	return LoadFrom(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, role)
}

func TestAPIKeysDoNotPrint(t *testing.T) {
	s, err := load(map[string]string{"FSA_API_KEYS": "laravel:topsecretvalue,pastedsecret:"}, "face")
	if err != nil {
		t.Fatal(err)
	}
	asJSON, _ := json.Marshal(s)
	for name, out := range map[string]string{"%v": fmt.Sprintf("%v", s), "%+v": fmt.Sprintf("%+v", s.APIKeys), "%#v": fmt.Sprintf("%#v", s.APIKeys), "json": string(asJSON)} {
		if strings.Contains(out, "topsecretvalue") {
			t.Errorf("%s prints the key", name)
		}
	}
	// A key pasted where the label goes must not reach the log either.
	if got := strings.Join(s.MalformedKeys, " "); got != "entry #2" {
		t.Errorf("malformed entries reported as %q", got)
	}
}

func TestDebugWithoutKeysStaysOnLoopback(t *testing.T) {
	for addr, ok := range map[string]bool{"127.0.0.1:8001": true, "[::1]:8001": true, "localhost:8001": true, "0.0.0.0:8001": false, ":8001": false, "10.0.0.5:8001": false} {
		_, err := load(map[string]string{"FSA_DEBUG": "true", "FSA_LISTEN_ADDR": addr}, "face")
		if (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
	if _, err := load(map[string]string{"FSA_DEBUG": "true", "FSA_LISTEN_ADDR": "0.0.0.0:8001", "FSA_API_KEYS": "a:b"}, "face"); err != nil {
		t.Errorf("with keys: %v", err)
	}
}

func TestShortSecretsAreWarnedAbout(t *testing.T) {
	s, err := load(map[string]string{"FSA_API_KEYS": "laravel:short", "FSA_CHALLENGE_SECRET": "x"}, "face")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(s.Weaknesses(), "\n")
	if !strings.Contains(got, "laravel") || !strings.Contains(got, "FSA_CHALLENGE_SECRET") || strings.Contains(got, "short:") {
		t.Fatalf("%q", got)
	}
	long := strings.Repeat("k", 32)
	s, _ = load(map[string]string{"FSA_API_KEYS": "laravel:" + long, "FSA_CHALLENGE_SECRET": long}, "face")
	if len(s.Weaknesses()) != 0 {
		t.Fatalf("%v", s.Weaknesses())
	}
}
