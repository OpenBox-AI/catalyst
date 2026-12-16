package decide

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"
)

// MaxFactsBytes bounds metadata.openbox_constraints as received. Facts are
// structural (identities, paths, fingerprints, counts, codes), so 16 KiB
// holds the 64-result, 32-occurrence maximum with room to spare.
const MaxFactsBytes = 16 << 10

// FactsKey is the metadata key the client sends its facts under.
const FactsKey = "openbox_constraints"

// Facts error codes. They are stored and returned as codes, never as parser
// text, because parser text can echo the payload.
const (
	FactsErrTooLarge  = "constraint_facts_too_large"
	FactsErrMalformed = "constraint_facts_malformed"
)

var (
	uuidRe         = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	hex64Re        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	etagRe         = regexp.MustCompile(`^"[0-9a-f]{64}"$`)
	repoRe         = regexp.MustCompile(`^[a-z0-9.-]+/[a-z0-9_.-]+/[a-z0-9_.-]+$`)
	codeRe         = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	continuationRe = regexp.MustCompile(`^[A-Za-z0-9_-]{22,128}$`)
	ticketRe       = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}$`)
)

// WireOccurrence, WireResult, WirePack, WireHost, WireSession and WireFacts
// mirror dev-event schema 1.12's closed constraintFacts object exactly.
type WireOccurrence struct {
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint"`
	CountBefore *int64 `json:"count_before,omitempty"`
	CountAfter  *int64 `json:"count_after,omitempty"`
}

type WireResult struct {
	RuleUID         string           `json:"rule_uid"`
	RuleRevisionUID string           `json:"rule_revision_uid"`
	Result          string           `json:"result"`
	ReasonCode      string           `json:"reason_code,omitempty"`
	Occurrences     []WireOccurrence `json:"occurrences,omitempty"`
}

type WirePack struct {
	Generation int64  `json:"generation"`
	PolicyHash string `json:"policy_hash"`
	ETag       string `json:"etag"`
}

type WireHost struct {
	ManagedSettings *bool `json:"managed_settings,omitempty"`
}

type WireSession struct {
	Branch        string `json:"branch,omitempty"`
	TicketKey     string `json:"ticket_key,omitempty"`
	TicketRead    *bool  `json:"ticket_read,omitempty"`
	FirstMutation *bool  `json:"first_mutation,omitempty"`
}

type WireFacts struct {
	FactsVersion   int          `json:"facts_version"`
	ActionID       string       `json:"action_id"`
	AttemptID      string       `json:"attempt_id"`
	Continuation   string       `json:"continuation,omitempty"`
	Repo           string       `json:"repo"`
	Pack           WirePack     `json:"pack"`
	Coverage       string       `json:"coverage"`
	CoverageReason string       `json:"coverage_reason,omitempty"`
	Results        []WireResult `json:"results"`
	Host           *WireHost    `json:"host,omitempty"`
	Session        *WireSession `json:"session,omitempty"`
}

var errMalformed = errors.New(FactsErrMalformed)

// ParseFacts strictly decodes and validates one facts object. It returns the
// facts or a facts error code. Anything that is not exactly the closed
// schema -- an unknown key at any depth, a duplicate rule or occurrence, an
// escaping path, a result that contradicts its occurrences -- is malformed,
// and a malformed object is never partially trusted.
func ParseFacts(raw json.RawMessage) (*WireFacts, string) {
	if len(raw) > MaxFactsBytes {
		return nil, FactsErrTooLarge
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return nil, FactsErrMalformed
	}
	for _, k := range []string{"facts_version", "action_id", "attempt_id", "repo", "pack", "coverage", "results"} {
		if v, ok := top[k]; !ok || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return nil, FactsErrMalformed
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f WireFacts
	if err := dec.Decode(&f); err != nil {
		return nil, FactsErrMalformed
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, FactsErrMalformed
	}
	if err := validateFacts(&f); err != nil {
		return nil, FactsErrMalformed
	}
	return &f, ""
}

func validateFacts(f *WireFacts) error {
	switch {
	case f.FactsVersion != 1,
		!uuidRe.MatchString(f.ActionID), !uuidRe.MatchString(f.AttemptID),
		f.Continuation != "" && !continuationRe.MatchString(f.Continuation),
		len(f.Repo) > 255 || !repoRe.MatchString(f.Repo),
		f.Pack.Generation < 1, !hex64Re.MatchString(f.Pack.PolicyHash), !etagRe.MatchString(f.Pack.ETag),
		f.CoverageReason != "" && !codeRe.MatchString(f.CoverageReason),
		f.Results == nil || len(f.Results) > 64:
		return errMalformed
	}
	switch f.Coverage {
	case "complete", "partial", "unavailable":
	default:
		return errMalformed
	}
	if s := f.Session; s != nil {
		if len(s.Branch) > 255 || (s.TicketKey != "" && !ticketRe.MatchString(s.TicketKey)) {
			return errMalformed
		}
	}
	seenRule := map[string]bool{}
	for _, r := range f.Results {
		if !uuidRe.MatchString(r.RuleUID) || !uuidRe.MatchString(r.RuleRevisionUID) ||
			(r.ReasonCode != "" && !codeRe.MatchString(r.ReasonCode)) || len(r.Occurrences) > 32 || seenRule[r.RuleUID] {
			return errMalformed
		}
		seenRule[r.RuleUID] = true
		switch r.Result {
		case ResultViolation:
		case ResultPass, ResultNotApplicable, ResultUnavailable:
			// Only a violation locates anything; occurrences on any other
			// result contradict it.
			if len(r.Occurrences) > 0 {
				return errMalformed
			}
		default:
			return errMalformed
		}
		seenOcc := map[string]bool{}
		for _, o := range r.Occurrences {
			if !CanonicalRepoPath(o.Path) || !hex64Re.MatchString(o.Fingerprint) ||
				(o.CountBefore != nil && *o.CountBefore < 0) || (o.CountAfter != nil && *o.CountAfter < 0) {
				return errMalformed
			}
			key := o.Path + "\x00" + o.Fingerprint
			if seenOcc[key] {
				return errMalformed
			}
			seenOcc[key] = true
		}
	}
	return nil
}

// CanonicalRepo reports whether s is a canonical lowercase host/owner/repo.
func CanonicalRepo(s string) bool { return len(s) <= 255 && repoRe.MatchString(s) }

// CanonicalRepoPath reports whether p is a canonical repo-relative POSIX
// path: non-empty, at most 1024 bytes, no leading or trailing slash, no
// backslash, no empty, "." or ".." segment and no control character.
func CanonicalRepoPath(p string) bool {
	if p == "" || len(p) > 1024 || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, `\`) {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// DeciderFacts converts validated wire facts into the decider's input.
func (f *WireFacts) DeciderFacts() *Facts {
	out := &Facts{
		ActionID:       f.ActionID,
		AttemptID:      f.AttemptID,
		Repo:           f.Repo,
		PackGeneration: f.Pack.Generation,
		PackPolicyHash: f.Pack.PolicyHash,
		Results:        make([]Result, 0, len(f.Results)),
	}
	if f.Host != nil {
		out.ManagedSettings = f.Host.ManagedSettings
	}
	for _, r := range f.Results {
		res := Result{RuleUID: r.RuleUID, RuleRevisionUID: r.RuleRevisionUID, Result: r.Result, ReasonCode: r.ReasonCode}
		for _, o := range r.Occurrences {
			res.Occurrences = append(res.Occurrences, Occurrence{Path: o.Path, Fingerprint: o.Fingerprint})
		}
		out.Results = append(out.Results, res)
	}
	return out
}

// HostProvider names the governed tool the facts describe for the
// managed-settings rule. Only Claude Code reports a host managed-settings
// state; facts without one are not subject to that downgrade, which errs
// toward enforcement for a client that omits it.
func (f *WireFacts) HostProvider() string {
	if f != nil && f.Host != nil && f.Host.ManagedSettings != nil {
		return "claude-code"
	}
	return ""
}

// InputDigest identifies the exact action input a once-grant binds: the
// activity type, the activity input as received (whitespace-compacted) and
// every reported occurrence (rule revision, path, fingerprint) in a sorted
// order. It is computed by Core from what it received, never taken from the
// client, and it excludes the attempt and action IDs so the retry of an
// acknowledged action -- a new host invocation of the same input -- matches.
func InputDigest(activityType string, activityInput json.RawMessage, f *WireFacts) string {
	h := sha256.New()
	h.Write([]byte("openbox-constraint-input/v1\x00"))
	h.Write([]byte(activityType))
	h.Write([]byte{0})
	if len(activityInput) > 0 {
		var compact bytes.Buffer
		if err := json.Compact(&compact, activityInput); err == nil {
			h.Write(compact.Bytes())
		} else {
			h.Write(activityInput)
		}
	}
	h.Write([]byte{0})
	if f != nil {
		var occ []string
		for _, r := range f.Results {
			for _, o := range r.Occurrences {
				occ = append(occ, r.RuleRevisionUID+"\x00"+o.Path+"\x00"+o.Fingerprint)
			}
		}
		sort.Strings(occ)
		for _, o := range occ {
			h.Write([]byte(o))
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// FactsDigest identifies the facts an attempt was decided on: the
// whitespace-compacted facts bytes, or the literal null when none were sent.
func FactsDigest(raw json.RawMessage) string {
	var compact bytes.Buffer
	if len(raw) == 0 || json.Compact(&compact, raw) != nil {
		compact.Reset()
		compact.WriteString("null")
	}
	sum := sha256.Sum256(compact.Bytes())
	return hex.EncodeToString(sum[:])
}

// ContinuationHash is how a continuation is stored: only its digest.
func ContinuationHash(token string) string {
	sum := sha256.Sum256([]byte("openbox-constraint-continuation/v1\x00" + token))
	return hex.EncodeToString(sum[:])
}
