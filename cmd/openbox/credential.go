package main

import (
	"net/url"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/devicelogin"
)

func safePrefix(token string) string {
	if len(token) > 12 {
		return token[:12]
	}
	return token
}

func selfHostedWithoutDataPlane(backendURL, baseURL string) bool {
	if strings.TrimSpace(baseURL) != "" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(backendURL))
	if err != nil || u.Host == "" {
		return false
	}
	def, err := url.Parse(devconfig.DefaultBaseURL)
	if err != nil {
		return false
	}
	return !sameDeployment(u.Hostname(), def.Hostname())
}

// sameDeployment reports whether two hosts plausibly belong to one OpenBox
// deployment. It is devicelogin's rule, so the login's issuer check and this
// URL-mismatch warning cannot disagree about what one deployment is.
func sameDeployment(host, defaultHost string) bool {
	return devicelogin.SameDeployment(host, defaultHost)
}
