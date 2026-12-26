package proxy

import (
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/secrets"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Catalogue ids of the two secret checks the relay runs.
const (
	CheckSecretInPrompt     = "secret_in_prompt"
	CheckSecretInToolResult = "secret_in_tool_result"
)

// Record constants of both secret checks, as the catalogue declares them.
const (
	corpusVersion  = "builtin-1"
	secretCategory = "context-exfiltration"
	secretSeverity = "high"
)

// HoldReason is what a held request would tell the developer; %s is the
// secret's category.
const holdReason = "OpenBox safety: this request was held on\nyour Mac because a new message carries a secret (%s). " +
	"Nothing was sent to the AI provider. The message is still in the\nconversation, so every retry is held until you " +
	"rewind past it (Esc Esc or /rewind) or start over with /clear. To stop holding, set\nSecret in model request to Warn in Settings → Safety Checks (openbox safety set proxy_secret_hold monitor) " +
	"in ~/.openbox/safety/settings.json."

// Decision is the relay's verdict on one request. Hold is decided and
// recorded; nothing renders it until a gateway seam that can refuse exists.
type Decision struct {
	Hold   bool
	Reason string
}

// RequestContext is what a check knows about the request beside its delta.
type RequestContext struct {
	Provider  string
	RequestID string
	Switches  Switches
}

// SecretCheck records secrets in new user, system and tool-result text as
// watched findings, once per (session_ref, rule, fingerprint), scanning each
// message once.
type SecretCheck struct {
	journalDir  string
	Sessions    *Store
	Detect      func(text string) []secrets.Hit
	Fingerprint func(kind, match string) (fp, keyID string, err error)
	Now         func() time.Time
}

func ruleFor(kind string) (rule, checkpoint string) {
	switch kind {
	case KindUserText, KindSystemText:
		return CheckSecretInPrompt, "ai_request"
	case KindToolResult:
		return CheckSecretInToolResult, "tool_result"
	}
	return "", ""
}

// Check scans d's new messages and returns the records to append and the
// decision for the request.
func (c *SecretCheck) Check(ref string, d Delta, rc RequestContext) ([]store.Record, Decision) {
	sw := rc.Switches
	var recs []store.Record
	var dec Decision
	// The hold switch is independent of the prompt and result scan switches.
	mode := "monitor"
	if sw.SecretEnforce {
		mode = "enforce"
	}
	in := decision.Input{Lane: "proxy", Modes: map[string]decision.Mode{
		builtin.CheckProxySecretHold: {Mode: mode},
		CheckSecretInPrompt:          {Mode: sw.Mode(CheckSecretInPrompt)},
		CheckSecretInToolResult:      {Mode: sw.Mode(CheckSecretInToolResult)},
	}}
	var reason string
	c.Sessions.with(ref, func(ss *session) {
		for _, m := range d.New {
			for _, h := range c.scanMessage(ss, m, sw) {
				key := store.DedupeKey(ref, h.rule, h.fp)
				if ss.reported[key] {
					continue
				}
				ss.reported[key] = true
				recs = append(recs, c.record(ref, rc, h))
				in.Findings = append(in.Findings, decision.Finding{Source: "proxy", Class: "watched", Check: h.rule, RuleID: h.rule, Severity: secretSeverity})
				if h.rule == CheckSecretInPrompt && secrets.Grade(h.category) == check.GradeProven {
					if _, ok := ss.held[m.Digest]; !ok {
						ss.held[m.Digest] = h.category
						ss.heldOrder = append(ss.heldOrder, m.Digest)
					}
				}
			}
		}
		// A retry retains the original finding only while enforcement stays enabled.
		if !sw.SecretEnforce {
			defer func() { ss.held, ss.heldOrder = map[string]string{}, nil }()
		}
		for _, dg := range d.Digests {
			if cat, ok := ss.held[dg]; ok {
				reason = cat
				in.Findings = append(in.Findings, decision.Finding{Source: "proxy", Class: "secret", Check: builtin.CheckProxySecretHold, RuleID: builtin.CheckProxySecretHold, Certainty: "known", Severity: secretSeverity})
				break
			}
		}
	})
	v := decision.Evaluate(in)
	if c.journalDir != "" {
		_ = decision.Write(c.journalDir, in, v)
	}
	if v.Action == decision.Hold {
		dec = Decision{Hold: true, Reason: fmtReason(reason)}
	}
	return recs, dec
}

func fmtReason(category string) string {
	return sprintf(holdReason, category)
}

// scanMessage returns m's secrets, scanning only the first time a message
// with this digest and these checks on is seen in the session.
func (c *SecretCheck) scanMessage(ss *session, m Message, sw Switches) []secretHit {
	memo := m.Digest
	for _, id := range []string{CheckSecretInPrompt, CheckSecretInToolResult} {
		if sw.Mode(id) == "off" {
			memo += "|" + id + "-off"
		}
	}
	if hits, ok := ss.secrets[memo]; ok {
		return hits
	}
	var hits []secretHit
	for _, p := range m.Parts {
		rule, cp := ruleFor(p.Kind)
		if rule == "" || p.Text == "" || sw.Mode(rule) == "off" {
			continue
		}
		found, truncated := secrets.Windowed(c.Detect, p.Text)
		seen := map[string]bool{}
		for _, h := range found {
			match := h.Span
			if match == "" {
				// The span could not be located: key the finding by the
				// message so it is still recorded once.
				match = m.Digest
			}
			fp, keyID, err := c.Fingerprint("secret:"+h.Category, match)
			if err != nil || seen[fp] {
				continue
			}
			seen[fp] = true
			hits = append(hits, secretHit{rule: rule, category: h.Category, checkpoint: cp, fp: fp, keyID: keyID,
				tool: clip(p.ToolName, 128), truncated: truncated})
		}
	}
	ss.secrets[memo] = hits
	return hits
}

func (c *SecretCheck) record(ref string, rc RequestContext, h secretHit) store.Record {
	safety := map[string]any{
		"finding_id":     store.FindingID(ref, "proxy", h.rule, h.fp, rc.RequestID),
		"rule_id":        h.rule,
		"corpus_version": corpusVersion,
		"category":       secretCategory,
		"severity":       secretSeverity,
		"checkpoint":     h.checkpoint,
		"mode":           "monitor",
		"outcome":        "watched",
		"truncated":      h.truncated,
		"source":         "proxy",
		"fingerprint":    h.fp,
		"key_id":         h.keyID,
	}
	if h.tool != "" {
		safety["tool"] = h.tool
	}
	return store.Record{V: store.RecordVersion, TS: c.Now().UTC(), SessionRef: ref, Provider: rc.Provider,
		RequestID: rc.RequestID, Safety: safety, DedupeKey: store.DedupeKey(ref, h.rule, h.fp), Origin: store.OriginProxy}
}

// clip keeps at most n runes.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func itoa(n int) string { return strconv.Itoa(n) }
