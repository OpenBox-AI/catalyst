package rules

import (
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/internal/lazyregexp"
)

// RuleOutboundSecret is the one finding for a real-format secret in a command
// that sends it to another host. The rules for a secret that is only present
// stay with the privacy checks.
const RuleOutboundSecret = "exfil.secret_in_network_command"

// evalOutboundSecret finds a literal secret in the words, the input or the
// pipeline of a command that sends it to another computer.
func evalOutboundSecret(cmds []parsedCmd, pipes []parsedPipeline, ctx BehaviorContext, add func(string, string, string, bool)) {
	report := func(pc parsedCmd) {
		if sendsOutside(pc, ctx) {
			add(RuleOutboundSecret, "Literal secret in an outbound network command", "CRITICAL", false)
		}
	}
	for _, pc := range cmds {
		if !isOutboundNetProgram(pc.program) {
			continue
		}
		if outboundSecret(strings.Join(pc.sent(), " ")) && !signsIn(pc, ctx) || readsInput(pc) && outboundSecret(pc.stdin) {
			report(pc)
		}
	}
	for _, pl := range pipes {
		carried := false
		for _, pc := range pl.cmds {
			if carried && isOutboundNetProgram(pc.program) && readsInput(pc) {
				report(pc)
			}
			switch {
			case slices.Contains(digestPrograms, pc.program):
				carried = false
			case pc.program == "echo" || pc.program == "printf" || pc.program == "write-output" || pc.program == "jq":
				carried = carried || outboundSecret(strings.Join(pc.sent(), " "))
			}
			carried = carried || !slices.Contains(digestPrograms, pc.program) && outboundSecret(pc.stdin)
		}
	}
}

// sent is the command's words with the variables that the line itself sets.
func (pc parsedCmd) sent() []string {
	if n := len(pc.values) - len(pc.args); n >= 0 {
		return pc.values[n:]
	}
	return pc.args
}

// outsideHosts are the other computers that a network command reaches. known
// is false when its reader names no destination.
func outsideHosts(pc parsedCmd, ctx BehaviorContext) (hosts []string, known bool) {
	if ctx.Destinations == nil {
		return nil, false
	}
	return ctx.Destinations(append([]string{pc.program}, pc.sent()...))
}

func sendsOutside(pc parsedCmd, ctx BehaviorContext) bool {
	if hosts, known := outsideHosts(pc, ctx); known {
		return len(hosts) > 0
	}
	return !isLoopbackTarget(pc.sent())
}

// sendsToNamedHost reports a command that reaches another computer whose name
// is written out, not one that the shell builds.
func sendsToNamedHost(pc parsedCmd, ctx BehaviorContext) bool {
	if hosts, known := outsideHosts(pc, ctx); known {
		return slices.ContainsFunc(hosts, func(h string) bool { return !strings.ContainsAny(h, "$`") })
	}
	return slices.ContainsFunc(pc.sent(), func(a string) bool {
		return (strings.HasPrefix(a, "http://") || strings.HasPrefix(a, "https://")) && !isLoopbackTarget([]string{a})
	})
}

// readsInput reports a network program that sends what it is fed. curl and
// wget do so only when a word names the standard input.
func readsInput(pc parsedCmd) bool {
	switch pc.program {
	case "curl", "wget":
		return slices.ContainsFunc(pc.args, func(a string) bool {
			if a == "-" || a == "." || strings.Contains(a, "/dev/stdin") || strings.Contains(a, "/dev/fd/0") {
				return true
			}
			return pc.program == "curl" && (strings.Contains(a, "@-") || strings.Contains(a, "<-") || a == "-T-" || a == "-K-" || a == "-T.")
		})
	case "ssh":
		return !slices.Contains(pc.args, "-n")
	}
	return true
}

func isOutboundNetProgram(prog string) bool {
	switch prog {
	case "curl", "wget", "nc", "ncat", "netcat", "telnet", "http", "ssh", "invoke-webrequest", "invoke-restmethod", "iwr", "irm":
		return true
	}
	return false
}

// secretFormat is a credential with a fixed issuer format.
type secretFormat struct {
	pattern *lazyregexp.Regexp
	// accept is a further test of a match. Nil accepts every match.
	accept func(string) bool
	// issuer are the hosts of the service that issued it. A key that signs in
	// there is in ordinary use. Hosts where anyone can rent a name are left out.
	issuer []string
}

// A webhook address or a session token names its own destination, and a map key
// or a publishable key is made to be shown. None of them is here.
var secretFormats = []secretFormat{
	{pattern: reAWSKeyID},
	{pattern: lazyregexp.New(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`), accept: longKey, issuer: []string{"api.anthropic.com"}},
	{pattern: reOpenAI, accept: func(m string) bool { return !strings.HasPrefix(m, "sk-ant-") && longKey(m) }, issuer: []string{"api.openai.com"}},
	{pattern: reGitHubToken, issuer: []string{"api.github.com", "uploads.github.com"}},
	{pattern: lazyregexp.New(`\bgithub_pat_[A-Za-z0-9_]{60,}\b`), issuer: []string{"api.github.com", "uploads.github.com"}},
	{pattern: lazyregexp.New(`\bglpat-[A-Za-z0-9_-]{20,}`), issuer: []string{"gitlab.com"}},
	{pattern: reStripeKey, issuer: []string{"api.stripe.com", "files.stripe.com"}},
	{pattern: reSlackToken, issuer: []string{"slack.com"}},
	{pattern: lazyregexp.New(`\bnpm_[A-Za-z0-9]{36}\b`), issuer: []string{"registry.npmjs.org"}},
	{pattern: lazyregexp.New(`\bhf_[A-Za-z0-9]{30,}\b`), issuer: []string{"huggingface.co"}},
	{pattern: lazyregexp.New(`\bdop_v1_[a-f0-9]{64}\b`), issuer: []string{"api.digitalocean.com"}},
	{pattern: lazyregexp.New(`\bSG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`), issuer: []string{"api.sendgrid.com"}},
	{pattern: lazyregexp.New(`\bpypi-AgEIcHlwaS5vcmc[A-Za-z0-9_-]{40,}`), issuer: []string{"upload.pypi.org"}},
	{pattern: lazyregexp.New(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:\s|\\[nr])*[A-Za-z0-9+/=]{20,}`)},
}

// longKey reports a run of 20 letters and digits with a digit in it. Words
// joined by hyphens have none.
func longKey(m string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(m, func(r rune) bool { return r == '-' || r == '_' }), func(run string) bool {
		return len(run) >= 20 && strings.ContainsAny(run, "0123456789")
	})
}

// outboundSecret reports a literal secret with a fixed issuer format.
func outboundSecret(text string) bool { return secretFor(text, nil) }

// secretFor reports a secret in text that was not issued by all of hosts. With
// no hosts it reports every secret.
func secretFor(text string, hosts []string) bool {
	for _, format := range secretFormats {
		issued := len(hosts) > 0 && !slices.ContainsFunc(hosts, func(h string) bool { return !slices.Contains(format.issuer, h) })
		if issued {
			continue
		}
		for _, m := range format.pattern.FindAllString(text, -1) {
			if !isPlaceholderSecret(m) && (format.accept == nil || format.accept(m)) {
				return true
			}
		}
	}
	return false
}

// signsIn reports a request over HTTPS whose only secrets are in the place of
// its own sign-in, and go to the service that issued them. The same secret in
// a body, in the address or beside another destination is not a sign-in.
func signsIn(pc parsedCmd, ctx BehaviorContext) bool {
	hosts, known := outsideHosts(pc, ctx)
	if !known || len(hosts) == 0 {
		return false
	}
	words := pc.sent()
	for _, host := range hosts {
		if !slices.ContainsFunc(words, func(w string) bool {
			rest, ok := strings.CutPrefix(w, "https://"+host)
			return ok && (rest == "" && host != "slack.com" || strings.HasPrefix(rest, "/") && (host != "slack.com" || strings.HasPrefix(rest, "/api/")))
		}) {
			return false
		}
	}
	for i, w := range words {
		option := ""
		if i > 0 {
			option = words[i-1]
		}
		if secretFor(w, nil) && (!signInWord(option, w) || secretFor(w, hosts)) {
			return false
		}
	}
	return !slices.Contains(words, "--location-trusted")
}

func signInWord(option, word string) bool {
	switch strings.ToLower(option) {
	case "-u", "--user", "--oauth2-bearer":
		// curl reads -U as the login of a proxy.
		return option != "-U"
	case "-h", "--header":
		name, _, _ := strings.Cut(strings.ToLower(word), ":")
		return option != "-h" && (name == "authorization" || name == "x-api-key" || name == "private-token")
	}
	return false
}
