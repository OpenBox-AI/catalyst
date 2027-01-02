package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func priceFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "finops", "testdata", "llm-prices-historical.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// pricesHome is an enabled FinOps ledger in a fresh OPENBOX_HOME.
func pricesHome(t *testing.T) (string, *finops.Store) {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvFinopsPriceUpdates, "")
	store, err := finops.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	on := true
	if _, err = store.Configure(finops.SettingsRequest{OperationID: "enable", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	return home, store
}

type priceServer struct {
	*httptest.Server
	hits atomic.Int32
}

func servePrices(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *priceServer {
	t.Helper()
	s := &priceServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestPriceRefreshGate(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		checked time.Time
		never   bool
		updates bool
		due     bool
	}{
		{"never checked", time.Time{}, true, true, true},
		{"checked 25h ago", now.Add(-25 * time.Hour), false, true, true},
		{"checked 23h ago", now.Add(-23 * time.Hour), false, true, false},
		{"updates off", now.Add(-25 * time.Hour), false, false, false},
		{"clock went backwards", now.Add(time.Hour), false, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := refreshDue(c.checked, c.never, now, nil, func() bool { return c.updates }); got != c.due {
				t.Fatalf("due=%v, want %v", got, c.due)
			}
		})
	}
	called := false
	refreshDue(now.Add(-time.Hour), false, now, nil, func() bool { called = true; return true })
	if called {
		t.Fatal("a hook resolved settings although the last check was recent")
	}
}

func TestPriceRefreshRespectsOptOut(t *testing.T) {
	home, _ := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
	t.Setenv(envFinopsPricesURL, srv.URL)
	t.Setenv(devconfig.EnvFinopsPriceUpdates, "0")
	if priceRefreshDue(home, time.Now(), nil) {
		t.Fatal("refresh due with updates turned off by env")
	}
	t.Setenv(devconfig.EnvFinopsPriceUpdates, "")
	if err := devconfig.SetFinopsPriceUpdates(false); err != nil {
		t.Fatal(err)
	}
	if priceRefreshDue(home, time.Now(), nil) {
		t.Fatal("refresh due with updates turned off by config")
	}
	if srv.hits.Load() != 0 {
		t.Fatalf("%d requests with updates off", srv.hits.Load())
	}
}

func TestPriceRefreshStoresListAndHonoursETag(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if ua := r.Header.Get("User-Agent"); ua != "openbox-cli" {
			t.Errorf("User-Agent %q identifies more than the client", ua)
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(priceFixture(t))
	})
	now := time.Now().UTC()
	got, err := refreshPrices(context.Background(), store, home, srv.URL, now)
	if err != nil || !got.Stored || !strings.HasPrefix(got.Version, "llm-prices-") || got.Rows == 0 {
		t.Fatalf("first refresh: %+v %v", got, err)
	}
	again, err := refreshPrices(context.Background(), store, home, srv.URL, now.Add(25*time.Hour))
	if err != nil || again.Stored || again.Version != got.Version {
		t.Fatalf("304 refresh: %+v %v", again, err)
	}
	if st := loadPricesState(home); !st.CheckedAt.Equal(now.Add(25*time.Hour)) || st.LastError != "" {
		t.Fatalf("check not recorded: %+v", st)
	}
}

// A list an older parser read is downloaded and read again, though it did not change.
func TestANewerParserReadsAnUnchangedListAgain(t *testing.T) {
	home, store := pricesHome(t)
	body, tagged := priceFixture(t), 0
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			tagged++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(body)
	})
	now := time.Now().UTC()
	refresh := func() {
		t.Helper()
		if _, err := refreshPrices(t.Context(), store, home, srv.URL, now); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	st := loadPricesState(home)
	st.Parser--
	if err := savePricesState(home, st); err != nil {
		t.Fatal(err)
	}
	refresh()
	if tagged != 0 {
		t.Fatal("the older parser's tag was sent")
	}
	refresh()
	if tagged != 1 {
		t.Fatal("the tag was not used once the list had been read again")
	}
}

func TestFetchFailureKeepsLastGoodSnapshot(t *testing.T) {
	failures := map[string]func(w http.ResponseWriter, r *http.Request){
		"server error": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"oversize": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(make([]byte, finops.MaxPriceListBytes+10))
		},
		"not json": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"timeout":  func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) },
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			home, store := pricesHome(t)
			good := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
			first, err := refreshPrices(context.Background(), store, home, good.URL, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			bad := servePrices(t, fail)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if _, err := refreshPrices(ctx, store, home, bad.URL, time.Now().Add(25*time.Hour)); err == nil {
				t.Fatal("a failed download reported success")
			}
			after, err := store.PriceListInUse()
			if err != nil || after.Version != first.Version {
				t.Fatalf("the last good list was replaced: %+v %v", after, err)
			}
			if st := loadPricesState(home); st.LastError == "" {
				t.Fatal("the failure was not recorded for rates show")
			}
		})
	}
}

func TestConcurrentAutoRefreshFetchesOnce(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write(priceFixture(t))
	})
	t.Setenv(envFinopsPricesURL, srv.URL)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); autoRefreshPrices(store, home) }()
	}
	wg.Wait()
	if n := srv.hits.Load(); n != 1 {
		t.Fatalf("%d downloads, want 1", n)
	}
}

func TestPriceListURLOverride(t *testing.T) {
	for url, ok := range map[string]bool{
		"":                                   true,
		"https://mirror.example/prices.json": true,
		"http://127.0.0.1:8080/p.json":       true,
		"http://localhost:8080/p.json":       true,
		"http://example.com/p.json":          false,
		"ftp://127.0.0.1/p.json":             false,
	} {
		t.Setenv(envFinopsPricesURL, url)
		got, err := priceListURL()
		if (err == nil) != ok {
			t.Fatalf("%q: err=%v", url, err)
		}
		if url == "" && got != finops.LLMPricesSource {
			t.Fatalf("default URL is %q", got)
		}
	}
}

func runRates(t *testing.T, args ...string) (map[string]any, int) {
	t.Helper()
	a, out, _ := testApp(nil)
	code := a.run(append([]string{"finops", "rates"}, args...))
	var doc map[string]any
	_ = json.Unmarshal(out.Bytes(), &doc)
	return doc, code
}

func TestRatesImportAndShow(t *testing.T) {
	home, _ := pricesHome(t)
	file := filepath.Join(home, "prices.json")
	if err := os.WriteFile(file, priceFixture(t), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, code := runRates(t, "import", file, "--json")
	if code != exitOK || doc["kind"] != "rates" || doc["data"].(map[string]any)["stored"] != true {
		t.Fatalf("import: %d %v", code, doc)
	}
	doc, code = runRates(t, "import", file, "--json")
	if code != exitOK || doc["data"].(map[string]any)["stored"] != false {
		t.Fatalf("re-import: %d %v", code, doc)
	}
	older := filepath.Join(home, "older.json")
	body := strings.Replace(string(priceFixture(t)), `"input": 4, "output": 20`, `"input": 3, "output": 20`, 1)
	if err := os.WriteFile(older, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(older, past, past); err != nil {
		t.Fatal(err)
	}
	if _, code = runRates(t, "import", older, "--json"); code == exitOK {
		t.Fatal("an older file replaced the price list in use")
	}
	doc, code = runRates(t, "show", "--json")
	data, _ := doc["data"].(map[string]any)
	if code != exitOK || !strings.HasPrefix(data["version"].(string), "llm-prices-") || data["updates"] != true {
		t.Fatalf("show: %d %v", code, doc)
	}
	for _, bad := range [][]string{{"show"}, {"import", "--json"}, {"fetch", "extra", "--json"}, {"nope", "--json"}} {
		if _, code := runRates(t, bad...); code == exitOK {
			t.Fatalf("accepted %v", bad)
		}
	}
}

type failingPriceStore struct{ priceStore }

func (failingPriceStore) AddPriceList([]finops.Rate) (bool, int, error) {
	return false, 0, finops.ErrBusy
}

func TestBusyStoreWriteIsRetriedOnTheNextHook(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
	now := time.Now()
	if _, err := refreshPrices(context.Background(), failingPriceStore{store}, home, srv.URL, now); !errors.Is(err, finops.ErrBusy) {
		t.Fatalf("store failure not reported: %v", err)
	}
	if !priceRefreshDue(home, now, nil) {
		t.Fatal("a store-side failure postponed the next check by a day")
	}
	if st := loadPricesState(home); st.LastError == "" {
		t.Fatal("the store failure was not recorded for rates show")
	}
}

func TestConfigTurnsPriceUpdatesOff(t *testing.T) {
	home, _ := pricesHome(t)
	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(`{"changes":{"finops_price_updates":false}}`)
	if code := a.run([]string{"config", "set", "--json"}); code != exitOK {
		t.Fatalf("config set: %d %s %s", code, out.String(), errb.String())
	}
	if on, source, err := devconfig.FinopsPriceUpdates(); on || source != "user" || err != nil {
		t.Fatalf("setting not saved: on=%v source=%s err=%v", on, source, err)
	}
	if priceRefreshDue(home, time.Now(), nil) {
		t.Fatal("refresh still due after config set false")
	}
	if v := finopsPriceUpdatesValue(); v.Value != false || v.Source != "user" {
		t.Fatalf("config get shows %+v", v)
	}
	t.Setenv(devconfig.EnvFinopsPriceUpdates, "1")
	if v := finopsPriceUpdatesValue(); v.Value != true || v.Source != "env" || v.Reason != devconfig.EnvFinopsPriceUpdates {
		t.Fatalf("env override not shown: %+v", v)
	}
}

func TestImportClearsTheDownloadTag(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(priceFixture(t))
	})
	if _, err := refreshPrices(context.Background(), store, home, srv.URL, time.Now()); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, "saved.json")
	body := strings.Replace(string(priceFixture(t)), `"input": 4, "output": 20`, `"input": 3, "output": 20`, 1)
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := importPriceList(store, home, file); err != nil {
		t.Fatal(err)
	}
	if st := loadPricesState(home); st.ETag != "" {
		t.Fatalf("an import kept the download tag %q, so the next download would be skipped", st.ETag)
	}
}

type unreadablePriceStore struct{ priceStore }

func (unreadablePriceStore) PriceListInUse() (finops.PriceListReport, error) {
	return finops.PriceListReport{}, finops.ErrBusy
}

func TestBusyStoreReadIsRetriedOnTheNextHook(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
	now := time.Now()
	if _, err := refreshPrices(context.Background(), unreadablePriceStore{store}, home, srv.URL, now); !errors.Is(err, finops.ErrBusy) {
		t.Fatalf("store failure not reported: %v", err)
	}
	if !priceRefreshDue(home, now, nil) || srv.hits.Load() != 0 {
		t.Fatalf("due=%v hits=%d after an unreadable store", priceRefreshDue(home, now, nil), srv.hits.Load())
	}
}

func TestRedirectToPlainHTTPIsRefused(t *testing.T) {
	home, store := pricesHome(t)
	target := "http://example.invalid/prices.json"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, http.StatusFound)
	}))
	defer srv.Close()
	defer swapPriceTransport(srv.Client().Transport)()
	if _, err := refreshPrices(context.Background(), store, home, srv.URL, time.Now()); err == nil {
		t.Fatal("followed a redirect to plain http")
	}
	if st := loadPricesState(home); st.LastError != "redirect_refused" {
		t.Fatalf("last error %q, want redirect_refused", st.LastError)
	}
}

func TestLastErrorIsACodeNotTheRequest(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	if _, err := refreshPrices(context.Background(), store, home, srv.URL+"/p.json?token=private-value", time.Now()); err == nil {
		t.Fatal("a 500 reported success")
	}
	if st := loadPricesState(home); st.LastError != "http_500" {
		t.Fatalf("last error %q, want http_500", st.LastError)
	}
	doc, _ := runRates(t, "show", "--json")
	if raw, _ := json.Marshal(doc); strings.Contains(string(raw), "private-value") || strings.Contains(string(raw), home) {
		t.Fatalf("rates show leaks request or path detail: %s", raw)
	}
}

// swapPriceTransport points downloads at a test server's transport.
func swapPriceTransport(rt http.RoundTripper) func() {
	old := priceTransport
	priceTransport = rt
	return func() { priceTransport = old }
}

// TestPricesWalkthrough is the end-to-end demonstration, through the CLI
// commands the desktop app runs: usage priced before a download keeps its
// cost, unpriced usage gains one, and new usage takes the downloaded price.
// Run it with -v to read the steps.
func TestPricesWalkthrough(t *testing.T) {
	_, store := pricesHome(t)
	status, err := store.Status()
	if err != nil {
		t.Fatal(err)
	}
	record := func(id, model string) {
		t.Helper()
		now := time.Now().UTC()
		o := finops.Observation{ID: id, Epoch: status.Epoch, Provider: "claude-code", Project: "demo", SessionID: "demo-session", SourceID: "demo",
			CanonicalID: id, Lane: "hook", Granularity: "call", Model: model, Purpose: "coding", SourceTime: now, ObservedAt: now,
			Raw: finops.Tokens{Input: finops.Ptr(1000), Output: finops.Ptr(200), CacheRead: finops.Ptr(0), CacheWrite: finops.Ptr(0)}, CacheSemantics: "separate", Evidence: "demo"}
		if err := store.Record(o); err != nil {
			t.Fatal(err)
		}
	}
	item := func(title string, ids ...string) string {
		t.Helper()
		cur, _ := store.Status()
		r, err := store.Mutate(finops.Mutation{OperationID: "demo-" + ids[0], Epoch: cur.Epoch, ExpectedRevision: cur.Revision, Action: "create", Project: "demo", Title: &title, ObservationIDs: ids})
		if err != nil {
			t.Fatal(err)
		}
		return r.WorkItemID
	}
	type line struct {
		model, version string
		nanos          int64
	}
	receipt := func(itemID string) map[string]line {
		t.Helper()
		a, out, errb := testApp(nil)
		a.stdin = strings.NewReader(`{"work_item_id":"` + itemID + `"}`)
		if code := a.run([]string{"finops", "receipt", "--query-stdin", "--json"}); code != exitOK {
			t.Fatalf("receipt: %s %s", out.String(), errb.String())
		}
		var doc struct {
			Data finops.Receipt `json:"data"`
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		lines := map[string]line{}
		for _, u := range doc.Data.Units {
			l := line{model: u.Model, version: "unpriced"}
			if u.Estimate != nil {
				l.version, l.nanos = u.Estimate.RateVersion, u.Estimate.Nanos
			}
			lines[u.ID] = l
			t.Logf("    %-14s %-16s $%.4f  %s", u.ID, l.model, float64(l.nanos)/1e9, l.version)
		}
		return lines
	}
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) {
		// Haiku is renamed to a model the packaged snapshot does not list.
		body := strings.Replace(string(priceFixture(t)), `"input": 4, "output": 20`, `"input": 3, "output": 20`, 1)
		body = strings.Replace(body, `"claude-haiku-5.5"`, `"claude-haiku-9.9"`, 1)
		_, _ = w.Write([]byte(strings.Replace(body, `"claude-haiku-5.5-100k"`, `"claude-haiku-9.9-100k"`, 1)))
	})
	t.Setenv(envFinopsPricesURL, srv.URL)

	t.Log("1. Two calls recorded before any download: Opus 5.5 (packaged price) and a Haiku the packaged snapshot lacks.")
	record("earlier-opus", "claude-opus-5-5")
	record("earlier-haiku", "claude-haiku-9-9")
	earlier := item("Earlier work", "earlier-opus", "earlier-haiku")
	before := receipt(earlier)

	t.Log("2. `openbox finops rates fetch` downloads a list that prices Opus 5.5 input at $3/M instead of $4/M.")
	doc, code := runRates(t, "fetch", "--json")
	data, _ := doc["data"].(map[string]any)
	if code != exitOK || data["stored"] != true || data["priced"] != float64(1) {
		t.Fatalf("fetch: %d %v", code, doc)
	}
	t.Logf("    stored=%v priced=%v version=%v", data["stored"], data["priced"], data["version"])

	t.Log("3. The earlier receipt again: the Opus cost is unchanged; only the unpriced Haiku call gained a price.")
	after := receipt(earlier)
	if after["earlier-opus"] != before["earlier-opus"] || !strings.HasPrefix(before["earlier-opus"].version, "llm-prices-20261127-") {
		t.Fatalf("a stored cost changed: %+v -> %+v", before["earlier-opus"], after["earlier-opus"])
	}
	if before["earlier-haiku"].version != "unpriced" || after["earlier-haiku"].version != data["version"] {
		t.Fatalf("haiku: %+v -> %+v", before["earlier-haiku"], after["earlier-haiku"])
	}

	t.Log("4. A new Opus call is priced with the downloaded list.")
	record("later-opus", "claude-opus-5-5")
	later := receipt(item("Later work", "later-opus"))
	if l := later["later-opus"]; l.version != data["version"] || l.nanos != 1000*3000+200*20000 || before["earlier-opus"].nanos != 1000*4000+200*20000 {
		t.Fatalf("new usage: %+v (earlier %+v)", l, before["earlier-opus"])
	}

	t.Log("5. Fetching again stores nothing: the prices did not change.")
	doc, code = runRates(t, "fetch", "--json")
	if data, _ := doc["data"].(map[string]any); code != exitOK || data["stored"] != false {
		t.Fatalf("second fetch: %d %v", code, doc)
	}
	t.Log("    stored=false")
}

type fullPriceStore struct{ priceStore }

func (fullPriceStore) AddPriceList([]finops.Rate) (bool, int, error) {
	return false, 0, finops.ErrCapacity
}

// Only a busy ledger is retried on the next hook; a failure that would repeat
// on every try waits a day like an outage, or each hook would download again.
func TestRepeatingStoreFailureWaitsADay(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
	now := time.Now()
	if _, err := refreshPrices(context.Background(), fullPriceStore{store}, home, srv.URL, now); !errors.Is(err, finops.ErrCapacity) {
		t.Fatalf("store failure not reported: %v", err)
	}
	if priceRefreshDue(home, now, nil) {
		t.Fatal("a repeating store failure made the next hook download again")
	}
}

func TestRedirectFromRemoteToLoopbackIsRefused(t *testing.T) {
	home, store := pricesHome(t)
	local := servePrices(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, local.URL+"/admin", http.StatusFound)
	}))
	defer remote.Close()
	defer swapPriceTransport(remote.Client().Transport)()
	if _, err := refreshPrices(context.Background(), store, home, remote.URL, time.Now()); err == nil {
		t.Fatal("an https origin redirected the download to plain http on this machine")
	}
	if n := local.hits.Load(); n != 0 {
		t.Fatalf("the local service received %d requests", n)
	}
}

func TestImportWaitsForARunningDownload(t *testing.T) {
	home, store := pricesHome(t)
	release, ok, err := store.TryWorkerLease("prices")
	if err != nil || !ok {
		t.Fatal("could not hold the download lease", err)
	}
	defer release()
	file := filepath.Join(home, "prices.json")
	if err := os.WriteFile(file, priceFixture(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, code := runRates(t, "import", file, "--json"); code == exitOK {
		t.Fatal("an import ran while a download held the price list")
	}
}

func TestPriceGateRetriesHourlyWithoutAList(t *testing.T) {
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	on := func() bool { return true }
	cases := []struct {
		name    string
		checked time.Time
		listed  func() bool
		due     bool
	}{
		{"no list, checked 2h ago", now.Add(-2 * time.Hour), func() bool { return false }, true},
		{"no list, checked 30m ago", now.Add(-30 * time.Minute), func() bool { return false }, false},
		{"list, checked 2h ago", now.Add(-2 * time.Hour), func() bool { return true }, false},
		{"hook gate, checked 2h ago", now.Add(-2 * time.Hour), nil, false},
		{"hook gate, checked 25h ago", now.Add(-25 * time.Hour), nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := refreshDue(c.checked, false, now, c.listed, on); got != c.due {
				t.Fatalf("due=%v, want %v", got, c.due)
			}
		})
	}
	asked := false
	refreshDue(now.Add(-30*time.Minute), false, now, func() bool { asked = true; return false }, on)
	refreshDue(now.Add(-25*time.Hour), false, now, func() bool { asked = true; return false }, on)
	if asked {
		t.Fatal("the ledger was asked for its list outside the hour-to-day window")
	}
}

// stampPriceCheck records a check made ago, with the tag of the list an
// earlier ledger downloaded.
func stampPriceCheck(t *testing.T, home string, ago time.Duration) {
	t.Helper()
	if err := savePricesState(home, pricesState{CheckedAt: time.Now().UTC().Add(-ago), ETag: `"v1"`}); err != nil {
		t.Fatal(err)
	}
}

// A new or cleared ledger inherits the check an earlier ledger made, and
// still downloads within the hour, without the earlier ledger's tag.
func TestNewLedgerDownloadsWithinAnHour(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != "" {
			t.Errorf("a ledger with no list sent If-None-Match %q", r.Header.Get("If-None-Match"))
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(priceFixture(t))
	})
	t.Setenv(envFinopsPricesURL, srv.URL)
	stampPriceCheck(t, home, 30*time.Minute)
	autoRefreshPrices(store, home)
	if n := srv.hits.Load(); n != 0 {
		t.Fatalf("%d downloads within the hour", n)
	}
	stampPriceCheck(t, home, time.Hour+time.Minute)
	autoRefreshPrices(store, home)
	inUse, err := store.PriceListInUse()
	if n := srv.hits.Load(); n != 1 || err != nil || inUse.Version == "" || inUse.Rows == 0 {
		t.Fatalf("downloads=%d list=%+v err=%v", n, inUse, err)
	}
	// Once the ledger holds a list, the daily rule is back.
	stampPriceCheck(t, home, time.Hour+time.Minute)
	autoRefreshPrices(store, home)
	if n := srv.hits.Load(); n != 1 {
		t.Fatalf("%d downloads an hour after a stored list, want 1", n)
	}
}

func TestFailingDownloadWithoutAListRetriesHourly(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	t.Setenv(envFinopsPricesURL, srv.URL)
	stampPriceCheck(t, home, 2*time.Hour)
	for range 5 {
		autoRefreshPrices(store, home)
	}
	if n, st := srv.hits.Load(), loadPricesState(home); n != 1 || st.LastError != "http_500" {
		t.Fatalf("first hour: downloads=%d state=%+v", n, st)
	}
	stampPriceCheck(t, home, time.Hour+time.Minute)
	for range 5 {
		autoRefreshPrices(store, home)
	}
	if n := srv.hits.Load(); n != 2 {
		t.Fatalf("%d downloads over two hours of failures, want 2", n)
	}
}

// busyPriceStore holds no list and is busy when asked to store one.
type busyPriceStore struct{}

func (busyPriceStore) AddPriceList([]finops.Rate) (bool, int, error) { return false, 0, finops.ErrBusy }
func (busyPriceStore) PriceListInUse() (finops.PriceListReport, error) {
	return finops.PriceListReport{}, nil
}

// A busy ledger is retried on the next hook, but a second download in a row
// it is too busy to store keeps the stamp, so with the hourly retry a ledger
// kept busy still costs at most one extra request an hour.
func TestRepeatedBusyStoreKeepsTheHourlyStamp(t *testing.T) {
	home, _ := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
	stampPriceCheck(t, home, 2*time.Hour)
	noList := func() bool { return false }
	now := time.Now().UTC()
	if _, err := refreshPrices(context.Background(), busyPriceStore{}, home, srv.URL, now); !errors.Is(err, finops.ErrBusy) {
		t.Fatalf("err=%v, want busy", err)
	}
	if !priceRefreshDue(home, now, noList) {
		t.Fatal("the first busy attempt was not retried on the next hook")
	}
	if _, err := refreshPrices(context.Background(), busyPriceStore{}, home, srv.URL, now.Add(time.Second)); !errors.Is(err, finops.ErrBusy) {
		t.Fatalf("err=%v, want busy", err)
	}
	if st := loadPricesState(home); priceRefreshDue(home, now.Add(time.Minute), noList) || st.LastError != "store_busy" || srv.hits.Load() != 2 {
		t.Fatalf("a second busy attempt rewound the stamp: %+v, downloads %d", st, srv.hits.Load())
	}
}

func TestPriceUpdatesOffStopsTheHourlyRetry(t *testing.T) {
	home, store := pricesHome(t)
	srv := servePrices(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(priceFixture(t)) })
	t.Setenv(envFinopsPricesURL, srv.URL)
	t.Setenv(devconfig.EnvFinopsPriceUpdates, "0")
	stampPriceCheck(t, home, 2*time.Hour)
	autoRefreshPrices(store, home)
	if n := srv.hits.Load(); n != 0 {
		t.Fatalf("%d downloads with price updates off", n)
	}
}
