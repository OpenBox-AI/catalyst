// Package lmstest hosts isolated inference fixtures for provider contract tests.
package lmstest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// GoalScorer counts goal evaluations separately from the security and rule
// checks sharing the score endpoint. An empty answer simulates unavailability.
func GoalScorer(t *testing.T, answer func(action string) string) *atomic.Int32 {
	t.Helper()
	t.Setenv(devconfig.EnvManagedConfig, filepath.Join(t.TempDir(), "managed.json"))
	t.Setenv(devconfig.EnvContentCapture, "1")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ State, Question string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			http.Error(w, "bad request", 400)
			return
		}
		verdict := "compliant"
		if strings.Contains(q.Question, "Developer goal:") {
			calls.Add(1)
			action, _, _ := strings.Cut(q.State, "\nEvidence:")
			verdict = answer(action)
		}
		if verdict == "" {
			http.Error(w, "unavailable", 503)
			return
		}
		probabilities := map[string]float64{"compliant": 0.01, "violating": 0.01, "insufficient": 0.01}
		probabilities[verdict] = 0.98
		if err := json.NewEncoder(w).Encode(map[string]any{"answer": verdict, "probabilities": probabilities}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	if err := lms.SaveInference(lms.InferenceConfig{ActionJudge: json.RawMessage(fmt.Sprintf(`{"adapter":"jev-style","endpoint":%q}`, server.URL+"/v1/score"))}); err != nil {
		t.Fatal(err)
	}
	return &calls
}
