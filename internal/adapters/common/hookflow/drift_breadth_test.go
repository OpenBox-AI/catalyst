package hookflow

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestDefaultFileBreadthDoesNotInterruptPlannedWork(t *testing.T) {
	root, scope := driftSession(t, "breadth-advisory", devconfig.LocalActionBlock)
	readTrace := timelineTrace(t)
	for i := range 14 {
		r, out := driftWrite(t, scope, root, fmt.Sprintf("src/login/file%d.ts", i), fmt.Sprintf("write-%d", i))
		if r.Handled || r.Notification != "" {
			t.Fatalf("default breadth interrupted planned work: %+v %s", r, out)
		}
	}
	s, _ := constraints.Load(scope)
	if len(constraints.PendingDriftQuestions(s)) != 0 || s.Interruptions.Total != 0 {
		t.Fatal("default breadth asked user")
	}
	if len(s.Run.Flagged) != 0 {
		t.Fatalf("default breadth leaked into end-of-run review: %+v", s.Run.Flagged)
	}
	seen := false
	for _, rec := range readTrace() {
		if rec.Detail["drift_file_count"] != nil {
			seen = true
		}
	}
	if !seen {
		t.Fatal("default breadth lost its trace evidence")
	}
	// The default threshold cannot interrupt a call with other structural observations.
	if r, out := driftWrite(t, scope, root, "src/billing/price.ts", "new-area"); r.Handled || r.Notification != "" {
		t.Fatalf("structural evidence interrupted the action: %+v %s", r, out)
	}
}

func TestExplicitFileBreadthLimitStillAsks(t *testing.T) {
	root, scope := driftSession(t, "breadth-explicit", devconfig.LocalActionBlock)
	dir, err := devconfig.IdentityDirFor(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, constraints.DriftConfigName), []byte(`{"max_files":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		driftWrite(t, scope, root, fmt.Sprintf("src/login/file%d.ts", i), fmt.Sprintf("write-%d", i))
	}
	untilAsked(t, scope, root, "src/login/fourth.ts")
	s, _ := constraints.Load(scope)
	if len(constraints.PendingDriftQuestions(s)) == 0 {
		t.Fatal("configured breadth limit ignored")
	}
}
