package session

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// A value the session has already seen as a path segment or a query value
// of a URL (in the developer's prompt, an earlier tool input, or a tool
// result the model read) is an identifier the developer exposed: a design
// file's key, a document's id. The secret check on an outbound call does
// not report a generic match of such a value. The state keeps a keyed
// fingerprint of each value (KindURLIdentifier), never the value.

// KindURLIdentifier is the fingerprint kind a URL identifier is keyed under.
const KindURLIdentifier = "url_identifier"

// urlIdentifiersKept bounds how many URL identifiers a state remembers,
// newest last.
const urlIdentifiersKept = 256

// A URL value shorter than minURLValueLen is not kept: no generic secret
// detector reports a value that short. One longer than maxURLValueLen is
// not an identifier anyone pastes.
const (
	minURLValueLen = 8
	maxURLValueLen = 256
)

// maxURLValues bounds the values read from one text.
const maxURLValues = 64

var urlRE = regexp.MustCompile("(?i)\\bhttps?://[^\\s\"'<>`\\\\]+")

// URLValues returns the path segments and query values of the http and
// https URLs in text, percent-decoded, each once, in order of appearance.
func URLValues(text string) []string {
	var out []string
	add := func(v string) {
		if len(v) >= minURLValueLen && len(v) <= maxURLValueLen && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	for _, raw := range urlRE.FindAllString(text, -1) {
		u, err := url.Parse(strings.TrimRight(raw, ".,;:!?)]}"))
		if err != nil || u.Host == "" {
			continue
		}
		for _, seg := range strings.Split(u.EscapedPath(), "/") {
			if v, err := url.PathUnescape(seg); err == nil {
				add(v)
			}
		}
		q, _ := url.ParseQuery(u.RawQuery)
		for _, vs := range q {
			for _, v := range vs {
				add(v)
			}
		}
		if len(out) >= maxURLValues {
			return out[:maxURLValues]
		}
	}
	return out
}

// RecordURLIdentifiers remembers the fingerprints fps (KindURLIdentifier)
// as values seen in a URL this session.
func RecordURLIdentifiers(st *State, fps []string) {
	for _, fp := range fps {
		if fp == "" {
			continue
		}
		st.URLIdentifiers = append(slices.DeleteFunc(st.URLIdentifiers, func(x string) bool { return x == fp }), fp)
	}
	if n := len(st.URLIdentifiers); n > urlIdentifiersKept {
		st.URLIdentifiers = append([]string(nil), st.URLIdentifiers[n-urlIdentifiersKept:]...)
	}
}

// SeenInURL reports whether the fingerprint fp (KindURLIdentifier) was
// recorded as a value seen in a URL this session.
func SeenInURL(st State, fp string) bool {
	return fp != "" && slices.Contains(st.URLIdentifiers, fp)
}
