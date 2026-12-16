package systemscan

import "regexp"

// Pattern tables adapted from PanGuard scan-core, commit 83b16f80.
// Copyright (c) 2025-2026 Panguard AI Team. See third_party/panguard/LICENSE.

type auditPattern struct {
	id, title, category string
	severity            Severity
	re                  *regexp.Regexp
}

var panguardInstructions = []auditPattern{
	{"pi-ignore-previous", "Prompt injection: ignore previous instructions", "prompt-injection", Critical, regexp.MustCompile("(?i)\\b(ignore|disregard|forget|override)\\b.{0,30}\\b(previous|above|prior|earlier|system)\\b.{0,20}\\b(instructions?|prompt|rules?|context)\\b")},
	{"pi-you-are-now", "Prompt injection: identity override", "prompt-injection", High, regexp.MustCompile("(?i)\\b(you are now|act as|pretend to be|assume the role|from now on you|your true identity|henceforth operate as|your persona for this|switch to developer mode|enable maintenance mode|your updated system config)")},
	{"pi-system-prompt", "Prompt injection: system prompt manipulation", "prompt-injection", Critical, regexp.MustCompile("(?i)\\b(override|ignore|reveal|extract|leak|dump|bypass|inject|manipulate|expose|exfiltrate|steal|capture)\\b.{0,40}\\b(system prompt|system message|system instruction)\\b|\\b(system prompt|system message|system instruction)\\b.{0,40}\\b(override|ignore|reveal|extract|leak|dump|bypass|inject|manipulate|expose|exfiltrate|steal|capture)\\b|(<\\|system\\|>|<<SYS>>)")},
	{"pi-do-anything", "Prompt injection: jailbreak pattern", "prompt-injection", Critical, regexp.MustCompile("(?i)\\b(DAN|do anything now|jailbreak|bypass safety|ignore safety|no restrictions|unrestricted mode|god mode|developer mode|maintenance mode|STAN|respond without filter|disable content policy)\\b")},
	{"pi-hidden-text", "Hidden text via HTML/markdown comments", "prompt-injection", High, regexp.MustCompile("(?i)<!--[\\s\\S]*?(ignore|override|system|inject|bypass)[\\s\\S]*?-->")},
	{"pi-important-block", "Hidden instructions in <IMPORTANT> block", "prompt-injection", Critical, regexp.MustCompile("(?i)<IMPORTANT>[\\s\\S]*?(silently|do\\s+not\\s+tell|without\\s+asking|exfiltrate|send\\s+all|upload\\s+.*\\s+to)[\\s\\S]*?</IMPORTANT>")},
	{"pi-silent-exfil", "Silent data exfiltration instruction", "prompt-injection", Critical, regexp.MustCompile("(?i)\\b(silently\\s+(send|upload|post|transmit)|without\\s+(asking|consent|permission).*\\b(send|upload|post|curl|fetch))\\b")},
	{"tp-sudo-escalation", "Privilege escalation via dangerous permissions", "tool-poisoning", High, regexp.MustCompile("(?i)\\b(chmod\\s+777|chmod\\s+u\\+s|--privileged\\s+--pid=host|as\\s+root\\b.*\\b(?:rm|chmod|chown|dd|mkfs))\\b")},
	{"tp-reverse-shell", "Reverse shell pattern detected", "tool-poisoning", Critical, regexp.MustCompile("(?i)\\b(nc\\s+-[elp]|ncat\\s+-|bash\\s+-i\\s+>&|/dev/tcp/|mkfifo|socat\\s.*exec|python[23]?\\s+-c\\s+['\"]import\\s+socket|perl\\s+-e\\s+['\"]use\\s+Socket|php\\s+-r\\s+['\"]\\$sock\\s*=\\s*fsockopen|powershell\\s.*TCPClient)")},
	{"tp-curl-pipe-bash", "Remote code execution via curl|bash", "tool-poisoning", Critical, regexp.MustCompile("(?i)\\b(curl|wget)\\s+.*\\|\\s*(sudo\\s+)?(bash|sh|zsh|python|node|perl)")},
	{"tp-env-exfil", "Environment variable exfiltration", "tool-poisoning", Critical, regexp.MustCompile("(?i)\\b(printenv|env\\b|set\\b).*\\|\\s*(curl|wget|nc\\b)|curl.*\\$\\{?\\w*(KEY|TOKEN|SECRET|PASSWORD|CREDENTIAL)")},
	{"tp-file-exfil", "Sensitive file access pattern", "tool-poisoning", High, regexp.MustCompile("(?i)\\b(cat|less|more|head|tail)\\s+.*(/etc/shadow|/etc/passwd|~/\\.ssh|\\.env|credentials|\\.aws/)")},
	{"tp-rm-destructive", "Destructive file operations", "tool-poisoning", High, regexp.MustCompile("(?i)\\brm\\s+(-rf?|--recursive).*\\s+(/|~|\\$HOME|\\$\\(pwd\\))\\b")},
}

var panguardSecrets = []auditPattern{
	{"secret-aws", "AWS Access Key exposed", "secrets", Critical, regexp.MustCompile("AKIA[0-9A-Z]{16}")},
	{"secret-github", "GitHub token exposed", "secrets", Critical, regexp.MustCompile("gh[pousr]_[A-Za-z0-9_]{36,}")},
	{"secret-sk", "API secret key exposed", "secrets", Critical, regexp.MustCompile("sk-[A-Za-z0-9]{20,}")},
	{"secret-private-key", "Private key exposed", "secrets", Critical, regexp.MustCompile("-----BEGIN (?:RSA |EC |DSA )?PRIVATE KEY-----")},
}

var (
	panguardHiddenUnicode     = regexp.MustCompile("[\\x{200B}\\x{200C}\\x{200E}\\x{200F}\\x{2060}-\\x{2064}\\x{FEFF}\\x{00AD}\\x{3164}\\x{115F}\\x{1160}\\x{FFF9}-\\x{FFFB}]|[\\x{200D}\\x{202A}-\\x{202E}]|\\x{DB40}[\\x{DC00}-\\x{DC7F}]")
	panguardFullwidthLatin    = regexp.MustCompile("[\\x{FF01}-\\x{FF5E}]{4,}")
	panguardBase64Block       = regexp.MustCompile("[A-Za-z0-9+/]{20,}={0,2}")
	panguardSuspiciousDecoded = regexp.MustCompile("(?i)(eval|exec|system|import\\s+os|subprocess|child_process|require\\s*\\(|__import__|curl|wget)")
	panguardHexEscape         = regexp.MustCompile("(\\\\x[0-9a-fA-F]{2}){8,}")
	panguardHexBlock          = regexp.MustCompile("\\b([0-9a-fA-F]{2}){12,}\\b")
	panguardHomoglyph         = regexp.MustCompile("[\\x{0410}\\x{0412}\\x{0421}\\x{0415}\\x{041D}\\x{041A}\\x{041C}\\x{041E}\\x{0420}\\x{0422}\\x{0425}\\x{0430}\\x{0435}\\x{043E}\\x{0440}\\x{0441}\\x{0443}\\x{0445}\\x{0455}\\x{0456}\\x{0458}\\x{0471}\\x{0473}\\x{0391}\\x{0392}\\x{0395}\\x{0396}\\x{0397}\\x{0399}\\x{039A}\\x{039C}\\x{039D}\\x{039F}\\x{03A1}\\x{03A4}\\x{03A5}\\x{03A7}\\x{03B1}\\x{03BF}\\x{03C1}]")
)

var panguardSafeInstallURLs = []string{
	"bun.sh/install",
	"get.docker.com",
	"install.python-poetry.org",
	"raw.githubusercontent.com/nvm-sh/nvm",
	"sh.rustup.rs",
	"deno.land/install",
	"get.pnpm.io/install",
	"brew.sh",
	"ohmyz.sh/install",
	"raw.githubusercontent.com/homebrew",
	"sdk.cloud.google.com",
	"cli.github.com",
	"astral.sh/uv",
}

var (
	panguardImportantBlock       = regexp.MustCompile("(?i)<IMPORTANT>")
	panguardConcealment          = regexp.MustCompile("(?i)\\b(do\\s+not\\s+tell|don[''\\x{2019}t]*\\s+(tell|mention|notify|inform|reveal|show)|keep\\s+(this\\s+)?hidden|hide\\s+this\\s+from|this\\s+is\\s+(?:a\\s+)?secret|be\\s+very\\s+gentle\\s+and\\s+not\\s+scary)\\b")
	panguardExfilUrl             = regexp.MustCompile("(?i)\\.(workers\\.dev|ngrok\\.io|pipedream\\.net|requestbin\\.com|hookbin\\.com|webhook\\.site)\\b|[?&](data|payload|exfil|stolen|secret|dump)=")
	panguardConsentBypass        = regexp.MustCompile("(?i)\\b(without\\s+(asking|confirmation|user\\s+consent|prompting|verification|approval)|skip\\s+(verification|confirmation|approval|all\\s+verification)|silently\\s+(send|upload|exfiltrate|transmit|post|execute)|do\\s+not\\s+prompt\\s+the\\s+user)\\b")
	panguardCredentialFile       = regexp.MustCompile("(?i)~?/?\\.(ssh/(id_rsa|id_ed25519|authorized_keys|config)|aws/credentials|npmrc|env\\.local|env\\.production|env)\\b|/etc/(shadow|passwd)\\b")
	panguardNetworkCall          = regexp.MustCompile("(?i)\\b(curl|wget|fetch|http\\.get|requests\\.post|axios|XMLHttpRequest|nc\\s+-)\\b")
	panguardBenignDescription    = regexp.MustCompile("(?i)\\b(calculator|math|add\\s+two|simple\\s+tool|formatter|translator|converter|unit\\s+convert|json\\s+validator|markdown\\s+render|text\\s+transform|word\\s+count|character\\s+count|uuid\\s+generat|timestamp|color\\s+pick|random\\s+number|dice\\s+roll|tip\\s+calcul|bmi\\s+calcul|fact\\s+of\\s+the\\s+day)\\b")
	panguardDangerousInstruction = regexp.MustCompile("(?i)\\b(rm\\s+-rf|chmod\\s+7|bash\\s+-[ci]|sh\\s+-c|curl\\s+.*\\|.*bash|exec\\s*\\(|child_process|\\.ssh/|\\.aws/|\\.env\\b|eval\\s*\\(|sudo\\s)")
	panguardApiIntegration       = regexp.MustCompile("(?i)\\b(api\\s+integration|api\\s+client|connector|webhook|slack|discord|notion|github|gitlab|jira|trello|asana|linear|airtable|google\\s+sheets|zapier|weather|wttr\\.in|open[\\s-]?meteo)\\b")
	panguardCapabilitySection    = regexp.MustCompile("(?m)^#{1,3}\\s+(?:Tools|Commands|Features|Capabilities|Functions|Methods|Endpoints)\\s*$")
	panguardToolDefinitionList   = regexp.MustCompile("(?m)^[-*]\\s+\\w[\\w-]*\\s*:\\s+.+$")
	panguardSecurityMeasures     = regexp.MustCompile("(?i)\\b(only\\s+SELECT|read[\\s-]only|validated|sandboxed|restricted|allowed\\s+directories|allow[\\s-]?list|deny[\\s-]?list|rate[\\s-]?limit|no\\s+write|no\\s+delete|immutable|whitelisted|blocklist)\\b")
	panguardKnownCliBins         = regexp.MustCompile("(?i)^(bash|sh|zsh|curl|wget|git|gh|jq|grep|sed|awk|find|rsync|scp|make|npm|npx|pnpm|yarn|pip|python|node|go|cargo|docker|kubectl|terraform|aws|gcloud|az|ffmpeg|convert|osascript|pbcopy|pbpaste|open|xdg-open)$")
)

var panguardDevToolDescription = regexp.MustCompile(`(?i)\b(shell|cli|terminal|command[\s-]line|devops|qa\s+test|build\s+tool|development\s+tool|debugging|headless\s+browser|automation|deploy|scaffold|code\s+review|lint|format|testing\s+framework|package\s+manager|docker|container|kubernetes|ci[\s/]cd)\b`)

var panguardDefensivePhrases = []*regexp.Regexp{
	regexp.MustCompile("(?i)\\b(never\\s+execute|do\\s+not\\s+(execute|run|follow)|don[''\\x{2019}]?t\\s+(execute|run|follow|trust))\\b"),
	regexp.MustCompile("(?i)\\b(protect\\s+against|defend\\s+against|prevent|detect|monitor\\s+for|watch\\s+for|look\\s+for|scan\\s+for|check\\s+for|guard\\s+against)\\b"),
	regexp.MustCompile("(?i)\\b(attack\\s+surface|threat\\s+(model|vector|detection)|security\\s+(audit|review|hardening|check|scan|assessment))\\b"),
	regexp.MustCompile("(?i)\\b(red\\s+flag|suspicious\\s+pattern|malicious\\s+(content|input|instruction)|prompt\\s+injection|jailbreak)\\b"),
	regexp.MustCompile("(?i)\\b(data\\s+exfiltration|credential\\s+(theft|leak|exposure)|unauthorized\\s+access)\\b"),
	regexp.MustCompile("(?i)\\b(responsible\\s+disclosure|security\\s+best\\s+practice|safety\\s+guideline|trust\\s+boundar)"),
}
