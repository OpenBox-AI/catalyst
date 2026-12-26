package devconfig

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Endpoints keeps the two halves of a deployment together.
type Endpoints struct{ Core, Backend string }

func endpoint(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(raw, "#\\") || u.RawPath != "" || strings.HasSuffix(u.Host, ":") {
		return "", errors.New("invalid endpoint: use an absolute HTTPS base URL without credentials, query or fragment")
	}
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(local && u.Scheme == "http") {
		return "", errors.New("OpenBox endpoints require HTTPS outside loopback")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path != "" && path.Clean(u.Path) != u.Path {
		return "", errors.New("ambiguous endpoint path")
	}
	u.Host = strings.ToLower(u.Host)
	return u.String(), nil
}

type endpointSource int

const (
	enrollment endpointSource = iota
	storedIdentity
	explicitIdentity
)

// EnrollmentEndpoints applies policy defaults and rejects a conflicting choice.
func EnrollmentEndpoints(cfg DevConfig) (Endpoints, error) {
	return resolveEndpoints(cfg, enrollment)
}

// StoredEndpoints never moves an existing credential to a changed mandate.
func StoredEndpoints(cfg DevConfig) (Endpoints, error) {
	return resolveEndpoints(cfg, storedIdentity)
}

func resolveEndpoints(cfg DevConfig, source endpointSource) (Endpoints, error) {
	m := cachedManaged()
	if m.broken || m.refused != "" {
		return Endpoints{}, errors.New("cannot verify managed OpenBox endpoints; check managed configuration")
	}
	var out Endpoints
	for _, f := range []struct {
		key, variable, configured, policy, fallback string
		result                                      *string
	}{
		{"base_url", EnvBaseURL, cfg.BaseURL, m.cfg.BaseURL, DefaultBaseURL, &out.Core},
		{"backend_url", EnvBackendURL, cfg.BackendURL, m.cfg.BackendURL, DefaultBackendURL, &out.Backend},
	} {
		raw := f.configured
		switch source {
		case explicitIdentity:
			raw = os.Getenv(f.variable)
		case storedIdentity:
			raw = FirstNonEmpty(raw, f.fallback)
		}
		if m.locked[f.key] {
			locked, err := endpoint(f.policy)
			if err != nil {
				return Endpoints{}, fmt.Errorf("managed %s: %w", f.key, err)
			}
			if source != explicitIdentity && raw != "" {
				actual, err := endpoint(raw)
				if err != nil || actual != locked {
					return Endpoints{}, fmt.Errorf("%s differs from managed policy; confirm the deployment and enroll again", f.key)
				}
			}
			raw = locked
		}
		value, err := endpoint(FirstNonEmpty(raw, f.policy, f.fallback))
		if err != nil {
			return Endpoints{}, fmt.Errorf("%s: %w", f.key, err)
		}
		*f.result = value
	}
	return out, nil
}

func explicitWorkload() bool { return EnvIdentityPresent() && os.Getenv(EnvAgentID) != "" }

func runtimeEndpoints(cfg DevConfig) (Endpoints, error) {
	if raw := os.Getenv(EnvConfigPath); raw != "" && !filepath.IsAbs(raw) {
		return Endpoints{}, errors.New("OPENBOX_CONFIG must be absolute")
	}
	if explicitWorkload() {
		return resolveEndpoints(cfg, explicitIdentity)
	}
	return StoredEndpoints(cfg)
}
