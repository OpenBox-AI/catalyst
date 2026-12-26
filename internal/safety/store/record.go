package store

import (
	"fmt"
	"regexp"
	"time"
)

// Record is one line of findings/<session_ref>.jsonl (the finding_record of
// api/scanner-protocol.v1.schema.json). Safety holds the openbox_safety object:
// fourteen closed structural keys, never matched text. DisplayID and Reason are
// local to the process and never written.
type Record struct {
	V          int            `json:"v"`
	TS         time.Time      `json:"ts"`
	SessionRef string         `json:"session_ref"`
	Provider   string         `json:"provider"`
	RequestID  string         `json:"request_id"`
	Safety     map[string]any `json:"safety"`
	DedupeKey  string         `json:"dedupe_key"`
	// Delivery coordinates belong to the local journal, never to openbox_safety.
	Origin        string `json:"origin,omitempty"`
	RunID         string `json:"run_id,omitempty"`
	RunGeneration int    `json:"run_generation,omitempty"`
	// Command is the blocked action's command with secrets removed, kept in
	// the local journal only while content capture is on, so the developer's
	// review can name it. It is never delivered: delivery sends Safety alone.
	Command string `json:"command,omitempty"`
	// Proofs contains only bounded observation digests. Like Command these
	// remain local and are excluded from the delivered Safety map.
	Proofs []string `json:"proofs,omitempty"`
	// InvocationID is the hook run that recorded the finding, so a local count
	// can tell that a refusal in the trace and this finding are one block. It
	// stays in the local journal.
	InvocationID string `json:"invocation_id,omitempty"`
	DisplayID    string `json:"-"`
	Reason       string `json:"-"`
}

// RecordVersion is the finding_record version.
const RecordVersion = 1

// MaxCommandBytes bounds Record.Command.
const MaxCommandBytes = 1024

// MaxProofs bounds the local contribution to less than 4 KiB.
const MaxProofs = 48

// safetyKeys are openbox_safety's keys and whether each is required.
var safetyKeys = map[string]bool{
	"finding_id": true, "rule_id": true, "corpus_version": true, "category": true, "severity": true,
	"checkpoint": true, "mode": true, "outcome": true, "truncated": true, "source": true,
	"fingerprint": false, "key_id": false, "tool": false, "path": false,
}

var (
	hex16     = regexp.MustCompile(`^[0-9a-f]{16}$`)
	hex64     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	ruleIDPat = regexp.MustCompile(`^(ATR-[0-9]{4}-[0-9]{5}|[a-z][a-z0-9_.]{2,63}(/[a-z][a-z0-9_-]{1,63})?)$`)
	category  = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	enums     = map[string]map[string]bool{
		"severity":   set("critical", "high", "medium", "low", "informational"),
		"checkpoint": set("ai_request", "tool_call", "tool_result", "inventory", "session"),
		"mode":       set("off", "monitor", "enforce"),
		"outcome": set("blocked", "held", "allowed_once", "allowed_always", "watched", "unavailable",
			"reported_false_alarm", "reported_real_attack", "reported_useful_block"),
		"source": set("hook", "scanner", "proxy", "scan", "session"),
	}
	providers = set("claude-code", "codex", "muse", "other")
)

func set(vals ...string) map[string]bool {
	m := map[string]bool{}
	for _, v := range vals {
		m[v] = true
	}
	return m
}

// Validate checks a record against the finding_record shape, so nothing that
// would fail the wire contract (or carry an unexpected key) is written.
func (r Record) Validate() error {
	switch {
	case r.V != RecordVersion:
		return fmt.Errorf("store: record version %d", r.V)
	case r.TS.IsZero():
		return fmt.Errorf("store: record has no timestamp")
	case !ValidSessionRef(r.SessionRef):
		return fmt.Errorf("store: session_ref %q is not canonical", r.SessionRef)
	case !providers[r.Provider]:
		return fmt.Errorf("store: provider %q", r.Provider)
	case !validOrigin(r.Origin):
		return fmt.Errorf("store: invalid delivery origin")
	case r.RunGeneration < 0 || len(r.RunID) > 128:
		return fmt.Errorf("store: invalid delivery run")
	case len(r.Proofs) > MaxProofs:
		return fmt.Errorf("store: too many proof digests")
	case len(r.Command) > MaxCommandBytes:
		return fmt.Errorf("store: command is longer than %d bytes", MaxCommandBytes)
	case len(r.InvocationID) > 128:
		return fmt.Errorf("store: invocation_id is longer than 128 bytes")
	case !hex16.MatchString(r.RequestID):
		return fmt.Errorf("store: request_id %q", r.RequestID)
	case !hex64.MatchString(r.DedupeKey):
		return fmt.Errorf("store: dedupe_key %q", r.DedupeKey)
	}
	for _, ref := range r.Proofs {
		if !hex64.MatchString(ref) {
			return fmt.Errorf("store: invalid proof digest")
		}
	}
	for k := range r.Safety {
		if _, ok := safetyKeys[k]; !ok {
			return fmt.Errorf("store: openbox_safety has no key %q", k)
		}
	}
	for k, required := range safetyKeys {
		v, ok := r.Safety[k]
		if !ok {
			if required {
				return fmt.Errorf("store: openbox_safety lacks %q", k)
			}
			continue
		}
		if k == "truncated" {
			if _, isBool := v.(bool); !isBool {
				return fmt.Errorf("store: truncated is not a boolean")
			}
			continue
		}
		s, isStr := v.(string)
		if !isStr {
			return fmt.Errorf("store: %s is not a string", k)
		}
		if err := checkSafetyString(k, s); err != nil {
			return err
		}
	}
	return nil
}

func checkSafetyString(k, s string) error {
	bad := false
	switch k {
	case "finding_id", "key_id":
		bad = !hex16.MatchString(s)
	case "fingerprint":
		bad = !hex64.MatchString(s)
	case "rule_id":
		bad = len(s) > 64 || !ruleIDPat.MatchString(s)
	case "category":
		bad = len(s) > 64 || !category.MatchString(s)
	case "corpus_version":
		bad = len(s) > 32
	case "tool", "path":
		bad = len([]rune(s)) > 128
	default:
		if allowed, ok := enums[k]; ok {
			bad = !allowed[s]
		}
	}
	if bad {
		return fmt.Errorf("store: openbox_safety %s %q is out of shape", k, s)
	}
	return nil
}

// TailPath keeps a structural path within 128 characters, tail-kept with a
// leading ellipsis, as openbox_safety.path requires.
func TailPath(p string) string {
	r := []rune(p)
	if len(r) <= 128 {
		return p
	}
	return "…" + string(r[len(r)-127:])
}
