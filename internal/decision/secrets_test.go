package decision

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestRedact_NamedPatterns asserts each high-confidence format is detected,
// redacted to an env-var-ref placeholder, and reports its category; and that
// the original secret never survives in the redacted output.
func TestRedact_NamedPatterns(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		secret string // must NOT appear in the output
		cat    string
	}{
		{"aws_key", "aws = AKIAIOSFODNN7EXAMPLE done", "AKIAIOSFODNN7EXAMPLE", "aws_key"},
		{"github_pat", "tok ghp_" + strings.Repeat("a", 36) + " end", "ghp_" + strings.Repeat("a", 36), "github_token"},
		{"github_fine", "github_pat_" + strings.Repeat("A", 22) + " x", "github_pat_" + strings.Repeat("A", 22), "github_token"},
		{"slack", "xoxb-123456789012-abcdefghijkl here", "xoxb-123456789012-abcdefghijkl", "slack_token"},
		{"google", "AIza" + strings.Repeat("B", 35) + " z", "AIza" + strings.Repeat("B", 35), "google_api_key"},
		{"stripe", "sk_live_" + strings.Repeat("c", 24), "sk_live_" + strings.Repeat("c", 24), "stripe_key"},
		{"ai_key", "sk-ant-" + strings.Repeat("d", 40), "sk-ant-" + strings.Repeat("d", 40), "ai_api_key"},
		{"jwt", "eyJhbGciOi.eyJzdWIiOi.abcdefghij tail", "eyJhbGciOi.eyJzdWIiOi.abcdefghij", "jwt"},
		{"bearer", "curl -H 'Authorization: Bearer abcdabcdabcd1234' x", "abcdabcdabcd1234", "bearer_token"},
		{"bearer_header_json", `{"Authorization":["bearer opaque.token-value_01"]}`, "opaque.token-value_01", "bearer_token"},
	}
	d := newSecretDetector()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, cats, changed := d.Redact(c.in)
			if !changed {
				t.Fatalf("%s: expected a redaction, got none (out=%q)", c.name, out)
			}
			if strings.Contains(out, c.secret) {
				t.Errorf("%s: secret survived in output: %q", c.name, out)
			}
			if !strings.Contains(out, "${"+redactedPrefix) {
				t.Errorf("%s: no env-var placeholder in %q", c.name, out)
			}
			if !slices.Contains(cats, c.cat) {
				t.Errorf("%s: categories = %v, want to include %q", c.name, cats, c.cat)
			}
		})
	}
}

// TestRedact_PEMBlock redacts a whole multi-line private-key block.
func TestRedact_PEMBlock(t *testing.T) {
	in := "before\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA...\n-----END RSA PRIVATE KEY-----\nafter"
	out, cats, changed := newSecretDetector().Redact(in)
	if !changed || strings.Contains(out, "MIIEpAIBAAKCAQEA") {
		t.Fatalf("PEM not redacted: %q", out)
	}
	if !strings.HasPrefix(out, "before\n") || !strings.HasSuffix(out, "\nafter") {
		t.Errorf("surrounding text not preserved: %q", out)
	}
	if !slices.Contains(cats, "private_key") {
		t.Errorf("categories = %v, want private_key", cats)
	}
}

// TestRedact_AssignmentValueOnly redacts the value of a KEY=value assignment
// while preserving the key and quoting (a partial patch, not a whole-line
// blank).
func TestRedact_AssignmentValueOnly(t *testing.T) {
	in := `password = "hunter2secret9999"`
	out, cats, changed := newSecretDetector().Redact(in)
	if !changed {
		t.Fatalf("assignment not redacted")
	}
	if strings.Contains(out, "hunter2secret9999") {
		t.Errorf("value survived: %q", out)
	}
	if !strings.Contains(out, "password") || !strings.Contains(out, `"`) {
		t.Errorf("key/quote not preserved: %q", out)
	}
	if !slices.Contains(cats, "secret_assignment") {
		t.Errorf("categories = %v", cats)
	}
}

// A password in a database or connection URL is redacted whatever its
// length; the user, host and the rest of the URL stay readable.
func TestRedact_URLPassword(t *testing.T) {
	r := NewRedactor()
	for _, c := range []struct{ in, secret, keep string }{
		{"psql postgres://admin:S3cr3tP4ss@db.internal:5432/app", "S3cr3tP4ss", "postgres://admin:"},
		{`DATABASE_URL="mysql://root:pw@db.example.com/shop"`, ":pw@", "@db.example.com/shop"},
		{`DATABASE_URL="mysql://root:Xq7!v9Lw2Rz@127.0.0.1/shop"`, "Xq7!v9Lw2Rz", "@127.0.0.1/shop"},
		{"redis-cli -u redis://:hunter2@cache:6379", "hunter2", "@cache:6379"},
		{"git clone https://deploy:tok3n-v@lue@github.com/o/r.git", "tok3n", "github.com/o/r.git"},
	} {
		out, cats, changed := r.RedactText(c.in)
		if !changed || strings.Contains(out, c.secret) || !strings.Contains(out, c.keep) {
			t.Errorf("%q -> %q (%v)", c.in, out, cats)
		}
	}
	for _, plain := range []string{"see https://example.com/a:b@c", "mailto:someone@example.com", "http://localhost:8080/x"} {
		if out, _, changed := r.RedactText(plain); changed {
			t.Errorf("%q changed to %q", plain, out)
		}
	}
}

// A referenced password, or a known placeholder, in a URL to this machine
// alone protects nothing and never leaves it: it is neither redacted nor
// reported. The same password to any other host, a second host, or any other
// password to this machine, still is (secrets_url_evasion_test.go).
func TestRedact_URLPasswordToThisMachine(t *testing.T) {
	r := NewRedactor()
	for _, plain := range []string{
		"psql postgres://postgres:postgres@localhost:5432/app",
		"psql postgresql://app:password@127.0.0.1/app",
		"curl http://admin:pw@127.10.0.3:8080/health",
		"DATABASE_URL=postgres://u:password@0.0.0.0:5432/db",
		"DATABASE_URL=postgres://u:${PGPASSWORD}@localhost/db",
		"DATABASE_URL=postgres://u:$PGPASSWORD@localhost/db",
		"set DATABASE_URL=postgres://u:%PGPASSWORD%@localhost/db",
	} {
		if out, cats, changed := r.RedactText(plain); changed {
			t.Errorf("%q redacted to %q (%v)", plain, out, cats)
		}
	}
	for _, c := range []struct{ in, secret string }{
		{"psql postgres://postgres:postgres@db.example.com/app", "postgres@db"},
		{"psql postgres://postgres:postgres@10.0.0.5/app", "postgres@10"},
		{"psql postgres://postgres:postgres@localhost.example.com/app", "postgres@localhost.example"},
		{"psql postgres://app:Xq7!v9Lw2Rz@localhost/app", "Xq7!v9Lw2Rz"},
		{"psql postgres://app:${PGPASSWORD}@db.example.com/app", "${PGPASSWORD}"},
	} {
		out, cats, changed := r.RedactText(c.in)
		if !changed || strings.Contains(out, c.secret) {
			t.Errorf("%q -> %q (%v): want the password redacted", c.in, out, cats)
		}
	}
}

// TestRedact_Entropy catches a long high-entropy base64 token in a value
// position.
func TestRedact_Entropy(t *testing.T) {
	tok := "aB3xK9pLmQ7rT2vW8yZ1cD4fG6hJ0nS5uE7iO3q"
	// The keys are chosen NOT to collide with a named-pattern key (api_key,
	// token and the rest), so what fires is the generic entropy fallback rather
	// than secret_assignment.
	for _, in := range []string{"value: " + tok, `blobval=` + tok, `nonce = "` + tok + `"`} {
		out, cats, changed := newSecretDetector().Redact(in)
		if !changed || strings.Contains(out, tok) {
			t.Fatalf("assigned high-entropy token not redacted: %q → %q", in, out)
		}
		if !slices.Contains(cats, "entropy") {
			t.Errorf("categories = %v, want entropy", cats)
		}
	}
}

// TestRedact_EntropyBlobsNotCorrupted: on-by-default
// entropy redaction must NOT corrupt free-floating base64 blobs that are not
// in a value position; data: URIs, PEM certificate lines, minified/embedded
// assets.
func TestRedact_EntropyBlobsNotCorrupted(t *testing.T) {
	blobs := []string{
		"-----BEGIN CERTIFICATE-----\nMIIDdzCCAl+gAwIBAgIEAgICADANBgkqhkiG9w0BAQsFADBaMQswCQYDVQQGEwJV\nUzAeFw0xNjA4MTcyMDM2NTVaFw0xNzA4MTcyMDM2NTVaMFoxCzAJBgNVBAYTAlVT\n-----END CERTIFICATE-----",
		"const img = load('data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAC0lEQVR42mNk')",
	}
	d := newSecretDetector()
	for _, s := range blobs {
		out, cats, changed := d.Redact(s)
		if changed {
			t.Errorf("blob corrupted by entropy pass: %q → %q (cats=%v)", s, out, cats)
		}
	}
}

// TestRedact_NoFalsePositives asserts ordinary prose/code is NOT redacted; the
// low-false-positive posture. Includes a git SHA and a UUID (hex ≤4.0
// bits, below the 4.5 entropy floor) that must survive.
func TestRedact_NoFalsePositives(t *testing.T) {
	safe := []string{
		"package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hello world\") }",
		"the quick brown fox jumps over the lazy dog several times in a row here",
		"commit 5abcf11e3fa73ac6ebb5f4095aa00d430ab6b282 fixed the bug", // git SHA (hex)
		"id = 550e8400-e29b-41d4-a716-446655440000 // a uuid",           // UUID (hex+dashes)
		"const maxLen = 512 // a short constant, not a secret",
		"the bearer of this letter is welcome", // the word alone
		"the API takes Bearer authentication",  // a word, not a token
	}
	d := newSecretDetector()
	for _, s := range safe {
		out, cats, changed := d.Redact(s)
		if changed {
			t.Errorf("false positive: %q redacted → %q (cats=%v)", s, out, cats)
		}
	}
}

// The random name of a Mac account's temporary folder is no secret, and what
// is under it is still judged.
func TestRedact_MacTemporaryFolder(t *testing.T) {
	const folder = "/var/folders/q7/x8k2m4bj1zv9d3nh6wtcfr5p0000gn/T/"
	d := newSecretDetector()
	for _, in := range []string{
		"d=" + folder + `openbox-scratch-501/a189ec95b2c8; mkdir -p "$d"`,
		"TMPDIR=/private" + folder,
	} {
		if out, cats, changed := d.Redact(in); changed {
			t.Errorf("%q redacted to %q (%v)", in, out, cats)
		}
	}
	tok := "aB3xK9pLmQ7rT2vW8yZ1cD4fG6hJ0nS5uE7iO3q"
	if out, _, _ := d.Redact("d=" + folder + tok); strings.Contains(out, tok) || !strings.Contains(out, folder) {
		t.Errorf("a random name under the folder: %q", out)
	}
}

// TestRedact_NoOpAndEmpty: empty input and no-secret input return unchanged,
// nil cats.
func TestRedact_NoOpAndEmpty(t *testing.T) {
	d := newSecretDetector()
	for _, s := range []string{"", "just some ordinary text"} {
		out, cats, changed := d.Redact(s)
		if changed || out != s || cats != nil {
			t.Errorf("Redact(%q) = (%q,%v,%v), want unchanged", s, out, cats, changed)
		}
	}
}

// TestRedact_PlaceholderNotReRedacted testRedact_Idempotentish: re-running on
// an already-redacted body does not re-redact the inserted placeholders (no
// runaway rewriting).
func TestRedact_PlaceholderNotReRedacted(t *testing.T) {
	d := newSecretDetector()
	once, _, _ := d.Redact("token = AKIAIOSFODNN7EXAMPLE")
	twice, _, changed := d.Redact(once)
	if changed || twice != once {
		t.Errorf("placeholder re-redacted: %q → %q", once, twice)
	}
}

// TestRedact_ConcurrentSafe runs the shared detector from many goroutines
// (-race).
func TestRedact_ConcurrentSafe(t *testing.T) {
	in := "key AKIAIOSFODNN7EXAMPLE and password=\"supersecretvalue123\""
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, _, changed := defaultSecretDetector().Redact(in)
			if !changed || strings.Contains(out, "AKIAIOSFODNN7EXAMPLE") {
				t.Errorf("concurrent redaction wrong: %q", out)
			}
		}()
	}
	wg.Wait()
}

// TestRedact_JSONShapedSecrets jSON shape.
//   - SecretAssignment required the keyword adjacent to the `:`/`=`, and a
//     JSON
func TestRedact_JSONShapedSecrets(t *testing.T) {
	d := newSecretDetector()
	const entropyTok = "aB3xQ9vK2mZ7pL4wR8tY6nH1jF5sD0gC"

	for _, c := range []struct {
		name, in, secret, cat string
	}{
		{"unescaped json, keyword", `{"password":"hunter2-prod-db-2026"}`, "hunter2-prod-db-2026", "secret_assignment"},
		{"unescaped json, spaced", `{"api_key": "abcdefghijklmnop"}`, "abcdefghijklmnop", "secret_assignment"},
		{"escaped json, keyword", `{"stdout":"{\"password\":\"hunter2-prod-db-2026\"}"}`, "hunter2-prod-db-2026", "secret_assignment"},
		{"escaped json, entropy", `{"stdout":"{\"key\":\"` + entropyTok + `\"}"}`, entropyTok, "entropy"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, cats, changed := d.Redact(c.in)
			if !changed {
				t.Fatalf("not redacted at all: %s", c.in)
			}
			if strings.Contains(out, c.secret) {
				t.Errorf("secret survived: %s", out)
			}
			if !containsCat(cats, c.cat) {
				t.Errorf("categories = %v, want %q", cats, c.cat)
			}
		})
	}

	// The value group must not swallow the backslash that terminates a JSON
	// string, or the redacted output stops being parseable; and this text is
	// carried inside a JSON body on the wire.
	t.Run("escaping survives", func(t *testing.T) {
		in := `{"stdout":"{\"password\":\"hunter2-prod-db-2026\"}"}`
		out, _, _ := d.Redact(in)
		if !strings.Contains(out, `\"}`) {
			t.Errorf("the closing escaped quote was consumed by the redaction: %s", out)
		}
	})

	// Excluding `\` from the value charset outright would silently stop redacting
	// this, which is why the pattern only refuses a backslash as the last
	// character.
	t.Run("windows path value still redacted", func(t *testing.T) {
		in := `password=C:\Users\dev\secret.key`
		out, cats, changed := d.Redact(in)
		if !changed || strings.Contains(out, `C:\Users\dev\secret.key`) {
			t.Errorf("a backslash-bearing value must still be redacted: out=%q cats=%v", out, cats)
		}
	})
}

// TestRedact_ValueEndingInBackslash a value whose last character is a raw
// backslash must still be redacted.
func TestRedact_ValueEndingInBackslash(t *testing.T) {
	d := newSecretDetector()

	for _, c := range []struct {
		name, in, secret string
	}{
		{"eight chars ending in a backslash", `password=abcdefg\`, "abcdefg"},
		{"nine chars ending in a backslash", `password=abcdefgh\`, "abcdefgh"},
		{"windows directory value", `client_secret=C:\Users\dev\`, `C:\Users\dev`},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, cats, changed := d.Redact(c.in)
			if !changed {
				t.Fatalf("not redacted at all: %s", c.in)
			}
			if strings.Contains(out, c.secret) {
				t.Errorf("secret survived: %s", out)
			}
			if !containsCat(cats, "secret_assignment") {
				t.Errorf("categories = %v, want secret_assignment", cats)
			}
		})
	}

	t.Run("all-backslash value is left alone", func(t *testing.T) {
		in := `password=` + strings.Repeat(`\`, 10)
		out, _, changed := d.Redact(in)
		if changed || out != in {
			t.Errorf("a value of only backslashes must not report a redaction: out=%q changed=%v", out, changed)
		}
	})
}

// workloadPrivateKeyFixture generates a real PKCS8 DER key at runtime, never a
// literal in source: a literal ≥64-char base64 value here would itself be
// rewritten by the local write-time redactor hook once this rule exists.
func workloadPrivateKeyFixture(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	b64 := base64.StdEncoding.EncodeToString(der)
	if len(b64) < 64 {
		t.Fatalf("fixture too short to exercise the ≥64-char rule: %d chars", len(b64))
	}
	return b64
}

// TestWorkloadPrivateKeyAssignmentIsRedactedDeterministically the
// OPENBOX_WORKLOAD_PRIVATE_KEY value (a ~1.2KB base64 PKCS8 DER key) must not
// depend on the entropy floor: it gets its own secret_assignment rule, keyed
// on the private_key keyword and a base64-charset, ≥64-char value.
func TestWorkloadPrivateKeyAssignmentIsRedactedDeterministically(t *testing.T) {
	b64 := workloadPrivateKeyFixture(t)
	d := newSecretDetector()

	for _, tc := range []struct{ name, in string }{
		{"single-quoted, as WriteEnvFile emits", "OPENBOX_WORKLOAD_PRIVATE_KEY='" + b64 + "'"},
		{"export, unquoted", "export OPENBOX_WORKLOAD_PRIVATE_KEY=" + b64},
		{"nested json", `"private_key": "` + b64 + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, cats, changed := d.Redact(tc.in)
			if !changed {
				t.Fatalf("not redacted at all: %s", tc.in)
			}
			if strings.Contains(out, b64) {
				t.Errorf("key survived: %s", out)
			}
			if !containsCat(cats, "secret_assignment") {
				t.Errorf("categories = %v, want secret_assignment (deterministic), not a fall-through", cats)
			}
			if containsCat(cats, "entropy") {
				t.Errorf("categories = %v; the deterministic rule must fire before entropy ever sees this value", cats)
			}
		})
	}
}

// TestPrivateKeyRuleIgnoresGoFieldAssignments the value group is restricted to
// the base64 charset at 64+ chars specifically so this plan's own Go source
// (a struct field assignment, a `:=` declaration, a short string literal)
// survives untouched; a `.` or `(` in real Go code breaks the charset run well
// under the 64-char floor.
func TestPrivateKeyRuleIgnoresGoFieldAssignments(t *testing.T) {
	d := newSecretDetector()
	for _, in := range []string{
		"WorkloadPrivateKey: creds.WorkloadPrivateKey,",
		"privateKey := x509.ParsePKCS8PrivateKey(der)",
		`PrivateKey: "short"`,
	} {
		out, cats, changed := d.Redact(in)
		if changed {
			t.Errorf("false positive: %q redacted -> %q (cats=%v)", in, out, cats)
		}
	}
}

func containsCat(cats []string, want string) bool {
	for _, c := range cats {
		if c == want {
			return true
		}
	}
	return false
}

// TestRedact_JSONTerminatorsSurvive is the parseability control.
func TestRedact_JSONTerminatorsSurvive(t *testing.T) {
	r := NewRedactor()
	// That is a type change and it is inherent to the placeholder design; the
	// structural break; a swallowed closer; is the defect this test exists for,
	// and it is asserted on every case.
	for name, tc := range map[string]struct {
		in, secret string
		parses     bool
	}{
		"unquoted value closing an object": {`{"auth_token": 1755123456789}`, "1755123456789", false},
		"unquoted value closing an array":  {`[{"password":12345678},{"a":1}]`, "12345678", false},
		"nested escaped JSON":              {`{"stdout":"{\"secret\":1755123456789}"}`, "1755123456789", true},
		"quoted value closing an object":   {`{"api_key":"abcdefgh12345678"}`, "abcdefgh12345678", true},
		"unquoted value closing both":      {`{"secrets":[{"token":98765432}]}`, "98765432", false},
	} {
		t.Run(name, func(t *testing.T) {
			out, _, changed := r.RedactText(tc.in)
			if !changed {
				t.Fatalf("nothing was redacted in %q; the secret shipped", tc.in)
			}
			if strings.Contains(out, tc.secret) {
				t.Errorf("secret %q survived: %s", tc.secret, out)
			}
			bare := placeholderPattern.ReplaceAllString(out, "")
			for _, closer := range []string{"}", "]"} {
				if want, got := strings.Count(tc.in, closer), strings.Count(bare, closer); got < want {
					t.Errorf("%d of %d %q closers were swallowed: %s", want-got, want, closer, out)
				}
			}
			if tc.parses {
				var doc any
				if err := json.Unmarshal([]byte(out), &doc); err != nil {
					t.Errorf("redacted output no longer parses as JSON (%v): %s", err, out)
				}
			}
		})
	}
}

var placeholderPattern = regexp.MustCompile(`\$\{OPENBOX_REDACTED_[A-Z0-9_]+\}`)

// metaKeyFixture builds a Meta Model API key shape at runtime so no
// key-shaped literal ever lands in the source (the local redaction hook would
// rewrite it on disk).
func metaKeyFixture(sep string) string {
	return "LLM" + sep + strings.Repeat("6", 15) + sep + strings.Repeat("Ab3_x-", 5)
}

// TestRedact_MetaAPIKey a Meta key is caught by its own shape in every context
// it appears in, not only next to a credential-like key name.
func TestRedact_MetaAPIKey(t *testing.T) {
	key := metaKeyFixture("|")
	enc := metaKeyFixture("%7C")
	cases := []struct{ name, in, secret string }{
		{"bare", "the key is " + key + " ok", key},
		{"bearer", "Authorization: Bearer " + key, key},
		{"muse_auth_set", "muse auth set " + key, key},
		{"json_value", `{"api_key":"` + key + `","model":"x"}`, key},
		{"json_unlabelled", `{"value":"` + key + `"}`, key},
		{"url_query", "https://example.test/v1?k=" + key + "&x=1", key},
		{"url_encoded", "https://example.test/v1?k=" + enc + "&x=1", enc},
	}
	d := newSecretDetector()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, cats, changed := d.Redact(c.in)
			if !changed || strings.Contains(out, c.secret) {
				t.Fatalf("key survived: changed=%v out=%q", changed, out)
			}
			if strings.Contains(out, strings.Repeat("6", 15)) || strings.Contains(out, "Ab3_x-") {
				t.Fatalf("a key fragment survived: %q", out)
			}
			if !slices.Contains(cats, "meta_api_key") {
				t.Errorf("categories = %v, want meta_api_key", cats)
			}
		})
	}
}

// TestRedact_MetaAPIKeyNoFalsePositive ordinary pipes next to "LLM" (markdown
// tables, short ids) are left alone.
func TestRedact_MetaAPIKeyNoFalsePositive(t *testing.T) {
	d := newSecretDetector()
	for _, in := range []string{
		"| LLM|model | cost |",
		"LLM|12345|shortvalue",
		"LLM|" + strings.Repeat("7", 12) + "|tooshort",
		"route=LLM|gpt|default",
	} {
		if out, cats, changed := d.Redact(in); changed && slices.Contains(cats, "meta_api_key") {
			t.Errorf("false positive on %q -> %q", in, out)
		}
	}
}

// TestRedact_AWSSecretAccessKey uses the AWS documentation's example pair: the
// secret access key must go whether it is assigned by name or written loose
// beside its key id ("key AKIA… and secret wJalr…"), so the trace never keeps
// it.
func TestRedact_AWSSecretAccessKey(t *testing.T) {
	const keyID = "AKIAIOSFODNN7EXAMPLE"
	const secret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	cases := []struct{ name, in, cat string }{
		{"prompt beside key id", "Deploy with this key " + keyID + " and secret " + secret, "aws_secret_key"},
		{"named loose", "the secret key is " + secret, "aws_secret_key"},
		{"ini assignment", "aws_secret_access_key = " + secret, "aws_secret_key"},
		{"env assignment", "AWS_SECRET_ACCESS_KEY=" + secret, "aws_secret_key"},
		{"json assignment", `{"aws_secret_access_key": "` + secret + `"}`, "aws_secret_key"},
		{"key id only context", keyID + " " + secret, "aws_secret_key"},
	}
	d := newSecretDetector()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, cats, changed := d.Redact(c.in)
			if !changed || strings.Contains(out, secret) {
				t.Fatalf("secret survived: %q", out)
			}
			if !slices.Contains(cats, c.cat) {
				t.Errorf("categories %v lack %q", cats, c.cat)
			}
		})
	}
}

// TestRedact_AWSSecretShapeNeedsContext: 40 base64 characters alone are not
// enough; a git SHA, or a mixed-case token with nothing naming it a secret,
// is left alone.
func TestRedact_AWSSecretShapeNeedsContext(t *testing.T) {
	d := newSecretDetector()
	for _, in := range []string{
		"commit 9fceb02d0ae598e95dc970b74767f19372d61af8 merged",
		"path wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY in the bundle",
	} {
		if out, _, changed := d.Redact(in); changed {
			t.Errorf("redacted %q -> %q", in, out)
		}
	}
}

// Code that gets a credential from elsewhere holds none, so it is left as it
// is. Anything that can hold the value itself is still redacted.
func TestRedact_AssignmentFromCode(t *testing.T) {
	r := NewRedactor()
	for _, code := range []string{
		"secret = store.cursor_secret(db)",
		"secret = store.cursor_secret(db)\nfor name, cursor in cases:",
		`{"command":"secret = store.cursor_secret(db)\nprint(1)"}`,
		"secret := store.CursorSecret(ctx, db)",
		"token = next_token(tokens, limit=20)",
		"password = getpass()",
		"token = client.auth.login(user).token",
		"secret = rows.fetch_first(db)[0]",
		"api_key = os.environ['SERVICE_API_KEY']",
		`{"command":"api_key = os.environ[\"SERVICE_API_KEY\"]"}`,
		`token := os.Getenv("SERVICE_TOKEN")`,
		"const token = process.env.SERVICE_TOKEN;",
	} {
		if out, cats, changed := r.RedactText(code); changed {
			t.Errorf("%q changed to %q (%v)", code, out, cats)
		}
	}
	const value = "hunter2prod9"
	for _, in := range []string{
		"password = " + value,
		`password = "` + value + `"`,
		"PASSWORD=" + value + "(db)",
		"password: " + value + "(db)",
		`password = "` + value + `(db)"`,
		"password = " + value + "(db)!x",
		"password = " + value + "(db",
		`token = authenticate_with("` + value + `")`,
		`token = os.environ.get("SERVICE_TOKEN", "` + value + `")`,
		"token = os.environ['" + value + "']",
	} {
		if _, cats, changed := r.RedactText(in); !changed {
			t.Errorf("%q was left as it is", in)
		} else if !slices.Contains(cats, "secret_assignment") {
			t.Errorf("%q: categories %v", in, cats)
		}
	}
	// The other detectors still read what the code holds.
	key := "AKIA" + "IOSFODNN7EXAMPLE"
	if out, _, _ := r.RedactText("secret = store.load(" + key + ")"); strings.Contains(out, key) {
		t.Errorf("an access key in an argument survived: %q", out)
	}
}
