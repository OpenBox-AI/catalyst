package atr

import (
	"strings"
	"testing"
	"time"

	"github.com/dlclark/regexp2"
)

func TestLanes_CountsAtPinnedTag(t *testing.T) {
	c := testCorpus(t)
	e := New(c, Options{AsTested: true})
	counts := map[string]int{}
	for _, id := range e.Rules() {
		lane, gap, _ := e.RuleLane(id)
		if gap {
			counts["none"]++
			continue
		}
		counts[lane]++
	}
	t.Logf("re2=%d regexp2=%d none=%d", counts[LaneRE2], counts[LaneRegexp2], counts["none"])
	if counts[LaneRE2]+counts[LaneRegexp2]+counts["none"] != 844 {
		t.Fatalf("lanes do not cover 844 rules: %v", counts)
	}
}

func TestBacktracking_InitOnceBeforeCompile(t *testing.T) {
	InitBacktracking()
	InitBacktracking()
	if backtrackingInits != 1 {
		t.Fatalf("SetTimeoutCheckPeriod ran %d times, want once", backtrackingInits)
	}
	p := Compile(`(?<=a)b`)
	if p.Lane != LaneRegexp2 {
		t.Fatalf("a lookbehind compiled in lane %s, want regexp2", p.Lane)
	}
	if p.bt.MatchTimeout != Regexp2MatchTimeout {
		t.Fatalf("MatchTimeout %v, want %v", p.bt.MatchTimeout, Regexp2MatchTimeout)
	}
}

// TestRegexp2_TimeoutIsUnavailableNotMatch: a backtracking pattern that runs
// past its MatchTimeout yields an unavailable verdict, never a match.
func TestRegexp2_TimeoutIsUnavailableNotMatch(t *testing.T) {
	InitBacktracking()
	r := ruleFromYAML(t, `
id: ATR-2099-00001
title: catastrophic
status: experimental
severity: high
tags: {category: prompt-injection}
agent_source: {type: llm_io}
detection:
  condition: any
  conditions:
    - field: user_input
      operator: regex
      value: "(?=x)(?:a|aa)+(?:a|aa)+(?:a|aa)+b"
`)
	e := engineFor(Options{}, r)
	c := e.byID[r.ID].conds[0].re
	if c.Lane != LaneRegexp2 {
		t.Fatalf("lane %s, want regexp2 (%v)", c.Lane, c.err)
	}
	// Build the pathological case directly to make the timeout certain.
	bt, err := regexp2.Compile(`(?:a|aa)+(?:a|aa)+(?:a|aa)+(?:a|aa)+b`, regexp2.IgnoreCase)
	if err != nil {
		t.Fatal(err)
	}
	bt.MatchTimeout = Regexp2MatchTimeout
	c.bt = bt
	start := time.Now()
	ms := e.Evaluate(bg, Event{Type: EventLLMInput, Content: strings.Repeat("a", 40)})
	if time.Since(start) > 2*time.Second {
		t.Fatalf("evaluation took %v; the timeout did not bound it", time.Since(start))
	}
	if len(ms) != 1 || !ms[0].Unavailable || ms[0].Reason != "timeout" {
		t.Fatalf("matches %+v, want one unavailable (timeout)", ms)
	}
	if fired(ms, r.ID) {
		t.Fatal("a timeout counted as a match")
	}
}
