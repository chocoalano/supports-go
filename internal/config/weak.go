package config

import (
	"fmt"
	"net"
)

const (
	minKeyBytes    = 16
	minSecretBytes = 32
)

// Weaknesses are settings that work but should not be used in production. No values are named.
func (s *Settings) Weaknesses() []string {
	if s.Debug {
		return nil
	}
	var w []string
	for _, k := range s.APIKeys {
		if len(k.Key) < minKeyBytes {
			w = append(w, fmt.Sprintf("the API key of %q is shorter than %d characters", k.Label, minKeyBytes))
		}
	}
	if s.Role.Serves(RoleFace) && s.Liveness.SecretSet && len(s.Liveness.Secret) < minSecretBytes {
		w = append(w, fmt.Sprintf("FSA_CHALLENGE_SECRET is shorter than %d characters", minSecretBytes))
	}
	return w
}

// loopbackOnly reports whether a listen address is reachable from this host only.
func loopbackOnly(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
