package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
)

// A developer finds the rule that held an action by the ID in the message, so
// that ID must be the one the session view lists beside the same rule text,
// also after another rule was removed and a new one took the next ID.
func TestHoldNamesTheRuleByItsListedID(t *testing.T) {
	const (
		removed  = "Never rename the glossary headings"
		kept     = "Keep every page under one screen"
		breaking = "Do not mention pricing in the public guide"
	)
	bin := buildTimelineIntegrationCLI(t)
	for _, p := range []struct{ provider, tool, pathKey string }{
		{lms.Claude, "Write", "file_path"}, {lms.Codex, "apply_patch", ""}, {lms.Muse, "write_file", "path"},
	} {
		t.Run(p.provider, func(t *testing.T) {
			f := newCatalystReplayFixture(t, bin, p.provider, true)
			scorer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<16))
				answer := `{"answer":"compliant","probabilities":{"compliant":0.9,"violating":0.05,"insufficient":0.05}}`
				if strings.Contains(string(body), breaking) {
					answer = `{"answer":"violating","probabilities":{"compliant":0.05,"violating":0.9,"insufficient":0.05}}`
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, answer)
			}))
			t.Cleanup(scorer.Close)
			f.setEndpoint(t, scorer.URL+"/v1/score")

			home := filepath.Join(f.root, "home")
			t.Setenv(devconfig.EnvHome, home)
			id, err := identity.Ensure(home)
			if err != nil {
				t.Fatal(err)
			}
			scope := constraints.Scope{Provider: f.provider, AgentID: id.AgentID, SessionID: "catalyst-jev-fixture", Checkout: f.repo}
			add := func(text string) {
				t.Helper()
				if _, err := constraints.Update(scope, func(s *constraints.State) error {
					id := constraints.AddConstraint(s, text, constraints.SourceExtracted).ID
					for _, m := range []*constraints.Memory{&s.Accepted, &s.Extracted} {
						for i := range m.Constraints {
							if m.Constraints[i].ID == id {
								// What an extracted rule with no exact check gets: it is judged.
								m.Constraints[i].Check = &constraints.Check{Kind: constraints.KindAdvisory, Status: constraints.CheckProposed, Root: f.repo, Reason: "no exact check"}
							}
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			cli := func(args ...string) []byte {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), f.bin, append([]string{"session"}, args...)...)
				cmd.Dir, cmd.Env = f.repo, f.env
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("session %v: %v: %s", args, err, stderr.String())
				}
				return out
			}
			add(removed)
			add(kept)
			// Not through the command: where OpenBox is installed for the whole
			// machine, removing a rule waits for the system prompt.
			if _, err := constraints.Update(scope, func(s *constraints.State) error {
				_, err := constraints.ReleaseConstraint(s, "C-1")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			add(breaking)

			var view struct {
				Constraints []struct {
					ID       string `json:"id"`
					Text     string `json:"text"`
					Released bool   `json:"released"`
				} `json:"constraints"`
			}
			if err := json.Unmarshal(cli("show", "--json", "--session", scope.SessionID), &view); err != nil {
				t.Fatal(err)
			}
			listed := ""
			for _, c := range view.Constraints {
				if c.Text == breaking && !c.Released {
					listed = c.ID
				}
			}
			if listed != "C-3" {
				t.Fatalf("the rule is listed as %q, want the next unused ID C-3: %+v", listed, view.Constraints)
			}

			out, _ := f.call(t, p.tool, p.pathKey, "docs/public.txt", "Pricing starts at ten.", "held")
			if !strings.Contains(out, breaking) {
				t.Fatalf("the action was not held over the rule: %s", out)
			}
			named := regexp.MustCompile(`C-\d+`).FindAllString(out, -1)
			if len(named) == 0 || slices.ContainsFunc(named, func(id string) bool { return id != listed }) {
				t.Fatalf("the hold names %v, but the rule is listed as %s: %s", named, listed, out)
			}
		})
	}
}
