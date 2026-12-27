package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
)

// startProvenReceiver runs the real receiver on a free port with this test
// home's key.
func startProvenReceiver(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind a loopback listener here: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	prove, save, err := telemetryProof(addr)
	if err != nil {
		t.Fatal(err)
	}
	r, err := telemetry.New(telemetry.Config{Addr: addr}, telemetry.WithListenerProof(prove), telemetry.WithLogWriter(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.StartStandalone(context.Background()); err != nil {
		t.Skipf("cannot start the receiver here: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })
	if err := save(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestTelemetryListenerTellsOurReceiverFromAStranger(t *testing.T) {
	home := isolateHome(t)
	stranger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"partialSuccess":{}}`)
	}))
	defer stranger.Close()
	strangerAddr := stranger.Listener.Addr().String()

	// A receiver from before this check left no key: that is not an alarm.
	if got := telemetryListener(strangerAddr); got != listenerUnproven {
		t.Fatalf("with no key = %v, want unproven", got)
	}
	ours := startProvenReceiver(t)
	if got := telemetryListener(ours); got != listenerOurs {
		t.Errorf("our receiver = %v, want ours", got)
	}
	if got := telemetryListener(strangerAddr); got != listenerForeign {
		t.Errorf("a stranger = %v, want foreign", got)
	}
	// A stranger that passes the challenge on to our live receiver on another port.
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, err := http.Get("http://" + ours + r.URL.RequestURI())
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		_, _ = io.Copy(w, resp.Body)
	}))
	defer relay.Close()
	if got := telemetryListener(relay.Listener.Addr().String()); got != listenerForeign {
		t.Errorf("a stranger relaying our answer = %v, want foreign", got)
	}

	// The next start keeps the key, so it never disowns a running receiver.
	path := filepath.Join(home, telemetryProofKeyFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, save, err := telemetryProof(ours); err != nil || save() != nil {
		t.Fatal("a second start failed", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("a second start replaced the key")
	}
	if fi, err := os.Stat(path); err != nil || os.PathSeparator == '/' && fi.Mode().Perm() != 0o600 {
		t.Errorf("key file = %v, %v; want 0600", fi.Mode(), err)
	}
}

// The three tools' export paths still reach the guarded receiver, and a page's
// request to it does not.
func TestTheReceiverTakesEveryToolsExportAndNoPages(t *testing.T) {
	isolateHome(t)
	addr := startProvenReceiver(t)
	post := func(path, host, origin string) int {
		req, err := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if host != "" {
			req.Host = host
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for _, path := range []string{"/v1/logs", "/v1/traces", "/v1/metrics", telemetry.MuseLogsPath, telemetry.MuseTracesPath} {
		if got := post(path, "", ""); got != http.StatusOK {
			t.Errorf("a tool's export to %s = %d, want 200", path, got)
		}
		if got := post(path, "rebound.example", ""); got != http.StatusForbidden {
			t.Errorf("a rebound name on %s = %d, want 403", path, got)
		}
		if got := post(path, "", "https://page.example"); got != http.StatusForbidden {
			t.Errorf("a page's post to %s = %d, want 403", path, got)
		}
	}
}

// aStrangerHoldsTheTelemetryPort makes every probe find a listener that is not
// ours, without touching the fixed port on this computer.
func aStrangerHoldsTheTelemetryPort(t *testing.T) {
	t.Helper()
	withReceiverListening(t, true)
	prev := telemetryListenerFn
	telemetryListenerFn = func(string) listenerOwner { return listenerForeign }
	t.Cleanup(func() { telemetryListenerFn = prev })
}

const strangerWarning = "another program is answering on 127.0.0.1:8789"

func TestReportsNameAStrangerOnTheTelemetryPort(t *testing.T) {
	installedMuse(t)
	if err := providers.WriteCodexOtel(providers.CodexConfigTOMLPath(), "http://127.0.0.1:8789/v1/logs"); err != nil {
		t.Fatal(err)
	}
	aStrangerHoldsTheTelemetryPort(t)

	a, out, errb := testApp(nil)
	if code := a.runDoctor(nil); code != exitOK && code != exitError {
		t.Fatalf("doctor exit = %d; stderr=%q", code, errb.String())
	}
	// The shared lane section, Codex's and Muse's.
	if n := strings.Count(flat(out.String()), strangerWarning); n != 3 {
		t.Errorf("doctor names the stranger %d times, want 3:\n%s", n, out)
	}
	found := false
	for _, f := range a.protectionFindings(true) {
		found = found || f.ID == "lanes.telemetry_foreign" && f.Severity == "error"
	}
	if !found {
		t.Error("no finding for the desktop app")
	}

	a, out, errb = testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("status exit = %d; stderr=%q", code, errb.String())
	}
	var v statusView
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(v.Lanes, func(l statusLane) bool { return l.Lane == "telemetry" && l.Foreign && !l.Up }) {
		t.Errorf("lanes = %+v, want telemetry foreign and not up", v.Lanes)
	}
	if !slices.ContainsFunc(v.HealthReasons, func(r statusHealthReason) bool { return r.Code == "lane.telemetry.foreign" }) {
		t.Errorf("health reasons = %+v", v.HealthReasons)
	}
}

// The readiness wait is a bare connect, which a stranger answers too. No tool is
// pointed at it.
func TestSetupNeverPointsAToolAtAStranger(t *testing.T) {
	skipUnlessSupervised(t)
	h := newLaneHarness(t)
	aStrangerHoldsTheTelemetryPort(t)
	portOccupied = func(string) (bool, string) { return false, "" } // it arrives after the first probe
	a, _, _ := testApp(map[string]string{"HOME": h.home})
	_, err := a.setupTelemetry(h.home, "127.0.0.1:18789", false)
	if err == nil || !strings.Contains(err.Error(), "another program is answering on 127.0.0.1:18789") {
		t.Fatalf("err = %v", err)
	}
	if raw, _ := os.ReadFile(claudeSettingsPath(h.home)); strings.Contains(string(raw), "18789") {
		t.Errorf("the tool was pointed at the stranger: %s", raw)
	}
}

func TestUninstallRemovesTheListenerKey(t *testing.T) {
	home := isolateHome(t)
	if _, save, err := telemetryProof("127.0.0.1:18789"); err != nil || save() != nil {
		t.Fatal("no key to remove", err)
	}
	a, _, _ := testApp(nil)
	a.purgeLaneData(home, true, false)
	if fileExists(filepath.Join(home, telemetryProofKeyFile)) {
		t.Error("the listener key outlived the receiver")
	}
}

// An older OpenBox service still holds the port, so this receiver cannot start.
// It must not leave a key behind: the older service cannot answer for it and
// would be reported as another program.
func TestAReceiverThatCannotStartLeavesNoKey(t *testing.T) {
	home := isolateHome(t)
	older := httptest.NewServer(http.NotFoundHandler())
	defer older.Close()
	addr := older.Listener.Addr().String()

	a, _, _ := testApp(nil)
	if code := a.runTelemetry([]string{"--addr", addr}); code == exitOK {
		t.Fatal("the receiver started on a port that is taken")
	}
	if fileExists(filepath.Join(home, telemetryProofKeyFile)) {
		t.Error("a receiver that never held the port left a key")
	}
	if got := telemetryListener(addr); got != listenerUnproven {
		t.Errorf("the older service = %v, want unproven", got)
	}
}

func TestTheRunningReceiverProvesItself(t *testing.T) {
	isolateHome(t)
	addr := freeLoopbackAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, done := make(chan struct{}), make(chan int, 1)
	a, _, errb := testApp(nil)
	a.telemetryCtx = ctx
	a.telemetryReady = func(string) { close(ready) }
	go func() { done <- a.runTelemetry([]string{"--addr", addr}) }()
	select {
	case <-ready:
	case code := <-done:
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if got := telemetryListener(addr); got != listenerOurs {
		t.Errorf("the running receiver = %v, want ours", got)
	}
	cancel()
	<-done
}
