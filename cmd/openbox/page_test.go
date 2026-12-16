package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestPageOf(t *testing.T) {
	asOf := time.Date(2026, 11, 9, 18, 0, 0, 0, time.UTC)
	nums := func(n int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	}
	for _, tc := range []struct {
		items, page, wantLen, wantPages int
	}{
		{0, 1, 0, 1},
		{10, 1, 10, 1},
		{11, 1, 10, 2},
		{11, 2, 1, 2},
		{11, 5, 0, 2},
	} {
		got, info := pageOf(nums(tc.items), pageReq{Number: tc.page, AsOf: asOf})
		if got == nil {
			t.Errorf("%d items page %d: nil slice, want empty", tc.items, tc.page)
		}
		if len(got) != tc.wantLen || info.Pages != tc.wantPages || info.Total != tc.items ||
			info.Number != tc.page || info.Size != pageSize || !info.AsOf.Equal(asOf) {
			t.Errorf("%d items page %d: len %d, info %+v; want len %d, pages %d", tc.items, tc.page, len(got), info, tc.wantLen, tc.wantPages)
		}
	}
	got, _ := pageOf(nums(11), pageReq{Number: 2, AsOf: asOf})
	if len(got) != 1 || got[0] != 10 {
		t.Errorf("page 2 of 11 = %v, want [10]", got)
	}
}

func TestPageOfSizeKeepsDefaultConsumersAndSupportsBoundedViews(t *testing.T) {
	asOf := time.Date(2026, 11, 13, 3, 30, 0, 0, time.UTC)
	items := make([]int, 13)
	for i := range items {
		items[i] = i
	}

	attention, attentionInfo := pageOfSize(items, pageReq{Number: 2, AsOf: asOf}, 5)
	if got, want := fmt.Sprint(attention), "[5 6 7 8 9]"; got != want {
		t.Fatalf("attention page = %s, want %s", got, want)
	}
	if attentionInfo.Size != 5 || attentionInfo.Pages != 3 || attentionInfo.Total != 13 {
		t.Fatalf("attention info = %+v", attentionInfo)
	}

	activity, activityInfo := pageOfSize(items, pageReq{Number: 3, AsOf: asOf}, 6)
	if got, want := fmt.Sprint(activity), "[12]"; got != want {
		t.Fatalf("activity page = %s, want %s", got, want)
	}
	if activityInfo.Size != 6 || activityInfo.Pages != 3 || activityInfo.Total != 13 {
		t.Fatalf("activity info = %+v", activityInfo)
	}

	legacy, legacyInfo := pageOf(items, pageReq{Number: 1, AsOf: asOf})
	if len(legacy) != 10 || legacyInfo.Size != 10 {
		t.Fatalf("legacy page changed: len=%d info=%+v", len(legacy), legacyInfo)
	}
}

func TestPageFlags(t *testing.T) {
	now := time.Date(2026, 11, 9, 18, 0, 0, 999, time.FixedZone("x", 7*3600))
	parse := func(args ...string) (pageReq, error) {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		get := pageFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return get(now)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--page", "0"}, "--page must be a positive whole number"},
		{[]string{"--page", "-1"}, "--page must be a positive whole number"},
		{[]string{"--page", "x"}, "--page must be a positive whole number"},
		{[]string{"--as-of", "yesterday"}, "--as-of must be an RFC3339 time"},
	} {
		if _, err := parse(tc.args...); err == nil || err.Error() != tc.want {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
	req, err := parse()
	if err != nil {
		t.Fatal(err)
	}
	if req.Number != 1 || !req.AsOf.Equal(now.Truncate(time.Second)) || req.AsOf.Location() != time.UTC {
		t.Errorf("defaults = %+v, want page 1 as of %v UTC", req, now.Truncate(time.Second))
	}
	req, err = parse("--page", "3", "--as-of", "2026-11-09T10:00:00Z")
	if err != nil || req.Number != 3 || !req.AsOf.Equal(time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("explicit = %+v, %v", req, err)
	}
}

// manySeeds is n findings of outcome, one minute apart before todayNow; with
// rules > 0 they cycle through that many distinct rules.
func manySeeds(outcome string, n, rules int, back time.Duration) []todaySeedFinding {
	var fs []todaySeedFinding
	for i := range n {
		rule := "dangerous_commands/curl-pipe-shell"
		if rules > 0 {
			rule = fmt.Sprintf("dangerous_commands/many-%c", 'a'+i%rules)
		}
		fs = append(fs, todaySeedFinding{ref: fmt.Sprintf("many-%02d", i%5), rule: rule, category: "excessive-autonomy",
			severity: "high", outcome: outcome, tool: "Bash", path: fmt.Sprintf("p%02d", i),
			at: todayNow.Add(-back - time.Duration(i+1)*time.Minute)})
	}
	return fs
}

func TestTodayManyPages(t *testing.T) {
	home := todayHome(t)
	todaySeed(t, home, manySeeds("blocked", 15, 0, time.Hour)...)
	todaySeed(t, home, manySeeds("allowed_once", 12, 0, 2*time.Hour)...)
	code, out, errOut := todayRun(t, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	var v struct {
		Blocked     []map[string]any `json:"blocked"`
		BlockedPage pageInfo         `json:"blocked_page"`
		AllowedPage pageInfo         `json:"allowed_page"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Blocked) != 10 || v.BlockedPage.Total != 15 || v.BlockedPage.Pages != 2 || v.AllowedPage.Total != 12 {
		t.Fatalf("blocked %d, pages %+v %+v", len(v.Blocked), v.BlockedPage, v.AllowedPage)
	}
	todayGolden(t, "today/many.json.golden", out)

	code, out, _ = todayRun(t, "--json", "--section", "allowed", "--page", "2", "--as-of", "2026-11-09T15:04:00Z")
	if code != exitOK || !strings.Contains(out, `"allowed_page":{"number":2,`) || !strings.Contains(out, `"blocked":[]`) {
		t.Fatalf("allowed page 2: exit %d\n%s", code, out)
	}
	if code, _, errOut := todayRun(t, "--json", "--page", "2"); code != exitUsage || !strings.Contains(errOut, "--page needs --section") {
		t.Fatalf("--page without --section: exit %d, %s", code, errOut)
	}
}

func TestReviewManyPages(t *testing.T) {
	home := todayHome(t)
	todaySeed(t, home, manySeeds("blocked", 15, 15, time.Hour)...)
	code, out, errOut := reviewRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	var v struct {
		Rules []reviewRule `json:"rules"`
		Page  pageInfo     `json:"page"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Rules) != 10 || v.Page.Total != 15 || v.Page.Pages != 2 {
		t.Fatalf("rules %d, page %+v", len(v.Rules), v.Page)
	}
	for i := 1; i < len(v.Rules); i++ {
		if v.Rules[i].LastAt.After(v.Rules[i-1].LastAt) {
			t.Fatalf("rules not newest first at %d: %v after %v", i, v.Rules[i].LastAt, v.Rules[i-1].LastAt)
		}
	}
	todayGolden(t, "review/many.json.golden", out)
}

// TestPageAsOfIsStable: findings that arrive after page 1 do not shift page 2.
func TestPageAsOfIsStable(t *testing.T) {
	home := todayHome(t)
	todaySeed(t, home, manySeeds("blocked", 25, 0, time.Hour)...)
	_, first, _ := todayRun(t, "--json", "--section", "blocked")
	var p1 struct {
		BlockedPage pageInfo `json:"blocked_page"`
	}
	if err := json.Unmarshal([]byte(first), &p1); err != nil {
		t.Fatal(err)
	}
	asOf := p1.BlockedPage.AsOf.Format(time.RFC3339)
	_, before, _ := todayRun(t, "--json", "--section", "blocked", "--page", "2", "--as-of", asOf)

	var newer []todaySeedFinding
	for i := range 3 {
		newer = append(newer, todaySeedFinding{ref: "late", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
			severity: "high", outcome: "blocked", tool: "Bash", path: fmt.Sprintf("late%d", i), at: todayNow.Add(time.Duration(i+1) * time.Minute)})
	}
	todaySeed(t, home, newer...)
	_, after, _ := todayRun(t, "--json", "--section", "blocked", "--page", "2", "--as-of", asOf)
	if after != before {
		t.Fatalf("page 2 shifted after newer findings arrived:\n--- before\n%s\n--- after\n%s", before, after)
	}
	if !strings.Contains(after, `"total":25`) {
		t.Fatalf("total changed:\n%s", after)
	}
}

// TestSessionListUpdatedInPlace: a session's time changes in place, so an
// updated session moves to page 1 (the sessions list is not cut at as_of).
func TestSessionListUpdatedInPlace(t *testing.T) {
	todayHome(t)
	prev := sessionNow
	sessionNow = func() time.Time { return todayNow }
	t.Cleanup(func() { sessionNow = prev })
	var ids []string
	for i := range 15 {
		ids = append(ids, fmt.Sprintf("sess-%02d", i))
	}
	writeSessions(t, ids, todayNow.Add(-time.Hour))
	list := func() []string {
		a, out, errb := testApp(nil)
		if code := a.run([]string{"session", "list", "--json"}); code != exitOK {
			t.Fatalf("exit %d: %s", code, errb)
		}
		var v struct {
			Sessions []struct {
				ID string `json:"session_id"`
			} `json:"sessions"`
			Page pageInfo `json:"page"`
		}
		if err := json.Unmarshal(out.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if v.Page.Total != 15 || len(v.Sessions) != 10 {
			t.Fatalf("page = %+v with %d sessions", v.Page, len(v.Sessions))
		}
		var got []string
		for _, s := range v.Sessions {
			got = append(got, s.ID)
		}
		return got
	}
	if got := list(); got[0] != "sess-00" {
		t.Fatalf("newest first: page 1 starts %v", got)
	}
	writeSessions(t, []string{"sess-14"}, todayNow.Add(-time.Second))
	if got := list(); got[0] != "sess-14" {
		t.Fatalf("an updated session should lead page 1, got %v", got)
	}
}

// writeSessions writes one session state per id, each a minute older than the
// one before, the first at newest.
func writeSessions(t *testing.T, ids []string, newest time.Time) {
	t.Helper()
	dir, err := constraints.SessionsDir("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, sid := range ids {
		scope := sessionstate.Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: "/work/repo", SessionID: sid}
		b, err := json.Marshal(map[string]any{"schema_version": sessionstate.SchemaVersion, "scope": scope,
			"updated_at": newest.Add(-time.Duration(i) * time.Minute), "state": json.RawMessage(`{"session_id":"` + sid + `"}`)})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, scope.Key()+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
