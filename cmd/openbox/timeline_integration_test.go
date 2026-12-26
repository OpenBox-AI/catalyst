package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/lms/lmstest"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const timelineRendererFixtureUpdateEnv = "OPENBOX_UPDATE_TIMELINE_RENDERER_FIXTURE"

type timelineRendererFixture struct {
	FixtureVersion int              `json:"fixture_version"`
	GeneratedBy    string           `json:"generated_by"`
	Provider       string           `json:"provider"`
	List           map[string]any   `json:"list"`
	Activities     []map[string]any `json:"activities"`
	Evidence       []map[string]any `json:"evidence"`
}

type timelineIntegrationEvent struct {
	hook    string
	fixture string
}

func buildTimelineIntegrationCLI(t *testing.T) string {
	t.Helper()
	// The .test suffix keeps detached FinOps workers out of fixture cleanup.
	name := "openbox.test"
	if runtime.GOOS == "windows" {
		name = "openbox.exe"
	}
	return buildHookIntegrationCLI(t, name)
}

// TestMain owns the image and its linker-isolated managed root for this suite.
var hookFixtureImage string
var buildHookFixture = sync.OnceValue(func() error {
	cmd := exec.Command("go", "build", testBuildLdflags, "-o", hookFixtureImage, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build hook fixture: %w\n%s", err, out)
	}
	return nil
})

func buildHookIntegrationCLI(t *testing.T, name string) string {
	t.Helper()
	if err := buildHookFixture(); err != nil {
		t.Fatal(err)
	}
	// Keep the exact executable name and a private inode for every fixture,
	// including those that exercise upgrade, relocation or detached workers.
	src, err := os.Open(hookFixtureImage)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	bin := filepath.Join(t.TempDir(), name)
	dst, err := os.OpenFile(bin, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		t.Fatalf("copy hook fixture: write %v, close %v", copyErr, closeErr)
	}
	return bin
}

func TestHookIntegrationCLIUsesIsolatedMachinePaths(t *testing.T) {
	bin := buildHookIntegrationCLI(t, "openbox")
	baseURL, _ := timelineIntegrationNoEgressServer(t)
	env, _ := timelineIntegrationEnv(t, t.TempDir(), false, baseURL)
	cmd := exec.Command(bin, "status", "--json")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var status statusView
	if err := json.Unmarshal(out, &status); err != nil {
		t.Fatal(err)
	}
	file := devconfig.ManagedHooksFileHere("codex")
	if !file.HasLane() {
		t.Skip("no managed Codex hooks on this platform")
	}
	for _, tool := range status.Tools {
		if tool.Provider == "codex" && strings.Contains(tool.HooksDetail, file.Path) {
			return
		}
	}
	t.Fatalf("child did not report its parent's isolated managed Codex path %q", file.Path)
}

func timelineIntegrationEnv(t *testing.T, root string, capture bool, baseURL string) ([]string, string) {
	t.Helper()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := identity.Ensure(home)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "dev.json")
	telemetry := false
	localConstraints := false
	if err = devconfig.WriteConfig(config, devconfig.Update{
		Mode:             devconfig.ModeStandalone,
		AgentID:          id.AgentID,
		Telemetry:        &telemetry,
		LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &localConstraints},
	}); err != nil {
		t.Fatal(err)
	}
	value := "0"
	if capture {
		value = "1"
	}
	tmp := t.TempDir()
	// Registered after the folders, so it runs before they are removed.
	awaitHookChildrenOf(t, home)
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"TMPDIR=" + tmp,
		"HOME=" + filepath.Join(root, "user-home"),
		"XDG_CONFIG_HOME=" + filepath.Join(root, "xdg"),
		"OPENBOX_HOME=" + home,
		"OPENBOX_CONFIG=" + config,
		"OPENBOX_AGENT_ID=" + id.AgentID,
		"OPENBOX_MODE=" + devconfig.ModeStandalone,
		"OPENBOX_TRACE_DIR=" + filepath.Join(root, "trace"),
		"OPENBOX_SPOOL_DIR=" + filepath.Join(root, "spool"),
		"OPENBOX_CONTENT_CAPTURE=" + value,
		"OPENBOX_BASE_URL=" + baseURL,
		"OPENBOX_BACKEND_URL=" + baseURL,
		"OPENBOX_ADVISORY_FILE=" + filepath.Join(root, "advisories.jsonl"),
		"OPENBOX_FINDINGS_CURSOR=" + filepath.Join(root, "findings.cursor"),
		"OPENBOX_ENFORCEMENT_FILE=" + filepath.Join(root, "enforcements.jsonl"),
		"OPENBOX_PENDING_APPROVAL_DIR=" + filepath.Join(root, "pending-approvals"),
		"OPENBOX_HALT_DIR=" + filepath.Join(root, "halted-sessions"),
		"CODEX_HOME=" + filepath.Join(root, "codex-home"),
		"CLAUDE_CONFIG_DIR=" + filepath.Join(root, "claude-home"),
	}, id.AgentID
}

func timelineIntegrationNoEgressServer(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "integration test rejects network requests", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	return server.URL, &requests
}

func timelineIntegrationCloudEnv(t *testing.T, root, baseURL string) ([]string, string) {
	t.Helper()
	env, _ := timelineIntegrationEnv(t, root, true, baseURL)
	config := filepath.Join(root, "dev.json")
	disabled := false
	if err := devconfig.WriteConfig(config, devconfig.Update{
		Mode:             devconfig.ModeCloud,
		AgentID:          fakecore.AgentID(),
		IdentityMethod:   devconfig.IdentityMethodKeycloakWorkload,
		RealtimeFlush:    &disabled,
		LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &disabled},
	}); err != nil {
		t.Fatal(err)
	}
	workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	env = timelineIntegrationSetEnv(env, devconfig.EnvAgentID, fakecore.AgentID())
	env = timelineIntegrationSetEnv(env, devconfig.EnvMode, devconfig.ModeCloud)
	env = timelineIntegrationSetEnv(env, devconfig.EnvAPIKeyDirect, fakecore.APIKey())
	env = timelineIntegrationSetEnv(env, devconfig.EnvWorkloadPrivateKey, workloadKey)
	return env, fakecore.AgentID()
}

func timelineIntegrationSetEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i := range env {
		if strings.HasPrefix(env[i], prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func timelineIntegrationPayload(t *testing.T, fixture, project, sessionID string, mutate func(map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err = json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode %s: %v", fixture, err)
	}
	payload["cwd"] = project
	payload["session_id"] = sessionID
	if mutate != nil {
		mutate(payload)
	}
	raw, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func runTimelineIntegrationHook(t *testing.T, bin string, env []string, provider string, event timelineIntegrationEvent, payload []byte) string {
	t.Helper()
	cmd := exec.Command(bin, "hook", provider, managedHookArg, event.hook)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(payload)
	trackHookChildren(t, cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\nstdout: %s\nstderr: %s", provider, event.hook, err, &stdout, &stderr)
	}
	return stdout.String()
}

func runTimelineIntegrationCLI(t *testing.T, bin string, env []string, sessionRef string, args ...string) (map[string]any, []byte) {
	t.Helper()
	argv := []string{"timeline", "--json", "--session-ref", sessionRef}
	cmd := exec.Command(bin, append(argv, args...)...)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("timeline %v: %v\nstdout: %s\nstderr: %s", args, err, out, &stderr)
	}
	var doc map[string]any
	if err = json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("timeline returned invalid JSON: %v\n%s", err, out)
	}
	if err = timelineSchema(t).Validate(doc); err != nil {
		t.Fatalf("timeline schema: %v", err)
	}
	if got, _ := doc["session_ref"].(string); got != sessionRef {
		t.Fatalf("timeline scope = %q, want %q", got, sessionRef)
	}
	return doc, out
}

func timelineIntegrationItems(t *testing.T, doc map[string]any) []map[string]any {
	t.Helper()
	raw, ok := doc["items"].([]any)
	if !ok {
		t.Fatalf("timeline items = %#v", doc["items"])
	}
	items := make([]map[string]any, 0, len(raw))
	for _, value := range raw {
		item, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("timeline item = %#v", value)
		}
		items = append(items, item)
	}
	return items
}

// timelineIntegrationPrompt is the text of the first turn's prompt: the list
// carries the prompt on its turn group, not as an item.
func timelineIntegrationPrompt(t *testing.T, doc map[string]any) string {
	t.Helper()
	groups, _ := doc["groups"].([]any)
	for _, value := range groups {
		group, _ := value.(map[string]any)
		if prompt, ok := group["prompt"].(map[string]any); ok && prompt["state"] == "captured" {
			text, _ := prompt["text"].(string)
			return text
		}
	}
	t.Fatalf("no captured turn prompt in %#v", groups)
	return ""
}

func timelineIntegrationSessionRef(t *testing.T, provider, agentID, project, sessionID string) string {
	t.Helper()
	checkout, err := sessionstate.CanonicalCheckout(project)
	if err != nil {
		t.Fatal(err)
	}
	scope := sessionstate.Scope{Provider: provider, AgentID: agentID, Checkout: checkout, SessionID: sessionID}
	if err = scope.Validate(); err != nil {
		t.Fatal(err)
	}
	return "sref1_" + scope.Key()
}

func timelineIntegrationExactTool(t *testing.T, bin string, env []string, sessionRef string, list map[string]any, callID string) (map[string]any, map[string]any) {
	t.Helper()
	snapshot, ok := list["snapshot"].(string)
	if !ok || snapshot == "" {
		t.Fatalf("timeline list has no snapshot: %T", list["snapshot"])
	}
	type candidate struct {
		item   map[string]any
		detail map[string]any
	}
	var candidates []candidate
	for _, item := range timelineIntegrationItems(t, list) {
		if item["kind"] != "tool" {
			continue
		}
		activityID, ok := item["activity_id"].(string)
		if !ok || activityID == "" {
			t.Fatalf("tool activity has no id: %T", item["activity_id"])
		}
		detail, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef, "--snapshot", snapshot, "--activity-id", activityID)
		evidenceIDs, ok := detail["evidence"].([]any)
		if !ok {
			t.Fatalf("tool detail has no evidence ids: %T", detail["evidence"])
		}
		matched := false
		for _, rawID := range evidenceIDs {
			evidenceID, ok := rawID.(string)
			if !ok || evidenceID == "" {
				t.Fatalf("tool evidence id has invalid type: %T", rawID)
			}
			evidence, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef, "--snapshot", snapshot, "--evidence-id", evidenceID)
			evidenceDoc, ok := evidence["evidence"].(map[string]any)
			if !ok {
				t.Fatalf("evidence response has no document: %T", evidence["evidence"])
			}
			record, ok := evidenceDoc["record"].(map[string]any)
			if !ok {
				t.Fatalf("evidence response has no record: %T", evidenceDoc["record"])
			}
			correlation, _ := record["correlation"].(map[string]any)
			if correlation["tool_call_id"] == callID {
				matched = true
				break
			}
		}
		if matched {
			candidates = append(candidates, candidate{item: item, detail: detail})
		}
	}
	if len(candidates) != 1 {
		activityIDs := make([]string, 0, len(candidates))
		for _, candidate := range candidates {
			activityIDs = append(activityIDs, candidate.item["activity_id"].(string))
		}
		t.Fatalf("exact tool call %q matched %d activities: %v", callID, len(candidates), activityIDs)
	}
	return candidates[0].item, candidates[0].detail
}

func assertTimelineIntegrationTrace(t *testing.T, root, provider, sessionRef string) {
	t.Helper()
	rows, _, err := trace.Read(filepath.Join(root, "trace"), func(row trace.Record) bool { return row.Activity != nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("built hooks emitted no activity metadata")
	}
	scopedInvocations := make(map[string]bool)
	scoped, unscoped := 0, 0
	for _, row := range rows {
		if row.Provider != provider || row.Activity.Version != 1 {
			t.Fatalf("activity metadata changed: stage=%q outcome=%q provider=%q version=%d", row.Stage, row.Outcome, row.Provider, row.Activity.Version)
		}
		switch row.SessionRef {
		case sessionRef:
			scoped++
			if row.HookInvocationID != "" {
				scopedInvocations[row.HookInvocationID] = true
			}
		case "":
			unscoped++
		default:
			t.Fatalf("activity metadata has wrong scope: stage=%q outcome=%q scoped=%d unscoped=%d", row.Stage, row.Outcome, scoped, unscoped)
		}
	}
	if scoped == 0 {
		t.Fatalf("activity metadata has no exact scoped row: scoped=%d unscoped=%d", scoped, unscoped)
	}
	for _, row := range rows {
		if row.SessionRef == "" && row.HookInvocationID != "" && !scopedInvocations[row.HookInvocationID] {
			t.Fatalf("unscoped invocation has no exact-scope link: stage=%q outcome=%q scoped=%d unscoped=%d", row.Stage, row.Outcome, scoped, unscoped)
		}
	}
}

func assertTimelineIntegrationDeliveryTrace(t *testing.T, root, sessionRef, callID, want string) {
	t.Helper()
	rows, _, err := trace.Read(filepath.Join(root, "trace"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var observed *trace.Record
	var mapped []*trace.Record
	for i := range rows {
		if rows[i].Stage == "activity.observed" && rows[i].Correlation != nil && rows[i].Correlation.ToolCallID == callID {
			observed = &rows[i]
		}
		if rows[i].Stage == "activity.mapped" && rows[i].Correlation != nil && rows[i].Correlation.ToolCallID == callID {
			mapped = append(mapped, &rows[i])
		}
	}
	if observed == nil {
		t.Fatalf("no scoped observation for native call %q", callID)
	}
	if len(mapped) == 0 {
		t.Fatalf("no mapped wire event for native call %q", callID)
	}
	for _, candidate := range mapped {
		if candidate.SessionRef != sessionRef || candidate.HookInvocationID == "" || candidate.HookInvocationID != observed.HookInvocationID {
			t.Fatalf("mapped wire event lost the exact observation scope for call %q", callID)
		}
	}
	type summary struct {
		stage, outcome                            string
		versioned, scoped, invocation, correlated bool
		sameMappedEvent                           bool
	}
	var diagnostics []summary
	for i := range rows {
		r := &rows[i]
		if r.Stage != trace.StageDeliverAttempt && r.Stage != trace.StageDeliverResult {
			continue
		}
		sameMapped := false
		for _, candidate := range mapped {
			if r.EventID != "" && r.EventID == candidate.EventID && r.ActivityID != "" && r.ActivityID == candidate.ActivityID {
				sameMapped = true
				break
			}
		}
		correlated := r.Correlation != nil && r.Correlation.ToolCallID == callID
		diagnostics = append(diagnostics, summary{
			stage: r.Stage, outcome: r.Outcome,
			versioned:       r.Activity != nil && r.Activity.Version == 1,
			scoped:          r.SessionRef == sessionRef,
			invocation:      r.HookInvocationID != "" && r.HookInvocationID == observed.HookInvocationID,
			correlated:      correlated,
			sameMappedEvent: sameMapped,
		})
		if r.Stage == trace.StageDeliverResult && r.Activity != nil && r.Activity.Version == 1 &&
			r.Activity.Delivery == want && r.SessionRef == sessionRef && r.HookInvocationID == observed.HookInvocationID &&
			correlated && sameMapped {
			return
		}
	}
	if len(diagnostics) > 12 {
		diagnostics = diagnostics[:12]
	}
	t.Fatalf("delivery result for call %q lacks eligible exact-scope evidence (want %q): %+v", callID, want, diagnostics)
}

func timelineIntegrationRendererFixture(t *testing.T, bin string, env []string, root, project, sessionRef string, list map[string]any) timelineRendererFixture {
	t.Helper()
	snapshot, ok := list["snapshot"].(string)
	if !ok || snapshot == "" {
		t.Fatal("renderer fixture source has no snapshot")
	}
	fixture := timelineRendererFixture{FixtureVersion: 1, GeneratedBy: "actual openbox hook and timeline CLI integration", Provider: "codex", List: list}
	seenEvidence := map[string]bool{}
	for _, item := range timelineIntegrationItems(t, list) {
		activityID, ok := item["activity_id"].(string)
		if !ok || activityID == "" {
			t.Fatal("renderer fixture source has an activity without identity")
		}
		detail, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef, "--snapshot", snapshot, "--activity-id", activityID)
		fixture.Activities = append(fixture.Activities, detail)
		evidenceIDs, ok := detail["evidence"].([]any)
		if !ok {
			t.Fatal("renderer fixture activity has no evidence list")
		}
		for _, rawID := range evidenceIDs {
			evidenceID, ok := rawID.(string)
			if !ok || evidenceID == "" || seenEvidence[evidenceID] {
				continue
			}
			seenEvidence[evidenceID] = true
			evidence, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef, "--snapshot", snapshot, "--evidence-id", evidenceID)
			fixture.Evidence = append(fixture.Evidence, evidence)
		}
	}
	normalized := newTimelineFixtureNormalizer(root, project).normalizeFixture(t, fixture)
	for _, doc := range append([]map[string]any{normalized.List}, append(normalized.Activities, normalized.Evidence...)...) {
		if err := timelineSchema(t).Validate(doc); err != nil {
			t.Fatalf("normalized renderer fixture violates timeline schema: %v", err)
		}
	}
	assertTimelineFixtureProvenance(t, normalized)
	return normalized
}

type timelineFixtureNormalizer struct {
	root, project string
	capturedCWD   string
	ids           map[string]map[string]string
	times         map[string]string
	numbers       map[string]map[float64]float64
	invalidTiming bool
}

func newTimelineFixtureNormalizer(root, project string) *timelineFixtureNormalizer {
	// The trace redacts the serialized hook before the fixture sees it. Its
	// synthetic cwd can be kept or redacted depending on the host's temp path.
	encoded, _ := json.Marshal(project)
	capturedCWD, _, _ := decision.NewRedactor().RedactText(`"cwd":` + string(encoded))
	return &timelineFixtureNormalizer{
		root: root, project: project, capturedCWD: capturedCWD,
		ids: map[string]map[string]string{}, times: map[string]string{}, numbers: map[string]map[float64]float64{"pid": {}},
	}
}

func (n *timelineFixtureNormalizer) normalizeFixture(t *testing.T, fixture timelineRendererFixture) timelineRendererFixture {
	t.Helper()
	// Supporting evidence may arrive in opaque hash order. Assign fixture
	// identities chronologically so every reference resolves to the same row.
	recorded := make(map[string]time.Time, len(fixture.Evidence))
	for _, doc := range fixture.Evidence {
		evidence := doc["evidence"].(map[string]any)
		id := evidence["evidence_id"].(string)
		stamp, err := time.Parse(time.RFC3339Nano, evidence["record"].(map[string]any)["ts"].(string))
		if err != nil {
			t.Fatalf("evidence %s timestamp: %v", id, err)
		}
		recorded[id] = stamp
	}
	sort.SliceStable(fixture.Evidence, func(i, j int) bool {
		left := fixture.Evidence[i]["evidence"].(map[string]any)["evidence_id"].(string)
		right := fixture.Evidence[j]["evidence"].(map[string]any)["evidence_id"].(string)
		return recorded[left].Before(recorded[right])
	})
	for _, doc := range fixture.Evidence {
		n.id("evidence", doc["evidence"].(map[string]any)["evidence_id"].(string), "e1_")
	}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err = json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	n.prepareTimes(document)
	normalized := n.value("", "", document)
	if n.invalidTiming {
		t.Fatal("renderer fixture contains a non-finite or negative timing measurement")
	}
	raw, err = json.Marshal(normalized)
	if err != nil {
		t.Fatal(err)
	}
	var result timelineRendererFixture
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func (n *timelineFixtureNormalizer) prepareTimes(document map[string]any) {
	values := map[string]bool{}
	var collect func(string, any)
	collect = func(key string, value any) {
		switch typed := value.(type) {
		case map[string]any:
			for childKey, child := range typed {
				collect(childKey, child)
			}
		case []any:
			for _, child := range typed {
				collect(key, child)
			}
		case string:
			if timelineFixtureTimestampKey(key) && typed != "" {
				values[typed] = true
			}
		}
	}
	collect("", document)
	ordered := make([]string, 0, len(values))
	for value := range values {
		ordered = append(ordered, value)
	}
	sort.Slice(ordered, func(i, j int) bool {
		left, leftErr := time.Parse(time.RFC3339Nano, ordered[i])
		right, rightErr := time.Parse(time.RFC3339Nano, ordered[j])
		if leftErr == nil && rightErr == nil && !left.Equal(right) {
			return left.Before(right)
		}
		return ordered[i] < ordered[j]
	})
	base := time.Date(2026, 11, 9, 15, 4, 0, 0, time.UTC)
	for index, value := range ordered {
		n.times[value] = base.Add(time.Duration(index) * time.Second).Format(time.RFC3339Nano)
	}
}

func timelineFixtureTimestampKey(key string) bool {
	switch key {
	case "ts", "occurred_at", "recorded_at", "recorded_as_of", "retained_from", "retained_until", "read_at", "as_of":
		return true
	default:
		return false
	}
}

func (n *timelineFixtureNormalizer) value(parent, key string, value any) any {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for childKey := range typed {
			keys = append(keys, childKey)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(typed))
		for _, childKey := range keys {
			out[childKey] = n.value(key, childKey, typed[childKey])
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, child := range typed {
			childKey := key
			if key == "activity_ids" {
				childKey = "activity_id"
			} else if key == "evidence" || parent == "provenance" {
				childKey = "evidence_id"
			}
			out[index] = n.value(key, childKey, child)
		}
		if len(out) > 0 && (key == "evidence" || parent == "provenance" && key == "supporting") {
			if _, isID := out[0].(string); isID {
				sort.Slice(out, func(i, j int) bool { return out[i].(string) < out[j].(string) })
			}
		}
		return out
	case string:
		if parent == "detail" && key == "stdin" {
			// Only replace the expected cwd field. Preserve every other byte
			// of the captured hook and leave an unexpected cwd visible.
			return strings.Replace(typed, n.capturedCWD, `"cwd":"<project>"`, 1)
		}
		return n.string(key, typed)
	case float64:
		if key == "pid" {
			if normalized, ok := n.numbers["pid"][typed]; ok {
				return normalized
			}
			normalized := float64(1001 + len(n.numbers["pid"]))
			n.numbers["pid"][typed] = normalized
			return normalized
		}
		if (parent == "timing" && key == "value") || (parent == "record" && key == "dur_ms") {
			if math.IsNaN(typed) || math.IsInf(typed, 0) || typed < 0 {
				n.invalidTiming = true
				return typed
			}
			return float64(1)
		}
		return typed
	default:
		return value
	}
}

func (n *timelineFixtureNormalizer) string(key, value string) string {
	if value == "" {
		return value
	}
	switch key {
	case "action_digest", "action":
		// A fresh fixture has a fresh session salt. Keep distinct valid
		// digests distinct, and leave a malformed digest visible.
		if len(value) == 32 && strings.Trim(value, "0123456789abcdef") == "" {
			return n.id("action_digest", value, "")
		}
		return value
	case "session_ref", "evaluated_session_ref", "session_context_ref":
		return "sref1_" + strings.Repeat("a", 64)
	case "snapshot":
		return "fixture_snapshot"
	case "activity_id", "wire_activity_id":
		return n.id("activity", value, "a1_")
	case "evidence_id":
		return n.id("evidence", value, "e1_")
	case "event_id":
		return n.id("event", value, "event_fixture_")
	case "hook_invocation_id":
		return n.id("invocation", value, "invocation_fixture_")
	case "request_id":
		return n.id("request", value, "request_fixture_")
	case "run_id":
		return n.id("run", value, "run_fixture_")
	case "cursor", "next_cursor":
		return n.id("cursor", value, "cursor_fixture_")
	case "ts", "occurred_at", "recorded_at", "recorded_as_of", "retained_from", "retained_until", "read_at", "as_of":
		if normalized, ok := n.times[value]; ok {
			return normalized
		}
		normalized := time.Date(2026, 11, 9, 15, 4, len(n.times), 0, time.UTC).Format(time.RFC3339Nano)
		n.times[value] = normalized
		return normalized
	}
	value = strings.ReplaceAll(value, n.project, "<project>")
	value = strings.ReplaceAll(value, n.root, "<isolated-root>")
	return value
}

func (n *timelineFixtureNormalizer) id(kind, value, prefix string) string {
	values := n.ids[kind]
	if values == nil {
		values = map[string]string{}
		n.ids[kind] = values
	}
	if normalized, ok := values[value]; ok {
		return normalized
	}
	index := len(values) + 1
	normalized := fmt.Sprintf("%s%064x", prefix, index)
	if kind == "action_digest" {
		normalized = fmt.Sprintf("%032x", index)
	} else if kind != "activity" && kind != "evidence" {
		normalized = fmt.Sprintf("%s%03d", prefix, index)
	}
	values[value] = normalized
	return normalized
}

func assertTimelineRendererFixture(t *testing.T, fixture timelineRendererFixture) {
	t.Helper()
	raw, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := filepath.Join("..", "..", "desktop", "src", "screens", "__fixtures__", "timeline-capture.json")
	if os.Getenv(timelineRendererFixtureUpdateEnv) == "1" {
		if err = os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
			err = os.WriteFile(path, raw, 0o644)
		}
		if err != nil {
			t.Fatalf("update renderer fixture: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read renderer fixture: %v (regenerate with %s=1)", err, timelineRendererFixtureUpdateEnv)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("renderer fixture is stale at %s; regenerate with %s=1", timelineFixtureMismatch(want, raw), timelineRendererFixtureUpdateEnv)
	}
}

func timelineFixtureMismatch(want, got []byte) string {
	var left, right any
	if json.Unmarshal(want, &left) != nil || json.Unmarshal(got, &right) != nil {
		return "<invalid-json>"
	}
	var summaries []string
	total := 0
	timelineFixtureMismatchesAt("$", left, right, &summaries, &total)
	return fmt.Sprintf("%s (total mismatches: %d)", strings.Join(summaries, "; "), total)
}

func timelineFixtureMismatchesAt(path string, left, right any, summaries *[]string, total *int) {
	leftMap, leftIsMap := left.(map[string]any)
	rightMap, rightIsMap := right.(map[string]any)
	if leftIsMap || rightIsMap {
		if !leftIsMap || !rightIsMap {
			timelineFixtureAddMismatch(path, left, right, summaries, total)
			return
		}
		keys := make([]string, 0, len(leftMap)+len(rightMap))
		seen := map[string]bool{}
		for key := range leftMap {
			seen[key] = true
			keys = append(keys, key)
		}
		for key := range rightMap {
			if !seen[key] {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			leftValue, leftOK := leftMap[key]
			rightValue, rightOK := rightMap[key]
			if !leftOK || !rightOK {
				timelineFixtureAddMismatch(path+"."+key, leftValue, rightValue, summaries, total)
				continue
			}
			timelineFixtureMismatchesAt(path+"."+key, leftValue, rightValue, summaries, total)
		}
		return
	}
	leftList, leftIsList := left.([]any)
	rightList, rightIsList := right.([]any)
	if leftIsList || rightIsList {
		if !leftIsList || !rightIsList || len(leftList) != len(rightList) {
			timelineFixtureAddMismatch(path, left, right, summaries, total)
			return
		}
		for index := range leftList {
			timelineFixtureMismatchesAt(fmt.Sprintf("%s[%d]", path, index), leftList[index], rightList[index], summaries, total)
		}
		return
	}
	leftRaw, _ := json.Marshal(left)
	rightRaw, _ := json.Marshal(right)
	if bytes.Equal(leftRaw, rightRaw) {
		return
	}
	timelineFixtureAddMismatch(path, left, right, summaries, total)
}

func timelineFixtureAddMismatch(path string, left, right any, summaries *[]string, total *int) {
	*total++
	if len(*summaries) >= 20 {
		return
	}
	leftRaw, _ := json.Marshal(left)
	rightRaw, _ := json.Marshal(right)
	leftHash, rightHash := sha256.Sum256(leftRaw), sha256.Sum256(rightRaw)
	*summaries = append(*summaries, fmt.Sprintf("%s (%T:%x != %T:%x)", path, left, leftHash[:6], right, rightHash[:6]))
}

func assertTimelineFixtureProvenance(t *testing.T, fixture timelineRendererFixture) {
	t.Helper()
	evidenceIDs := map[string]bool{}
	for _, document := range fixture.Evidence {
		evidence, _ := document["evidence"].(map[string]any)
		if evidenceID, _ := evidence["evidence_id"].(string); evidenceID != "" {
			evidenceIDs[evidenceID] = true
		}
	}
	for activityIndex, document := range fixture.Activities {
		activity, _ := document["activity"].(map[string]any)
		provenance, _ := activity["provenance"].(map[string]any)
		for fact, rawIDs := range provenance {
			ids, ok := rawIDs.([]any)
			if !ok {
				continue
			}
			for _, rawID := range ids {
				evidenceID, ok := rawID.(string)
				if !ok || !evidenceIDs[evidenceID] {
					t.Fatalf("activity %d provenance %q has unresolved evidence reference", activityIndex, fact)
				}
			}
		}
	}
}

func TestTimelineFixtureNormalizerDeterministic(t *testing.T) {
	fixture := func(suffix, root, project, firstTime, secondTime string, pid float64, timing []float64) timelineRendererFixture {
		activityID, evidenceID := "raw-activity-"+suffix, "raw-evidence-"+suffix
		facts := make([]any, 0, len(timing))
		for _, value := range timing {
			facts = append(facts, map[string]any{"timing": map[string]any{"scope": "call", "unit": "ms", "value": value}})
		}
		return timelineRendererFixture{
			FixtureVersion: 1, GeneratedBy: "actual openbox hook and timeline CLI integration", Provider: "codex",
			List: map[string]any{"snapshot": "snapshot-" + suffix, "session_ref": "session-" + suffix, "recorded_as_of": secondTime, "items": []any{map[string]any{"activity_id": activityID, "preview": project + "/file.go"}}},
			Activities: []map[string]any{{
				"snapshot": "snapshot-" + suffix, "session_ref": "session-" + suffix, "evidence": []any{evidenceID},
				"activity": map[string]any{"activity_id": activityID, "timing": map[string]any{"scope": "call", "unit": "ms", "value": timing[0]}, "provenance": map[string]any{"timing": []any{evidenceID}}},
				"content":  map[string]any{"input": map[string]any{"value": float64(42)}},
				"facts":    facts,
			}},
			Evidence: []map[string]any{{"snapshot": "snapshot-" + suffix, "session_ref": "session-" + suffix, "evidence": map[string]any{
				"evidence_id": evidenceID, "record": map[string]any{"pid": pid, "dur_ms": timing[1], "ts": firstTime, "event_id": "event-" + suffix, "detail": map[string]any{"path": root + "/trace.jsonl"}, "related": []any{map[string]any{"pid": pid}, map[string]any{"pid": pid + 1}}},
			}}},
		}
	}
	left := fixture("left", "/tmp/left", "/tmp/left/project", "2026-01-01T00:00:00Z", "2026-01-01T00:00:01Z", 4123, []float64{1, 2, 2})
	right := fixture("right", "/tmp/right", "/tmp/right/project", "2027-02-02T00:00:00Z", "2027-02-02T00:00:01Z", 9876, []float64{9, 8, 7})
	normalizedLeft := newTimelineFixtureNormalizer("/tmp/left", "/tmp/left/project").normalizeFixture(t, left)
	normalizedRight := newTimelineFixtureNormalizer("/tmp/right", "/tmp/right/project").normalizeFixture(t, right)
	leftRaw, _ := json.Marshal(normalizedLeft)
	rightRaw, _ := json.Marshal(normalizedRight)
	if !bytes.Equal(leftRaw, rightRaw) {
		t.Fatalf("equivalent fixture normalization differs at %s", timelineFixtureMismatch(leftRaw, rightRaw))
	}
	assertTimelineFixtureProvenance(t, normalizedLeft)
	content := normalizedLeft.Activities[0]["content"].(map[string]any)["input"].(map[string]any)
	if content["value"] != float64(42) {
		t.Fatal("normalizer changed an arbitrary content value")
	}
	record := normalizedLeft.Evidence[0]["evidence"].(map[string]any)["record"].(map[string]any)
	related := record["related"].([]any)
	if record["pid"] != related[0].(map[string]any)["pid"] || record["pid"] == related[1].(map[string]any)["pid"] {
		t.Fatal("PID normalization lost repeat equality or distinct-process inequality")
	}
	changedUnit := right
	changedUnit.Activities[0]["activity"].(map[string]any)["timing"].(map[string]any)["unit"] = "s"
	normalizedChanged := newTimelineFixtureNormalizer("/tmp/right", "/tmp/right/project").normalizeFixture(t, changedUnit)
	changedRaw, _ := json.Marshal(normalizedChanged)
	if bytes.Equal(leftRaw, changedRaw) {
		t.Fatal("normalizer erased a timing unit change")
	}
}

func TestTimelineFixtureCapturedWorkingDirectory(t *testing.T) {
	const suffix = `,"tool_input":{"command":"go test ./..."}}`
	for _, project := range []string{"/tmp/project", "/tmp/" + t.Name() + "1234567890/001/project"} {
		normalizer := newTimelineFixtureNormalizer(filepath.Dir(project), project)
		captured, _, _ := decision.NewRedactor().RedactText(`{"cwd":"` + project + `"` + suffix)
		if got := normalizer.value("detail", "stdin", captured); got != `{"cwd":"<project>"`+suffix {
			t.Fatalf("unexpected normalized hook: %s", got)
		}
		unrelated := `{"cwd":"/another/project"` + suffix
		if got := normalizer.value("detail", "stdin", unrelated); got != unrelated {
			t.Fatal("normalization changed a different checkout")
		}
	}
}

func TestTimelineIntegrationBuiltHookToCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	cases := []struct {
		provider, sessionID, fixtureDir, toolCallID, wantExecution string
		events                                                     []timelineIntegrationEvent
		wantPrompt                                                 bool
	}{
		{
			provider: "codex", sessionID: "0195c7e4-1111-7000-8000-000000000001",
			fixtureDir: filepath.Join("..", "..", "internal", "adapters", "codex", "testdata"),
			events:     []timelineIntegrationEvent{{"SessionStart", "sessionstart.json"}, {"UserPromptSubmit", "userpromptsubmit.json"}, {"PreToolUse", "pretooluse.json"}, {"PostToolUse", "posttooluse.json"}, {"SessionEnd", "sessionend.json"}},
			toolCallID: "call_5f1e2d3c", wantExecution: "result_received", wantPrompt: true,
		},
		{
			provider: "muse", sessionID: "sess-0001",
			fixtureDir: filepath.Join("..", "..", "internal", "adapters", "muse", "testdata"),
			events:     []timelineIntegrationEvent{{"SessionStart", "session-start-startup.json"}, {"UserPromptSubmit", "user-prompt-submit.json"}, {"PreToolUse", "pre-tool-use-bash.json"}, {"PostToolUse", "post-tool-use.json"}, {"SessionEnd", "session-end.json"}},
			toolCallID: "call_0001", wantExecution: "succeeded", wantPrompt: true,
		},
		{
			provider: "claude-code", sessionID: "s-fixture-timeline-01",
			fixtureDir: filepath.Join("..", "..", "internal", "adapters", "claude-code", "testdata"),
			events:     []timelineIntegrationEvent{{"SessionStart", "timeline-session-start.json"}, {"UserPromptSubmit", "timeline-user-prompt-submit.json"}, {"PreToolUse", "timeline-pre-tool-use.json"}, {"PostToolUse", "timeline-post-tool-use.json"}, {"SessionEnd", "timeline-session-end.json"}},
			toolCallID: "toolu_timeline_fixture_01", wantExecution: "succeeded", wantPrompt: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "project")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			baseURL, requests := timelineIntegrationNoEgressServer(t)
			env, agentID := timelineIntegrationEnv(t, root, true, baseURL)
			if tc.provider == "claude-code" {
				// An interactive Claude Code session's hooks carry this flag;
				// without it the prompt is not taken as the developer's.
				env = append(env, "CLAUDE_CODE_SESSION_ATTENDED=1")
			}
			t.Setenv(devconfig.EnvHome, filepath.Join(root, "home"))
			checkout, err := sessionstate.CanonicalCheckout(project)
			if err != nil {
				t.Fatal(err)
			}
			scope := constraints.Scope{Provider: tc.provider, AgentID: agentID, SessionID: tc.sessionID, Checkout: checkout}
			for _, event := range tc.events {
				payload := timelineIntegrationPayload(t, filepath.Join(tc.fixtureDir, event.fixture), project, tc.sessionID, nil)
				stdout := runTimelineIntegrationHook(t, bin, env, tc.provider, event, payload)
				if event.hook == "UserPromptSubmit" {
					// This binary deliberately suppresses the detached inference
					// worker. Apply its fixture result at the real storage boundary.
					st, err := constraints.Load(scope)
					if err != nil || st.PendingExtraction == nil {
						t.Fatalf("missing extraction for native prompt: %v", err)
					}
					rev := st.PendingExtraction.ToRevision
					if !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalPreserve}) {
						t.Fatal("could not apply fixture prompt extraction")
					}
				}
				if event.hook == "PreToolUse" && (strings.Contains(stdout, `"deny"`) || strings.Contains(stdout, `"block"`)) {
					t.Fatalf("standalone PreToolUse was not allowed: %s", stdout)
				}
			}
			sessionRef := timelineIntegrationSessionRef(t, tc.provider, agentID, project, tc.sessionID)
			assertTimelineIntegrationTrace(t, root, tc.provider, sessionRef)
			list, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef)
			items := timelineIntegrationItems(t, list)
			if len(items) == 0 {
				t.Fatal("built hooks produced no timeline activities")
			}
			tool, detail := timelineIntegrationExactTool(t, bin, env, sessionRef, list, tc.toolCallID)
			wantCommand := map[string]string{"claude-code": "go vet ./...", "codex": "go test ./...", "muse": "ls -la"}[tc.provider]
			field := detail["content"].(map[string]any)["input"].(map[string]any)
			if field["state"] != "captured" || field["value"] != wantCommand {
				t.Errorf("ordinary shell input missing or changed, state=%v", field["state"])
			}
			if title, _ := tool["title"].(string); !strings.HasPrefix(title, "Tool: ") {
				t.Fatalf("tool title = %q", title)
			}
			governance, _ := tool["governance"].([]any)
			if len(governance) == 0 {
				t.Fatal("tool activity lost its OpenBox decision")
			}
			if tool["execution"] != tc.wantExecution {
				t.Fatalf("exact tool result = %q, want %q", tool["execution"], tc.wantExecution)
			}
			if tc.wantPrompt {
				if strings.TrimSpace(timelineIntegrationPrompt(t, list)) == "" {
					t.Fatal("prompt intent is not readable")
				}
			}
			if len(detail["evidence"].([]any)) == 0 || len(detail["checks"].([]any)) == 0 {
				t.Fatal("activity detail lost evidence or governance checks")
			}
			if tc.provider == "codex" {
				fixture := timelineIntegrationRendererFixture(t, bin, env, root, project, sessionRef, list)
				assertTimelineRendererFixture(t, fixture)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("standalone hook-to-CLI route attempted %d network requests", got)
			}
		})
	}
}

func TestTimelineIntegrationPausedHooksLeaveNoTrace(t *testing.T) {
	if testing.Short() || (runtime.GOOS != "darwin" && runtime.GOOS != "windows") {
		t.Skip("builds and executes the desktop CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	root := t.TempDir()
	project := filepath.Join(root, "project")
	traceDir := filepath.Join(root, "trace")
	for _, dir := range []string{project, traceDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	baseURL, requests := timelineIntegrationNoEgressServer(t)
	env, _ := timelineIntegrationEnv(t, root, true, baseURL)
	home := filepath.Join(root, "home")
	const sid = "0195c7e4-1111-7000-8000-000000000001"
	const paused = "printf paused-callback-should-disappear"
	const resumed = "printf resumed-callback-should-be-visible"
	fixtures := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata")
	run := func(event timelineIntegrationEvent, command string) string {
		t.Helper()
		payload := timelineIntegrationPayload(t, filepath.Join(fixtures, event.fixture), project, sid, func(p map[string]any) {
			p["tool_input"] = map[string]string{"command": command}
		})
		child := exec.Command(bin, "hook", "codex", "--home", home, managedHookArg, event.hook)
		child.Env, child.Stdin = env, bytes.NewReader(payload)
		trackHookChildren(t, child)
		out, err := child.CombinedOutput()
		if err != nil {
			t.Fatalf("hook: %v: %s", err, out)
		}
		return string(out)
	}
	config := filepath.Join(home, "codex", "dev.json")
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(config, devconfig.Update{Mode: devconfig.ModeStandalone}); err != nil {
		t.Fatal(err)
	}
	pause, err := beginProtection(home)
	if err != nil {
		t.Fatal(err)
	}
	pause.Phase, pause.InventorySaved, pause.FilesDetached = "paused", true, true
	sealPauseForBuiltCLI(t, home, pause)
	if err := pause.save(home); err != nil {
		t.Fatal(err)
	}
	events := []timelineIntegrationEvent{{"PreToolUse", "pretooluse.json"}, {"PostToolUse", "posttooluse.json"}}
	for _, event := range events {
		if out := run(event, paused); out != "" {
			t.Fatalf("paused %s hook wrote output: %q", event.hook, out)
		}
	}
	if records, _, err := trace.Read(traceDir, nil); err != nil || len(records) != 0 {
		t.Fatalf("paused hook wrote %d trace records: %v", len(records), err)
	}
	if err := os.Remove(protectionStatePath(home)); err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		run(event, resumed)
	}
	records, _, err := trace.Read(traceDir, func(record trace.Record) bool {
		return record.SessionID == sid && record.Stage == trace.StageHookIn
	})
	encoded, jsonErr := json.Marshal(records)
	if err != nil || jsonErr != nil || len(records) != len(events) ||
		bytes.Count(encoded, []byte(resumed)) != len(events) || bytes.Contains(encoded, []byte(paused)) {
		t.Fatalf("hook trace did not retain only the resumed command: %s (%v, %v)", encoded, err, jsonErr)
	}
	if requests.Load() != 0 {
		t.Fatalf("personal hook contacted the network %d times", requests.Load())
	}
}

func TestTimelineIntegrationPreActionGoalDecision(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, capture := range []bool{true, false} {
		t.Run(fmt.Sprintf("capture=%t", capture), func(t *testing.T) {
			root := t.TempDir()
			project, err := sessionstate.CanonicalCheckout(root)
			if err != nil {
				t.Fatal(err)
			}
			const sessionID = "0195c7e4-1111-7000-8000-000000000318"
			baseURL, requests := timelineIntegrationNoEgressServer(t)
			env, agent := timelineIntegrationEnv(t, root, capture, baseURL)
			on := true
			// The goal check holds a conflicting change only under the block policy.
			if err := devconfig.WriteConfig(filepath.Join(root, "dev.json"), devconfig.Update{
				LocalConstraints: &devconfig.LocalConstraintsConfig{Enabled: &on, Action: devconfig.LocalActionBlock},
			}); err != nil {
				t.Fatal(err)
			}
			t.Setenv(devconfig.EnvHome, filepath.Join(root, "home"))
			scope := constraints.Scope{Provider: "codex", AgentID: agent, SessionID: sessionID, Checkout: project}
			if _, err := constraints.Update(scope, func(s *constraints.State) error {
				s.Accepted.Goal = constraints.Goal{Text: "Review the PR", Status: constraints.GoalActive,
					Revision: 1, Source: constraints.SourceCLI, AreaPaths: []string{"src/**"}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			scores := lmstest.GoalScorer(t, func(string) string { return "violating" })
			env = append(env, devconfig.EnvManagedConfig+"="+os.Getenv(devconfig.EnvManagedConfig))
			fixture := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata", "pretooluse.json")
			payload := timelineIntegrationPayload(t, fixture, project, sessionID, func(doc map[string]any) {
				doc["tool_input"] = map[string]string{"command": "git archive HEAD | tar -x -C " + filepath.Join(project, "work", "pr318")}
			})
			stdout := runTimelineIntegrationHook(t, bin, env, "codex", timelineIntegrationEvent{"PreToolUse", "pretooluse.json"}, payload)
			ref := "sref1_" + scope.Key()
			list, _ := runTimelineIntegrationCLI(t, bin, env, ref)
			item, detail := timelineIntegrationExactTool(t, bin, env, ref, list, "call_5f1e2d3c")
			reason := detail["content"].(map[string]any)["reason"].(map[string]any)
			// The content capture setting governs only what leaves the machine
			// and what Timeline keeps: the local goal check reads the action
			// either way, and the native hook holds the conflicting change.
			nativeReason := wireDenial(t, stdout)
			if !strings.Contains(nativeReason, hookflowtest.OnlyCorrected) || !strings.Contains(nativeReason, "Goal alignment") || item["execution"] != "prevented" || scores.Load() != 1 {
				t.Fatalf("expected the native hook and Timeline to hold the attempt: wire=%q execution=%v calls=%d", stdout, item["execution"], scores.Load())
			}
			var saved map[string]any
			for _, raw := range detail["facts"].([]any) {
				fact := raw.(map[string]any)
				check, _ := fact["governance"].(map[string]any)
				if check["source"] == "local_constraints" && check["verdict"] == "deny" {
					if check["applied"] != "deny" || check["refused"] != true || check["emitted"] != true || check["write_state"] != "complete" || check["bytes_expected"] != float64(len(stdout)) || check["bytes_written"] != float64(len(stdout)) {
						t.Fatalf("native refusal evidence = %v, stdout bytes = %d", check, len(stdout))
					}
					content, _ := fact["content"].(map[string]any)
					saved, _ = content["reason"].(map[string]any)
				}
			}
			if capture {
				goalReason, _ := reason["value"].(string)
				if !strings.Contains(goalReason, "Goal alignment") || !strings.Contains(nativeReason, goalReason) || reason["state"] != "captured" {
					t.Fatalf("goal denial wire=%s reason=%v", stdout, reason)
				}
			} else {
				// Timeline keeps no content with capture off.
				if reason["state"] != "capture_disabled" || reason["value"] != nil {
					t.Fatalf("capture-off Timeline reason=%v", reason)
				}
				projection, err := json.Marshal([]any{list, detail})
				if err != nil {
					t.Fatal(err)
				}
				for _, private := range []string{"Review the PR", "git archive HEAD"} {
					if bytes.Contains(projection, []byte(private)) {
						t.Fatalf("capture-off Timeline kept %q", private)
					}
				}
			}
			if saved == nil || saved["state"] != reason["state"] || saved["value"] != reason["value"] {
				t.Fatalf("native decision fact=%v displayed=%v facts=%v", saved, reason, detail["facts"])
			}
			if requests.Load() != 0 {
				t.Fatal("standalone goal evaluation contacted the configured control plane")
			}
		})
	}
}

func TestTimelineIntegrationCaptureDisabledCanary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	const sessionID = "0195c7e4-1111-7000-8000-000000000001"
	canary := "TIMELINE-CAPTURE-OFF-" + strings.Repeat("x", 24)
	fixture := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata", "pretooluse.json")
	payload := timelineIntegrationPayload(t, fixture, project, sessionID, func(doc map[string]any) {
		doc["tool_input"] = map[string]any{"command": canary}
	})
	baseURL, requests := timelineIntegrationNoEgressServer(t)
	env, agentID := timelineIntegrationEnv(t, root, false, baseURL)
	runTimelineIntegrationHook(t, bin, env, "codex", timelineIntegrationEvent{"PreToolUse", "pretooluse.json"}, payload)
	sessionRef := timelineIntegrationSessionRef(t, "codex", agentID, project, sessionID)
	assertTimelineIntegrationTrace(t, root, "codex", sessionRef)
	list, output := runTimelineIntegrationCLI(t, bin, env, sessionRef)
	if bytes.Contains(output, []byte(canary)) {
		t.Fatal("capture-disabled canary reached the timeline projection")
	}
	tool, _ := timelineIntegrationExactTool(t, bin, env, sessionRef, list, "call_5f1e2d3c")
	contentAvailability, ok := tool["content_availability"].(map[string]any)
	if !ok {
		t.Fatalf("capture-disabled tool has no content availability: %T", tool["content_availability"])
	}
	availability, ok := contentAvailability["input"].(map[string]any)
	if !ok {
		t.Fatalf("capture-disabled tool has no input availability: %T", contentAvailability["input"])
	}
	if availability["state"] != "capture_disabled" {
		t.Fatalf("capture-disabled input state = %q", availability["state"])
	}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(raw, []byte(canary)) {
			t.Errorf("capture-disabled canary persisted in %s", filepath.Base(path))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("capture-disabled standalone route attempted %d network requests", got)
	}
}

func TestTimelineIntegrationPrivateATREvidence(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	const sessionID = "0195c7e4-1111-7000-8000-000000000001"
	const callID = "call_5f1e2d3c"
	fixture := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata", "pretooluse.json")
	// This is AWS's documented example access-key shape, assembled so it can
	// never be mistaken for a credential stored in the repository.
	exampleKey := strings.Join([]string{"AKIA", "IOSFODNN7EXAMPLE"}, "")
	payload := timelineIntegrationPayload(t, fixture, project, sessionID, func(doc map[string]any) {
		doc["tool_input"] = map[string]any{"command": "printf %s " + exampleKey}
	})
	baseURL, requests := timelineIntegrationNoEgressServer(t)
	env, agentID := timelineIntegrationEnv(t, root, true, baseURL)
	stdout := runTimelineIntegrationHook(t, bin, env, "codex", timelineIntegrationEvent{"PreToolUse", "pretooluse.json"}, payload)
	if strings.Contains(stdout, "secret_in_tool_call") || strings.Contains(stdout, exampleKey) {
		t.Fatal("local privacy evidence returned a retired security warning or exposed the example key")
	}
	sessionRef := timelineIntegrationSessionRef(t, "codex", agentID, project, sessionID)
	list, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef)
	tool, detail := timelineIntegrationExactTool(t, bin, env, sessionRef, list, callID)
	if tool["hold_outcome"] != nil {
		t.Fatalf("private ATR evidence produced a human hold: %v", tool["hold_outcome"])
	}
	availability := tool["content_availability"].(map[string]any)["input"].(map[string]any)
	if availability["state"] != "captured" || availability["redacted"] != true {
		t.Fatalf("private action input availability = %v, want captured and redacted", availability)
	}
	assertLocalShellInput(t, detail, "printf %s [redacted secret]")
	if got := requests.Load(); got != 0 {
		t.Fatalf("private Personal action attempted %d network requests", got)
	}
}

func TestTimelineIntegrationPreexistingHaltRefusesCurrentCall(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	const sessionID = "0195c7e4-1111-7000-8000-000000000001"
	const callID = "call_5f1e2d3c"
	baseURL, requests := timelineIntegrationNoEgressServer(t)
	env, agentID := timelineIntegrationCloudEnv(t, root, baseURL)
	haltDir := filepath.Join(root, "halted-sessions")
	t.Setenv(devconfig.EnvHaltDir, haltDir)
	hookflow.WriteSessionHalt(log.New(io.Discard, "", 0), sessionID, client.Evaluation{Reason: "fixture halt", PolicyID: "fixture-policy"})
	fixture := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata", "pretooluse.json")
	payload := timelineIntegrationPayload(t, fixture, project, sessionID, nil)
	stdout := runTimelineIntegrationHook(t, bin, env, "codex", timelineIntegrationEvent{"PreToolUse", "pretooluse.json"}, payload)
	if !strings.Contains(stdout, `"permissionDecision":"deny"`) {
		t.Fatalf("preexisting halt did not refuse the current call: %s", stdout)
	}
	sessionRef := timelineIntegrationSessionRef(t, "codex", agentID, project, sessionID)
	list, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef)
	tool, detail := timelineIntegrationExactTool(t, bin, env, sessionRef, list, callID)
	field := detail["content"].(map[string]any)["input"].(map[string]any)
	if field["state"] != "not_recorded" || field["withheld_reason"] != "safety_check_incomplete" || field["value"] != nil {
		t.Errorf("halted command was not withheld with explanation, state=%v reason=%v", field["state"], field["withheld_reason"])
	}
	if tool["execution"] != "prevented" {
		t.Fatalf("halted call execution = %q, want prevented", tool["execution"])
	}
	governance := tool["governance"].([]any)
	if len(governance) == 0 || governance[len(governance)-1].(map[string]any)["source"] != "session-halt" {
		t.Fatalf("halted call lost session-halt governance: %#v", governance)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("preexisting halt attempted %d network requests", got)
	}
}

func TestTimelineIntegrationCloudDeliveryOutcomes(t *testing.T) {
	memhttptest.RequireBind(t)
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tc := range []struct {
		name       string
		status     int
		wantOutput string
		want       string
	}{{"accepted", 0, "", "accepted"}, {"rejected", http.StatusServiceUnavailable, `"permissionDecision":"deny"`, "failed"}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "project")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			server := fakecore.NewReal(t, fakecore.Script{AlwaysStatus: tc.status})
			env, agentID := timelineIntegrationCloudEnv(t, root, server.URL())
			const sessionID = "0195c7e4-1111-7000-8000-000000000001"
			const callID = "call_5f1e2d3c"
			fixture := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata", "pretooluse.json")
			payload := timelineIntegrationPayload(t, fixture, project, sessionID, nil)
			stdout := runTimelineIntegrationHook(t, bin, env, "codex", timelineIntegrationEvent{"PreToolUse", "pretooluse.json"}, payload)
			if tc.wantOutput != "" && !strings.Contains(stdout, tc.wantOutput) {
				t.Fatalf("rejected delivery did not fail closed: %s", stdout)
			}
			if server.V3EvaluateAttempts() == 0 {
				t.Fatal("cloud delivery did not reach the controlled server")
			}
			endFixture := filepath.Join("..", "..", "internal", "adapters", "codex", "testdata", "sessionend.json")
			endPayload := timelineIntegrationPayload(t, endFixture, project, sessionID, nil)
			runTimelineIntegrationHook(t, bin, env, "codex", timelineIntegrationEvent{"SessionEnd", "sessionend.json"}, endPayload)
			sessionRef := timelineIntegrationSessionRef(t, "codex", agentID, project, sessionID)
			assertTimelineIntegrationDeliveryTrace(t, root, sessionRef, callID, tc.want)
			list, _ := runTimelineIntegrationCLI(t, bin, env, sessionRef)
			tool, _ := timelineIntegrationExactTool(t, bin, env, sessionRef, list, callID)
			if !timelineIntegrationContains(tool["delivery"], tc.want) {
				t.Fatalf("delivery outcomes = %#v, want %q", tool["delivery"], tc.want)
			}
		})
	}
}

func timelineIntegrationContains(value any, want string) bool {
	items, _ := value.([]any)
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestTimelineIntegrationATRNativeDenies(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	bin := buildTimelineIntegrationCLI(t)
	for _, tc := range []struct{ provider, fixture string }{
		{"claude-code", "timeline-pre-tool-use.json"},
		{"codex", "pretooluse.json"},
		{"muse", "pre-tool-use-bash.json"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "project")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			baseURL, requests := timelineIntegrationNoEgressServer(t)
			env, agentID := timelineIntegrationEnv(t, root, true, baseURL)
			// The case is about a blocking check, so the checks that blocked by default lock at Block.
			managed := filepath.Join(root, "managed.json")
			if err := os.WriteFile(managed, []byte(settingstest.WithLockedAtBlock(t, "{}", settingstest.PreviousDefaultBlocks...)), 0o600); err != nil {
				t.Fatal(err)
			}
			env = append(env, devconfig.EnvManagedConfig+"="+managed)
			fixture := filepath.Join("..", "..", "internal", "adapters", tc.provider, "testdata", tc.fixture)
			var callID string
			payload := timelineIntegrationPayload(t, fixture, project, "atr-runtime-native-fixture", func(doc map[string]any) {
				callID = doc["tool_use_id"].(string)
				// This is a generated fixture value and the hook never executes the submitted input.
				doc["tool_input"] = map[string]string{"command": "echo " + "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)}
			})
			stdout := runTimelineIntegrationHook(t, bin, env, tc.provider, timelineIntegrationEvent{"PreToolUse", tc.fixture}, payload)
			var reply struct {
				Hook struct {
					Decision string `json:"permissionDecision"`
					Reason   string `json:"permissionDecisionReason"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(stdout), &reply); err != nil {
				t.Fatalf("native hook returned invalid JSON: %v (%q)", err, stdout)
			}
			if reply.Hook.Decision != "deny" || !strings.Contains(reply.Hook.Reason, "ATR-") ||
				strings.Contains(reply.Hook.Reason, "allow S-") || strings.Contains(reply.Hook.Reason, strings.Repeat("Zq9Lm2", 6)) {
				t.Fatalf("native hook did not return a content-free ATR denial: %+v", reply.Hook)
			}
			rows, _, err := trace.Read(filepath.Join(root, "trace"), func(row trace.Record) bool {
				return row.Stage == "safety.atr.verdict"
			})
			if err != nil || len(rows) != 1 || rows[0].Outcome != "DENY" {
				t.Fatalf("ATR verdict trace = %+v, %v", rows, err)
			}
			t.Logf("cold native ATR baseline=%v final=%v source=%v coverage=%v duration=%.1fms",
				rows[0].Detail["baseline"], rows[0].Detail["final"], rows[0].Detail["source"], rows[0].Detail["coverage"], rows[0].DurMS)
			ref := timelineIntegrationSessionRef(t, tc.provider, agentID, project, "atr-runtime-native-fixture")
			list, _ := runTimelineIntegrationCLI(t, bin, env, ref)
			_, detail := timelineIntegrationExactTool(t, bin, env, ref, list, callID)
			assertLocalShellInput(t, detail, "echo [redacted secret]")
			if got := requests.Load(); got != 0 {
				t.Fatalf("standalone ATR denial attempted %d network requests", got)
			}
		})
	}
}
