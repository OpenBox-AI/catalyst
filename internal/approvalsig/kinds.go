package approvalsig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// What may happen to a lasting record without asking the developer again,
// and how it reads in a consent window, is the record kind's own business:
// the package that declares a lasting kind registers both. A signer that
// does not trust its caller (the Windows approval service) applies them to
// the bytes it is given, so code injected into a signed client can neither
// widen a record by resealing it nor have the developer read one text while
// another record is signed.

// ResealRule reports whether newBody, a record's signed fields as JSON, is a
// change of oldBody this kind allows without a new confirmation (a goal
// revision moving forward, a continuation token, a value made stricter). It
// returns nil for an allowed change and a reason otherwise. Both bodies are
// already known to be of this kind.
type ResealRule func(oldBody, newBody []byte) error

// Describer renders one record's signed fields, as JSON, as the text a
// consent window shows for it: what it lets through, where, under which
// rule. It must read only the body, never the caller's words.
type Describer func(body []byte) (string, error)

var (
	kindsMu     sync.RWMutex
	resealRules = map[string]ResealRule{}
	describers  = map[string]Describer{}
)

// RegisterKind records a lasting kind's reseal rule and describer. A record
// package calls it in init, beside DeclareLasting. A nil rule means the kind
// is never resealed without a confirmation.
func RegisterKind(kind string, reseal ResealRule, describe Describer) {
	kindsMu.Lock()
	defer kindsMu.Unlock()
	if reseal != nil {
		resealRules[kind] = reseal
	}
	if describe != nil {
		describers[kind] = describe
	}
}

// BodyOf splits a Message of this version into its kind and its signed
// fields' JSON.
func BodyOf(msg []byte) (kind string, body []byte, ok bool) {
	rest, found := bytes.CutPrefix(msg, messagePrefix())
	if !found {
		return "", nil, false
	}
	k, b, found := bytes.Cut(rest, []byte{0})
	if !found || len(k) == 0 {
		return "", nil, false
	}
	return string(k), b, true
}

// ErrResealRefused is a reseal that is not the change its kind allows.
var ErrResealRefused = errors.New("approvalsig: that change to a confirmed record needs a new confirmation")

// CheckReseal reports whether msg may replace prev, both Messages, without a
// new confirmation: same kind, and the change is one the kind's rule allows.
// A lasting kind with no rule is never resealed.
func CheckReseal(prev, msg []byte) error {
	pk, pb, ok1 := BodyOf(prev)
	nk, nb, ok2 := BodyOf(msg)
	if !ok1 || !ok2 {
		return fmt.Errorf("%w: not approval records", ErrResealRefused)
	}
	if pk != nk {
		return fmt.Errorf("%w: %s cannot become %s", ErrResealRefused, pk, nk)
	}
	kindsMu.RLock()
	rule := resealRules[pk]
	kindsMu.RUnlock()
	if rule == nil {
		return fmt.Errorf("%w: %s is never resealed", ErrResealRefused, pk)
	}
	if err := rule(pb, nb); err != nil {
		return fmt.Errorf("%w: %v", ErrResealRefused, err)
	}
	return nil
}

// Describe renders msg, a Message of a lasting kind, with its kind's
// describer: the text a consent window shows for the record it signs.
func Describe(msg []byte) (string, error) {
	k, b, ok := BodyOf(msg)
	if !ok {
		return "", errors.New("approvalsig: not an approval record")
	}
	kindsMu.RLock()
	d := describers[k]
	kindsMu.RUnlock()
	if d == nil {
		return plainDescription(k, b)
	}
	return d(b)
}

// plainDescription is a record with no describer of its own, shown as its
// kind and every signed field: plainer than a kind's own text, but still
// read from the record, never from the caller.
func plainDescription(kind string, body []byte) (string, error) {
	m, err := topLevel(body)
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(kind)
	for _, k := range keys {
		v := string(m[k])
		var s string
		if json.Unmarshal(m[k], &s) == nil {
			v = s // a string field reads as its text, quoted once below
		}
		fmt.Fprintf(&b, "\n  %s: %s", k, Quote(v, 200))
	}
	return b.String(), nil
}

// SameExcept reports whether two JSON objects are equal in every top-level
// field but those named: the usual shape of a reseal rule.
func SameExcept(oldBody, newBody []byte, fields ...string) error {
	o, err := topLevel(oldBody)
	if err != nil {
		return err
	}
	n, err := topLevel(newBody)
	if err != nil {
		return err
	}
	skip := map[string]bool{}
	for _, f := range fields {
		skip[f] = true
	}
	for k, v := range o {
		if skip[k] {
			continue
		}
		if !bytes.Equal(v, n[k]) {
			return fmt.Errorf("%s changed", k)
		}
	}
	for k := range n {
		if _, had := o[k]; !had && !skip[k] {
			return fmt.Errorf("%s added", k)
		}
	}
	return nil
}

func topLevel(body []byte) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("not a record: %v", err)
	}
	return m, nil
}
