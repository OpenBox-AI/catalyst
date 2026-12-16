package inventory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func toolChange(t *Tool) string {
	changed := changedFields(t.TrustedFields, t.Fields)
	if len(changed) == 0 {
		return "definition changed"
	}
	var parts []string
	for _, f := range changed {
		if f == "description" {
			if add, del, ok := descriptionWords(t.TrustedDef, t.Def); ok {
				parts = append(parts, fmt.Sprintf("description changed (+%d words, -%d words)", add, del))
				continue
			}
		}
		parts = append(parts, f+" changed")
	}
	if !slices.Contains(changed, "input_schema") {
		parts = append(parts, "input_schema unchanged")
	}
	return strings.Join(parts, ", ")
}

// descriptionWords counts the words added to and removed from a tool's
// description, as multisets.
func descriptionWords(oldDef, newDef json.RawMessage) (added, removed int, ok bool) {
	desc := func(def json.RawMessage) (string, bool) {
		if len(def) == 0 {
			return "", false
		}
		var d struct {
			Description string `json:"description"`
		}
		if json.Unmarshal(def, &d) != nil {
			return "", false
		}
		return d.Description, true
	}
	a, okA := desc(oldDef)
	b, okB := desc(newDef)
	if !okA || !okB {
		return 0, 0, false
	}
	count := map[string]int{}
	for _, w := range strings.Fields(a) {
		count[w]++
	}
	for _, w := range strings.Fields(b) {
		if count[w] > 0 {
			count[w]--
		} else {
			added++
		}
	}
	for _, n := range count {
		removed += n
	}
	return added, removed, true
}

// Diff prints, for the terminal only, what changed in each drifted item
// named name: a server (its tools and configuration fields) or a skill (by
// name or path). It reads the inventory without changing it.
func Diff(dir, name string) (string, error) {
	inv, err := Load(dir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	keys := make([]string, 0, len(inv.Servers))
	for k := range inv.Servers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		s := inv.Servers[k]
		if s.Name != name {
			continue
		}
		where := projectLabel(s.ProjectRoot)
		if s.Identity != nil && s.Identity.Drifted() {
			fmt.Fprintf(&b, "MCP server %s (%s, %s): configuration changed: %s (values are not kept; see %s)\n",
				s.Name, s.Provider, where, strings.Join(changedFields(s.Identity.TrustedFields, s.Identity.Fields), ", "), s.Identity.ConfigPath)
		}
		tools := make([]string, 0, len(s.Tools))
		for t := range s.Tools {
			tools = append(tools, t)
		}
		slices.Sort(tools)
		for _, tn := range tools {
			t := s.Tools[tn]
			if !t.Drifted() {
				continue
			}
			fmt.Fprintf(&b, "MCP tool %s/%s (%s, %s): %s\n", s.Name, tn, s.Provider, where, toolChange(t))
			b.WriteString(lineDiff(prettyJSON(t.TrustedDef), prettyJSON(t.Def)))
		}
	}
	skillKeys := make([]string, 0, len(inv.Skills))
	for k := range inv.Skills {
		skillKeys = append(skillKeys, k)
	}
	slices.Sort(skillKeys)
	for _, k := range skillKeys {
		sk := inv.Skills[k]
		if (sk.Name != name && sk.Path != name) || !sk.Drifted() {
			continue
		}
		fmt.Fprintf(&b, "Skill %s (%s, %s): SKILL.md changed\n", sk.Name, sk.Path, projectLabel(sk.ProjectRoot))
		if sk.Text == "" || sk.TrustedText == "" {
			b.WriteString("  (the file is too large to keep a copy; compare it by hand)\n")
			continue
		}
		b.WriteString(lineDiff(sk.TrustedText, sk.Text))
	}
	if b.Len() == 0 {
		return fmt.Sprintf("Nothing named %q has changed since it was trusted.\n", name), nil
	}
	return b.String(), nil
}

func projectLabel(root string) string {
	if root == "" {
		return "no project"
	}
	return root
}

func prettyJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "(definition too large to keep)\n"
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw) + "\n"
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw) + "\n"
	}
	return string(b) + "\n"
}

// lineDiff is a minimal line diff of a and b: unchanged lines with two
// spaces, removed with "- ", added with "+ ".
func lineDiff(a, b string) string {
	x, y := strings.Split(strings.TrimRight(a, "\n"), "\n"), strings.Split(strings.TrimRight(b, "\n"), "\n")
	const maxLines = 4000
	if len(x) > maxLines || len(y) > maxLines {
		return "--- trusted\n" + a + "+++ current\n" + b
	}
	// Longest common subsequence table, from the end.
	lcs := make([][]int, len(x)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out strings.Builder
	i, j := 0, 0
	for i < len(x) && j < len(y) {
		switch {
		case x[i] == y[j]:
			out.WriteString("  " + x[i] + "\n")
			i, j = i+1, j+1
		case lcs[i+1][j] >= lcs[i][j+1]:
			out.WriteString("- " + x[i] + "\n")
			i++
		default:
			out.WriteString("+ " + y[j] + "\n")
			j++
		}
	}
	for ; i < len(x); i++ {
		out.WriteString("- " + x[i] + "\n")
	}
	for ; j < len(y); j++ {
		out.WriteString("+ " + y[j] + "\n")
	}
	return out.String()
}

// Coverage is whether tool definitions are seen: covered when the transport
// lane wrote its status within a day and has seen tool definitions.
func Coverage(dir string, now time.Time) string {
	raw, err := os.ReadFile(filepath.Join(dir, "proxy-status.json"))
	if err != nil {
		return "not_covered"
	}
	var st struct {
		UpdatedAt time.Time `json:"updated_at"`
		Providers map[string]struct {
			ToolsSeen int64 `json:"tools_seen"`
		} `json:"providers"`
	}
	if json.Unmarshal(raw, &st) != nil || now.Sub(st.UpdatedAt) > 24*time.Hour {
		return "not_covered"
	}
	for _, p := range st.Providers {
		if p.ToolsSeen > 0 {
			return "covered"
		}
	}
	return "not_covered"
}
