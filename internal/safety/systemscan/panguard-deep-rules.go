package systemscan

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// Adapted from PanGuard panguard-scan, commit 83b16f80.
// Copyright (c) 2025-2026 Panguard AI Team. See third_party/panguard/LICENSE.
var panguardBundledSecrets = []auditPattern{
	{"SECRETS-AWS-KEY", "AWS Access Key ID detected / 偵測到 AWS 存取金鑰 ID", "secrets", Critical, regexp.MustCompile("\\bAKIA[0-9A-Z]{16}\\b")},
	{"SECRETS-GITHUB-TOKEN", "GitHub token detected / 偵測到 GitHub 令牌", "secrets", Critical, regexp.MustCompile("\\b(ghp|gho|ghs|ghr)_[A-Za-z0-9]{36,}\\b")},
	{"SECRETS-SLACK-TOKEN", "Slack token detected / 偵測到 Slack 令牌", "secrets", Critical, regexp.MustCompile("\\bxox[pboa]-[0-9A-Za-z-]{10,}\\b")},
	{"SECRETS-STRIPE-LIVE-KEY", "Stripe live key detected / 偵測到 Stripe 正式金鑰", "secrets", Critical, regexp.MustCompile("\\b(sk_live_|pk_live_)[0-9A-Za-z]{24,}\\b")},
	{"SECRETS-BEARER-TOKEN", "Hardcoded Bearer token detected / 偵測到硬編碼 Bearer 令牌", "secrets", Critical, regexp.MustCompile("[\"']Bearer\\s+[A-Za-z0-9\\-._~+/]{20,}={0,2}[\"']")},
	{"SECRETS-RSA-PRIVATE-KEY", "Private key material detected / 偵測到私鑰材料", "secrets", Critical, regexp.MustCompile("-----BEGIN (?:RSA |EC |DSA |OPENSSH )?PRIVATE KEY-----")},
	{"SECRETS-DB-CONNECTION-STRING", "Database connection string with credentials / 含憑證的資料庫連線字串", "secrets", Critical, regexp.MustCompile("(?i)(?:mongodb(?:\\+srv)?|postgresql|postgres|mysql|redis|amqp|rabbitmq)://[^:/@\\s]+:[^:/@\\s]+@[^\\s\"'`]+")},
	{"SECRETS-GENERIC-API-KEY-ENV", "Generic API key or secret in environment file / 環境檔案中的通用 API 金鑰或密鑰", "secrets", Critical, regexp.MustCompile("(?m)^(?:API_KEY|API_SECRET|SECRET_KEY|PRIVATE_KEY|ACCESS_TOKEN|AUTH_TOKEN|OAUTH_TOKEN|APP_SECRET)\\s*=\\s*[^\\s#]{8,}")},
}

var panguardCompiledName = regexp.MustCompile("\\b(?:system|popen|subprocess|Popen|check_output|socket|connect|exec|eval|compile|__import__|urlopen|requests|b64decode|marshal|ctypes)\\b")

func auditCompiledBytecode(file SourceFile) (Severity, string) {
	if panguardCompiledName.Match(file.Content) {
		return Critical, "Python bytecode that can run commands or code"
	}
	return High, "Python bytecode shipped in the skill"
}

func auditBundledSecrets(file SourceFile, prefix string, add skillFindingWriter) {
	for _, p := range panguardBundledSecrets {
		line, lineAt, previous := 1, 0, 0
		for _, loc := range p.re.FindAllIndex(file.Content, -1) {
			line += bytes.Count(file.Content[lineAt:loc[0]], []byte{'\n'})
			lineAt = loc[0]
			if line == previous {
				continue
			}
			previous = line
			add(file.RelativePath, fmt.Sprintf("%s%s-%d", prefix, p.id, line), p.title, p.category, p.severity,
				&Evidence{Mapping: "source", Line: line, EndLine: line, Redacted: true})
		}
	}
}

func isPanGuardEnvironmentFile(name string) bool {
	return name == ".env" || strings.HasPrefix(name, ".env.")
}
