package main

import (
	"bufio"
	"context"
	"encoding/json"
	"hash/fnv"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/gatewayemit"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway/gatewaytest"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

const (
	museRelayDID         = "did:aip:00000000-0000-5000-a000-0000000000c3"
	museRelayUserAgent   = "muse-build/1.4.15 (macos; arm64)"
	museRelayCommittedAt = "2026-09-30T10:00:00Z"
	museRelaySettings    = `{"telemetry":{"enabled":true,"destination":"external","endpoint":"http://127.0.0.1:8789"}}`
	museRelayReceiver    = "127.0.0.1:8789"
)

// museRelayHeaders is a Muse model call's identifying headers in the shape
// measured on Muse 1.4.15: the thread id is the session, the user-agent is
// Muse's own signal, and the rest ride along unread.
func museRelayHeaders(thread string) map[string]string {
	return map[string]string{
		"X-Tbh-Thread-Id":              thread,
		"X-Tbh-Root-Session-Id":        thread,
		"X-Tbh-Session-Id":             thread,
		"X-Tbh-Agent-Role":             "main",
		"X-Meta-Ai-Gateway-Session-Id": "gw-" + thread,
		"X-Client-Id":                  "tbh:exec",
		"User-Agent":                   museRelayUserAgent,
		"Accept":                       "text/event-stream",
	}
}

// museRelayRecord is the activation record with the system PAC committed (or
// pending) for the named providers.
func museRelayRecord(pending bool, providers string) string {
	if pending {
		return `{"system":{"pending":true,"pac_activated":false,"providers":[` + providers + `]}}`
	}
	return `{"system":{"pac_activated":true,"activated_at":"` + museRelayCommittedAt + `","providers":[` + providers + `]}}`
}

// newMuseElectionFixturePaths lays out the files both daemons are handed for
// Muse's election. Nothing is written: each test writes the state it drives.
func newMuseElectionFixturePaths(t *testing.T) museElectionPaths {
	t.Helper()
	dir := t.TempDir()
	return museElectionPaths{
		settings:  filepath.Join(dir, "settings.json"),
		pacRecord: filepath.Join(dir, "activation.json"),
		marker:    filepath.Join(dir, "muse-spool", "relay-observed", "muse"),
	}
}

func writeMuseFixtureFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// museProducers counts how many records each daemon made of one Muse call.
type museProducers struct {
	relayRecords, telemetryRecords int
}

// feedMuseCallToBothDaemons sends one Muse model call down each lane: the
// relay sees the wire request (thread id + Muse's user-agent), telemetry
// receives Muse's own model_call export for the same session. Both emitters
// are built by the daemons' own constructors; relayPaths and telemetryPaths
// are what each daemon's unit gave it.
func feedMuseCallToBothDaemons(t *testing.T, relayPaths, telemetryPaths museElectionPaths) museProducers {
	t.Helper()
	t.Setenv(obgit.EnvSessionDir, t.TempDir())
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	t.Setenv(devconfig.EnvSpoolRoot, t.TempDir())

	var mu sync.Mutex
	var relayN, telemetryN int
	counter := func(n *int) func(context.Context, client.DevEvent) bool {
		return func(context.Context, client.DevEvent) bool {
			mu.Lock()
			defer mu.Unlock()
			*n++
			return true
		}
	}

	relay := &gatewayemit.Emitter{
		Lane:              gatewayemit.LaneProxy,
		Deliver:           counter(&relayN),
		Warn:              func(string, ...any) {},
		CandidatesForHost: transport.CandidatesForHost,
		Providers: relayProviderLanes(map[string]providerIdentity{"muse": {DID: museRelayDID}},
			filepath.Join(t.TempDir(), "settings.json"), codexElectionPaths{}, relayPaths, nil),
	}
	relay.Emit(context.Background(), gateway.Captured{
		HTTPMethod:      "POST",
		HTTPURL:         "https://api.meta.ai/v1/responses",
		HTTPStatus:      200,
		RequestHeaders:  museRelayHeaders("muse-once"),
		ResponseHeaders: map[string]string{"Content-Type": "text/event-stream"},
		RequestBody:     `{"model":"fixture-model","stream":true,"input":[]}`,
		ResponseBody:    "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n",
		StartedAt:       time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC),
		EndedAt:         time.Date(2026, 9, 30, 12, 0, 2, 0, time.UTC),
	})

	tel := newMuseTelemetryEmitter(telemetryPaths, museRelayReceiver, t.TempDir(), func() bool { return true }, nil,
		func() string { return museRelayDID }, counter(&telemetryN), func(string, ...any) {}, nil)
	if err := tel.Emit(context.Background(), routeRecord("model_call", map[string]string{
		"session_id": "muse-once", "gen_ai_response_id": "resp-once", "gen_ai_request_model": "fixture-model",
		"gen_ai_usage_input_tokens": "12", "gen_ai_usage_output_tokens": "3",
	})); err != nil {
		t.Fatalf("telemetry Emit: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	return museProducers{relayRecords: relayN, telemetryRecords: telemetryN}
}

// TestAMuseCallIsRecordedByExactlyOneDaemonInEveryElectionState is the
// once-only invariant for Muse: whatever the settings, the record and the
// relay's evidence say, the same call fed to both daemons is recorded by one
// of them when any lane is routed, and never by both.
func TestAMuseCallIsRecordedByExactlyOneDaemonInEveryElectionState(t *testing.T) {
	for _, tc := range []struct {
		name          string
		settings      bool
		record        string // "" = no record
		marker        string // "" = none
		wantRelay     bool
		wantTelemetry bool
	}{
		{name: "nothing routed"},
		{name: "telemetry only", settings: true, wantTelemetry: true},
		{name: "PAC lists muse, relay has not seen muse", settings: true, record: museRelayRecord(false, `"muse"`), wantTelemetry: true},
		{name: "PAC lists muse, relay has seen muse", settings: true, record: museRelayRecord(false, `"muse"`), marker: museRelayCommittedAt, wantRelay: true},
		{name: "relay has seen muse, telemetry not routed", record: museRelayRecord(false, `"muse"`), marker: museRelayCommittedAt, wantRelay: true},
		{name: "pending PAC, stale evidence", settings: true, record: museRelayRecord(true, `"muse"`), marker: museRelayCommittedAt, wantTelemetry: true},
		{name: "marker from another activation", settings: true, record: museRelayRecord(false, `"muse"`), marker: "2026-01-01T00:00:00Z", wantTelemetry: true},
		{name: "PAC lists only codex", settings: true, record: museRelayRecord(false, `"codex"`), marker: museRelayCommittedAt, wantTelemetry: true},
		{name: "unreadable record", settings: true, record: "{not json", marker: museRelayCommittedAt, wantTelemetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := newMuseElectionFixturePaths(t)
			if tc.settings {
				writeMuseFixtureFile(t, paths.settings, museRelaySettings)
			}
			if tc.record != "" {
				writeMuseFixtureFile(t, paths.pacRecord, tc.record)
			}
			if tc.marker != "" {
				writeMuseFixtureFile(t, paths.marker, tc.marker+"\n")
			}
			got := feedMuseCallToBothDaemons(t, paths, paths)
			if (got.relayRecords > 0) != tc.wantRelay || (got.telemetryRecords > 0) != tc.wantTelemetry {
				t.Errorf("relay recorded %d event(s), telemetry %d; want relay=%v telemetry=%v",
					got.relayRecords, got.telemetryRecords, tc.wantRelay, tc.wantTelemetry)
			}
			if got.relayRecords > 0 && got.telemetryRecords > 0 {
				t.Errorf("one call was recorded by both daemons")
			}
		})
	}
}

// TestAMuseSettingslessRelayNeverRecordsMuse: a relay whose unit carries no
// Muse settings path (no Muse among its providers, or an older unit) has no
// Muse arm, so it records nothing for Muse however the evidence reads, and
// telemetry, which reads the same evidence, is the one that stands down.
func TestAMuseSettingslessRelayNeverRecordsMuse(t *testing.T) {
	paths := newMuseElectionFixturePaths(t)
	writeMuseFixtureFile(t, paths.settings, museRelaySettings)
	writeMuseFixtureFile(t, paths.pacRecord, museRelayRecord(false, `"muse"`))
	relayPaths := paths
	relayPaths.settings = ""
	got := feedMuseCallToBothDaemons(t, relayPaths, paths)
	if got.relayRecords != 0 {
		t.Errorf("a relay with no Muse settings path recorded %d event(s)", got.relayRecords)
	}
	if got.telemetryRecords == 0 {
		t.Error("telemetry stood down though the relay has never seen a Muse call")
	}
}

// TestTheGateRecordsMuseEvidenceOnlyForAMuseModelCompletion: the relay's Muse
// marker is the proof Muse's model calls route through it, so it must not be
// written by Muse's own service calls, a thread id without Muse's user-agent,
// another tool's call on the shared host, a refused call, or while the record
// is pending or does not list Muse.
func TestTheGateRecordsMuseEvidenceOnlyForAMuseModelCompletion(t *testing.T) {
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(t.TempDir(), "enforcements.jsonl"))
	t.Setenv(obgit.EnvSessionDir, t.TempDir())
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	t.Setenv(devconfig.EnvSpoolRoot, t.TempDir())
	call := func(url string, headers map[string]string) gateway.Captured {
		return gateway.Captured{HTTPMethod: "POST", HTTPURL: url, RequestHeaders: headers}
	}
	committed := museRelayRecord(false, `"claude-code","codex","muse"`)
	for _, tc := range []struct {
		name   string
		record string
		call   gateway.Captured
		halt   bool
		want   bool
	}{
		{"muse completion under a committed record", committed,
			call("https://api.meta.ai/v1/responses", museRelayHeaders("m1")), false, true},
		{"muse's key call", committed,
			call("https://api.meta.ai/muse-code/key", museRelayHeaders("m1")), false, false},
		{"muse's telemetry upload", committed,
			call("https://api.meta.ai/muse-code/telemetry/logs", museRelayHeaders("m1")), false, false},
		{"thread id without muse's user-agent", committed,
			call("https://api.meta.ai/v1/responses", map[string]string{"X-Tbh-Thread-Id": "m1", "X-Client-Id": "tbh:exec"}), false, false},
		{"claude code call on the shared host", committed,
			call("https://api.meta.ai/v1/responses", map[string]string{"X-Claude-Code-Session-Id": "s1"}), false, false},
		{"codex call on the shared host", committed,
			call("https://api.meta.ai/v1/responses", map[string]string{"X-Client-Request-Id": "t1", "Originator": "codex_cli_rs"}), false, false},
		{"muse completion while the record is pending", museRelayRecord(true, `"muse"`),
			call("https://api.meta.ai/v1/responses", museRelayHeaders("m1")), false, false},
		{"muse completion under a record without muse", museRelayRecord(false, `"codex"`),
			call("https://api.meta.ai/v1/responses", museRelayHeaders("m1")), false, false},
		{"muse completion refused because its run is latched", committed,
			call("https://api.meta.ai/v1/responses", museRelayHeaders("m1")), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(devconfig.EnvHaltDir, t.TempDir())
			paths := newMuseElectionFixturePaths(t)
			writeMuseFixtureFile(t, paths.pacRecord, tc.record)
			if tc.halt {
				hookflow.WriteSessionHalt(discardMainLogger(), "m1", client.Evaluation{Verdict: client.VerdictHalt, Reason: "test"})
			}
			h := haltDecorator{onMuseCall: museObserver(paths, nil)}
			if _, err := h.Evaluate(context.Background(), tc.call); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(paths.marker)
			if got := err == nil; got != tc.want {
				t.Errorf("marker written = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestCodexAndMuseEvidenceStayApart: one tool's call is never the other's
// evidence, so one tool's relay election cannot silence the other's telemetry.
func TestCodexAndMuseEvidenceStayApart(t *testing.T) {
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(t.TempDir(), "enforcements.jsonl"))
	t.Setenv(obgit.EnvSessionDir, t.TempDir())
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	t.Setenv(devconfig.EnvSpoolRoot, t.TempDir())
	dir := t.TempDir()
	record := filepath.Join(dir, "activation.json")
	writeMuseFixtureFile(t, record, museRelayRecord(false, `"codex","muse"`))
	codex := codexElectionPaths{config: filepath.Join(dir, "config.toml"), pacRecord: record, marker: filepath.Join(dir, "codex-marker")}
	muse := museElectionPaths{settings: filepath.Join(dir, "settings.json"), pacRecord: record, marker: filepath.Join(dir, "muse-marker")}
	h := haltDecorator{onCodexCall: codexObserver(codex, nil), onMuseCall: museObserver(muse, nil)}

	if _, err := h.Evaluate(context.Background(), gateway.Captured{HTTPMethod: "POST",
		HTTPURL: "https://api.meta.ai/v1/responses", RequestHeaders: museRelayHeaders("m2")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(codex.marker); err == nil {
		t.Error("a Muse call was recorded as Codex evidence")
	}
	if _, err := os.Stat(muse.marker); err != nil {
		t.Errorf("a Muse call was not recorded as Muse evidence: %v", err)
	}

	if _, err := h.Evaluate(context.Background(), gateway.Captured{HTTPMethod: "POST",
		HTTPURL:        "https://api.openai.com/v1/responses",
		RequestHeaders: map[string]string{"X-Client-Request-Id": "t2", "Originator": "codex_cli_rs"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(codex.marker); err != nil {
		t.Errorf("a Codex call was not recorded as Codex evidence: %v", err)
	}
}

// writeMuseSubagentLink records child's parent where Muse's hook path records
// it (muse.SubagentParentOf reads <spool>/lifecycle/subagents/<name>.json,
// the name being the session id made path-safe plus its FNV-32a hash).
func writeMuseSubagentLink(t *testing.T, spoolDir, child, parent string) {
	t.Helper()
	var b strings.Builder
	for _, r := range child {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(child))
	name := b.String() + "-" + strconv.FormatUint(uint64(h.Sum32()), 16) + ".json"
	raw, err := json.Marshal(map[string]any{"child_session_id": child, "parent_session_id": parent, "updated_at": 1})
	if err != nil {
		t.Fatal(err)
	}
	writeMuseFixtureFile(t, filepath.Join(spoolDir, "lifecycle", "subagents", name), string(raw))
}

// TestAMuseSubagentCallIsUnderItsParentsHaltLatch: a subagent's calls are
// recorded in its parent's session and run, so a halted parent refuses them
// at the relay too; a session with no recorded parent answers for itself.
func TestAMuseSubagentCallIsUnderItsParentsHaltLatch(t *testing.T) {
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(t.TempDir(), "enforcements.jsonl"))
	t.Setenv(obgit.EnvSessionDir, t.TempDir())
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	root := t.TempDir()
	t.Setenv(devconfig.EnvSpoolRoot, root)
	writeMuseSubagentLink(t, filepath.Join(root, museRelaySpoolSubdir), "muse-child", "muse-parent")
	hookflow.WriteSessionHalt(discardMainLogger(), "muse-parent", client.Evaluation{Verdict: client.VerdictHalt, Reason: "test"})

	if p, id, ok := attributeRelayed("api.meta.ai", museRelayHeaders("muse-child")); !ok || p != "muse" || id != "muse-parent" {
		t.Fatalf("attributeRelayed = (%q, %q, %v), want the child folded into muse-parent", p, id, ok)
	}
	refused, err := (haltDecorator{}).Evaluate(context.Background(), gateway.Captured{HTTPMethod: "POST",
		HTTPURL: "https://api.meta.ai/v1/responses", RequestHeaders: museRelayHeaders("muse-child")})
	if err != nil {
		t.Fatal(err)
	}
	if refused.Verdict != client.VerdictHalt {
		t.Errorf("a halted parent's subagent call got %q, want HALT", refused.Verdict)
	}
	other, err := (haltDecorator{}).Evaluate(context.Background(), gateway.Captured{HTTPMethod: "POST",
		HTTPURL: "https://api.meta.ai/v1/responses", RequestHeaders: museRelayHeaders("muse-unlinked")})
	if err != nil {
		t.Fatal(err)
	}
	if other.Verdict != client.VerdictAllow {
		t.Errorf("an unlinked Muse session got %q, want ALLOW", other.Verdict)
	}
}

// museStreamFixture is a synthetic Muse model-call reply in the measured
// shape: an OpenAI Responses event stream. No real content.
func museStreamFixture(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "relay", "muse-responses-stream.sse"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestRelayRecordsAMuseResponsesStreamUnderItsSession drives the production
// relay wiring end to end: a Muse model call through the relay to a streamed
// Responses reply is recorded under the Muse session, signed by Muse's
// identity, with both bodies; Claude Code's and Codex's calls on the same host
// never land with Muse, and Muse's service calls are not recorded.
func TestRelayRecordsAMuseResponsesStreamUnderItsSession(t *testing.T) {
	stream := museStreamFixture(t)
	upstream := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/v1/responses" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write(stream)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)
	gatewaytest.SwapUpstreamDial(t, memhttptest.DialContext)
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	t.Setenv(obgit.EnvSessionDir, t.TempDir())
	t.Setenv(devconfig.EnvSpoolRoot, t.TempDir())

	ca, err := transport.LoadOrCreateCA(t.TempDir())
	if err != nil {
		t.Fatalf("LoadOrCreateCA: %v", err)
	}
	spools := map[string]string{}
	deliver := map[string]func(context.Context, client.DevEvent) bool{}
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		spools[tool] = t.TempDir()
		deliver[tool] = testSpoolDeliver(spools[tool])
	}
	warn := &warnLog{}
	force := true
	identities := map[string]providerIdentity{
		"claude-code": {DID: multiCCDID}, "codex": {DID: multiCodexDID}, "muse": {DID: museRelayDID},
	}
	musePaths := newMuseElectionFixturePaths(t)
	em := &gatewayemit.Emitter{
		Lane: gatewayemit.LaneProxy,
		Deliver: func(ctx context.Context, ev client.DevEvent) bool {
			d, ok := deliver[ev.Tool.Name]
			return ok && d(ctx, ev)
		},
		Warn:              warn.record,
		Verbose:           warn.record,
		CandidatesForHost: transport.CandidatesForHost,
		// Elections forced on: this test is about attribution and the
		// recorded shape; the election has its own tests above.
		Providers: relayProviderLanes(identities, filepath.Join(t.TempDir(), "settings.json"),
			codexElectionPaths{}, musePaths, &force),
	}
	p, err := transport.New(transport.Config{Upstream: upstream.URL, Providers: []string{"claude-code", "codex", "muse"}},
		ca, hostRestoringEmitter{next: em}, transport.WithBodyCapture(relayCapturesBody))
	if err != nil {
		t.Fatalf("transport.New: %v", err)
	}

	post := func(path, body string, headers map[string]string) {
		t.Helper()
		conn := connectAndHandshake(t, p, ca, "api.meta.ai")
		req, err := http.NewRequest(http.MethodPost, "https://api.meta.ai"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(testHostHeader, "api.meta.ai")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if err := req.Write(conn); err != nil {
			t.Fatalf("write request: %v", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(conn), req)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	request := `{"model":"fixture-model","stream":true,"instructions":"synthetic instructions",` +
		`"input":[{"role":"user","content":[{"type":"input_text","text":"synthetic prompt"}]}]}`

	post("/muse-code/key", `{}`, museRelayHeaders("muse-e2e"))
	post("/v1/responses", request, map[string]string{"X-Claude-Code-Session-Id": "cc-on-meta"})
	post("/v1/responses", request, map[string]string{"X-Client-Request-Id": "codex-on-meta", "Originator": "codex_cli_rs"})
	post("/v1/responses", request, museRelayHeaders("muse-e2e"))
	waitForSpool(t, spools["muse"], "muse-e2e", warn)
	waitForSpool(t, spools["claude-code"], "cc-on-meta", warn)

	evs := readBothSpooledHalves(t, spools["muse"])
	if len(evs) != 2 {
		t.Fatalf("muse spool holds %d events, want exactly the model call's pair (the key call is not one)", len(evs))
	}
	for _, ev := range evs {
		if ev.Tool.Name != "muse" || ev.DeveloperDID != museRelayDID || ev.SessionID != "muse-e2e" {
			t.Errorf("event is %s signed %s in session %s, want muse signed %s in muse-e2e",
				ev.Tool.Name, ev.DeveloperDID, ev.SessionID, museRelayDID)
		}
		// The scheme is the test upstream's; the host and path are the call's.
		if ev.Span == nil || !strings.HasSuffix(ev.Span.HTTPURL, "://api.meta.ai/v1/responses") {
			t.Errorf("event span = %+v, want Muse's model-call URL", ev.Span)
		}
	}
	var reqBody, respBody string
	for _, ev := range evs {
		reqBody += ev.Span.RequestBody
		respBody += ev.Span.ResponseBody
	}
	if !strings.Contains(reqBody, "synthetic prompt") {
		t.Errorf("the request body was not recorded: %q", reqBody)
	}
	for _, want := range []string{"synthetic fixture reply", "response.completed", "resp_fixture_0001"} {
		if !strings.Contains(respBody, want) {
			t.Errorf("the streamed reply lost %q: %q", want, respBody)
		}
	}
	for _, ev := range readBothSpooledHalves(t, spools["claude-code"]) {
		if ev.SessionID != "cc-on-meta" {
			t.Errorf("claude-code spool holds session %s", ev.SessionID)
		}
	}
}

// TestTheLaneUnitsCarryWhatMusesElectionReads: both daemons resolve Muse's
// election from Muse's settings and the system-PAC record, and a daemon has
// no $HOME to derive either, so each unit that serves Muse carries both, and
// one record flag serves Codex and Muse together.
func TestTheLaneUnitsCarryWhatMusesElectionReads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	a, _, _ := testApp(map[string]string{"HOME": home})
	const addr = "127.0.0.1:18790"
	record := activation.RecordPath(home)
	museSettings := providers.MuseSettingsPath()

	flags := func(spec laneservice.Spec) map[string][]string {
		out := map[string][]string{}
		for i, arg := range spec.Args {
			if strings.HasPrefix(arg.Value, "--") && i+1 < len(spec.Args) {
				out[arg.Value] = append(out[arg.Value], spec.Args[i+1].Value)
			}
		}
		return out
	}
	check := func(t *testing.T, name string, got map[string][]string, wantMuse, wantCodex, wantRecord bool) {
		t.Helper()
		if v := got[laneservice.MuseSettingsFlag]; wantMuse != (len(v) == 1 && v[0] == museSettings) || len(v) > 1 {
			t.Errorf("%s: %s = %v, want present=%v (%s)", name, laneservice.MuseSettingsFlag, v, wantMuse, museSettings)
		}
		if v := got[laneservice.CodexSettingsFlag]; wantCodex != (len(v) == 1) || len(v) > 1 {
			t.Errorf("%s: %s = %v, want present=%v", name, laneservice.CodexSettingsFlag, v, wantCodex)
		}
		if v := got[laneservice.PACRecordFlag]; wantRecord != (len(v) == 1 && v[0] == record) || len(v) > 1 {
			t.Errorf("%s: %s = %v, want exactly one %s: %v", name, laneservice.PACRecordFlag, v, record, wantRecord)
		}
	}

	check(t, "relay for muse", flags(a.transportSpec(home, addr, false, []string{"muse"})), true, false, true)
	check(t, "relay for codex and muse", flags(a.transportSpec(home, addr, false, []string{"codex", "muse"})), true, true, true)
	check(t, "relay for every provider", flags(a.transportSpec(home, addr, false, []string{"claude-code", "codex", "muse"})), true, true, true)
	check(t, "relay for claude code", flags(a.transportSpec(home, addr, false, []string{"claude-code"})), false, false, false)
	check(t, "telemetry for a muse install", flags(a.telemetrySpec(home, addr, false, provider.Muse)), true, false, true)
	check(t, "telemetry for a codex install", flags(a.telemetrySpec(home, addr, false, provider.Codex)), false, true, true)
}
