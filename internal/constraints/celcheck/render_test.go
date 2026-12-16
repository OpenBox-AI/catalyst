package celcheck

import (
	"strings"
	"testing"
)

func call1(name string, args ...string) Condition { return Condition{Call: name, Args: args} }

func TestRenderConditions(t *testing.T) {
	cases := []struct {
		c     Condition
		expr  string
		kinds string
		paths string
	}{
		{call1("changed", "example-backend/**"), `changed("example-backend/**")`, "change", "example-backend/**"},
		{Condition{All: []Condition{call1("changed", "package.json"), {Not: &Condition{Call: "changed", Args: []string{"package-lock.json"}}}}},
			`changed("package.json") && !changed("package-lock.json")`, "change", "package.json"},
		{Condition{Any: []Condition{call1("changed", "go.mod"), call1("command_matches", `^go get\b`)}},
			`changed("go.mod") || command_matches("^go get\\b")`, "change,command", "go.mod"},
		{call1("changed_outside", "web/**", "docs/**"), `changed_outside(["web/**", "docs/**"])`, "change", "**"},
		{call1("token_violations", "web/**"), `token_violations("web/**") > 0`, "change", "web/**"},
		{Condition{Not: &Condition{Call: "ticket_read"}}, `!ticket_read()`, "change", "**"},
		{call1("history_has", "read", "docs/**"), `history_has("read", "docs/**")`, "change", "**"},
		{Condition{All: []Condition{call1("added_matches", "src/api/**", `app\.(get|post)\(`), {Not: &Condition{Call: "added_matches", Args: []string{"src/api/**", `validate\(`}}}}},
			`added_matches("src/api/**", "app\\.(get|post)\\(") && !added_matches("src/api/**", "validate\\(")`, "change", "src/api/**"},
		{Condition{Any: []Condition{call1("changed", "a/**"), {All: []Condition{call1("changed", "b/**"), call1("changed", "c/**")}}}},
			`changed("a/**") || (changed("b/**") && changed("c/**"))`, "change", "a/**,b/**,c/**"},
	}
	for _, tc := range cases {
		r, err := Render(tc.c)
		if err != nil {
			t.Errorf("Render(%+v): %v", tc.c, err)
			continue
		}
		if r.Expr != tc.expr || strings.Join(r.AppliesTo.Kinds, ",") != tc.kinds || strings.Join(r.AppliesTo.Paths, ",") != tc.paths {
			t.Errorf("Render = %q %v %v, want %q %s %s", r.Expr, r.AppliesTo.Kinds, r.AppliesTo.Paths, tc.expr, tc.kinds, tc.paths)
		}
		if _, err := Compile(r.Expr); err != nil {
			t.Errorf("%s does not type-check: %v", r.Expr, err)
		}
	}
}

func TestRenderRefusesUnboundedOrUnknown(t *testing.T) {
	deep := call1("changed", "x")
	for i := 0; i < 5; i++ {
		deep = Condition{Not: &deep}
	}
	wide := Condition{Any: make([]Condition, 12)}
	for i := range wide.Any {
		wide.Any[i] = call1("changed", "x")
	}
	for name, c := range map[string]Condition{
		"deep":          deep,
		"wide":          wide,
		"unknown":       call1("delete_everything", "x"),
		"path_matches":  call1("path_matches", "a", "b"),
		"arity":         call1("changed"),
		"bad regex":     call1("command_matches", "("),
		"absolute glob": call1("changed", "/etc/**"),
		"escaping glob": call1("changed", "../x/**"),
		"empty":         {},
		"two kinds":     {Call: "changed", Args: []string{"x"}, Not: &Condition{Call: "ticket_read"}},
	} {
		if r, err := Render(c); err == nil {
			t.Errorf("%s rendered: %q", name, r.Expr)
		}
	}
}

func TestFromNodes(t *testing.T) {
	c, err := FromNodes([]Node{
		{Op: "all", Children: []int{1, 2}},
		{Op: "call", Call: "changed", Args: []string{"package.json"}},
		{Op: "not", Children: []int{3}},
		{Op: "call", Call: "changed", Args: []string{"package-lock.json"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(c)
	if err != nil || r.Expr != `changed("package.json") && !changed("package-lock.json")` {
		t.Fatalf("render = %q %v", r.Expr, err)
	}
	for name, nodes := range map[string][]Node{
		"none":      {},
		"cycle":     {{Op: "not", Children: []int{0}}},
		"shared":    {{Op: "all", Children: []int{1, 1}}, {Op: "call", Call: "changed", Args: []string{"x"}}},
		"dangling":  {{Op: "not", Children: []int{4}}},
		"not-two":   {{Op: "not", Children: []int{1, 2}}, {Op: "call", Call: "ticket_read"}, {Op: "call", Call: "ticket_read"}},
		"bad-op":    {{Op: "xor"}},
		"unused":    {{Op: "call", Call: "ticket_read"}, {Op: "call", Call: "ticket_read"}},
		"too-many":  make([]Node, 13),
		"call-kids": {{Op: "call", Call: "ticket_read", Children: []int{1}}, {Op: "call", Call: "ticket_read"}},
		"empty-all": {{Op: "all"}},
	} {
		if _, err := FromNodes(nodes); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
