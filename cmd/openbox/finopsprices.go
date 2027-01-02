package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// `openbox finops rates show|fetch|import` keeps the public LLM price list
// FinOps estimates new usage with. A downloaded list only prices usage that
// has no estimate yet; an estimate, once made, never changes.

// envFinopsPricesURL points the download at a mirror or a local test server.
const envFinopsPricesURL = "OPENBOX_FINOPS_PRICES_URL"

// pricesStateFile remembers the last check between runs. Its modification
// time is the check time, so the gate a hook runs is a single stat.
const pricesStateFile = "finops-prices-state.json"

const (
	priceRefreshInterval = 24 * time.Hour
	// priceRetryInterval is how soon a ledger that holds no downloaded list
	// checks again. The check stamp outlives the ledger, so without it a new
	// or cleared ledger would keep the packaged prices for up to a day after
	// a check an earlier ledger made; and while downloads fail it is still at
	// most one request an hour.
	priceRetryInterval = time.Hour
	priceFetchTimeout  = 10 * time.Second
	priceUserAgent     = "openbox-cli" // no version, user, organisation or machine
)

type pricesState struct {
	CheckedAt time.Time `json:"checked_at,omitzero"`
	ETag      string    `json:"etag,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	// Parser is the finops.PriceListParser that read the list ETag names.
	Parser int `json:"parser,omitempty"`
}

var (
	errPriceListTooLarge = errors.New("price list too large")
	errPriceRedirect     = errors.New("price list redirect refused")
	// priceTransport is nil (the default transport, which honours the
	// system proxy settings) outside tests.
	priceTransport http.RoundTripper
)

type priceHTTPError int

func (e priceHTTPError) Error() string { return fmt.Sprintf("download price list: HTTP %d", int(e)) }

// priceErrorCode is what `rates show` reports for a failed check: a code,
// never the error text, which can carry the request URL or a local path.
func priceErrorCode(err error) string {
	var status priceHTTPError
	var timeout interface{ Timeout() bool }
	switch {
	case errors.As(err, &status):
		return fmt.Sprintf("http_%d", int(status))
	case errors.Is(err, errPriceRedirect):
		return "redirect_refused"
	case errors.Is(err, errPriceListTooLarge):
		return "too_large"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.Is(err, finops.ErrBusy):
		return "store_busy"
	case errors.Is(err, finops.ErrInvalid):
		return "invalid_price_list"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return "network"
	}
	return "store_unavailable"
}

type priceStore interface {
	AddPriceList([]finops.Rate) (bool, int, error)
	PriceListInUse() (finops.PriceListReport, error)
}

func pricesStatePath(home string) string { return filepath.Join(home, pricesStateFile) }

func loadPricesState(home string) pricesState {
	var st pricesState
	if raw, err := devconfig.ReadRegular(pricesStatePath(home), 4<<10); err == nil {
		_ = json.Unmarshal(raw, &st)
	}
	return st
}

// savePricesState writes st and stamps the file with its check time; a zero
// check time stamps the epoch, which reads as due.
func savePricesState(home string, st pricesState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	path := pricesStatePath(home)
	if err = atomicfile.Write(path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	stamp := st.CheckedAt
	if stamp.IsZero() {
		stamp = time.Unix(0, 0)
	}
	return os.Chtimes(path, stamp, stamp)
}

// refreshDue decides from the last check whether to look further: a day
// after it, or an hour after it while listed reports that the ledger holds no
// downloaded list. listed is asked only inside that window, and nil means
// "assume a list", which leaves the daily rule. The download runs in every
// mode, standalone included; only the price-updates setting turns it off.
func refreshDue(checked time.Time, never bool, now time.Time, listed, updates func() bool) bool {
	if !never {
		age := now.Sub(checked)
		if age < priceRetryInterval || age < priceRefreshInterval && (listed == nil || listed()) {
			return false
		}
	}
	return updates()
}

// priceRefreshDue is the price gate. The hook path passes a nil listed, so
// its check stays a single stat: whether the ledger holds a list is asked
// only by the worker, which holds the store, and a new or cleared ledger
// starts one anyway for the usage it records. While updates are off nothing
// is stamped, so after a day each hook re-reads one small settings file;
// that is the whole cost.
func priceRefreshDue(home string, now time.Time, listed func() bool) bool {
	info, err := os.Stat(pricesStatePath(home))
	var checked time.Time
	if err == nil {
		checked = info.ModTime()
	}
	return refreshDue(checked, err != nil, now, listed, func() bool {
		on, _, _ := devconfig.FinopsPriceUpdates()
		return on
	})
}

// priceListURL is the documented llm-prices API, or an override that is
// HTTPS or plain HTTP to this machine.
func priceListURL() (string, error) {
	raw := os.Getenv(envFinopsPricesURL)
	if raw == "" {
		return finops.LLMPricesSource, nil
	}
	u, err := url.Parse(raw)
	if err != nil || !allowedPriceURL(u) {
		return "", fmt.Errorf("%w: %s must be https, or http to this machine", finops.ErrInvalid, envFinopsPricesURL)
	}
	return raw, nil
}

// redirectAllowed keeps a redirect on HTTPS. Plain HTTP to this machine is
// followed only from a download that started there, so a remote origin can
// never point the request at a local service.
func redirectAllowed(from, next *url.URL) bool {
	if next.Scheme == "https" && next.Host != "" {
		return true
	}
	return from.Scheme == "http" && allowedPriceURL(next)
}

// allowedPriceURL is the rule for the URL a download starts from.
func allowedPriceURL(u *url.URL) bool {
	if u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	return u.Scheme == "http" && (host == "localhost" || (ip != nil && ip.IsLoopback()))
}

func fetchPriceList(ctx context.Context, from, etag string) (body []byte, newETag string, notModified bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("User-Agent", priceUserAgent)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	client := &http.Client{Timeout: priceFetchTimeout, Transport: priceTransport, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !redirectAllowed(via[0].URL, next.URL) {
			return errPriceRedirect
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", false, fmt.Errorf("download price list: %w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotModified:
		return nil, etag, true, nil
	case http.StatusOK:
	default:
		return nil, "", false, priceHTTPError(resp.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, finops.MaxPriceListBytes+1))
	if err != nil {
		return nil, "", false, fmt.Errorf("download price list: %w", err)
	}
	if len(body) > finops.MaxPriceListBytes {
		return nil, "", false, errPriceListTooLarge
	}
	return body, resp.Header.Get("ETag"), false, nil
}

// refreshPrices downloads the list and stores it when its prices changed.
// The check time is written before the download, so an outage, a bad list
// or a full ledger costs one request a day, or an hour while the ledger holds
// no list. Only a busy ledger rewinds it, so that one transient failure is
// retried on the next hook rather than later. A second download in a row the
// ledger is too busy to store keeps the stamp, so a ledger kept busy costs at
// most one extra request per interval, never one per hook.
func refreshPrices(ctx context.Context, store priceStore, home, from string, now time.Time) (finops.PriceListReport, error) {
	prev := loadPricesState(home)
	st := prev
	st.CheckedAt = now.UTC()
	if err := savePricesState(home, st); err != nil {
		return finops.PriceListReport{}, err
	}
	downloaded := false
	// fail records err's code, rewinding the check time only for a busy ledger.
	fail := func(err error) (finops.PriceListReport, error) {
		base := st
		if errors.Is(err, finops.ErrBusy) && !(downloaded && prev.LastError == priceErrorCode(finops.ErrBusy)) {
			base = prev
		}
		base.LastError = priceErrorCode(err)
		_ = savePricesState(home, base)
		return finops.PriceListReport{}, err
	}
	inUse, err := store.PriceListInUse()
	if err != nil {
		return fail(err)
	}
	etag := ""
	if inUse.Version != "" && prev.Parser == finops.PriceListParser {
		etag = prev.ETag // a cleared ledger must download again, and so must a newer parser
	}
	body, newETag, notModified, err := fetchPriceList(ctx, from, etag)
	downloaded = true
	var rates []finops.Rate
	if err == nil && !notModified {
		rates, _, err = finops.ParseLLMPrices(body, now)
	}
	if err != nil {
		return fail(err)
	}
	stored, priced := false, 0
	if !notModified {
		if stored, priced, err = store.AddPriceList(rates); err != nil {
			return fail(err)
		}
		st.ETag, st.Parser = newETag, finops.PriceListParser
	}
	st.LastError = ""
	if err = savePricesState(home, st); err != nil {
		return finops.PriceListReport{}, err
	}
	return inUseAfterAdd(store, stored, priced)
}

// inUseAfterAdd reports the list in use together with what the add did.
func inUseAfterAdd(store priceStore, stored bool, priced int) (finops.PriceListReport, error) {
	report, err := store.PriceListInUse()
	report.Stored, report.Priced = stored, priced
	return report, err
}

// autoRefreshPrices is the worker's refresh: one process at a time,
// re-checking the gate once it holds the lease. Unlike the hook it asks the
// ledger whether it holds a list, so a new or cleared ledger downloads one
// within the hour instead of the day.
func autoRefreshPrices(store *finops.Store, home string) {
	release, ok, err := store.TryWorkerLease("prices")
	if err != nil || !ok {
		return
	}
	defer release()
	now := time.Now().UTC()
	listed := func() bool {
		inUse, err := store.PriceListInUse()
		return err != nil || inUse.Version != "" // unreadable: keep the daily rule
	}
	if !priceRefreshDue(home, now, listed) {
		return
	}
	from, err := priceListURL()
	if err != nil {
		st := loadPricesState(home)
		st.CheckedAt, st.LastError = now, "invalid_url"
		_ = savePricesState(home, st)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), priceFetchTimeout)
	defer cancel()
	_, _ = refreshPrices(ctx, store, home, from, now)
}

// importPriceList stores a price list saved to a file, dated by the file's
// modification time; a file older than the list in use is refused rather
// than replacing newer prices. It forgets the download's tag, so the next
// download is compared with the server again instead of skipped.
func importPriceList(store priceStore, home, path string) (finops.PriceListReport, error) {
	info, err := os.Stat(path)
	if err != nil {
		return finops.PriceListReport{}, err
	}
	body, err := devconfig.ReadRegular(path, finops.MaxPriceListBytes+1)
	if err != nil {
		return finops.PriceListReport{}, err
	}
	published := info.ModTime().UTC()
	inUse, err := store.PriceListInUse()
	if err != nil {
		return finops.PriceListReport{}, err
	}
	if inUse.PublishedAt != nil && published.Before(*inUse.PublishedAt) {
		return finops.PriceListReport{}, fmt.Errorf("%w: %s is older than the price list in use", finops.ErrInvalid, filepath.Base(path))
	}
	rates, _, err := finops.ParseLLMPrices(body, published)
	if err != nil {
		return finops.PriceListReport{}, err
	}
	stored, priced, err := store.AddPriceList(rates)
	if err != nil {
		return finops.PriceListReport{}, err
	}
	if st := loadPricesState(home); st.ETag != "" {
		st.ETag = ""
		if err = savePricesState(home, st); err != nil {
			return finops.PriceListReport{}, err
		}
	}
	return inUseAfterAdd(store, stored, priced)
}

func parseRatesArgs(args []string) (verb, file string, err error) {
	var rest []string
	jsonFlags := 0
	for _, a := range args {
		if a == "--json" {
			jsonFlags++
			continue
		}
		rest = append(rest, a)
	}
	if jsonFlags != 1 || len(rest) == 0 {
		return "", "", finops.ErrInvalid
	}
	verb, rest = rest[0], rest[1:]
	switch {
	case (verb == "show" || verb == "fetch") && len(rest) == 0:
		return verb, "", nil
	case verb == "import" && len(rest) == 1:
		return verb, rest[0], nil
	}
	return "", "", finops.ErrInvalid
}

func (a *app) runFinopsRates(args []string) int {
	verb, file, err := parseRatesArgs(args)
	if err != nil {
		return a.finopsFailure(err)
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.finopsFailure(err)
	}
	store, err := openInteractiveFinopsStore(home)
	if err != nil {
		return a.finopsFailure(err)
	}
	defer store.Close()
	var report finops.PriceListReport
	switch verb {
	case "show":
		report, err = store.PriceListInUse()
	case "import":
		err = withPricesLease(store, func() (e error) { report, e = importPriceList(store, home, file); return e })
	case "fetch":
		report, err = fetchPricesNow(store, home)
	}
	if err != nil {
		return a.finopsFailure(err)
	}
	st := loadPricesState(home)
	if !st.CheckedAt.IsZero() {
		report.CheckedAt = &st.CheckedAt
	}
	report.LastError = st.LastError
	report.Updates, report.UpdatesSource, _ = devconfig.FinopsPriceUpdates()
	return a.finopsDocument("rates", report)
}

// fetchPricesNow is the explicit download: it ignores the daily gate and the
// opt-out, because running the command is the consent.
func fetchPricesNow(store *finops.Store, home string) (finops.PriceListReport, error) {
	from, err := priceListURL()
	if err != nil {
		return finops.PriceListReport{}, err
	}
	var report finops.PriceListReport
	err = withPricesLease(store, func() (e error) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*priceFetchTimeout)
		defer cancel()
		report, e = refreshPrices(ctx, store, home, from, time.Now().UTC())
		return e
	})
	return report, err
}

// withPricesLease runs fn while no other process changes the price list, so
// an import cannot replace a list a download stored a moment earlier.
func withPricesLease(store *finops.Store, fn func() error) error {
	release, ok, err := store.TryWorkerLease("prices")
	if err != nil {
		return err
	}
	if !ok {
		return errors.Join(finops.ErrBusy, errors.New("a price list download is already running"))
	}
	defer release()
	return fn()
}
