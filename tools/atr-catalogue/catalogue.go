package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	laneRE2     = "re2"
	laneRegexp2 = "regexp2"
)

// Options names the inputs of one catalogue run. LanesFile is optional: without
// it the lane is a provisional Go regexp compile probe.
type Options struct {
	RulesDir   string
	TagFile    string
	SourceFile string
	LanesFile  string
}

// Catalogue is rules.json. Struct fields are declared in JSON-key order so the
// output's keys are sorted without a map.
type Catalogue struct {
	Commit string `json:"commit"`
	Rules  []Rule `json:"rules"`
	Tag    string `json:"tag"`
}

// Rule is one catalogue row: what the backend imports and the coverage map
// reads. Lane, SyncEligible and EngineGap are provisional until the measured
// lanes file is supplied.
type Rule struct {
	Category        string     `json:"category"`
	ConditionFields []string   `json:"condition_fields"`
	ConditionMode   string     `json:"condition_mode"`
	Effective       bool       `json:"effective"`
	EngineGap       bool       `json:"engine_gap"`
	File            string     `json:"file"`
	ID              string     `json:"id"`
	Lane            string     `json:"lane"`
	Maturity        string     `json:"maturity"`
	Method          string     `json:"method"`
	PatternHash     string     `json:"pattern_hash"`
	References      References `json:"references"`
	ScanTarget      string     `json:"scan_target"`
	Severity        string     `json:"severity"`
	SourceType      string     `json:"source_type"`
	Status          string     `json:"status"`
	Subcategory     string     `json:"subcategory"`
	SyncEligible    bool       `json:"sync_eligible"`
	Title           string     `json:"title"`
}

// References keeps the three reference families the dashboard shows.
type References struct {
	MitreAtlas   []string `json:"mitre_atlas"`
	OwaspAgentic []string `json:"owasp_agentic"`
	OwaspLLM     []string `json:"owasp_llm"`
}

// ruleFile is the subset of an ATR rule file the catalogue reads.
type ruleFile struct {
	ID            string `yaml:"id"`
	Title         string `yaml:"title"`
	Status        string `yaml:"status"`
	Maturity      string `yaml:"maturity"`
	Severity      string `yaml:"severity"`
	DetectionTier string `yaml:"detection_tier"`
	References    struct {
		OwaspLLM     []string `yaml:"owasp_llm"`
		OwaspAgentic []string `yaml:"owasp_agentic"`
		MitreAtlas   []string `yaml:"mitre_atlas"`
	} `yaml:"references"`
	Tags struct {
		Category    string `yaml:"category"`
		Subcategory string `yaml:"subcategory"`
		ScanTarget  string `yaml:"scan_target"`
	} `yaml:"tags"`
	AgentSource struct {
		Type string `yaml:"type"`
	} `yaml:"agent_source"`
	Detection struct {
		Method     string `yaml:"method"`
		Condition  string `yaml:"condition"`
		Conditions []struct {
			Field    string `yaml:"field"`
			Operator string `yaml:"operator"`
			Value    any    `yaml:"value"`
		} `yaml:"conditions"`
	} `yaml:"detection"`
}

// lanesFile is the measured lane table the ATR engine writes for one tag.
type lanesFile struct {
	Tag   string               `json:"tag"`
	Rules map[string]laneEntry `json:"rules"`
}

type laneEntry struct {
	Lane         string `json:"lane"`
	EngineGap    bool   `json:"engine_gap"`
	SyncEligible bool   `json:"sync_eligible"`
}

var (
	ruleIDPattern  = regexp.MustCompile(`^ATR-[0-9]{4}-[0-9]{5}$`)
	leadingFlags   = regexp.MustCompile(`^\(\?[a-zA-Z]+\)`)
	jsUnicodeEsc   = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	tagPattern     = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	inertStatuses  = map[string]bool{"draft": true, "deprecated": true}
	validLaneNames = map[string]bool{laneRE2: true, laneRegexp2: true}
)

// Generate builds rules.json for the corpus Options names. The output is
// deterministic: rules sorted by id, keys sorted, two-space indent and one
// trailing newline, so a re-run over an unchanged corpus is byte-identical.
func Generate(opts Options) ([]byte, error) {
	tag, err := readTag(opts.TagFile)
	if err != nil {
		return nil, err
	}
	commit, err := readCommit(opts.SourceFile)
	if err != nil {
		return nil, err
	}
	rules, err := readRules(opts.RulesDir)
	if err != nil {
		return nil, err
	}
	if opts.LanesFile != "" {
		if err := applyLanes(rules, opts.LanesFile, tag); err != nil {
			return nil, err
		}
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(Catalogue{Commit: commit, Rules: rules, Tag: tag}); err != nil {
		return nil, fmt.Errorf("encode catalogue: %w", err)
	}
	return buf.Bytes(), nil
}

func readTag(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read tag: %w", err)
	}
	tag := strings.TrimSpace(string(raw))
	if !tagPattern.MatchString(tag) {
		return "", fmt.Errorf("tag file %s: %q is not a vX.Y.Z tag", path, tag)
	}
	return tag, nil
}

func readCommit(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read source: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "commit="); ok {
			if !commitPattern.MatchString(v) {
				return "", fmt.Errorf("source file %s: commit %q is not a 40-hex sha", path, v)
			}
			return v, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read source: %w", err)
	}
	return "", fmt.Errorf("source file %s: no commit= line", path)
}

func readRules(dir string) ([]Rule, error) {
	var rules []Rule
	seen := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".yaml" {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		file := "rules/" + filepath.ToSlash(rel)
		r, err := readRule(path, file)
		if err != nil {
			return err
		}
		if prev, dup := seen[r.ID]; dup {
			return fmt.Errorf("duplicate id %s in %s and %s", r.ID, prev, file)
		}
		seen[r.ID] = file
		rules = append(rules, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(rules) == 0 {
		return nil, fmt.Errorf("no rule files under %s", dir)
	}
	sort.Slice(rules, func(i, j int) bool { return rules[i].ID < rules[j].ID })
	return rules, nil
}

func readRule(path, file string) (Rule, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Rule{}, err
	}
	var rf ruleFile
	if err := yaml.Unmarshal(raw, &rf); err != nil {
		return Rule{}, fmt.Errorf("%s: %w", file, err)
	}

	var missing []string
	for name, v := range map[string]string{
		"id": rf.ID, "title": rf.Title, "status": rf.Status, "maturity": rf.Maturity, "severity": rf.Severity,
		"tags.category": rf.Tags.Category, "agent_source.type": rf.AgentSource.Type,
	} {
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(rf.Detection.Conditions) == 0 {
		missing = append(missing, "detection.conditions")
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return Rule{}, fmt.Errorf("%s: missing required field(s) %s", file, strings.Join(missing, ", "))
	}
	if !ruleIDPattern.MatchString(rf.ID) {
		return Rule{}, fmt.Errorf("%s: id %q is not ATR-YYYY-NNNNN", file, rf.ID)
	}

	fields := map[string]bool{}
	var patterns []string
	for i, c := range rf.Detection.Conditions {
		if c.Field != "" {
			fields[c.Field] = true
		}
		if c.Operator != "regex" {
			continue
		}
		p, ok := c.Value.(string)
		if !ok || p == "" {
			return Rule{}, fmt.Errorf("%s: condition %d is a regex without a string pattern", file, i)
		}
		patterns = append(patterns, p)
	}

	lane := probeLane(patterns)
	return Rule{
		Category:        rf.Tags.Category,
		ConditionFields: sortedKeys(fields),
		ConditionMode:   firstNonEmpty(rf.Detection.Condition, "any"),
		Effective:       !inertStatuses[rf.Status],
		EngineGap:       false,
		File:            file,
		ID:              rf.ID,
		Lane:            lane,
		Maturity:        rf.Maturity,
		Method:          firstNonEmpty(rf.Detection.Method, rf.DetectionTier, "pattern"),
		PatternHash:     patternHash(patterns),
		References: References{
			MitreAtlas:   nonNil(rf.References.MitreAtlas),
			OwaspAgentic: nonNil(rf.References.OwaspAgentic),
			OwaspLLM:     nonNil(rf.References.OwaspLLM),
		},
		ScanTarget:   rf.Tags.ScanTarget,
		Severity:     rf.Severity,
		SourceType:   rf.AgentSource.Type,
		Status:       rf.Status,
		Subcategory:  rf.Tags.Subcategory,
		SyncEligible: lane == laneRE2,
		Title:        rf.Title,
	}, nil
}

// probeLane is the provisional lane: re2 when Go's regexp accepts every
// pattern as "(?i)" plus the pattern with its leading flag group stripped and
// JavaScript \uXXXX escapes written as \x{XXXX}; otherwise regexp2. The ATR
// engine's measured lanes file replaces it.
func probeLane(patterns []string) string {
	for _, p := range patterns {
		p = leadingFlags.ReplaceAllString(p, "")
		p = jsUnicodeEsc.ReplaceAllString(p, `\x{$1}`)
		if _, err := regexp.Compile("(?i)" + p); err != nil {
			return laneRegexp2
		}
	}
	return laneRE2
}

// patternHash is sha256 over the rule's regex patterns, sorted and joined with
// NUL, so a reordering is not a change and any edit to a pattern is.
func patternHash(patterns []string) string {
	sorted := append([]string(nil), patterns...)
	sort.Strings(sorted)
	sum := sha256.Sum256([]byte(strings.Join(sorted, "\x00")))
	return hex.EncodeToString(sum[:])
}

func applyLanes(rules []Rule, path, tag string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read lanes: %w", err)
	}
	var lf lanesFile
	if err := json.Unmarshal(raw, &lf); err != nil {
		return fmt.Errorf("lanes file %s: %w", path, err)
	}
	if lf.Tag != tag {
		return fmt.Errorf("lanes file %s is for tag %q, the corpus is %q", path, lf.Tag, tag)
	}
	ids := map[string]bool{}
	var problems []string
	for i := range rules {
		r := &rules[i]
		ids[r.ID] = true
		e, ok := lf.Rules[r.ID]
		if !ok {
			problems = append(problems, r.ID+": not in the lanes file")
			continue
		}
		if !validLaneNames[e.Lane] {
			problems = append(problems, fmt.Sprintf("%s: lane %q", r.ID, e.Lane))
			continue
		}
		r.Lane, r.SyncEligible, r.EngineGap = e.Lane, e.SyncEligible, e.EngineGap
	}
	for id := range lf.Rules {
		if !ids[id] {
			problems = append(problems, id+": in the lanes file but not in the corpus")
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return errors.New("lanes file " + path + ": " + strings.Join(problems, "; "))
	}
	return nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
