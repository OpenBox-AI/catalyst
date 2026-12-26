package devconfig

import (
	"path/filepath"
	"testing"
)

func TestStoredEndpointsIgnoreEnvironment(t *testing.T) {
	isolateConfig(t)
	t.Setenv(EnvConfigPath, "")
	t.Setenv(EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
	t.Setenv(EnvBaseURL, "https://other.invalid/core")
	t.Setenv(EnvBackendURL, "https://other.invalid/api")
	writeEnvFileForTest(t, map[string]string{EnvAPIKeyDirect: "test", EnvWorkloadPrivateKey: testWorkloadKey})
	path := DefaultConfigPath()
	writeJSON(t, path, `{"agent_id":"`+testAgentID+`","base_url":"https://example.org/core","backend_url":"https://example.org/api"}`)
	for _, override := range []string{"", filepath.Join(t.TempDir(), "other.json")} {
		if override != "" {
			writeJSON(t, override, `{"agent_id":"`+testAgentID+`","base_url":"https://other.invalid","mode":"standalone"}`)
		}
		t.Setenv(EnvConfigPath, override)
		c, err := ResolveCredentials()
		if err != nil || c.BaseURL != "https://example.org/core" || ResolveBackendURL() != "https://example.org/api" || Standalone() {
			t.Errorf("stored deployment lost, err=%v", err)
		}
		if u, _ := ResolveCoordinates(); u != "https://example.org/core" {
			t.Error("delivery origin changed")
		}
	}
}

func TestEndpointMandates(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"locked", `{"locked":["base_url","backend_url"],"base_url":"https://example.org/core","backend_url":"https://example.org/api"}`, true},
		{"missing", `{"locked":["base_url"]}`, false},
		{"broken", `{`, false},
		{"invalid", `{"locked":["backend_url"],"backend_url":"http://localhost.invalid"}`, false},
		{"userinfo", `{"locked":["base_url"],"base_url":"https://user@example.org"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateConfig(t)
			managed := filepath.Join(t.TempDir(), "managed.json")
			writeJSON(t, managed, tc.body)
			t.Setenv(EnvManagedConfig, managed)
			t.Setenv(EnvBaseURL, "https://other.invalid")
			t.Setenv(EnvBackendURL, "https://other.invalid")
			t.Setenv(EnvAPIKeyDirect, "test")
			t.Setenv(EnvWorkloadPrivateKey, testWorkloadKey)
			t.Setenv(EnvAgentID, testAgentID)
			c, err := ResolveCredentials()
			if !tc.ok {
				if err == nil || ResolveBackendURL() != "" {
					t.Fatal("accepted unusable endpoint mandate")
				}
				return
			}
			if err != nil || c.BaseURL != "https://example.org/core" || ResolveBackendURL() != "https://example.org/api" {
				t.Fatalf("mandate not enforced: %v", err)
			}
		})
	}
}

func TestChangedMandateDoesNotMoveStoredCredentials(t *testing.T) {
	isolateConfig(t)
	t.Setenv(EnvConfigPath, "")
	m := filepath.Join(t.TempDir(), "managed.json")
	t.Setenv(EnvManagedConfig, m)
	writeJSON(t, m, `{"locked":["base_url"],"base_url":"https://new.invalid"}`)
	writeJSON(t, DefaultConfigPath(), `{"agent_id":"`+testAgentID+`","base_url":"https://old.invalid"}`)
	writeEnvFileForTest(t, map[string]string{EnvAPIKeyDirect: "test", EnvWorkloadPrivateKey: testWorkloadKey})
	if _, err := ResolveCredentials(); err == nil {
		t.Fatal("must require new enrollment")
	}
	if _, err := ResolveCredentialsFor(BoundProvider()); err == nil {
		t.Fatal("daemon must also require new enrollment")
	}
	t.Setenv(EnvConfigPath, "relative.json")
	if _, err := DevConfigPath(); err == nil {
		t.Fatal("accepted a relative config override")
	}
}

func TestEnvironmentWorkloadIsIndependentOfStoredIdentity(t *testing.T) {
	isolateConfig(t)
	t.Setenv(EnvConfigPath, "")
	writeJSON(t, DefaultConfigPath(), `{"agent_id":"`+testAgentID+`","base_url":"https://stored.example","backend_url":"https://stored.example/api"}`)
	writeEnvFileForTest(t, map[string]string{EnvAPIKeyDirect: "stored", EnvWorkloadPrivateKey: testWorkloadKey})
	stored, err := ResolveCredentials()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvBaseURL, "https://ci.example")
	t.Setenv(EnvBackendURL, "https://ci.example/api")
	t.Setenv(EnvAPIKeyDirect, "ci")
	if _, err := ResolveCredentials(); err == nil {
		t.Fatal("borrowed stored workload key")
	}
	t.Setenv(EnvWorkloadPrivateKey, testWorkloadKey)
	if _, err := ResolveCredentials(); err == nil {
		t.Fatal("borrowed stored agent id")
	}
	t.Setenv(EnvAgentID, testAgentID)
	ci, err := ResolveCredentials()
	if err != nil || ci.BaseURL != "https://ci.example" || ci.BackendURL != ResolveBackendURL() || ci.TokenCachePath == stored.TokenCachePath {
		t.Fatal("environment workload lost isolation", err)
	}
}
