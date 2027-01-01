package decision

import (
	"maps"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/zricethezav/gitleaks/v8/detect"
)

//   - Deterministic + stateless + concurrency-safe: the pattern set is
//     compiled once at package init; Redact reads no shared mutable state, so
//     the server can call it from parallel connection handlers with no lock
//     (no I/O either).
//   - Local-only (INV-1/INV-2): it never logs the content or the secret, never
//     performs I/O.

const (
	redactedPrefix = "OPENBOX_REDACTED"

	minAssignmentValueLen = 8

	minEntropyTokenLen = 24
	entropyThreshold   = 4.5
)

type namedPattern struct {
	category   string
	re         *regexp.Regexp
	valueGroup int
	// minLen is the shortest value redacted; minAssignmentValueLen when 0.
	minLen int
	// format is the detector's evidence: true when it recognises a
	// credential by its format (a provider prefix, a PEM block, a JWT's
	// shape, the password slot of a URL, a bearer credential, an AWS
	// secret by its own variable name and length), false when it decides
	// from a credential word and a value's length alone. Only a format
	// detector's values are proven (CategoryGrade).
	format bool
	// notSecret, when set, reports a match whose value protects nothing
	// although it has the detector's shape. It is given the whole text and the
	// match's submatch indexes in it (so it can read what follows the match),
	// and decides the redaction and the finding together: a value it clears
	// is neither replaced nor reported.
	notSecret func(text string, loc []int) bool
}

type secretDetector struct {
	patterns []namedPattern
	gitleaks *detect.Detector
}

// defaultSecretDetector lazy, deliberately.
var defaultSecretDetector = sync.OnceValue(newSecretDetector)

func newSecretDetector() *secretDetector {
	// Tests call newSecretDetector freely, so this must stay cheap: the
	// patterns are compiled once.
	return &secretDetector{gitleaks: gitleaksDetector(), patterns: namedPatterns}
}

// namedPatterns are OpenBox's own detectors, in the order they run: a
// specific category ahead of the generic assignment, so the specific one
// wins.
var namedPatterns = []namedPattern{
	{category: "private_key", format: true, re: regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)},
	{category: "aws_key", format: true, re: regexp.MustCompile(`\b(?:AKIA|ASIA|AGPA|AIDA|AROA|ANPA|ANVA|A3T)[0-9A-Z]{16}\b`)},
	{category: "github_token", format: true, re: regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`)},
	{category: "github_token", format: true, re: regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}\b`)},
	{category: "slack_token", format: true, re: regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
	{category: "google_api_key", format: true, re: regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`)},
	{category: "stripe_key", format: true, re: regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[0-9A-Za-z]{16,}\b`)},
	{category: "ai_api_key", format: true, re: regexp.MustCompile(`\bsk-(?:ant-)?[A-Za-z0-9_\-]{20,}\b`)},
	{category: "jwt", format: true, re: regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{5,}\.eyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]{5,}\b`)},
	// An HTTP bearer credential (Authorization: Bearer <token>), whatever
	// the token's shape; only the token goes. The scheme's slot holds a
	// credential by definition, so this is a format.
	{category: "bearer_token", format: true, valueGroup: 2, re: regexp.MustCompile(`(?i)(\bbearer\s+)([A-Za-z0-9\-._~+/]{16,}=*)`)},
	// The password in a URL's user info (postgres://user:pass@host),
	// whatever its length: a connection string is the one place a short
	// password is written out in full. The host stops at any character a host
	// cannot hold (, ; & | = @), so a following URL's scheme is never
	// swallowed by it. The password runs to the LAST @ before the path, as a
	// client reads it, so a password that holds an @ is redacted whole and
	// its tail is not left behind as the "host". A reference, or a known
	// placeholder sent to this machine alone, is not a secret
	// (protectsNothing).
	{category: "url_password", format: true, valueGroup: 2, minLen: 1, notSecret: protectsNothing,
		re: regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.\-]*://[^\s:/?#@'"]*:)([^\s/?#'"]+)(@)(\[[0-9a-f:.]+\]|[^\s/?#'"\\:,;&|=@]*)`)},
	// Meta Model API key: LLM|<app id>|<secret>, pipes possibly
	// URL-encoded. Its own shape rule because the pipes split it into
	// fragments the entropy pass never sees whole, and it is ahead of
	// secret_assignment so the specific category wins.
	{category: "meta_api_key", format: true, re: regexp.MustCompile(`\bLLM(?:\||%7[Cc])\d{10,}(?:\||%7[Cc])[A-Za-z0-9_\-]{20,}`)},
	// An AWS secret access key by its assignment name, ahead of the
	// generic assignment so the specific category wins. Written without
	// an assignment it is caught by shape (redactAWSSecretKeys).
	{category: "aws_secret_key", format: true, valueGroup: 2, re: regexp.MustCompile(`(?i)((?:aws[_-]?)?secret[_-]?access[_-]?key[\\"']*\s*[:=]\s*[\\"']*)([A-Za-z0-9/+]{40})(["']?)`)},
	// The generic assignment: a credential word, then any value of 8 or
	// more characters. It recognises a name, not a format. Code that gets
	// the value from elsewhere holds none (assignedByCode).
	{category: "secret_assignment", valueGroup: 2, notSecret: assignedByCode, re: regexp.MustCompile(`(?i)((?:api[_-]?key|secret|token|password|passwd|pwd|access[_-]?key|auth[_-]?token|client[_-]?secret)[\\"']*\s*[:=]\s*[\\"']*)([^\s"',;]{8,})(["']?)`)},
	// private[_-]?key gets its own entry rather than joining the generic
	// list above: the generic value group is charset-agnostic at 8+ chars,
	// which would also match this plan's own Go source
	// (`WorkloadPrivateKey: creds.WorkloadPrivateKey,`). Restricting the
	// value group to the base64 charset at 64+ chars catches a real
	// PKCS8 DER key (over a kilobyte of base64) while a Go identifier --
	// short, and delimited by `.` or `(`, neither in the charset -- never
	// reaches that length here.
	{category: "secret_assignment", valueGroup: 2, re: regexp.MustCompile(`(?i)((?:private[_-]?key)[\\"']*\s*[:=]\s*[\\"']*)([A-Za-z0-9+/=_-]{64,})(["']?)`)},
}

// isValueTerminator the generic assignment pattern's value group excludes
// whitespace, quotes, commas and semicolons, so those can never be swallowed.
func isValueTerminator(b byte) bool {
	switch b {
	case '\\', '}', ']', ')':
		return true
	}
	return false
}

// Redact scans text and returns (redacted, categories, changed). Categories is
// the sorted, de-duplicated set of pattern categories that fired (never the
// secret itself; INV-2). Changed reports whether any redaction was applied;
// when false, redacted == text and categories is nil (so the caller can
// cheaply skip a no-op).
func (d *secretDetector) Redact(text string) (redacted string, categories []string, changed bool) {
	if text == "" {
		return text, nil, false
	}
	catSet := map[string]struct{}{}
	out := text

	for i := range d.patterns {
		p := d.patterns[i]
		// MatchString first: ReplaceAllStringFunc allocates even when it replaces nothing.
		if !p.re.MatchString(out) {
			continue
		}
		if p.notSecret != nil {
			out = redactJudged(out, p, catSet)
			continue
		}
		out = p.re.ReplaceAllStringFunc(out, func(m string) string {
			if p.valueGroup == 0 {
				catSet[p.category] = struct{}{}
				return placeholder(p.category)
			}
			loc := p.re.FindStringSubmatchIndex(m)
			g := p.valueGroup
			if loc == nil || len(loc) < 2*(g+1) || loc[2*g] < 0 {
				return m // group did not participate → leave untouched (safe)
			}
			val := m[loc[2*g]:loc[2*g+1]]
			minLen := p.minLen
			if minLen == 0 {
				minLen = minAssignmentValueLen
			}
			if len(val) < minLen || strings.Contains(val, redactedPrefix) {
				return m
			}
			end := loc[2*g+1]
			for end > loc[2*g] && isValueTerminator(m[end-1]) {
				end--
			}
			if end == loc[2*g] {
				return m
			}
			catSet[p.category] = struct{}{}
			return m[:loc[2*g]] + placeholder(p.category) + m[end:]
		})
	}
	out = redactAWSSecretKeys(out, catSet)
	out = redactGitleaks(d.gitleaks, out, catSet)

	out = d.redactEntropy(out, catSet)
	if out == text {
		return text, nil, false
	}
	return out, sortedCategories(catSet), true
}

// passDetectors are the detectors written as a pass rather than a pattern,
// with their evidence (namedPattern.format): the entropy pass guesses from
// a value's randomness after an assignment; the AWS secret pass
// (redactAWSSecretKeys) recognises the 40-character AWS secret beside AWS
// context, as its assignment pattern does by name.
var passDetectors = []struct {
	category string
	format   bool
}{{category: "entropy"}, {category: "aws_secret_key", format: true}}

// macUserFolder is the folder macOS makes for each account's temporary files.
// Its random name is in every such path, and is no secret.
var macUserFolder = regexp.MustCompile(`^(?:/private)?/var/folders/[a-z0-9_]{2}/[a-z0-9_]{28,32}/[CT](?:/|$)`)

func (d *secretDetector) redactEntropy(text string, catSet map[string]struct{}) string {
	var b strings.Builder
	b.Grow(len(text))
	n := len(text)
	i := 0
	for i < n {
		if !isSecretChar(text[i]) {
			b.WriteByte(text[i])
			i++
			continue
		}
		j := i
		for j < n && isSecretChar(text[j]) {
			j++
		}
		start := i
		if loc := macUserFolder.FindStringIndex(text[i:j]); loc != nil {
			start += loc[1] // only what follows the folder is judged
			b.WriteString(text[i:start])
		}
		tok := text[start:j]
		if len(tok) >= minEntropyTokenLen &&
			!strings.Contains(tok, redactedPrefix) &&
			precededByAssignment(text, i) &&
			shannonEntropy(tok) >= entropyThreshold {
			catSet["entropy"] = struct{}{}
			b.WriteString(placeholder("entropy"))
		} else {
			b.WriteString(tok)
		}
		i = j
	}
	return b.String()
}

// awsSecretKeyLen is the length of an AWS secret access key: 40 characters
// of the base64 alphabet.
const awsSecretKeyLen = 40

// awsSecretContextWindow is how far before a candidate a word naming it as a
// secret is looked for ("secret wJalr…", "the secret key is wJalr…").
const awsSecretContextWindow = 32

// redactAWSSecretKeys removes AWS secret access keys written without an
// assignment (`key AKIA… and secret wJalr…`), which the assignment rules
// cannot see and the entropy pass skips for want of a `=` or `:`. The shape
// alone (40 base64 characters) also fits other strings, so a candidate must
// mix upper and lower case with a digit, '/' or '+' (a git SHA is lower-case
// hex) and sit beside AWS context: an access key id in the same text, or the
// word "secret" or "aws" just before it.
func redactAWSSecretKeys(text string, catSet map[string]struct{}) string {
	_, hasKeyID := catSet["aws_key"]
	var b strings.Builder
	n := len(text)
	last := 0
	for i := 0; i < n; {
		if !isSecretChar(text[i]) {
			i++
			continue
		}
		j := i
		for j < n && isSecretChar(text[j]) {
			j++
		}
		boundedLeft := i == 0 || !isBase64Byte(text[i-1])
		boundedRight := j == n || !isBase64Byte(text[j])
		if j-i == awsSecretKeyLen && boundedLeft && boundedRight &&
			awsSecretShape(text[i:j]) && (hasKeyID || awsSecretNamedBefore(text, i)) {
			b.WriteString(text[last:i])
			b.WriteString(placeholder("aws_secret_key"))
			catSet["aws_secret_key"] = struct{}{}
			last = j
		}
		i = j
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func isBase64Byte(c byte) bool { return isSecretChar(c) || c == '=' || c == '_' || c == '-' }

func awsSecretShape(tok string) bool {
	var upper, lower, other bool
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		switch {
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		default:
			other = true
		}
	}
	return upper && lower && other
}

func awsSecretNamedBefore(text string, start int) bool {
	from := max(0, start-awsSecretContextWindow)
	before := strings.ToLower(text[from:start])
	return strings.Contains(before, "secret") || strings.Contains(before, "aws")
}

func precededByAssignment(text string, start int) bool {
	k := start - 1
	for k >= 0 {
		switch text[k] {
		case ' ', '\t', '"', '\'', '\\':
			k--
		case '=', ':':
			return true
		default:
			return false
		}
	}
	return false
}

func isSecretChar(b byte) bool {
	switch {
	case b >= 'A' && b <= 'Z':
		return true
	case b >= 'a' && b <= 'z':
		return true
	case b >= '0' && b <= '9':
		return true
	case b == '+' || b == '/':
		return true
	}
	return false
}

// redactJudged is a pattern's redaction when the pattern has a judge
// (namedPattern.notSecret): each match is judged in the text it sits in, so
// the judge can read what follows it.
func redactJudged(text string, p namedPattern, catSet map[string]struct{}) string {
	var b strings.Builder
	last := 0
	for _, loc := range p.re.FindAllStringSubmatchIndex(text, -1) {
		g := p.valueGroup
		if len(loc) < 2*(g+1) || loc[2*g] < 0 {
			continue
		}
		val := text[loc[2*g]:loc[2*g+1]]
		minLen := p.minLen
		if minLen == 0 {
			minLen = minAssignmentValueLen
		}
		if len(val) < minLen || strings.Contains(val, redactedPrefix) || p.notSecret(text, loc) {
			continue
		}
		end := loc[2*g+1]
		for end > loc[2*g] && isValueTerminator(text[end-1]) {
			end--
		}
		if end == loc[2*g] {
			continue
		}
		catSet[p.category] = struct{}{}
		b.WriteString(text[last:loc[2*g]])
		b.WriteString(placeholder(p.category))
		last = end
	}
	b.WriteString(text[last:])
	return b.String()
}

// codeValue is the right side of an assignment in program code that holds no
// value of its own: a call whose arguments are plain names or short numbers,
// or a read of a named environment variable. A quoted argument, other than
// the variable's name, may be the credential, so it is not matched.
var codeValue = func() *regexp.Regexp {
	const (
		name = `[A-Za-z_][A-Za-z0-9_]{0,39}(?:\.[A-Za-z_][A-Za-z0-9_]{0,39})*`
		arg  = `(?:[A-Za-z_][A-Za-z0-9_]{0,39}=)?(?:` + name + `|[0-9]{1,6})`
		args = `\([ ]*(?:` + arg + `(?:,[ ]*` + arg + `)*)?[ ]*\)`
		env  = `\\?["'][A-Z][A-Z0-9_]{0,63}\\?["']`
	)
	return regexp.MustCompile(`^(?:` + name + args + `(?:\.` + name + `|` + args + `|\[[0-9]{1,6}\])*` +
		`|os\.environ\[` + env + `\]|(?:os\.environ\.get|os\.getenv|os\.Getenv)\(` + env + `\)|process\.env\.[A-Z][A-Z0-9_]{0,63}` +
		`)(?:[\s;,)\]}"]|\\n|$)`)
}()

// assignedByCode reports a secret_assignment match whose value is program
// code, as in "secret = store.cursor_secret(db)". Only an unquoted value
// after "= " is read as code: KEY=value and "key: value" are how settings
// files write a credential. loc are the match's submatch indexes in text:
// group 1 is the name with its separator, group 2 the value.
func assignedByCode(text string, loc []int) bool {
	return strings.HasSuffix(text[loc[2]:loc[3]], "= ") && codeValue.MatchString(text[loc[4]:])
}

// urlPasswordReference is a password written as a reference the shell or
// the program resolves (${VAR}, $VAR, %VAR%, $(…)), not as its value.
var urlPasswordReference = regexp.MustCompile(`^(?:\$\{?[A-Za-z_][A-Za-z0-9_]*\}?|%[A-Za-z_][A-Za-z0-9_]*%|\$\(.*\))$`)

// placeholderPasswords are the passwords a tutorial or a throwaway database
// ships with. They are names, not secrets, and are cleared only on this
// machine. How short or how repetitive a password is says nothing about
// whether it is real: a short random password is as much a credential as a
// long one.
var placeholderPasswords = map[string]bool{
	"password": true, "passwd": true, "pass": true, "pw": true, "postgres": true, "mysql": true, "root": true, "admin": true,
	"secret": true, "changeme": true, "example": true, "test": true, "guest": true, "default": true,
}

// protectsNothing reports a url_password match that is a reference or a
// known placeholder and goes to this machine alone: the whole authority, up
// to the next / ? # quote or whitespace, is one loopback host (with a port).
// Anything else (a second host, a remote one, any other password) is a
// secret. loc are the match's submatch indexes in text: group 2 is the
// password, group 4 the host.
func protectsNothing(text string, loc []int) bool {
	if len(loc) < 10 || loc[4] < 0 || loc[8] < 0 {
		return false
	}
	pw := text[loc[4]:loc[5]]
	if !urlPasswordReference.MatchString(pw) && !placeholderPasswords[strings.ToLower(pw)] {
		return false
	}
	end := loc[9]
	for end < len(text) && !strings.ContainsRune("/?#'\" \t\r\n\\", rune(text[end])) {
		end++
	}
	if end < len(text) && text[end] == '\\' {
		// A backslash ends the authority for some URL parsers and is part
		// of the user info for others; either reading may name another host.
		return false
	}
	if !loopbackAuthority(text[loc[8]:end]) {
		return false
	}
	return queryNamesOnlyLoopback(text[end:])
}

// queryNamesOnlyLoopback reports that the query string that starts rest
// (when it has one) names no host but this machine. A client such as libpq
// takes the host, its address or a service name from the query and lets it
// override the authority, so a loopback authority proves nothing alone.
func queryNamesOnlyLoopback(rest string) bool {
	if i := strings.IndexAny(rest, "#'\" \t\r\n"); i >= 0 {
		rest = rest[:i]
	}
	_, q, found := strings.Cut(rest, "?")
	if !found {
		return true
	}
	for _, pair := range strings.FieldsFunc(q, func(r rune) bool { return r == '&' || r == ';' }) {
		key, val, _ := strings.Cut(pair, "=")
		// A key may be percent-encoded (ho%73t is host): a client decodes it
		// before it reads the name, and so must this. A key that cannot be
		// decoded may be any name at all.
		for range 2 {
			dec, err := url.QueryUnescape(key)
			if err != nil {
				return false
			}
			key = dec
		}
		key = strings.ToLower(key)
		if !strings.Contains(key, "host") && !strings.Contains(key, "addr") && !strings.Contains(key, "serv") {
			continue
		}
		if dec, err := url.QueryUnescape(val); err == nil {
			val = dec
		}
		for _, h := range strings.Split(val, ",") {
			if !loopbackAuthority(h) {
				return false
			}
		}
	}
	return true
}

// loopbackAuthority reports a URL authority (the part after user@) that is
// exactly one loopback host, with or without a port.
func loopbackAuthority(a string) bool {
	if strings.HasPrefix(a, "[") {
		host, rest, ok := strings.Cut(a[1:], "]")
		if !ok || (rest != "" && (!strings.HasPrefix(rest, ":") || !validPort(rest[1:]))) {
			return false
		}
		return loopbackHost(host)
	}
	host, port, hasPort := strings.Cut(a, ":")
	if hasPort && !validPort(port) {
		return false
	}
	return loopbackHost(host)
}

func validPort(p string) bool {
	if p == "" || len(p) > 5 {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
	}
	return true
}

// loopbackHost reports a host that is this machine by what it is, not by its
// name: localhost, 127.0.0.0/8, ::1 and the unspecified address a local
// server listens on. A name that merely ends in .localhost, or Docker's name
// for the host, resolves wherever the machine's resolver says.
func loopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func shannonEntropy(s string) float64 {
	if s == "" {
		return 0
	}
	var freq [256]int
	for i := 0; i < len(s); i++ {
		freq[s[i]]++
	}
	n := float64(len(s))
	e := 0.0
	for _, c := range freq {
		if c == 0 {
			continue
		}
		p := float64(c) / n
		e -= p * math.Log2(p)
	}
	return e
}

// Placeholder is what a value of category is replaced with
// (${OPENBOX_REDACTED_SECRET_ASSIGNMENT} for secret_assignment), so a
// caller can count or name the replacements without seeing a value.
func Placeholder(category string) string { return placeholder(category) }

func placeholder(category string) string {
	var b strings.Builder
	b.Grow(len(redactedPrefix) + len(category) + 4)
	b.WriteString("${")
	b.WriteString(redactedPrefix)
	b.WriteByte('_')
	for i := 0; i < len(category); i++ {
		c := category[i]
		switch {
		case c >= 'a' && c <= 'z':
			b.WriteByte(c - 32)
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_':
			b.WriteByte(c)
		default:
			b.WriteByte('_')
		}
	}
	b.WriteByte('}')
	return b.String()
}

func sortedCategories(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(set))
}
