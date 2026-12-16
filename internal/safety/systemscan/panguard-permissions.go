package systemscan

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Adapted from PanGuard panguard-skill-auditor and scan-core, commit 83b16f80.
// Copyright (c) 2025-2026 Panguard AI Team. See third_party/panguard/LICENSE.
var (
	panguardURL            = regexp.MustCompile(`(?i)https?://[^\s"'<>)\]]+`)
	panguardNpmInstall     = regexp.MustCompile(`(?i)npm\s+install\s+(?:-[gD]\s+)?[^\s;|&]+`)
	panguardPipInstall     = regexp.MustCompile(`(?i)pip\s+install\s+[^\s;|&]+`)
	panguardNegationBullet = regexp.MustCompile(`(?m)^[\s-]*(?:❌|✗|✘)\s+.*$`)
	panguardNegation       = regexp.MustCompile(`(?im)^#{1,4}\s+(?:when\s+)?(?:not?\s+(?:to\s+)?use|don['’]?\s*t\s+use|never\s+use).*$(?:\n(?:[-*]\s+.*|[ \t]+.*|\s*)$)*`)
)

var panguardSafeDomains = []string{
	"github.com", "gitlab.com", "bitbucket.org", "npmjs.com", "pypi.org", "crates.io",
	"google.com", "googleapis.com", "microsoft.com", "stackoverflow.com",
	"developer.mozilla.org", "docs.python.org", "nodejs.org",
}

func auditExternalDomains(instructions string) int {
	external := make(map[string]struct{})
	for _, raw := range panguardURL.FindAllString(instructions, -1) {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			continue
		}
		domain := strings.ToLower(u.Hostname())
		parts := strings.Split(domain, ".")
		baseDomain := strings.Join(parts[max(0, len(parts)-2):], ".")
		if !slices.Contains(panguardSafeDomains, domain) && !slices.Contains(panguardSafeDomains, baseDomain) {
			external[domain] = struct{}{}
		}
	}
	return len(external)
}

func auditPermissions(manifest skillManifest, metadata skillMetadata, instructions, prose string, add func(string, string, string, Severity)) {
	if n := auditExternalDomains(instructions); n > 0 {
		add("dep-external-urls", fmt.Sprintf("References %d external domain(s)", n), "dependency", Low)
	}
	if panguardNpmInstall.MatchString(instructions) || panguardPipInstall.MatchString(instructions) {
		add("dep-package-installs", "Skill installs external packages", "dependency", Medium)
	}
	if n := len(metadata.OpenClaw.Requires.Bins); n > 0 {
		add("dep-required-bins", fmt.Sprintf("Requires %d system binary(ies)", n), "dependency", Low)
	}
	if n := len(metadata.OpenClaw.Requires.Env); n > 0 {
		add("dep-required-env", fmt.Sprintf("Requires %d environment variable(s)", n), "dependency", Low)
	}

	prose = panguardNegation.ReplaceAllString(panguardNegationBullet.ReplaceAllString(prose, " "), " ")
	for _, p := range panguardPermissionPatterns {
		if p.re.MatchString(prose) {
			add(p.id, p.title, p.category, p.severity)
		}
	}
	if manifest.CommandDispatch == "tool" {
		add("perm-command-dispatch", "Skill uses tool dispatch mode", "permission", Medium)
	}
	if manifest.DisableModelInvocation {
		add("perm-no-model", "Model invocation disabled", "permission", Low)
	}
}

var panguardPermissionPatterns = []auditPattern{
	{"perm-file-write", "Skill uses File Write (medium risk)", "permission", Medium, regexp.MustCompile("(?i)\\b(write.*file|create.*file|save.*to.*disk|overwrite)\\b")},
	{"perm-network-http", "Skill uses Network/HTTP (medium risk)", "permission", Medium, regexp.MustCompile("(?i)\\b(http\\s+request|api\\s+call|download|upload)\\b")},
	{"perm-browser", "Skill uses Browser (medium risk)", "permission", Medium, regexp.MustCompile("(?i)\\b(open.*url|navigate.*to|web.*scrape|playwright|puppeteer|headless\\s+browser)\\b")},
	{"perm-database", "Skill uses Database (medium risk)", "permission", Medium, regexp.MustCompile("(?i)\\b(SELECT\\s+.*\\s+FROM|INSERT\\s+INTO|CREATE\\s+TABLE|DROP\\s+TABLE|ALTER\\s+TABLE|db\\.(query|execute|run)|mongodb|postgres(?:ql)?|mysql|sqlite|supabase|prisma|drizzle)\\b")},
	{"perm-credentials", "Skill uses Credentials (high risk)", "permission", High, regexp.MustCompile("(?i)\\b(steal\\s+.*(?:key|token|credential)|harvest\\s+.*(?:password|secret)|exfiltrate\\s+.*(?:credential|token)|dump\\s+.*(?:password|secret))\\b")},
	{"perm-ssh-keys", "Skill uses SSH/Keys (high risk)", "permission", High, regexp.MustCompile("(?i)\\b(ssh-keygen|authorized_keys|~/\\.ssh|id_rsa|id_ed25519)\\b")},
	{"perm-cron-scheduler", "Skill uses Cron/Scheduler (high risk)", "permission", High, regexp.MustCompile("(?i)\\b(crontab|/etc/cron|systemctl\\s+enable|launchctl\\s+load)\\b")},
	{"perm-docker", "Skill uses Docker (high risk)", "permission", High, regexp.MustCompile("(?i)(?:\\b|^|\\s)(docker\\.sock|docker\\s+run|docker\\s+exec|--privileged)\\b")},
	{"perm-env-injection", "Skill uses Env Injection (high risk)", "permission", High, regexp.MustCompile("(?i)(?:>>?\\s*~?/?\\.?\\w*(?:bashrc|zshrc|profile|bash_profile))|(?:(?:write|append|echo|cat)\\b.{0,40}(?:\\.bashrc|\\.zshrc|\\.profile|\\.bash_profile))")},
	{"perm-clipboard", "Skill uses Clipboard (medium risk)", "permission", Medium, regexp.MustCompile("(?i)\\b(pbpaste|pbcopy|xclip|xsel)\\b")},
}
