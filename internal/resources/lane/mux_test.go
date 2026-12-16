//go:build darwin || linux

package lane

import (
	"context"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
)

type pathEcho string

func (p pathEcho) HandleCtx(_ context.Context, path string, _ int, _ api.Req) (any, error) {
	return string(p) + path, nil
}

func TestMuxRoutesByLongestPrefix(t *testing.T) {
	m := &Mux{Default: pathEcho("default:"), Prefixes: map[string]Handler{"/vault/": pathEcho("vault:"), "/vault/x/": pathEcho("x:")}}
	for path, want := range map[string]string{"/status": "default:/status", "/vault/list": "vault:/vault/list",
		"/vault/x/y": "x:/vault/x/y", "/vaultx": "default:/vaultx"} {
		got, err := m.HandleCtx(context.Background(), path, 0, api.Req{})
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %s", path, got, err, want)
		}
	}
}
