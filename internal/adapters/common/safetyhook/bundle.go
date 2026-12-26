package safetyhook

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

const maxBundleSize = 1 << 20
const refreshInterval = time.Minute

// signedBundle contains the verified team mode floors and block list.
type signedBundle struct {
	locks map[string]string
	// blockList is the organisation's signed block list, nil when the
	// backend has signed none.
	blockList *bundleBlockList
	// verifiedAt is when this bundle was last fetched and verified, or its
	// own signed time when it carries one.
	verifiedAt time.Time
	// signedAt is the bundle's own top-level signed time, zero when it
	// carries none.
	signedAt time.Time
}

// bundleBlockList is the signed bundle's `block_list` member. pattern_hashes
// pins each rule's pattern as the organisation signed it off.
type bundleBlockList struct {
	Version       int64              `json:"version"`
	CorpusVersion string             `json:"corpus_version"`
	RuleIDs       []string           `json:"rule_ids"`
	PatternHashes map[string]*string `json:"pattern_hashes"`
	SignedAt      string             `json:"signed_at"`
}

func (b *bundleBlockList) valid() bool {
	if b == nil || b.Version <= 0 || b.RuleIDs == nil {
		return false
	}
	seen := map[string]bool{}
	for _, id := range b.RuleIDs {
		if !atrRuleID.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

var atrRuleID = regexp.MustCompile(`^ATR-[0-9]{4}-[0-9]{5}$`)

// bundleCache is where one enrollment's verified bundle is cached, and what
// it is verified against.
type bundleCache struct {
	path, org, keyID string
	pub              ed25519.PublicKey
	base             *url.URL
}

// cacheFor resolves this enrollment's bundle cache under dir. It touches no
// file and no network.
func cacheFor(dir, pin, keyID string) (bundleCache, error) {
	pub, err := base64.StdEncoding.DecodeString(pin)
	if err != nil || len(pub) != ed25519.PublicKeySize || keyID == "" {
		return bundleCache{}, errors.New("incomplete or invalid safety bundle signing pin")
	}
	org, _, err := devconfig.ResolveOrganizationWithSource()
	if err != nil || org == "" {
		return bundleCache{}, errors.New("signed safety locks require an organization alias")
	}
	base := devconfig.ResolveBackendURL()
	if base == "" {
		return bundleCache{}, errors.New("cannot verify the safety bundle backend")
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return bundleCache{}, errors.New("safety bundle backend must use HTTPS or loopback HTTP")
	}
	scope := sha256.Sum256([]byte(base + "\x00" + org + "\x00" + devconfig.ResolveAgentID() + "\x00" + keyID + "\x00" + pin))
	return bundleCache{path: filepath.Join(dir, fmt.Sprintf("%x.json", scope)), org: org, keyID: keyID,
		pub: ed25519.PublicKey(pub), base: u}, nil
}

// read verifies the cached bundle and reports whether it is younger than
// the refresh interval. Nil when there is none or it does not verify.
func (c bundleCache) read() (*signedBundle, bool) {
	f, err := os.Open(c.path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() > maxBundleSize {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBundleSize+1))
	if err != nil {
		return nil, false
	}
	b, err := verifyBundle(raw, c.org, c.keyID, c.pub)
	if err != nil || c.rolledBack(b) != nil {
		return nil, false
	}
	b.verifiedAt = freshAsOf(b, info.ModTime())
	age := time.Since(info.ModTime())
	return &b, age >= 0 && age < refreshInterval
}

// loadBundle refreshes the last verified bundle at most once per minute.
// Both downloaded and cached bytes are verified against this enrollment.
func loadBundle(ctx context.Context, logger *log.Logger, dir, pin, keyID string) (signedBundle, error) {
	c, err := cacheFor(dir, pin, keyID)
	if err != nil {
		return signedBundle{}, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return signedBundle{}, err
	}
	path, u, org, pub, read := c.path, c.base, c.org, c.pub, c.read
	cached, fresh := read()
	if fresh {
		return *cached, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	lock := flock.New(path+".lock", flock.SetPermissions(0600))
	locked, lockErr := lock.TryLockContext(ctx, 15*time.Millisecond)
	if locked {
		defer lock.Unlock()
		cached, fresh = read()
		if fresh {
			return *cached, nil
		}
		creds, err := devconfig.ResolveCredentials()
		if err == nil && creds.BackendURL != u.String() {
			err = devconfig.ErrEnrollment
		}
		if err == nil {
			var raw []byte
			raw, err = fetchBundle(ctx, u, creds.APIKey)
			if err == nil {
				var verified signedBundle
				verified, err = verifyBundle(raw, org, keyID, pub)
				if err == nil {
					err = c.rolledBack(verified)
				}
				if err == nil {
					if err := hookflow.AtomicWriteFile(path, raw, 0600); err != nil {
						return signedBundle{}, err
					}
					if err := c.recordSeen(verified); err != nil && logger != nil {
						logger.Printf("safety: cannot record the block-list version seen: %v", err)
					}
					verified.verifiedAt = freshAsOf(verified, time.Now())
					return verified, nil
				}
			}
		}
		lockErr = err
	} else if lockErr == nil {
		lockErr = errors.New("safety bundle cache lock unavailable")
	}
	if cached != nil {
		if logger != nil {
			logger.Printf("safety: retaining verified team locks after refresh failed: %v", lockErr)
		}
		return *cached, nil
	}
	return signedBundle{}, fmt.Errorf("no verified safety bundle: %w", lockErr)
}

// freshAsOf is when a verified bundle counts as current from: its own
// signed time when it carries one (a cache file's time can be touched, and
// an old bundle re-served), otherwise when it was fetched.
func freshAsOf(b signedBundle, fetched time.Time) time.Time {
	if !b.signedAt.IsZero() {
		return b.signedAt
	}
	return fetched
}

// seenFile records, per organization, the highest signed block-list version
// this machine has verified, so an older bundle (re-served, or written into
// the cache) is refused instead of rolling the team's list back.
const seenFile = "block-list-seen.json"

func (c bundleCache) seenPath() string { return filepath.Join(filepath.Dir(c.path), seenFile) }

func (c bundleCache) seenVersions() map[string]int64 {
	seen := map[string]int64{}
	raw, err := os.ReadFile(c.seenPath())
	if err == nil {
		_ = json.Unmarshal(raw, &seen)
	}
	return seen
}

// rolledBack refuses a bundle whose block list is older than the highest
// version already verified for this organization. A bundle with no block
// list after one was seen is older too: the backend never withdraws a
// signed list.
func (c bundleCache) rolledBack(b signedBundle) error {
	high := c.seenVersions()[c.org]
	if high <= 0 {
		return nil
	}
	var v int64
	if b.blockList != nil {
		v = b.blockList.Version
	}
	if v < high {
		return fmt.Errorf("refusing an older safety bundle: block list version %d is below version %d already verified", v, high)
	}
	return nil
}

// recordSeen raises this organization's highest verified block-list
// version to b's.
func (c bundleCache) recordSeen(b signedBundle) error {
	if b.blockList == nil {
		return nil
	}
	lock := flock.New(c.seenPath()+".lock", flock.SetPermissions(0600))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	locked, err := lock.TryLockContext(ctx, 10*time.Millisecond)
	if err != nil || !locked {
		return fmt.Errorf("lock %s: %v", c.seenPath(), err)
	}
	defer lock.Unlock()
	seen := c.seenVersions()
	if b.blockList.Version <= seen[c.org] {
		return nil
	}
	seen[c.org] = b.blockList.Version
	raw, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	return hookflow.AtomicWriteFile(c.seenPath(), raw, 0600)
}

func fetchBundle(ctx context.Context, base *url.URL, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base.JoinPath("safety-check", "bundle").String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("safety bundle HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleSize+1))
	if len(raw) > maxBundleSize {
		return nil, errors.New("safety bundle too large")
	}
	return raw, err
}

func verifyBundle(raw []byte, org, keyID string, pub ed25519.PublicKey) (signedBundle, error) {
	var envelope struct {
		Schema       int    `json:"schema"`
		Organization string `json:"organization_id"`
		KeyID        string `json:"signing_key_id"`
		Signature    string `json:"signature"`
		Locks        []struct {
			Check string
			Mode  string
		} `json:"locks"`
		BlockList *bundleBlockList `json:"block_list"`
		SignedAt  string           `json:"signed_at"`
	}
	if len(raw) > maxBundleSize || json.Unmarshal(raw, &envelope) != nil || envelope.Schema != 1 ||
		envelope.Organization != org || envelope.KeyID != keyID || envelope.Locks == nil {
		return signedBundle{}, errors.New("invalid safety bundle scope or schema")
	}
	// Backend sends canonical JSON. Preserve its nested canonical values and
	// JSON number spelling while removing the two unsigned envelope members.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return signedBundle{}, err
	}
	delete(fields, "signing_key_id")
	delete(fields, "signature")
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(fields); err != nil {
		return signedBundle{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(envelope.Signature)
	if err != nil || len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, bytes.TrimSuffix(body.Bytes(), []byte("\n")), sig) {
		return signedBundle{}, errors.New("invalid safety bundle signature")
	}
	locks := make(map[string]string, len(envelope.Locks))
	for _, l := range envelope.Locks {
		if l.Check == "" || (l.Mode != "monitor" && l.Mode != "enforce") || locks[l.Check] != "" {
			return signedBundle{}, errors.New("invalid safety bundle lock")
		}
		locks[l.Check] = l.Mode
	}
	b := signedBundle{locks: locks}
	// The signed time is optional. One that does not parse, or lies in the
	// future, is ignored and freshness falls back to the fetch time.
	if at, err := time.Parse(time.RFC3339, envelope.SignedAt); err == nil && !at.After(time.Now().Add(5*time.Minute)) {
		b.signedAt = at
	}
	// A pointer this client cannot follow safely is dropped, not fatal: the
	// locks it was signed with still apply, and the index stays as it is.
	// Likewise a block list out of shape is dropped and the locks kept. The
	// member is parsed from the signed bytes; the signature above covered
	// them as served.
	if envelope.BlockList.valid() {
		b.blockList = envelope.BlockList
	}
	return b, nil
}
