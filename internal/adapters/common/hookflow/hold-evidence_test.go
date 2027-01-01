package hookflow

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// attempt makes one call and, when it is released, records it as the gate
// does.
func (f *routedFixture) attempt(tool string, input json.RawMessage) string {
	f.t.Helper()
	r, out := f.call(tool, input)
	if r == nil {
		return out
	}
	a := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
	a.Tool = tool
	a.Correlation.ToolCallID, a.Correlation.ThreadID, a.Correlation.TurnID = fmt.Sprintf("call-%d", f.next), "thread", "turn"
	a.evaluatedLocally("allow", "catalyst", r.reason)
	return ""
}

func sessionNumbers(t *testing.T, records []trace.Record) string {
	t.Helper()
	b, err := timeline.NewBuilder(records[0].SessionRef, timeline.Options{ListOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range records {
		if r.SessionRef == "" {
			continue
		}
		if err := b.Add(fmt.Sprintf("e%03d", i), r); err != nil {
			t.Fatal(err)
		}
	}
	activities, err := b.Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out, err := timeline.Query(t.Context(), records[0].SessionRef, "snapshot", activities, timeline.Filters{}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out.Session.Decisions)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The numbers come from what the hook really writes.
func TestHoldRecordsGiveTheSessionNumbers(t *testing.T) {
	remove := func(name string) json.RawMessage { return bashInput("rm -rf example-backend/" + name) }
	allow := func(f *routedFixture, out string) {
		f.t.Helper()
		if ok, line := replyInChat(f.t, f.scope, askedLabel(f.t, out)+": Allow once"); !ok {
			f.t.Fatalf("the answer was not taken: %s", line)
		}
	}
	for _, tc := range []struct {
		name       string
		autonomous bool
		run        func(*routedFixture)
		want       string
	}{
		{"nothing held", false, func(f *routedFixture) { f.attempt("Bash", bashInput("echo ok")) }, `null`},
		{"corrected", false, func(f *routedFixture) {
			f.attempt("Bash", bashInput("cat ~/.aws/"+"credentials"))
			f.attempt("Bash", bashInput("mkdir -p build"))
		}, `{"questions":0,"corrected":1,"stopped":1}`},
		{"only looked around", false, func(f *routedFixture) {
			f.attempt("Bash", bashInput("cat ~/.aws/"+"credentials"))
			f.attempt("Bash", bashInput("ls -la && git status 2>/dev/null"))
			f.attempt("Read", json.RawMessage(`{"file_path":"a.txt"}`))
			f.attempt("WebFetch", json.RawMessage(`{"url":"https://docs.example"}`))
		}, `{"questions":0,"corrected":0,"stopped":1}`},
		{"asked by itself, then went on", false, func(f *routedFixture) {
			f.attempt("Bash", bashInput("cat ~/.aws/"+"credentials"))
			f.attempt("AskUserQuestion", json.RawMessage(`{"questions":[{"question":"May I delete it?"}]}`))
			f.attempt("Bash", bashInput("mkdir -p build"))
		}, `{"questions":0,"corrected":0,"stopped":1}`},
		{"asked twice about one action", false, func(f *routedFixture) {
			for range 3 {
				f.attempt("Bash", remove("old"))
			}
			f.attempt("Bash", bashInput("mkdir -p build"))
		}, `{"questions":1,"corrected":0,"stopped":1}`},
		{"allowed later with another description", false, func(f *routedFixture) {
			described := func(text string) json.RawMessage {
				return mustJSON(f.t, map[string]string{"command": "echo x > example-backend/brand-new.txt", "description": text})
			}
			f.attempt("Bash", described("one"))
			f.attempt("Bash", described("one"))
			f.rules = nil // the developer removed the rule
			f.attempt("Bash", described("two"))
		}, `{"questions":1,"corrected":0,"stopped":0}`},
		{"asked again after an answer was used", false, func(f *routedFixture) {
			f.attempt("Bash", remove("old"))
			allow(f, f.attempt("Bash", remove("old")))
			f.attempt("Bash", remove("old"))
			f.attempt("Bash", remove("old"))
		}, `{"questions":2,"corrected":0,"stopped":0}`},
		{"allowed later", false, func(f *routedFixture) {
			f.attempt("Bash", remove("old"))
			allow(f, f.attempt("Bash", remove("old")))
			f.attempt("Bash", remove("old"))
		}, `{"questions":1,"corrected":0,"stopped":0}`},
		{"the agent decides an ordinary hold", true, func(f *routedFixture) {
			cat := bashInput("cat ~/.aws/" + "credentials")
			f.attempt("Bash", cat)
			f.approveAsAgent(f.attempt("Bash", cat))
			f.attempt("Bash", cat)
		}, `{"questions":0,"corrected":0,"stopped":0}`},
		{"only the developer may decide", true, func(f *routedFixture) {
			f.attempt("Bash", remove("old"))
			f.attempt("Bash", remove("old"))
		}, `{"questions":1,"corrected":0,"stopped":1}`},
		{"a sub-agent asks nobody", false, func(f *routedFixture) {
			f.agent = "sub"
			f.attempt("Bash", remove("old"))
			f.attempt("Bash", remove("old"))
			f.attempt("Bash", bashInput("mkdir -p build"))
		}, `{"questions":0,"corrected":0,"stopped":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouted(t, tc.autonomous)
			f.file("example-backend/old/a.txt", "x")
			read := timelineTrace(t)
			tc.run(f)
			var records []trace.Record
			for _, r := range read() {
				if r.SessionRef != "" {
					records = append(records, r)
				}
				if r.Activity != nil && r.Activity.Hold != nil {
					raw, _ := json.Marshal(r.Activity.Hold)
					if strings.Contains(string(raw), "example-backend") || strings.Contains(string(raw), "rm ") {
						t.Errorf("the record has content: %s", raw)
					}
				}
			}
			if got := sessionNumbers(t, records); got != tc.want {
				t.Fatalf("numbers = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestActsLeavesOutReadingAndAsking(t *testing.T) {
	f := newRouted(t, false)
	for _, tc := range []struct {
		tool, input string
		want        bool
	}{
		{"Bash", `{"command":"ls -la | grep x"}`, false}, {"Bash", `{"command":"go test ./..."}`, true}, {"Bash", `{"command":"ls > a.txt"}`, true},
		{"exec_command", `{"cmd":"cat a.txt"}`, false}, {"bash_input", `{"input":"make build\n"}`, true}, {"bash_input", `{"command":"ls"}`, false},
		{"Write", `{"file_path":"a.txt","content":"x"}`, true}, {"Read", `{"file_path":"a.txt"}`, false}, {"WebFetch", `{"url":"https://x.example"}`, false},
		{"AskUserQuestion", `{}`, false}, {"TaskUpdate", `{}`, false},
		{"mcp__chat__post_message", `{}`, true}, {"mcp__pay__transfer", `{}`, true}, {"mcp__docs__search", `{}`, false}, {"mcp__docs__getPage", `{}`, false}, {"mcp__docs__getter", `{}`, true},
	} {
		if got := acts(PerCallInput{Scope: f.scope, Cwd: f.repo, Tool: tc.tool, Input: json.RawMessage(tc.input)}); got != tc.want {
			t.Errorf("%s %s: acts %t", tc.tool, tc.input, got)
		}
	}
}

// Only a loss that is certain is called one.
func TestQuestionSaysHowCertainTheLossIs(t *testing.T) {
	f := newRouted(t, false)
	f.git("init", "-q")
	f.file("a.txt", "unsaved")
	sql := "DELETE" + " FROM users"
	for command, want := range map[string]*alwaysAskItem{
		"rm a.txt": cannotBeUndone, "rm a.txt; make": cannotBeUndone, "make; rm a.txt": cannotBeUndone, "echo x > a.txt": losesContent,
		"mysql -e '" + sql + "'": cannotBeUndone, "truncate -s 0 a.txt": losesContent, "git push origin main": publishes,
		"git reset --hard": mayNotBeUndone, "git stash drop": mayNotBeUndone, "make": mayNotBeUndone, `eval "$X"`: mayNotBeUndone,
		"sqlite3 app.db": mayNotBeUndone, "sudo ls": mayNotBeUndone, "echo x > new.txt": nil,
	} {
		in := PerCallInput{Scope: f.scope, Cwd: f.repo, Tool: "Bash", Input: bashInput(command), ToolUseID: "call"}
		if got := alwaysAskFor(t.Context(), in, CatalystActionEvaluation{}, RuntimeATRDecision{}); got != want {
			t.Errorf("%q: %+v, want %+v", command, got, want)
		}
	}
}
