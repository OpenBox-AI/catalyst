package allow

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// An always grant reads, in a consent window, as what it lets through:
// every value from its own signed fields, each on the line it belongs to.
func TestAlwaysGrantDescribesItsSignedFields(t *testing.T) {
	g := grant{ProjectRoot: "/work/app", Tool: "Bash", RuleID: "dangerous_commands/curl_pipe_sh",
		Fingerprint: "fp-1", KeyID: "k1", Reason: "vendored\ninstaller", Created: time.Unix(1, 0).UTC()}
	msg, err := approvalsig.Message(sigAlways, g.fields())
	if err != nil {
		t.Fatal(err)
	}
	text, err := approvalsig.Describe(msg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"Bash"`, `"dangerous_commands/curl_pipe_sh"`, `"fp-1"`, `"k1"`, `"/work/app"`, `"vendored\ninstaller"`} {
		if !strings.Contains(text, want) {
			t.Errorf("description %q lacks %s", text, want)
		}
	}
	if strings.Count(text, "\n") != 1 {
		t.Errorf("a field broke the description's lines: %q", text)
	}
}

// OpenBox never moves an always grant, so no change to one is a reseal.
func TestAlwaysGrantIsNeverResealed(t *testing.T) {
	g := grant{ProjectRoot: "/work/app", Tool: "Bash", RuleID: "r", Fingerprint: "fp", KeyID: "k", Reason: "x", Created: time.Unix(1, 0).UTC()}
	wider := g
	wider.RuleID = "other"
	prev, _ := approvalsig.Message(sigAlways, g.fields())
	next, _ := approvalsig.Message(sigAlways, wider.fields())
	if err := approvalsig.CheckReseal(prev, next); !errors.Is(err, approvalsig.ErrResealRefused) {
		t.Fatalf("an always grant was resealed: %v", err)
	}
}
