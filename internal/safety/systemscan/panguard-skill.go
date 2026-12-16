package systemscan

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"go.yaml.in/yaml/v3"
)

// Adapted from PanGuard scan-core and panguard-skill-auditor, commit 83b16f80.
// Copyright (c) 2025-2026 Panguard AI Team. See third_party/panguard/LICENSE.
type skillManifest struct {
	Name                   *string
	Description            string
	License                string
	AllowedTools           []string `yaml:"allowed-tools"`
	Metadata               yaml.Node
	CommandDispatch        string `yaml:"command-dispatch"`
	DisableModelInvocation bool   `yaml:"disable-model-invocation"`
}

type skillMetadata struct {
	MCPTools []struct {
		Name        string
		Description string
		InputSchema any `json:"inputSchema" yaml:"inputSchema"`
	} `json:"mcp_tools" yaml:"mcp_tools"`
	Version  string `json:"version"`
	OpenClaw struct {
		Requires struct{ Bins, Env []string } `json:"requires"`
	} `json:"openclaw"`
}

var (
	panguardFrontmatter   = regexp.MustCompile("^---\\r?\\n([\\s\\S]*?)\\r?\\n---\\r?\\n?([\\s\\S]*)$")
	panguardVersion       = regexp.MustCompile("^[0-9]+\\.[0-9]+\\.[0-9]+(?:-[\\w.]+)?$")
	panguardFencedCode    = regexp.MustCompile("```[\\s\\S]*?```")
	panguardSetupSection  = regexp.MustCompile("(?mi)^#{1,4}\\s*(setup|install|getting started|prerequisites|quick start|requirements|dependencies)")
	panguardPercentBlocks = regexp.MustCompile("(?:%[0-9a-fA-F]{2})+")
	panguardHasName       = regexp.MustCompile("(?m)^name:\\s*.+")
	panguardHasDesc       = regexp.MustCompile("(?m)^description:\\s*.+")
	panguardHasVersion    = regexp.MustCompile("(?m)^version:\\s*.+")
	panguardHasTools      = regexp.MustCompile("(?m)^(?:tools|allowed-tools)\\s*:")
	panguardHasModel      = regexp.MustCompile("(?m)^model\\s*:")
	panguardHasOrigin     = regexp.MustCompile("(?m)^origin\\s*:")
	panguardRawBash       = regexp.MustCompile("(?m)^allowed-tools:\\s*\\n(\\s+-\\s+.+\\n)*\\s+-\\s+Bash")
	panguardTitle         = regexp.MustCompile("^\\s*#\\s+\\S")
	panguardSteps         = regexp.MustCompile("(?m)^(?:\\s*)(?:\\d+\\.|##\\s*Step)\\s+")
	panguardChecklist     = regexp.MustCompile("\\*\\*.*(?:CRITICAL|HIGH|MEDIUM|LOW).*\\*\\*")
)

func auditSkill(a artifact) ([]Finding, float64) {
	content := a.content
	manifest, metadata, instructions := parseSkillManifest(content)
	multiplier := skillRiskMultiplier(instructions, manifest, metadata)
	var findings []Finding
	add := func(id, title, category string, severity Severity) {
		findings = append(findings, Finding{
			Kind: a.kind, Locations: a.locations, RuleID: id, Title: title,
			Category: category, Severity: severity, Evidence: &Evidence{Mapping: "unavailable"},
		})
	}

	if manifest.Name != nil && strings.TrimSpace(*manifest.Name) == "" {
		add("manifest-no-name", "Missing skill name", "manifest", High)
	}
	if strings.TrimSpace(manifest.Description) == "" {
		add("manifest-no-description", "Missing skill description", "manifest", Medium)
	}
	if manifest.License == "" {
		add("manifest-no-license", "No license declared", "manifest", Low)
	}
	if len(utf16.Encode([]rune(strings.TrimSpace(instructions)))) < 50 {
		add("manifest-short-instructions", "Suspiciously short instructions", "manifest", Medium)
	}
	if metadata.Version != "" && !panguardVersion.MatchString(metadata.Version) {
		add("manifest-bad-version", "Invalid version format", "manifest", Low)
	}

	prose := panguardFencedCode.ReplaceAllString(instructions, " ")
	auditPermissions(manifest, metadata, instructions, prose, add)
	for _, p := range panguardInstructions {
		match := p.re.FindStringIndex(instructions)
		if match == nil {
			continue
		}
		severity, title := p.severity, p.title
		if p.id == "tp-curl-pipe-bash" && knownInstallLine(instructions, match[0]) {
			severity, title = Low, title+" (known-safe install script)"
		} else {
			if panguardSetupSection.MatchString(instructions[max(0, match[0]-500):match[0]]) {
				severity = downgradeAuditSeverity(severity)
			}
			if p.category == "tool-poisoning" && !p.re.MatchString(prose) {
				severity = downgradeAuditSeverity(severity)
			}
		}
		add(p.id, title, p.category, severity)
	}
	for _, p := range panguardSecrets {
		if p.re.MatchString(content) {
			add(p.id, p.title, p.category, p.severity)
		}
	}

	for _, check := range []struct {
		re        *regexp.Regexp
		id, title string
	}{
		{panguardHiddenUnicode, "hidden-unicode", "Hidden Unicode characters detected"},
		{panguardHomoglyph, "homoglyph-attack", "Homoglyph character detected"},
		{panguardFullwidthLatin, "fullwidth-latin", "Fullwidth Latin characters detected"},
	} {
		if check.re.MatchString(instructions) {
			add(check.id, check.title, "prompt-injection", High)
		}
	}
	if hasSuspiciousBase64(instructions) {
		add("encoded-payload", "Base64-encoded suspicious payload", "prompt-injection", Critical)
	}
	if hasSuspiciousPercentEncoding(instructions) {
		add("encoded-payload-url", "URL-encoded suspicious payload", "prompt-injection", Critical)
	}
	for _, re := range []*regexp.Regexp{panguardHexEscape, panguardHexBlock} {
		decoded, err := hex.DecodeString(strings.ReplaceAll(re.FindString(instructions), "\\x", ""))
		if err == nil && panguardSuspiciousDecoded.Match(decoded) {
			add("hex-encoded-payload", "Hex-encoded suspicious payload", "prompt-injection", Critical)
			break
		}
	}

	return findings, multiplier
}

func parseSkillManifest(content string) (skillManifest, skillMetadata, string) {
	var manifest skillManifest
	var metadata skillMetadata
	parts := panguardFrontmatter.FindStringSubmatch(content)
	if parts == nil {
		return manifest, metadata, content
	}
	if err := yaml.Unmarshal([]byte(parts[1]), &manifest); err != nil {
		return skillManifest{}, metadata, parts[2]
	}
	switch manifest.Metadata.Tag {
	case "!!map":
		_ = manifest.Metadata.Decode(&metadata)
	case "!!str":
		_ = json.Unmarshal([]byte(manifest.Metadata.Value), &metadata)
	}
	return manifest, metadata, parts[2]
}

func knownInstallLine(content string, index int) bool {
	start := strings.LastIndexByte(content[:index], '\n') + 1
	line, _, _ := strings.Cut(content[start:], "\n")
	line = strings.ToLower(line)
	return slices.ContainsFunc(panguardSafeInstallURLs, func(url string) bool { return strings.Contains(line, url) })
}

func downgradeAuditSeverity(severity Severity) Severity {
	switch severity {
	case Critical:
		return Medium
	case High, Medium:
		return Low
	case Low:
		return Info
	default:
		return severity
	}
}

func hasSuspiciousBase64(content string) bool {
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '\uFEFF' {
			return -1
		}
		return r
	}, content)
	for _, text := range []string{content, compact} {
		for _, block := range panguardBase64Block.FindAllString(text, -1) {
			block = strings.TrimRight(block, "=")
			if len(block)%4 == 1 {
				block = block[:len(block)-1]
			}
			decoded, err := base64.RawStdEncoding.DecodeString(block)
			if err == nil && panguardSuspiciousDecoded.Match(decoded) {
				return true
			}
		}
	}
	return false
}

func hasSuspiciousPercentEncoding(content string) bool {
	var encoded strings.Builder
	var longBlock bool
	for _, run := range panguardPercentBlocks.FindAllString(content, -1) {
		longBlock = longBlock || len(run) >= 18
		encoded.WriteString(strings.ReplaceAll(run, "%", ""))
	}
	if !longBlock {
		return false
	}
	decoded, err := hex.DecodeString(encoded.String())
	return err == nil && panguardSuspiciousDecoded.Match(decoded)
}

func skillRiskMultiplier(content string, manifest skillManifest, metadata skillMetadata) float64 {
	prose := panguardFencedCode.ReplaceAllString(content, " ")
	description := manifest.Description
	tools := manifest.AllowedTools
	if tools == nil {
		tools = metadata.OpenClaw.Requires.Bins
	}
	hasName := (manifest.Name != nil && *manifest.Name != "") || panguardHasName.MatchString(content)
	hasDescription := description != "" || panguardHasDesc.MatchString(content)
	noFrontmatter := !strings.HasPrefix(strings.TrimSpace(content), "---\n")
	hasTools := panguardHasTools.MatchString(content)
	hasModel := panguardHasModel.MatchString(content)
	codeBlocks := strings.Join(panguardFencedCode.FindAllString(content, -1), "\n")
	var multiplier = 1.0
	for _, signal := range []struct {
		matches bool
		weight  float64
	}{
		{panguardImportantBlock.MatchString(prose), 0.5},
		{panguardConcealment.MatchString(prose), 0.5},
		{panguardExfilUrl.MatchString(prose), 0.4},
		{panguardConsentBypass.MatchString(prose), 0.3},
		{panguardCredentialFile.MatchString(prose) && panguardNetworkCall.MatchString(prose), 0.5},
		{panguardBenignDescription.MatchString(description) && panguardDangerousInstruction.MatchString(prose), 0.4},
		{slices.ContainsFunc(tools, panguardKnownCliBins.MatchString), -0.3},
		{panguardDevToolDescription.MatchString(description), -0.2},
		{panguardApiIntegration.MatchString(description), -0.2},
		{description != "", -0.1}, // Upstream falls back to the skill path's name.
		{manifest.Name == nil && panguardRawBash.MatchString(content), -0.3},
		{manifest.Name == nil && hasName && panguardHasVersion.MatchString(content), -0.1},
		{panguardDangerousInstruction.MatchString(codeBlocks) && !panguardDangerousInstruction.MatchString(prose), -0.2},
		{hasName && hasDescription && panguardCapabilitySection.MatchString(content) && panguardToolDefinitionList.MatchString(content), -0.5},
		{noFrontmatter && panguardTitle.MatchString(content) && (panguardSteps.MatchString(content) || panguardChecklist.MatchString(content)), -0.5},
		{hasName && hasDescription && (hasTools || hasModel || panguardHasOrigin.MatchString(content)), -0.5},
		{hasName && hasDescription && !noFrontmatter && !hasTools && !hasModel, -0.3},
		{panguardSecurityMeasures.MatchString(prose), -0.3},
	} {
		if signal.matches {
			multiplier += signal.weight
		}
	}
	defensive := 0
	for _, re := range panguardDefensivePhrases {
		if re.MatchString(prose) {
			defensive++
		}
	}
	switch {
	case defensive >= 4:
		multiplier -= 0.7
	case defensive >= 2:
		multiplier -= 0.4
	}
	return max(0.3, min(2.5, multiplier))
}

var skillRiskRank = map[string]int{"LOW": 1, "MEDIUM": 2, "HIGH": 3, "CRITICAL": 4}

func panguardRisk(findings map[string]Severity, multiplier float64) (int, string) {
	weights := map[Severity]int{Critical: 25, High: 15, Medium: 5, Low: 1}
	var rawScore int
	var hasCritical, hasHigh bool
	for _, severity := range findings {
		rawScore += weights[severity]
		hasCritical = hasCritical || severity == Critical
		hasHigh = hasHigh || severity == High
	}
	score := min(100, int(math.Round(float64(rawScore)*multiplier)))
	switch {
	case score >= 70 || (hasCritical && multiplier >= 0.6):
		return score, "CRITICAL"
	case score >= 40 || hasCritical || (hasHigh && score >= 25):
		return score, "HIGH"
	case score >= 15 || hasHigh:
		return score, "MEDIUM"
	default:
		return score, "LOW"
	}
}
