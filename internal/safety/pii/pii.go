// Package pii finds personal data in a prompt or a tool call: email
// addresses, phone numbers, US social security numbers, IBANs and payment
// card numbers, checksummed where the format has a checksum.
package pii

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// CheckID is the catalogue id of the personal-data check.
const CheckID = "personal_data"

// maxScan bounds the text scanned per input.
const maxScan = 512 << 10

type detector struct {
	name, title string
	// grade is what a match carries: proven for a value with a checksum
	// (IBAN, card number), inferred for one recognised by its shape alone.
	grade check.Grade
	re    *regexp.Regexp
	// accept validates a match at [start,end) of s and returns its
	// normalised form.
	accept func(s string, start, end int) (string, bool)
}

var (
	emailRE = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9](?:[a-z0-9\-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9\-]*[a-z0-9])?)*\.[a-z]{2,}\b`)
	phoneRE = regexp.MustCompile(`\+[1-9]\d{7,14}\b|(?:\+?1[-. ]?)?(?:\([2-9]\d{2}\)\s?|\b[2-9]\d{2}[-. ])[2-9]\d{2}[-. ]\d{4}\b`)
	ssnRE   = regexp.MustCompile(`\b(\d{3})-(\d{2})-(\d{4})\b`)
	ibanRE  = regexp.MustCompile(`\b[A-Z]{2}\d{2}[ ]?[A-Z0-9]`)
	cardRE  = regexp.MustCompile(`\b(?:\d[ -]?){12,18}\d\b`)

	detectors = []detector{
		{name: "email", title: "Email address", grade: check.GradeInferred, re: emailRE, accept: acceptEmail},
		{name: "phone", title: "Phone number", grade: check.GradeInferred, re: phoneRE, accept: acceptPhone},
		{name: "us-ssn", title: "US social security number", grade: check.GradeInferred, re: ssnRE, accept: acceptSSN},
		{name: "iban", title: "IBAN", grade: check.GradeProven, re: ibanRE, accept: nil},
		{name: "card-number", title: "Payment card number", grade: check.GradeProven, re: cardRE, accept: acceptCard},
	}
)

// Rules lists the rule ids of this check with the grade each match carries.
func Rules() map[string]check.Grade {
	out := make(map[string]check.Grade, len(detectors))
	for _, d := range detectors {
		out[CheckID+"/"+d.name] = d.grade
	}
	return out
}

// Check is the personal-data check.
type Check struct{ Fingerprint check.Fingerprinter }

// ID implements check.Check.
func (c *Check) ID() string { return CheckID }

// Evaluate implements check.Check: the prompt, or every string value of the
// tool call's input.
func (c *Check) Evaluate(_ context.Context, in check.Input) []check.Result {
	var out []check.Result
	seen := map[string]bool{}
	scan := func(path, s string) {
		if len(s) > maxScan {
			s = s[:maxScan]
		}
		digits := strings.ContainsAny(s, "0123456789")
		for _, d := range detectors {
			if !d.possible(s, digits) {
				continue
			}
			for _, loc := range d.re.FindAllStringIndex(s, -1) {
				norm, ok := d.match(s, loc[0], loc[1])
				if !ok || seen[d.name+norm] {
					continue
				}
				seen[d.name+norm] = true
				r := check.Result{Check: CheckID, Rule: CheckID + "/" + d.name, Title: d.title, Severity: check.SeverityMedium, Path: path, Grade: d.grade}
				out = append(out, check.Hit(c.Fingerprint, r, r.Rule, norm))
			}
		}
	}
	if in.Prompt != "" {
		scan("prompt", in.Prompt)
		return out
	}
	if len(in.Input) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(in.Input, &v); err != nil {
		return nil
	}
	budget := maxScan
	walk(v, "tool_input", func(path, s string) {
		if budget <= 0 {
			return
		}
		if len(s) > budget {
			s = s[:budget]
		}
		budget -= len(s)
		scan(path, s)
	})
	return out
}

// Redact replaces in s every value the check reports as personal data
// with marker, keeping the rest of s, and reports whether it replaced any.
// Unlike Evaluate it scans the whole of s.
func Redact(s, marker string) (string, bool) {
	type span struct{ start, end int }
	var spans []span
	digits := strings.ContainsAny(s, "0123456789")
	for _, d := range detectors {
		if !d.possible(s, digits) {
			continue
		}
		for _, loc := range d.re.FindAllStringIndex(s, -1) {
			end := loc[1]
			if d.name == "iban" {
				_, n, ok := ibanRead(s[loc[0]:])
				if !ok {
					continue
				}
				end = loc[0] + n
			} else if _, ok := d.accept(s, loc[0], loc[1]); !ok {
				continue
			}
			spans = append(spans, span{loc[0], end})
		}
	}
	if len(spans) == 0 {
		return s, false
	}
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	var b strings.Builder
	at := 0
	for _, sp := range spans {
		if sp.end <= at {
			continue // inside a value already replaced
		}
		if sp.start >= at {
			b.WriteString(s[at:sp.start])
			b.WriteString(marker)
		} // else it overlaps the value just replaced, which the marker covers
		at = sp.end
	}
	b.WriteString(s[at:])
	return b.String(), true
}

// possible is a cheap prefilter: an email needs '@', every other detector
// needs a digit, so a text without them skips the full regex pass.
func (d detector) possible(s string, digits bool) bool {
	if d.name == "email" {
		return strings.IndexByte(s, '@') >= 0
	}
	return digits
}

func (d detector) match(s string, start, end int) (string, bool) {
	if d.name == "iban" {
		return ibanAt(s[start:])
	}
	return d.accept(s, start, end)
}

func walk(v any, path string, fn func(path, s string)) {
	switch x := v.(type) {
	case string:
		fn(path, x)
	case []any:
		for _, el := range x {
			walk(el, path+"[]", fn)
		}
	case map[string]any:
		for k, el := range x {
			walk(el, path+"."+k, fn)
		}
	}
}

func acceptEmail(s string, start, end int) (string, bool) {
	m := strings.ToLower(s[start:end])
	local, domain, _ := strings.Cut(m, "@")
	if local == "noreply" || local == "no-reply" || strings.HasPrefix(local, "noreply+") {
		return "", false
	}
	for _, ex := range []string{"example.com", "example.org", "example.net"} {
		if domain == ex || strings.HasSuffix(domain, "."+ex) {
			return "", false
		}
	}
	if end < len(s) && s[end] == ':' {
		return "", false // user@host:path is an scp or git remote
	}
	return m, true
}

func acceptPhone(s string, start, end int) (string, bool) {
	var b strings.Builder
	for i := start; i < end; i++ {
		if c := s[i]; c >= '0' && c <= '9' || c == '+' {
			b.WriteByte(c)
		}
	}
	if start > 0 && (s[start-1] >= '0' && s[start-1] <= '9') {
		return "", false
	}
	return b.String(), true
}

func acceptSSN(s string, start, end int) (string, bool) {
	m := ssnRE.FindStringSubmatch(s[start:end])
	if m == nil {
		return "", false
	}
	area, group, serial := m[1], m[2], m[3]
	if area == "000" || area == "666" || area[0] == '9' || group == "00" || serial == "0000" {
		return "", false
	}
	return area + group + serial, true
}

func acceptCard(s string, start, end int) (string, bool) {
	var b strings.Builder
	for i := start; i < end; i++ {
		if c := s[i]; c >= '0' && c <= '9' {
			b.WriteByte(c)
		}
	}
	d := b.String()
	if len(d) < 13 || len(d) > 19 || !cardIIN(d) || !luhn(d) {
		return "", false
	}
	return d, true
}
