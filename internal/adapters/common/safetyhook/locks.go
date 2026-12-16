// Package safetyhook fetches the team's signed safety bundle for a cloud-mode
// hook: its locks become the safety settings resolver's server-lock layer,
// and its signed block list joins the release block list in the safety gate.
package safetyhook

import (
	"context"
	"log"
	"path/filepath"
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// teamBundle loads this enrollment's verified bundle: nil, nil when no
// signing key is pinned.
func teamBundle(ctx context.Context, logger *log.Logger) (*signedBundle, error) {
	pub, keyID := devconfig.ResolveOrgSigningKey()
	if pub == "" && keyID == "" {
		return nil, nil
	}
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	b, err := loadBundle(ctx, logger, filepath.Join(store.Dir(home), "bundle"), pub, keyID)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func locksOf(b *signedBundle) []settings.Lock {
	if b == nil {
		return nil
	}
	out := make([]settings.Lock, 0, len(b.locks))
	for check, mode := range b.locks {
		out = append(out, settings.Lock{Check: check, Mode: mode})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Check < out[j].Check })
	return out
}

// TeamLocks returns the team's signed check locks for this enrollment, or
// none when no signing key is pinned. The bundle is verified on every read.
func TeamLocks(ctx context.Context, logger *log.Logger) ([]settings.Lock, error) {
	b, err := teamBundle(ctx, logger)
	return locksOf(b), err
}

// teamRules is what this device runs of a signed block list: the rules the
// embedded ATR catalogue knows as sync-eligible without an engine gap, whose
// pattern is the one the organisation signed off (when it pinned a hash),
// at most atr.MaxSyncRules, in id order. Each rule left out is logged.
func teamRules(logger *log.Logger, bl *bundleBlockList) []string {
	if bl == nil {
		return nil
	}
	cat, err := atr.LoadCatalogue()
	if err != nil {
		logger.Printf("safety: team block list: %v", err)
		return nil
	}
	ids := append([]string(nil), bl.RuleIDs...)
	sort.Strings(ids)
	var out []string
	for _, id := range ids {
		r, ok := cat.Rules[id]
		switch {
		case !ok:
			logger.Printf("safety: team block list: %s is not in this build's corpus; skipped", id)
		case !r.SyncEligible || r.EngineGap:
			logger.Printf("safety: team block list: %s cannot run in the hook; skipped", id)
		case bl.PatternHashes[id] != nil && *bl.PatternHashes[id] != r.PatternHash:
			logger.Printf("safety: team block list: %s was signed off for a different pattern; skipped", id)
		case len(out) == atr.MaxSyncRules:
			logger.Printf("safety: team block list: over %d rules; %s skipped", atr.MaxSyncRules, id)
		default:
			out = append(out, id)
		}
	}
	return out
}

// teamBlockListOf is the gate's view of a verified bundle's block list.
func teamBlockListOf(logger *log.Logger, b *signedBundle) *hookflow.TeamBlockList {
	if b == nil || b.blockList == nil {
		return nil
	}
	return &hookflow.TeamBlockList{Version: b.blockList.Version, Rules: teamRules(logger, b.blockList)}
}

// Bundle states posture and doctor report.
const (
	BundleFresh   = "fresh"
	BundleStale   = "stale"
	BundleMissing = "missing"
)

// BundleStatus is the device's view of its signed team bundle.
type BundleStatus struct {
	// Pinned: an organisation signing key is pinned.
	Pinned bool
	// State is BundleFresh, BundleStale (verified more than store.StaleAfter
	// ago) or BundleMissing (no verified bundle).
	State string
	// Age is how long ago the bundle was verified; zero when missing.
	Age time.Duration
	// BlockListVersion is the signed block list's version, 0 when the
	// bundle carries none.
	BlockListVersion int64
}

func statusOf(pinned bool, b *signedBundle, now time.Time) BundleStatus {
	st := BundleStatus{Pinned: pinned, State: BundleMissing}
	if b == nil {
		return st
	}
	st.Age = now.Sub(b.verifiedAt)
	if st.Age < 0 {
		st.Age = 0
	}
	st.State = BundleFresh
	if st.Age > store.StaleAfter {
		st.State = BundleStale
	}
	if b.blockList != nil {
		st.BlockListVersion = b.blockList.Version
	}
	return st
}

// CachedBundleStatus reads this enrollment's cached bundle without any
// network call, for doctor. A cache that does not verify is missing.
func CachedBundleStatus() (BundleStatus, error) {
	pub, keyID := devconfig.ResolveOrgSigningKey()
	if pub == "" && keyID == "" {
		return statusOf(false, nil, time.Now()), nil
	}
	home, err := devconfig.Home()
	if err != nil {
		return BundleStatus{Pinned: true, State: BundleMissing}, err
	}
	c, err := cacheFor(filepath.Join(store.Dir(home), "bundle"), pub, keyID)
	if err != nil {
		return BundleStatus{Pinned: true, State: BundleMissing}, err
	}
	b, _ := c.read()
	return statusOf(true, b, time.Now()), nil
}

// Register makes the team bundle this hook run's server-lock source, team
// block-list source and bundle-posture source, every read bounded by
// deadline: the verified cache answers within the refresh interval, and
// once the deadline has passed a failed refresh is not retried. A fetch that
// fails is logged by the reader and the layers below decide. Standalone
// registers nothing.
func Register(logger *log.Logger, deadline time.Time) {
	if devconfig.Standalone() {
		return
	}
	load := func() (*signedBundle, error) {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		return teamBundle(ctx, logger)
	}
	settings.RegisterLockSource(func() ([]settings.Lock, error) {
		b, err := load()
		return locksOf(b), err
	})
	hookflow.RegisterTeamBlockList(func() (*hookflow.TeamBlockList, error) {
		b, err := load()
		return teamBlockListOf(logger, b), err
	})
	hookflow.RegisterBundlePosture(func() hookflow.BundlePosture {
		pub, keyID := devconfig.ResolveOrgSigningKey()
		b, _ := load()
		st := statusOf(pub != "" || keyID != "", b, time.Now())
		return hookflow.BundlePosture{Pinned: st.Pinned, State: st.State, Age: st.Age}
	})
}
