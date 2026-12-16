package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// priceModes are the ways a machine can be set up: connected, standalone by
// the environment, and one installed tool configured standalone.
var priceModes = map[string]func(t *testing.T){
	"connected":                 func(*testing.T) {},
	"standalone by environment": func(t *testing.T) { t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone) },
	"standalone tool":           writeStandaloneToolConfig,
}

// writeStandaloneToolConfig installs one tool in standalone mode through its
// own config file rather than the environment.
func writeStandaloneToolConfig(t *testing.T) {
	t.Helper()
	path, err := devconfig.DevConfigPathFor(provider.Supported()[0])
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(devconfig.DevConfig{Mode: devconfig.ModeStandalone})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if mode, err := devconfig.ResolveModeFor(provider.Supported()[0]); err != nil || mode != devconfig.ModeStandalone {
		t.Fatalf("tool not standalone: mode=%q err=%v", mode, err)
	}
}

// The daily price download runs in every mode with default settings, and
// still at most once a day.
func TestDailyPriceDownloadRunsInEveryMode(t *testing.T) {
	for name, setMode := range priceModes {
		t.Run(name, func(t *testing.T) {
			home, store := pricesHome(t)
			srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
			t.Setenv(envFinopsPricesURL, srv.URL)
			setMode(t)
			if !priceRefreshDue(home, time.Now(), nil) {
				t.Fatal("the daily price download is not due with default settings")
			}
			// Exercise a real busy ledger before allowing the next worker attempt.
			lock := flock.New(filepath.Join(home, "finops", "writer.lock"))
			if err := lock.Lock(); err != nil {
				t.Fatal(err)
			}
			autoRefreshPrices(store, home)
			if err := lock.Unlock(); err != nil {
				t.Fatal(err)
			}
			if n, st := srv.hits.Load(), loadPricesState(home); n != 0 || st.LastError != "store_busy" || !priceRefreshDue(home, time.Now(), nil) {
				t.Fatalf("busy ledger: downloads=%d state=%+v due=%v", n, st, priceRefreshDue(home, time.Now(), nil))
			}
			// A best-effort worker may yield before HTTP if its store lock budget
			// expires. Retry exactly that documented case, as the next hook does.
			deadline := time.Now().Add(5 * time.Second)
			for {
				autoRefreshPrices(store, home)
				if srv.hits.Load() != 0 || loadPricesState(home).LastError != "store_busy" {
					break
				}
				if !priceRefreshDue(home, time.Now(), nil) {
					t.Fatal("a busy store suppressed the next daily refresh attempt")
				}
				if time.Now().After(deadline) {
					t.Fatal("store remained busy before the price download")
				}
			}
			if n := srv.hits.Load(); n != 1 {
				t.Fatalf("%d downloads, want 1; refresh state: %+v", n, loadPricesState(home))
			}
			inUse, err := store.PriceListInUse()
			if err != nil || inUse.Version == "" {
				t.Fatalf("no price list stored: %+v %v", inUse, err)
			}
			autoRefreshPrices(store, home)
			if n := srv.hits.Load(); n != 1 {
				t.Fatalf("%d downloads within a day, want 1", n)
			}
			if !priceRefreshDue(home, time.Now().Add(priceRefreshInterval+time.Minute), nil) {
				t.Fatal("the download is not due again a day later")
			}
		})
	}
}

// Turning price updates off, by config or by environment, stops the daily
// download in every mode.
func TestPriceUpdatesOffStopsTheDownloadInEveryMode(t *testing.T) {
	optOuts := map[string]func(t *testing.T){
		"config": func(t *testing.T) {
			if err := devconfig.SetFinopsPriceUpdates(false); err != nil {
				t.Fatal(err)
			}
		},
		"environment": func(t *testing.T) { t.Setenv(devconfig.EnvFinopsPriceUpdates, "0") },
	}
	for modeName, setMode := range priceModes {
		for optName, optOut := range optOuts {
			t.Run(modeName+", off by "+optName, func(t *testing.T) {
				home, store := pricesHome(t)
				srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
				t.Setenv(envFinopsPricesURL, srv.URL)
				setMode(t)
				optOut(t)
				if priceRefreshDue(home, time.Now(), nil) {
					t.Fatal("the daily download is due with price updates off")
				}
				autoRefreshPrices(store, home)
				if n := srv.hits.Load(); n != 0 {
					t.Fatalf("%d downloads with price updates off", n)
				}
			})
		}
	}
}

// A busy ledger reports store_busy however deeply the busy error is wrapped.
func TestWrappedBusyStoreReportsStoreBusy(t *testing.T) {
	for name, err := range map[string]error{
		"store lock":    fmt.Errorf("%w: %w", finops.ErrUnavailable, finops.ErrBusy),
		"wrapped again": fmt.Errorf("add price list: %w", fmt.Errorf("%w: %w", finops.ErrUnavailable, finops.ErrBusy)),
		"lease held":    errors.Join(finops.ErrBusy, errors.New("a price list download is already running")),
	} {
		if got := priceErrorCode(err); got != "store_busy" {
			t.Errorf("%s: code %q, want store_busy", name, got)
		}
	}
	if got := priceErrorCode(fmt.Errorf("%w: lock acquisition failed", finops.ErrUnavailable)); got != "store_unavailable" {
		t.Errorf("an unavailable store reported %q, want store_unavailable", got)
	}
}
