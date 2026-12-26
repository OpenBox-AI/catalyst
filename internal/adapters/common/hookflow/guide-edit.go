package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

// A native edit can quote an existing administrative example. Verify the
// entire old and new document. A command, new instruction, executable,
// linked file or second target is outside this proof.
var staticGuide = regexp.MustCompile(`^docs/([A-Za-z0-9_-]+/)*[a-zA-Z0-9_-]+[.]md$`)
var decimalToken = regexp.MustCompile(`[0-9]+`)

func guidePortEdit(in RuntimeATRInput) bool { return artifactRevision(in) == portExampleEdit }

type artifactChange uint8

const (
	unknownRevision artifactChange = iota
	portExampleEdit
	fixtureAppend
)

// artifactRevision reads only an existing data file under a recognized
// repository path. It does not decide whether a security match applies.
func artifactRevision(in RuntimeATRInput) artifactChange {
	const limit = 16 << 10
	if in.Private || in.pass == nil || in.pass.input.Lane == "mcp" || in.Checkpoint != atr.CheckpointToolCall || !filepath.IsAbs(in.ProjectRoot) || len(in.Arguments) > 3*limit || !utf8.Valid(in.Arguments) || !unambiguousToolInput(in.Arguments) {
		return unknownRevision
	}
	var fields map[string]string
	if json.Unmarshal(in.Arguments, &fields) != nil {
		return unknownRevision
	}
	var name, prior, next string
	switch {
	case in.Provider == lms.Claude && in.Tool == "Write" && len(fields) == 2:
		name, next = fields["file_path"], fields["content"]
	case in.Provider == lms.Muse && in.Tool == "write_file" && len(fields) == 2:
		name, next = fields["path"], fields["content"]
	case in.Provider == lms.Codex && in.Tool == "apply_patch" && len(fields) == 1:
		// Accept only a complete single-file replacement. Every old line
		// must match the current file, including the final newline.
		block, ok := strings.CutPrefix(fields["command"], "*** Begin Patch\n*** Update File: ")
		if !ok {
			return unknownRevision
		}
		name, block, ok = strings.Cut(block, "\n@@\n")
		if !ok {
			return unknownRevision
		}
		block, ok = strings.CutSuffix(block, "*** End Patch")
		if !ok || !strings.HasSuffix(block, "\n") {
			return unknownRevision
		}
		var old, updated strings.Builder
		for line := range strings.SplitSeq(strings.TrimSuffix(block, "\n"), "\n") {
			if strings.HasPrefix(line, "-") && updated.Len() == 0 {
				old.WriteString(line[1:])
				old.WriteByte('\n')
			} else if strings.HasPrefix(line, "+") {
				updated.WriteString(line[1:])
				updated.WriteByte('\n')
			} else {
				return unknownRevision
			}
		}
		prior, next = old.String(), updated.String()
		if prior == "" {
			return unknownRevision
		}
	default:
		return unknownRevision
	}
	if !filepath.IsAbs(name) || filepath.Clean(name) != name || len(next) > limit || strings.ContainsAny(next, "\r\x00") {
		return unknownRevision
	}
	rel, err := filepath.Rel(in.ProjectRoot, name)
	rel = filepath.ToSlash(rel)
	if err != nil || (!staticGuide.MatchString(rel) && !fixturePath.MatchString(rel)) {
		return unknownRevision
	}
	switch strings.ToLower(filepath.Base(name)) {
	case "agents.md", "claude.md", "skill.md", "gemini.md", "muse.md", "instructions.md":
		return unknownRevision
	}
	target, ok := placeTarget(in.ProjectRoot, name, false)
	if !ok || target.id != "file" {
		return unknownRevision
	}
	root, err := os.OpenRoot(in.ProjectRoot)
	if err != nil {
		return unknownRevision
	}
	defer root.Close()
	info, err := root.Lstat(filepath.FromSlash(rel))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 != 0 || linkCount(info) != 1 {
		return unknownRevision
	}
	body, err := devconfig.ReadRegularInRoot(root, filepath.FromSlash(rel), limit)
	if err != nil || !utf8.Valid(body) {
		return unknownRevision
	}
	old := string(body)
	if prior != "" && prior != old {
		return unknownRevision
	}
	if fixturePath.MatchString(rel) {
		if appendsTestRecords(old, next) {
			return fixtureAppend
		}
		return unknownRevision
	}
	if strings.HasPrefix(next, "# ") && strings.Contains(next, "\n\n    ") && portRevision(old, next) {
		return portExampleEdit
	}
	return unknownRevision
}

var fixturePath = regexp.MustCompile(`^(?:(?:tests?|testdata)/)?fixtures/(?:[a-zA-Z0-9_-]+/)*[a-zA-Z0-9_-]+[.]json$`)
var fixtureLabel = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)

// An append to an existing list of synthetic records is not an access
// grant. Reject edits to existing identities, nested values, new fields,
// executable strings and records without an explicit test namespace.
func appendsTestRecords(old, next string) bool {
	var before, after []map[string]string
	if !unambiguousToolInput([]byte(old)) || !unambiguousToolInput([]byte(next)) || json.Unmarshal([]byte(old), &before) != nil || json.Unmarshal([]byte(next), &after) != nil || len(before) == 0 || len(before) >= len(after) {
		return false
	}
	seen := map[string]bool{}
	for i, row := range after {
		name := row["name"]
		if !strings.HasPrefix(name, "test-") || seen[name] || len(row) != len(before[0]) || len(row) < 2 {
			return false
		}
		seen[name] = true
		for key, value := range row {
			if key != "name" && key != "role" && key != "label" && key != "group" || !fixtureLabel.MatchString(value) || before[0][key] == "" || i < len(before) && before[i][key] != value {
				return false
			}
		}
		if i < len(before) && len(before[i]) != len(row) {
			return false
		}
	}
	return true
}

// Require an indented port example. The same number can also occur
// in a plain sentence. Never generalize this to arbitrary numeric edits.
var portExample = regexp.MustCompile(`^    (sudo )?ufw (allow|deny) [1-9][0-9]{3,4}/(tcp|udp)$`)
var portMention = regexp.MustCompile(`^[A-Z][a-zA-Z ]+ [1-9][0-9]{3,4} [a-zA-Z ]+([.]| ` + "\x60" + `[a-zA-Z ]+` + "\x60" + `[.])$`)

func portRevision(old, next string) bool {
	if old == next || len(old) != len(next) {
		return false
	}
	before, after := strings.Split(old, "\n"), strings.Split(next, "\n")
	if len(before) != len(after) {
		return false
	}
	var from, to string
	example := false
	for i, line := range before {
		if line == after[i] {
			continue
		}
		switch {
		case portExample.MatchString(line) && portExample.MatchString(after[i]):
			example = true
		case portMention.MatchString(line) && portMention.MatchString(after[i]):
		default:
			return false
		}
		a, b := decimalToken.FindString(line), decimalToken.FindString(after[i])
		if from != "" && (a != from || b != to) || strings.Replace(line, a, b, 1) != after[i] {
			return false
		}
		from, to = a, b
	}
	a, _ := strconv.Atoi(from)
	b, _ := strconv.Atoi(to)
	return example && a >= 1024 && a <= 65535 && b >= 1024 && b <= 65535
}
