package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
)

// TestResolveProviderIdentitiesSkipsAnUnconfiguredProvider is the common
// machine: only claude-code has ever been `init`-ed, so Codex has no store,
// and the daemon must still come up governing the tool it can rather than
// failing outright.
func TestResolveProviderIdentitiesSkipsAnUnconfiguredProvider(t *testing.T) {
	isolateHomeOnly(t)
	seedCredentials(t, "claude-code")

	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	identities := resolveProviderIdentities(warn)

	cc, ok := identities["claude-code"]
	if !ok {
		t.Fatal("claude-code was seeded a full identity and must resolve")
	}
	if cc.DID != testDIDFor(t, "claude-code") {
		t.Errorf("DID = %q, want %q", cc.DID, testDIDFor(t, "claude-code"))
	}
	if cc.Client == nil {
		t.Error("claude-code resolved with no client; nothing could sign its egress")
	}
	if _, ok := identities["codex"]; ok {
		t.Error("codex has no store on this machine and must not resolve an identity")
	}
	if len(warnings) == 0 {
		t.Error("skipping an unconfigured provider must say so, or a silent gap looks identical to a working one")
	}
}

// TestResolveProviderIdentitiesResolvesBothWhenBothAreConfigured pins the
// core claim: a Codex record is attributable to the Codex agent's own DID and
// client, never the CC one, once both tools have been `init`-ed.
func TestResolveProviderIdentitiesResolvesBothWhenBothAreConfigured(t *testing.T) {
	isolateHomeOnly(t)
	seedCredentials(t, "claude-code", "codex")

	identities := resolveProviderIdentities(nil)
	cc, ccOK := identities["claude-code"]
	codex, codexOK := identities["codex"]
	if !ccOK || !codexOK {
		t.Fatalf("both tools were seeded; got claude-code=%v codex=%v", ccOK, codexOK)
	}
	if cc.DID == codex.DID {
		t.Fatal("fixture drift: the two tools must carry distinct DIDs")
	}
	if cc.DID != testDIDFor(t, "claude-code") || codex.DID != testDIDFor(t, "codex") {
		t.Errorf("DIDs = %q, %q; want each tool's own", cc.DID, codex.DID)
	}
	if cc.Client == codex.Client {
		t.Fatal("the two providers must not share one client: the client is what signs the egress")
	}
}

// TestResolveProviderIdentitiesNeverBindsAProvider pins the isolation
// property pre-resolution exists for: it must never flip the process-global
// bound provider, because two concurrent records would then resolve each
// other's identity store. BoundProvider must read exactly what it did before
// the call, on either side of it.
func TestResolveProviderIdentitiesNeverBindsAProvider(t *testing.T) {
	isolateHomeOnly(t)
	seedCredentials(t, "claude-code", "codex")

	before := devconfig.BoundProvider()
	resolveProviderIdentities(nil)
	after := devconfig.BoundProvider()
	if before != after {
		t.Fatalf("BoundProvider changed from %q to %q; pre-resolution must not bind", before, after)
	}
}

// TestResolveProviderIdentitiesHonoursEachToolsOwnContentCapture is the
// privacy-posture fix: a lane daemon governs every configured tool for its
// whole life, and each tool's content_capture posture must come from THAT
// tool's own dev.json, never from whichever tool a startup-only BindProvider
// call happened to bind for unrelated setup work. Proven on the wire, not
// merely on the Credentials struct: codex's client must never carry the
// relayed request body when codex opted out, while claude-code's does, with
// codex opting IN and claude-code opting OUT flipped in the other test below.
func TestResolveProviderIdentitiesHonoursEachToolsOwnContentCapture(t *testing.T) {
	memhttptest.RequireBind(t)
	isolateHomeOnly(t)

	ccFake := fakecore.New(t, fakecore.Script{})
	codexFake := fakecore.New(t, fakecore.Script{})
	on, off := true, false
	seedIdentityWithCapture(t, "claude-code", ccFake, &on)
	seedIdentityWithCapture(t, "codex", codexFake, &off)

	identities := resolveProviderIdentities(nil)
	cc, ccOK := identities["claude-code"]
	codex, codexOK := identities["codex"]
	if !ccOK || !codexOK {
		t.Fatalf("both tools were seeded; got claude-code=%v codex=%v", ccOK, codexOK)
	}

	emitModelCall(t, cc.Client, "claude-code", cc.DID)
	emitModelCall(t, codex.Client, "codex", codex.DID)

	if got := ccFake.Inbox(); len(got) != 1 || !hasActivityInput(got[0]) {
		t.Errorf("claude-code opted IN to content_capture and must carry activity_input on the wire; inbox=%v", got)
	}
	if got := codexFake.Inbox(); len(got) != 1 || hasActivityInput(got[0]) {
		t.Errorf("codex opted OUT of content_capture and must NOT carry activity_input on the wire; inbox=%v", got)
	}
}

// TestResolveProviderIdentitiesHonoursTheOppositeContentCaptureDirection
// flips which tool opts out, so the property proven above is not an artifact
// of always testing codex as the one that opts out.
func TestResolveProviderIdentitiesHonoursTheOppositeContentCaptureDirection(t *testing.T) {
	memhttptest.RequireBind(t)
	isolateHomeOnly(t)

	ccFake := fakecore.New(t, fakecore.Script{})
	codexFake := fakecore.New(t, fakecore.Script{})
	on, off := true, false
	seedIdentityWithCapture(t, "claude-code", ccFake, &off)
	seedIdentityWithCapture(t, "codex", codexFake, &on)

	identities := resolveProviderIdentities(nil)
	cc := identities["claude-code"]
	codex := identities["codex"]

	emitModelCall(t, cc.Client, "claude-code", cc.DID)
	emitModelCall(t, codex.Client, "codex", codex.DID)

	if got := ccFake.Inbox(); len(got) != 1 || hasActivityInput(got[0]) {
		t.Errorf("claude-code opted OUT of content_capture and must NOT carry activity_input on the wire; inbox=%v", got)
	}
	if got := codexFake.Inbox(); len(got) != 1 || !hasActivityInput(got[0]) {
		t.Errorf("codex opted IN to content_capture and must carry activity_input on the wire; inbox=%v", got)
	}
}

// seedIdentityWithCapture is seedToolCredentials plus an explicit
// content_capture posture and a fake core to sign against, for the tests
// above that need each tool's posture to differ.
func seedIdentityWithCapture(t *testing.T, tool string, fake *fakecore.Server, capture *bool) {
	t.Helper()
	envPath, err := devconfig.EnvFilePathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	// WriteEnvFile's format cannot represent a multi-line value, so
	// fakecore.WorkloadPrivateKey()'s PEM is normalized to the single-line
	// base64 DER form the credential file (and OPENBOX_WORKLOAD_PRIVATE_KEY
	// generally) actually stores.
	workloadKey, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(envPath, map[string]string{
		devconfig.EnvAPIKeyDirect:       fakecore.APIKey(),
		devconfig.EnvWorkloadPrivateKey: workloadKey,
	}); err != nil {
		t.Fatal(err)
	}
	cfgPath, err := devconfig.DevConfigWritePathFor(tool)
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteConfig(cfgPath, devconfig.Update{
		AgentID:        fakecore.AgentID(),
		IdentityMethod: devconfig.IdentityMethodKeycloakWorkload,
		BaseURL:        fake.URL(),
		ContentCapture: capture,
	}); err != nil {
		t.Fatal(err)
	}
}

// emitModelCall sends one relayed-call-shaped DevEvent (the opening half,
// which is what carries activity_input) through c, failing the test on
// delivery error.
func laneModelEvent(tool, did string) client.DevEvent {
	return client.DevEvent{
		SchemaVersion:  client.SchemaVersion,
		EventID:        "ev-" + tool,
		EventType:      client.EventTurnStarted,
		SessionID:      "sess-" + tool,
		DeveloperDID:   did,
		Timestamp:      "2026-09-23T10:00:00Z",
		StartedAt:      "2026-09-23T10:00:00Z",
		Tool:           client.Tool{Name: tool, Kind: client.ToolShell},
		ActivityType:   client.ActivityTypeLLMCompletion,
		ProxyRequestID: "px-" + tool,
		Span: &client.Span{
			SemanticType: client.ActivityTypeLLMCompletion,
			Stage:        "started",
			HTTPMethod:   "POST",
			HTTPURL:      "https://api.example/v1/messages",
			RequestBody:  `{"prompt":"a prompt that must never egress with content_capture off"}`,
		},
	}
}
func emitModelCall(t *testing.T, c *client.Client, tool, did string) {
	t.Helper()
	ev := laneModelEvent(tool, did)
	if _, err := c.Emit(context.Background(), ev); err != nil {
		t.Fatalf("%s: Emit: %v", tool, err)
	}
}

func hasActivityInput(r fakecore.Received) bool {
	v, ok := r.Body["activity_input"]
	return ok && v != nil
}

// Markers for one relayed call's two bodies. Each is unique in the outbound
// bytes: nothing else in a payload could contain it.
const (
	laneRequestMarker  = "lane-request-body-marker"
	laneResponseMarker = "lane-response-body-marker"
)

// emitRelayedCall sends both halves of one relayed model call through c, the
// way the transport lane does: the opening event carries the request body,
// the closing one the response body. It returns the outbound bytes core
// received for the two.
func emitRelayedCall(t *testing.T, c *client.Client, fake *fakecore.Server, did, id string) [][]byte {
	t.Helper()
	before := len(fake.Inbox())
	base := client.DevEvent{
		SchemaVersion:  client.SchemaVersion,
		SessionID:      "sess-live-capture",
		DeveloperDID:   did,
		Timestamp:      "2026-12-02T10:00:00Z",
		StartedAt:      "2026-12-02T10:00:00Z",
		Tool:           client.Tool{Name: "claude-code", Kind: client.ToolShell},
		ActivityType:   client.ActivityTypeLLMCompletion,
		ProxyRequestID: "px-" + id,
	}
	started := base
	started.EventID, started.EventType = "ev-started-"+id, client.EventTurnStarted
	started.Span = &client.Span{
		SemanticType: client.ActivityTypeLLMCompletion, Stage: "started",
		HTTPMethod: "POST", HTTPURL: "https://api.example/v1/messages",
		RequestBody: `{"prompt":"` + laneRequestMarker + `"}`,
	}
	completed := base
	completed.EventID, completed.EventType = "ev-completed-"+id, client.EventTurnCompleted
	completed.EndedAt = "2026-12-02T10:00:01Z"
	completed.Span = &client.Span{
		SemanticType: client.ActivityTypeLLMCompletion, Stage: "completed",
		HTTPMethod: "POST", HTTPURL: "https://api.example/v1/messages", HTTPStatus: 200,
		ResponseBody: `{"reply":"` + laneResponseMarker + `"}`,
	}
	for _, ev := range []client.DevEvent{started, completed} {
		if _, err := c.Emit(context.Background(), ev); err != nil {
			t.Fatalf("Emit %s: %v", ev.EventID, err)
		}
	}
	got := fake.Inbox()[before:]
	if len(got) != 2 {
		t.Fatalf("core received %d records for call %s, want 2", len(got), id)
	}
	return [][]byte{got[0].Raw, got[1].Raw}
}

// clearContentCaptureEnv drops the process-wide override for one test, so
// only dev.json decides.
func clearContentCaptureEnv(t *testing.T) {
	t.Helper()
	t.Setenv(devconfig.EnvContentCapture, "")
	os.Unsetenv(devconfig.EnvContentCapture)
}

// TestLaneContentCaptureAppliesWithoutRestart is the privacy fix for a lane
// daemon: it builds each tool's client once, at startup, and then relays for
// hours. content_capture is labelled as applying immediately, so turning it
// off with `openbox config set` must strip the bodies from the very next
// relayed event, on the same client, and turning it back on must restore
// them. Asserted on the bytes core received, not on any struct.
func TestLaneContentCaptureAppliesWithoutRestart(t *testing.T) {
	memhttptest.RequireBind(t)
	isolateHomeOnly(t)
	clearContentCaptureEnv(t)
	fake := fakecore.New(t, fakecore.Script{})
	on := true
	seedIdentityWithCapture(t, "claude-code", fake, &on)

	// Once, as the daemon does at startup; never rebuilt below.
	cc, ok := resolveProviderIdentities(nil)["claude-code"]
	if !ok {
		t.Fatal("claude-code was seeded and must resolve")
	}

	steps := []struct {
		name       string
		set        string // a config set request, or "" for none
		wantBodies bool
	}{
		{"capture on at startup", "", true},
		{"capture turned off", `{"provider":"claude-code","changes":{"content_capture":false}}`, false},
		{"capture turned back on", `{"provider":"claude-code","changes":{"content_capture":true}}`, true},
	}
	for i, s := range steps {
		if s.set != "" {
			if code, _, errb := configRun(t, s.set, "set", "--json"); code != exitOK {
				t.Fatalf("%s: config set exit %d: %s", s.name, code, errb)
			}
		}
		raws := emitRelayedCall(t, cc.Client, fake, cc.DID, fmt.Sprint(i))
		for j, raw := range raws {
			t.Logf("%s, record %d outbound bytes: %s", s.name, j, raw)
		}
		// The opening record carries the request body, the closing one the
		// response body.
		gotRequest := bytes.Contains(raws[0], []byte(laneRequestMarker))
		gotResponse := bytes.Contains(raws[1], []byte(laneResponseMarker))
		if s.wantBodies && (!gotRequest || !gotResponse) {
			t.Errorf("%s: bodies missing from the outbound bytes (request %v, response %v)", s.name, gotRequest, gotResponse)
		}
		if !s.wantBodies {
			for j, raw := range raws {
				if bytes.Contains(raw, []byte(laneRequestMarker)) || bytes.Contains(raw, []byte(laneResponseMarker)) {
					t.Errorf("%s: record %d still carries a body on the wire: %s", s.name, j, raw)
				}
			}
		}
	}
}

// A broken identity path must stop the whole send, even metadata.
func TestLaneContentCaptureResolverErrorStopsDelivery(t *testing.T) {
	memhttptest.RequireBind(t)
	isolateHomeOnly(t)
	clearContentCaptureEnv(t)
	fake := fakecore.New(t, fakecore.Script{})
	on := true
	seedIdentityWithCapture(t, "claude-code", fake, &on)

	cc, ok := resolveProviderIdentities(nil)["claude-code"]
	if !ok {
		t.Fatal("claude-code was seeded and must resolve")
	}
	t.Setenv(devconfig.EnvHome, "not-an-absolute-home")
	if _, err := devconfig.ResolveContentCaptureFor("claude-code"); err == nil {
		t.Fatal("fixture: a relative OPENBOX_HOME must make the resolver fail")
	}
	if laneContentCapture("claude-code")() {
		t.Error("a resolver error answered capture on; it must answer off")
	}

	if _, err := cc.Client.Emit(t.Context(), laneModelEvent("claude-code", cc.DID)); err == nil || fake.BootstrapHits() != 0 || len(fake.Inbox()) != 0 {
		t.Fatal("unreadable configuration permitted a send")
	}
}

// BenchmarkLaneEmit compares one relayed event sent to the fake core by a
// lane client that resolved capture once at startup (fixed) with one that
// reads the setting for every event (live). The gap is the per-event cost of
// applying the setting immediately.
func BenchmarkLaneEmit(b *testing.B) {
	memhttptest.RequireBind(b)
	b.Setenv(devconfig.EnvHome, b.TempDir())
	b.Setenv(devconfig.EnvContentCapture, "")
	os.Unsetenv(devconfig.EnvContentCapture)
	cfgPath, err := devconfig.DevConfigWritePathFor("claude-code")
	if err != nil {
		b.Fatal(err)
	}
	on := true
	if err := devconfig.WriteConfig(cfgPath, devconfig.Update{ContentCapture: &on}); err != nil {
		b.Fatal(err)
	}
	for _, mode := range []struct {
		name    string
		resolve func() bool
	}{
		{"fixed", client.FixedContentCapture(true)},
		{"live", laneContentCapture("claude-code")},
	} {
		b.Run(mode.name, func(b *testing.B) {
			fake := fakecore.New(b, fakecore.Script{})
			c, err := client.New(client.Config{
				BaseURL: fake.URL(), APIKey: fakecore.APIKey(),
				WorkloadPrivateKey: fakecore.WorkloadPrivateKey(),
				ContentCapture:     mode.resolve, MaxRetries: &zeroLaneRetries,
			})
			if err != nil {
				b.Fatal(err)
			}
			ev := client.DevEvent{
				SchemaVersion: client.SchemaVersion, EventType: client.EventTurnStarted,
				SessionID: "sess-bench", DeveloperDID: "did:aip:bench",
				Timestamp: "2026-12-02T10:00:00Z", StartedAt: "2026-12-02T10:00:00Z",
				Tool:         client.Tool{Name: "claude-code", Kind: client.ToolShell},
				ActivityType: client.ActivityTypeLLMCompletion, ProxyRequestID: "px-bench",
				Span: &client.Span{
					SemanticType: client.ActivityTypeLLMCompletion, Stage: "started",
					HTTPMethod: "POST", HTTPURL: "https://api.example/v1/messages",
					RequestBody: `{"prompt":"bench"}`,
				},
			}
			b.ResetTimer()
			for i := range b.N {
				ev.EventID = fmt.Sprintf("ev-bench-%d", i)
				if _, err := c.Emit(context.Background(), ev); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkLaneContentCaptureResolve is the per-event cost the live resolver
// adds to every relayed event: one read of the tool's dev.json (the managed
// layer is cached on its file stamp).
func BenchmarkLaneContentCaptureResolve(b *testing.B) {
	home := b.TempDir()
	b.Setenv(devconfig.EnvHome, home)
	cfgPath, err := devconfig.DevConfigWritePathFor("claude-code")
	if err != nil {
		b.Fatal(err)
	}
	on := true
	if err := devconfig.WriteConfig(cfgPath, devconfig.Update{ContentCapture: &on}); err != nil {
		b.Fatal(err)
	}
	resolve := laneContentCapture("claude-code")
	b.ResetTimer()
	for range b.N {
		if !resolve() {
			b.Fatal("capture resolved off")
		}
	}
}

// TestLaneIdentityUsesMemoryCache a lane daemon is long-lived and holds its
// workload token in memory for its whole life; it must never write to the
// same on-disk cache file a short-lived hook process reads and writes,
// because the two would race a concurrent Store/Invalidate against one file.
// Proven by absence: after a real cold Emit through the resolved client,
// this tool's on-disk cache path must not exist at all.
func TestLaneIdentityUsesMemoryCache(t *testing.T) {
	memhttptest.RequireBind(t)
	isolateHomeOnly(t)
	fake := fakecore.New(t, fakecore.Script{})
	on := true
	seedIdentityWithCapture(t, "claude-code", fake, &on)

	identities := resolveProviderIdentities(nil)
	cc, ok := identities["claude-code"]
	if !ok {
		t.Fatal("claude-code was seeded and must resolve")
	}
	emitModelCall(t, cc.Client, "claude-code", cc.DID)

	cachePath, err := devconfig.WorkloadTokenCachePathFor("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Errorf("a lane identity's token reached the on-disk cache at %s (err=%v); it must stay in memory", cachePath, err)
	}
}

// TestResolveProviderIdentitiesPassesWarnAsTheClientsLogger is the Logger-
// parity fix: without it, client.Emit's own diagnostic detail (not just the
// caller's own "delivery failed: %v" line) fell back to a discarding
// nopLogger for both lane daemons' send path. A client built with no base
// URL at all fails inside Emit before any network call, which is enough to
// prove the client's OWN logger -- not the caller's after-the-fact wrapping
// -- received something.
func TestResolveProviderIdentitiesPassesWarnAsTheClientsLogger(t *testing.T) {
	isolateHomeOnly(t)
	seedCredentials(t, "claude-code")
	// An empty BaseURL still resolves DID/APIKey/PrivateKey, but Emit's POST
	// will fail to build/dial, which is where the client's OWN Logger.Printf
	// fires.
	t.Setenv(devconfig.EnvBaseURL, "")

	var warnings []string
	identities := resolveProviderIdentities(func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})
	cc, ok := identities["claude-code"]
	if !ok {
		t.Fatal("claude-code was seeded and must resolve")
	}

	before := len(warnings)
	_, _ = cc.Client.Emit(context.Background(), client.DevEvent{
		EventID:      "ev-logger-parity",
		EventType:    client.EventTurnStarted,
		SessionID:    "sess-logger-parity",
		DeveloperDID: cc.DID,
		Timestamp:    "2026-09-23T10:00:00Z",
		Tool:         client.Tool{Name: "claude-code", Kind: client.ToolShell},
		ActivityType: client.ActivityTypeLLMCompletion,
	})
	if len(warnings) <= before {
		t.Error("the client built by resolveProviderIdentities never used the warn closure as its Logger")
	}
}

func TestLaneQueueHoldsAcrossEnrollmentChange(t *testing.T) {
	memhttptest.RequireBind(t)
	for _, tool := range []string{"claude-code", "codex", "muse"} {
		t.Run(tool, func(t *testing.T) {
			isolateHomeOnly(t)
			clearAgentEnv(t)
			root := t.TempDir()
			t.Setenv(devconfig.EnvSpoolDir, root)
			approved := fakecore.New(t, fakecore.Script{})
			other := fakecore.New(t, fakecore.Script{})
			seedIdentityWithCapture(t, tool, approved, nil)
			creds, err := devconfig.ResolveCredentialsFor(tool)
			if err != nil {
				t.Fatal(err)
			}
			warmer, err := newTokenWarmer(tool, creds)
			if err != nil {
				t.Fatal(err)
			}
			start := func() (*hookflow.LaneQueue, providerIdentity) {
				ids := resolveProviderIdentities(nil)
				q := laneQueues(ids, log.New(io.Discard, "", 0))[tool]
				if q == nil {
					t.Fatal("missing lane queue")
				}
				return q, ids[tool]
			}
			q, id := start()
			emitModelCall(t, id.Client, tool, id.DID)
			ev := laneModelEvent(tool, id.DID)
			ev.EventID = "held-event"
			if err := q.Engine.Spool.Append(ev); err != nil {
				t.Fatal(err)
			}
			hold := func(q *hookflow.LaneQueue) {
				t.Helper()
				n, err := q.Engine.Flush(t.Context(), ev.SessionID, q.Client)
				if err == nil || n != 0 || q.Dropped() != 0 || q.Engine.Spool.PendingCount(ev.SessionID) != 1 {
					t.Fatalf("queue not held: delivered=%d dropped=%d err=%v", n, q.Dropped(), err)
				}
			}
			envPath, err := devconfig.EnvFilePathFor(tool)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{devconfig.EnvAPIKeyDirect, devconfig.EnvWorkloadPrivateKey} {
				if err := devconfig.WriteEnvFile(envPath, map[string]string{key: "rotated-fixture"}); err != nil {
					t.Fatal(err)
				}
				hold(q)
				if _, err := id.Client.Emit(t.Context(), ev); err == nil {
					t.Errorf("stale client sent after %s rotation", key)
				}
				seedIdentityWithCapture(t, tool, approved, nil)
			}
			cfgPath, err := devconfig.DevConfigPathFor(tool)
			if err != nil {
				t.Fatal(err)
			}
			if err := devconfig.WriteConfig(cfgPath, devconfig.Update{AgentID: "0195c7e4-1111-7000-8000-000000000001"}); err != nil {
				t.Fatal(err)
			}
			hold(q)
			if _, err := id.Client.Emit(t.Context(), ev); err == nil {
				t.Error("stale client sent after agent rotation")
			}
			seedIdentityWithCapture(t, tool, other, nil)
			if _, err := id.Client.Emit(t.Context(), ev); err == nil {
				t.Error("warm client accepted stale identity")
			}
			if err := warmer.Warm(t.Context()); err == nil {
				t.Error("warmer bootstrapped stale identity")
			}
			hold(q)
			restarted, _ := start()
			hold(restarted)
			if approved.BootstrapHits() != 1 || len(approved.Inbox()) != 1 || other.BootstrapHits() != 0 || len(other.Inbox()) != 0 {
				t.Fatal("delivery crossed enrollment boundary")
			}
			seedIdentityWithCapture(t, tool, approved, nil)
			restored, _ := start()
			n, err := restored.Engine.Flush(t.Context(), ev.SessionID, restored.Client)
			if err != nil || n != 1 || len(approved.Inbox()) != 2 {
				t.Fatalf("restored delivery failed: n=%d err=%v", n, err)
			}
			legacy := hookflow.Spool{Dir: root}
			if err := legacy.Append(ev); err != nil {
				t.Fatal(err)
			}
			hold(restored)
			if bytes.Contains(approved.Inbox()[1].Raw, []byte("_openbox_delivery_binding")) {
				t.Error("local binding reached core")
			}
		})
	}
}
