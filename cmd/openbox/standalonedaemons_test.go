package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// seedStandaloneWithCredentials is the machine a switch from cloud leaves:
// claude-code's registered credentials are kept for a later login, and its
// dev.json says standalone.
func seedStandaloneWithCredentials(t *testing.T) {
	t.Helper()
	isolateHomeOnly(t)
	clearAgentEnv(t)
	t.Setenv(devconfig.EnvMode, "")
	seedCredentials(t, "claude-code")
	if err := devconfig.WriteConfig(seedDevConfigPath(t, "claude-code"), devconfig.Update{Mode: devconfig.ModeStandalone}); err != nil {
		t.Fatal(err)
	}
	if mode, err := devconfig.ResolveModeFor("claude-code"); err != nil || mode != devconfig.ModeStandalone {
		t.Fatalf("fixture mode = %q (%v), want standalone", mode, err)
	}
}

// clientTripwire fails the test if any server client is constructed.
func clientTripwire(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	prev := client.OnNew
	client.OnNew = func() { n.Add(1) }
	t.Cleanup(func() { client.OnNew = prev })
	return &n
}

// recordWarmers swaps the warmer constructor for one that records which tools
// it was asked for and starts nothing.
func recordWarmers(t *testing.T) *[]string {
	t.Helper()
	var started []string
	prev := newTokenWarmer
	newTokenWarmer = func(tool string, _ devconfig.Credentials) (tokenWarmer, error) {
		started = append(started, tool)
		return nil, errors.New("recorded, not started")
	}
	t.Cleanup(func() { newTokenWarmer = prev })
	return &started
}

func TestTokenWarmerSkipsAStandaloneTool(t *testing.T) {
	seedStandaloneWithCredentials(t)
	started := recordWarmers(t)
	var logs bytes.Buffer

	startTokenWarmers(context.Background(), log.New(&logs, "", 0))

	if len(*started) != 0 {
		t.Errorf("a token warmer was started for %v on a standalone install", *started)
	}
	if !strings.Contains(logs.String(), "standalone") {
		t.Errorf("skipping a standalone tool was silent: %q", logs.String())
	}
}

// TestTokenWarmerIgnoresTheModeOverrideOnARegisteredInstall the environment
// can only tighten the mode: OPENBOX_MODE=standalone does not take a
// registered cloud install out of cloud mode, so its warmer keeps running.
func TestTokenWarmerIgnoresTheModeOverrideOnARegisteredInstall(t *testing.T) {
	isolateHomeOnly(t)
	clearAgentEnv(t)
	seedCredentials(t, "claude-code")
	started := recordWarmers(t)

	startTokenWarmers(context.Background(), log.New(&bytes.Buffer{}, "", 0))
	if len(*started) != 1 || (*started)[0] != "claude-code" {
		t.Fatalf("control: a cloud install should start claude-code's warmer, started %v", *started)
	}

	*started = nil
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	startTokenWarmers(context.Background(), log.New(&bytes.Buffer{}, "", 0))
	if len(*started) != 1 || (*started)[0] != "claude-code" {
		t.Errorf("%s=standalone left cloud mode on a registered install: started %v", devconfig.EnvMode, *started)
	}
}

type countingWarmer struct{ calls atomic.Int32 }

func (w *countingWarmer) Warm(context.Context) error { w.calls.Add(1); return nil }

// A daemon resolved its warmers at startup; a tool switched to standalone
// while it runs must stop being renewed from the next tick.
func TestTokenWarmLoopStopsRenewingOnceTheToolIsStandalone(t *testing.T) {
	seedStandaloneWithCredentials(t)
	prev := tokenWarmInterval
	tokenWarmInterval = time.Millisecond
	t.Cleanup(func() { tokenWarmInterval = prev })

	w := &countingWarmer{}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	warmTokenLoop(ctx, log.New(&bytes.Buffer{}, "", 0), "claude-code", w)

	if n := w.calls.Load(); n != 0 {
		t.Errorf("the warmer renewed a standalone tool's token %d time(s)", n)
	}
}

func TestLaneIdentitiesSkipAStandaloneTool(t *testing.T) {
	seedStandaloneWithCredentials(t)
	built := clientTripwire(t)
	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	identities := resolveProviderIdentities(warn)

	if _, ok := identities["claude-code"]; ok {
		t.Error("a standalone tool resolved a lane identity, so a shared daemon would send its records")
	}
	if n := built.Load(); n != 0 {
		t.Errorf("a server client was built %d time(s) for a standalone install", n)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "standalone") {
		t.Errorf("skipping a standalone tool was silent: %q", warnings)
	}
}

// On a standalone machine the relay runs: it records and gates on this
// machine. It still builds no server client and speaks for no server.
func TestTransportStartsOnAStandaloneMachineWithNoServerClient(t *testing.T) {
	memhttptest.RequireBind(t)
	seedStandaloneWithCredentials(t)
	built := clientTripwire(t)
	// The shared fixture stubs a cert for install tests; a relay that really
	// starts mints its own CA, so the stub goes.
	if openboxHome, err := devconfig.Home(); err == nil {
		caPath, _ := transport.CAPaths(openboxHome)
		_ = os.Remove(caPath)
	}

	ctx, cancel := context.WithCancel(context.Background())
	a, _, errb := testApp(nil)
	a.transportCtx = ctx
	listening := make(chan struct{}, 1)
	a.transportReady = func(string) { listening <- struct{}{}; cancel() }

	done := make(chan int, 1)
	go func() { done <- a.runTransport([]string{"--addr", "127.0.0.1:0"}) }()
	select {
	case <-listening:
	case code := <-done:
		t.Fatalf("runTransport returned %d without listening on a standalone machine: %q", code, errb.String())
	case <-time.After(10 * time.Second):
		t.Fatal("runTransport did not start listening on a standalone machine")
	}
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("exit = %d, want %d", code, exitOK)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("runTransport did not stop")
	}
	if !strings.Contains(errb.String(), "records and gates on this machine") {
		t.Errorf("the relay does not say it is local for the standalone tools: %q", errb.String())
	}
	if n := built.Load(); n != 0 {
		t.Errorf("a server client was built %d time(s) for a standalone install", n)
	}
}
