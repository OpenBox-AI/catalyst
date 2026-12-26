//go:build darwin || linux

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// sampleResourcesAt is the clock of the desktop samples, so the goldens hold still.
var sampleResourcesAt = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func sampleMinutesAgo(n int) time.Time { return sampleResourcesAt.Add(-time.Duration(n) * time.Minute) }
func sampleMinutesAgoP(n int) *time.Time {
	t := sampleMinutesAgo(n)
	return &t
}

// sampleResourcesStatus is a Mac with two agent sessions sharing memory: a
// lease each, something left by an ended session on its way to a pause, a
// waiting request, an approval from a terminal, a leak and a stop.
func sampleResourcesStatus() api.Status {
	return api.Status{
		APIVersion: 1, DaemonVersion: "1.4.0",
		Mem: sysinfo.MemStats{TotalMB: 32768, AvailableMB: 6144, CompressedMB: 2048, WiredMB: 3072, SwapTotalMB: 2048,
			SwapUsedMB: 512, FreePercent: 18, DiskFreeGB: 120, Load1: 4.2, Cores: 10, PressureLevel: 2, Thermal: 0},
		HeadroomMB: 2048, PendingMB: 1024,
		Waiters: []*model.Waiter{{Session: "codex-4412", Kind: "simulator", NeedMB: 3072, Since: sampleMinutesAgo(2),
			LastSeen: sampleMinutesAgo(0), Agent: "codex", Purpose: "UI tests on the iPhone simulator"}},
		Config: model.Config{HeadroomGB: 4, GraceMinutes: 20, PauseMinutes: 30, IdleMinutes: 45, DryRun: true,
			RunawayStop: true, RunProcesses: 200, TrialProcesses: 50,
			AutoStop: map[string]bool{"owner_gone": true}},
		Leases: map[string]*model.Lease{
			"a1b2c3d4": {ID: "a1b2c3d4", Session: "7f3e2a10-claude", Agent: "claude", Kind: "compose", MemGB: 6,
				Purpose: "integration tests against the local stack", TTL: 30, Created: sampleMinutesAgo(25),
				Expires: sampleMinutesAgo(-5), Resources: []string{"compose:billing"}, Verified: true, LastUsed: sampleMinutesAgo(1)},
			"e5f60718": {ID: "e5f60718", Session: "codex-4412", Agent: "codex", Kind: "build", MemGB: 4,
				Purpose: "release build", TTL: 15, Created: sampleMinutesAgo(4), Expires: sampleMinutesAgo(-11),
				Verified: true, LastUsed: sampleMinutesAgo(0)},
		},
		Resources: map[string]*model.Resource{
			"compose:billing": {ID: "compose:billing", Kind: model.RKContainers, Source: "docker", Name: "billing",
				Detail: "4 containers", MemMB: 5632, FirstSeen: sampleMinutesAgo(25), LeaseID: "a1b2c3d4",
				StartedBy: "7f3e2a10-claude", Ports: []string{"5432", "8080"}},
			"srv:48211": {ID: "srv:48211", Kind: model.RKServer, Source: "procs", Name: "vite", Detail: "dev server on :5173",
				MemMB: 912, PID: 48211, FirstSeen: sampleMinutesAgo(190), Owner: "9c41d2e0-claude",
				OwnerGoneAt: sampleMinutesAgoP(70), OrphanSince: sampleMinutesAgoP(70), NextStep: "pause",
				NextAt: sampleMinutesAgoP(-12), NextFrom: sampleMinutesAgoP(70), NextDry: false, Restart: "npm run dev"},
			"sim:6F1C2D": {ID: "sim:6F1C2D", Kind: model.RKSimulator, Source: "simctl", Name: "iPhone 17",
				Detail: "iOS 26.1", MemMB: 2304, UDID: "6F1C2D", FirstSeen: sampleMinutesAgo(300),
				OrphanSince: sampleMinutesAgoP(240), PausedAt: sampleMinutesAgoP(15), NextStep: "stop",
				NextAt: sampleMinutesAgoP(-15), NextFrom: sampleMinutesAgoP(15), NextDry: true},
			"vm:docker": {ID: "vm:docker", Kind: model.RKDockerVM, Source: "docker", Name: "Docker Desktop",
				Detail: "VM", MemMB: 7168, FirstSeen: sampleMinutesAgo(600), AskOnly: true, Pinned: true},
		},
		Sessions: map[string]*model.Session{
			"7f3e2a10-claude": {ID: "7f3e2a10-claude", Agent: "claude", Cwd: "/Users/you/src/billing",
				LastSeen: sampleMinutesAgo(1), FootprintMB: 7400, Repo: "billing", Branch: "feat/invoices"},
			"codex-4412": {ID: "codex-4412", Agent: "codex", Cwd: "/Users/you/src/mobile", LastSeen: sampleMinutesAgo(0),
				FootprintMB: 4900, Priority: 1},
			"9c41d2e0-claude": {ID: "9c41d2e0-claude", Agent: "claude", Cwd: "/Users/you/src/web", LastSeen: sampleMinutesAgo(70),
				FootprintMB: 0, EndedAt: sampleMinutesAgoP(70), EndReason: "session ended"},
		},
		Questions: map[string]*model.Question{
			"srv:48211": {ResourceID: "srv:48211", Text: "Is vite (dev server on :5173) yours? It has run unclaimed for 70 minutes.",
				Created: sampleMinutesAgo(60), Delivered: map[string]bool{}, Answers: map[string]string{}},
		},
		LastSweep: sampleMinutesAgo(0),
		Events:    []model.Event{},
		Learned:   map[string]float64{"compose": 5800, "build": 3900},
		Stopped: []*model.Stopped{{Resource: model.Resource{ID: "srv:39102", Kind: model.RKServer, Source: "procs",
			Name: "next dev", Detail: "dev server on :3000", MemMB: 1400, PID: 39102, FirstSeen: sampleMinutesAgo(900)},
			StoppedAt: sampleMinutesAgo(120), FreedMB: 1400, Why: "left by an ended session and unused for 2 hours", By: "openbox"}},
		FreedTodayMB: 1400, FreedWeekMB: 9200,
		Approvals: map[string]*model.Approval{
			"0badc0de": {ID: "0badc0de", What: "pin compose:billing", Created: sampleMinutesAgo(1), Expires: sampleMinutesAgo(-1),
				Request: map[string]any{"resource_id": "compose:billing"}, Path: "/pin", From: "Terminal", State: "pending"},
		},
		Sources:   map[string]string{"docker": "", "procs": "", "simctl": ""},
		Self:      sysinfo.SelfUsage{RSSMB: 38, HeapMB: 12, CPUPercent: 0.4, Goroutines: 21, SweepMS: 140},
		StartedAt: sampleMinutesAgo(1440),
		TrustLevels: []api.TrustLevel{
			{Category: "owner_gone", Title: "What ended sessions left", Detail: "an agent exited or finished its task, and nothing has used it since",
				On: true, Decided: 9, Reviewed: 6, Wrong: 0, Days: 8, Eligible: true, Evidence: "9 decisions in 8 days; 6 reviewed, 0 wrong (0%)."},
			{Category: "unclaimed", Title: "Unclaimed things", Detail: "running with no lease, and nobody is known to own it",
				Decided: 3, Days: 2, Evidence: "3 decisions in 2 days; none reviewed yet."},
			{Category: "idle_lease", Title: "Idle leases", Detail: "its holder let it sit idle and did not answer when asked",
				Blocked: "turn on the level above first", Evidence: "No decisions of this kind yet."},
		},
		Leaks: []*model.Leak{{ID: "lk42", PID: 51007, ProcStart: sampleMinutesAgo(400), Name: "node", Cmd: "node server.js",
			Since: sampleMinutesAgo(180), StartMB: 600, NowMB: 2900, RateMBh: 766, Flagged: sampleMinutesAgo(30), Action: "stop"}},
		Incidents: []*runaway.Incident{
			{ID: "ra05", Project: "/Users/you/src/web", Agent: "claude", Session: "9c41d2e0-claude", Command: "npm run images",
				Runs: []string{"5c1e"}, Code: "a7", State: runaway.Resolved, Times: 1, Peak: 12, PeakMB: 14200, Created: sampleMinutesAgo(600), Updated: sampleMinutesAgo(560),
				Finding: runaway.Finding{Why: runaway.Memory, Program: "node", Count: 12, Copies: 11, Line: 1, Took: 40 * time.Second, MemMB: 14200, GrewMB: 3100},
				Told:    []string{"9c41d2e0-claude"}},
			{ID: "ra06", Project: "/Users/you/src/mobile", Agent: "codex", Session: "codex-4412", Command: "make fixtures",
				Runs: []string{"77b0"}, Code: "b2", State: runaway.Waiting, Times: 1, Peak: 4, PeakMB: 300, Created: sampleMinutesAgo(50), Updated: sampleMinutesAgo(50),
				Finding: runaway.Finding{Why: runaway.Disk, Program: "genfix", Count: 4, Copies: 1, Line: 1, Took: 5 * time.Minute, MemMB: 280, WroteB: 42 << 30, FreeB: 900 << 20},
				Told:    []string{"codex-4412"}, Reminded: true, Unresolved: true},
			{ID: "ra07", Project: "/Users/you/src/billing", Agent: "claude", Session: "7f3e2a10-claude", Command: "bash shard.sh",
				Runs: []string{"3bd9"}, Code: "c4", State: runaway.NeedsYou, Times: 2, Peak: 163, PeakMB: 9800, Created: sampleMinutesAgo(30), Updated: sampleMinutesAgo(9),
				Finding: runaway.Finding{Why: runaway.Processes, Program: "cmd_openbox.bin", Count: 163, Copies: 151, Line: 40, Took: 2 * time.Second, MemMB: 9800},
				Told:    []string{"7f3e2a10-claude"}},
		},
	}
}

// sampleResourcesReview is the decisions OpenBox took or would have taken, two of them marked.
func sampleResourcesReview() *api.ReviewResp {
	return &api.ReviewResp{
		Decisions: []*model.Decision{
			{ID: "d9", Time: sampleMinutesAgo(120), Action: "stop", Resource: "srv:39102", Name: "next dev", MemMB: 1400,
				Why: "left by an ended session and unused for 2 hours", Category: "owner_gone"},
			{ID: "d8", Time: sampleMinutesAgo(15), Action: "pause", Resource: "sim:6F1C2D", Name: "iPhone 17", MemMB: 2304,
				Why: "running with no lease for 4 hours", DryRun: true, Category: "unclaimed"},
			{ID: "d7", Time: sampleMinutesAgo(1500), Action: "stop", Resource: "srv:20311", Name: "storybook", MemMB: 800,
				Why: "left by an ended session", Category: "owner_gone", Verdict: "right"},
			{ID: "d6", Time: sampleMinutesAgo(1600), Action: "pause", Resource: "proc:20118", Name: "jest", MemMB: 1100,
				Why: "running with no lease", DryRun: true, Category: "unclaimed", Verdict: "wrong", Note: "I was watching it"},
		},
		Reviewed: 2, Wrong: 1, FalseRate: 0.5,
	}
}

// The status document the desktop's Resources page reads, pinned as a golden
// that sync-fixtures copies into the app's tests.
func TestResourcesStatusGolden(t *testing.T) {
	prev := fetchResourcesStatus
	t.Cleanup(func() { fetchResourcesStatus = prev })
	fetchResourcesStatus = func(string, time.Duration) (api.Status, error) { return sampleResourcesStatus(), nil }
	a, out, errb := testApp(nil)
	if code := a.runResources([]string{"status", "--json", "--dir", t.TempDir()}); code != exitOK {
		t.Fatalf("status exit %d: %s", code, errb.String())
	}
	todayGolden(t, "resources/status.json.golden", out.String())
}

type reviewLane struct{ verbLane }

func (l *reviewLane) HandleCtx(ctx context.Context, path string, pid int, req api.Req) (any, error) {
	if path == "/review" {
		return sampleResourcesReview(), nil
	}
	return l.verbLane.HandleCtx(ctx, path, pid, req)
}

// The review document the page lists decisions from.
func TestResourcesReviewGolden(t *testing.T) {
	dir := serveVerbLane(t, &reviewLane{})
	a, out, errb := testApp(nil)
	if code := a.runResources([]string{"review", "--json", "--all", "--dir", dir}); code != exitOK {
		t.Fatalf("review exit %d: %s", code, errb.String())
	}
	todayGolden(t, "resources/review.json.golden", out.String())
}

// Every verb's --json answer is one object with the schema version the
// desktop bridge requires; without it the app refuses the line.
func TestResourcesVerbsJSONCarriesTheSchemaVersion(t *testing.T) {
	dir := serveVerbLane(t, &verbLane{})
	for _, args := range [][]string{
		{"release", "--json", "L1"},
		{"stop", "--json", "srv:48211"},
		{"resume", "--json", "sim:6F1C2D"},
		{"pin", "--json", "vm:docker"},
		{"collect", "--json"},
		{"review", "mark", "--json", "--note=I was using it", "d8", "wrong"},
		{"config", "--json", "--dry-run=false"},
		{"approve", "--json", "0badc0de"},
		{"leak", "dismiss", "--json", "lk42"},
		{"config", "--json", "--runaway-stop=false"},
		{"incident", "--json", "ra07", "allow"},
	} {
		// The desktop's order: verb path, --json, flags, positionals.
		var argv []string
		for _, arg := range args {
			argv = append(argv, arg)
			if arg == "--json" {
				argv = append(argv, "--dir", dir)
			}
		}
		a, out, errb := testApp(nil)
		code := a.runResources(argv)
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		var doc map[string]any
		if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &doc) != nil {
			t.Fatalf("%v: exit %d, not one JSON line: %q (stderr %q)", args, code, out.String(), errb.String())
		}
		if doc["schema_version"] != float64(1) {
			t.Fatalf("%v: no schema_version 1 in %s", args, lines[0])
		}
	}
}

func TestResourcesJSONRefusesANonObject(t *testing.T) {
	if _, err := resourcesJSON([]string{"a"}); err == nil {
		t.Fatal("a JSON array was accepted as a document")
	}
	b, err := resourcesJSON(&api.CountResp{N: 2})
	if err != nil || string(b) != `{"n":2,"schema_version":1}` {
		t.Fatalf("got %s, %v", b, err)
	}
}
