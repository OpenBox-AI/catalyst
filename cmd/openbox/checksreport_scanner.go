package main

import (
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

type scannerCoverageView struct {
	HookObservations        int            `json:"hook_observations"`
	LegacyObservations      int            `json:"legacy_observations"`
	LegacyPendingUnresolved int            `json:"legacy_pending_unresolved"`
	ReferencedClaims        int            `json:"referenced_claims"`
	UnlinkedSettlements     int            `json:"unlinked_settlements"`
	Admissions              map[string]int `json:"admissions"`
	ObservedStates          map[string]int `json:"observed_states"`
	Outcomes                map[string]int `json:"outcomes"`
}

type scannerClaimKey struct{ provider, session, version, ref string }

type scannerClaimEvidence struct {
	observed, conflicting bool
	terminal              string
}

func (c *scannerClaimEvidence) recordTerminal(state string) {
	if state == "" {
		return
	}
	if c.terminal != "" && c.terminal != state {
		c.conflicting = true
	}
	c.terminal = state
}

func scannerTerminal(state string) string {
	switch scanner.ScanState(state) {
	case scanner.ScanCompleted:
		return "complete"
	case scanner.ScanPartial:
		return "incomplete"
	case scanner.ScanFailed, scanner.ScanDropped:
		return state
	default:
		return ""
	}
}

func scannerObservedState(o constraints.CheckOccurrence) string {
	if terminal := scannerTerminal(o.CoverageState); terminal != "" {
		return terminal
	}
	switch o.CoverageState {
	case "pending", "unavailable":
		return o.CoverageState
	case "":
		switch o.Coverage {
		case "complete", "incomplete", "pending", "unavailable":
			return o.Coverage
		}
	}
	return "unknown"
}

func scannerClaimOf(o constraints.CheckOccurrence) (scannerClaimKey, bool) {
	var ref [16]byte
	if len(o.CoverageRef) != hex.EncodedLen(len(ref)) || o.SessionID == "" || o.Provider == "" || o.RuleVersion == "" {
		return scannerClaimKey{}, false
	}
	if _, err := hex.Decode(ref[:], []byte(o.CoverageRef)); err != nil {
		return scannerClaimKey{}, false
	}
	return scannerClaimKey{o.Provider, o.SessionID, o.RuleVersion, o.CoverageRef}, true
}

func scannerSettlement(o constraints.CheckOccurrence) bool {
	return o.Check == constraints.LabelCheckSafety && o.Rule == constraints.RuleScannerCoverage &&
		o.Stage == constraints.CheckpointScannerSettlement && o.Action == ""
}

func summarizeScannerCoverage(recs []trace.Record) *scannerCoverageView {
	rep := scannerCoverageView{Admissions: map[string]int{}, ObservedStates: map[string]int{}, Outcomes: map[string]int{}}
	seen := map[[3]string]struct{}{}
	claims := map[scannerClaimKey]*scannerClaimEvidence{}
	claim := func(key scannerClaimKey) *scannerClaimEvidence {
		if c := claims[key]; c != nil {
			return c
		}
		c := &scannerClaimEvidence{}
		claims[key] = c
		return c
	}
	for _, rec := range recs {
		o, ok := constraints.CheckOccurrenceOf(rec)
		if !ok || o.Check != constraints.LabelCheckSafety || o.Rule != constraints.RuleScannerCoverage || o.Action != "" {
			continue
		}
		key, linked := scannerClaimOf(o)
		state := scannerTerminal(o.CoverageState)
		if scannerSettlement(o) {
			if linked && state != "" && o.ID == o.CoverageRef {
				claim(key).recordTerminal(state)
			}
			continue
		}
		if o.Stage != "post_tool" {
			continue
		}
		id := [3]string{o.Provider, o.SessionID, o.ID}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		rep.HookObservations++
		observed := scannerObservedState(o)
		rep.ObservedStates[observed]++
		switch o.Admission {
		case "":
			rep.LegacyObservations++
			if observed == "pending" {
				rep.LegacyPendingUnresolved++
			}
		case "queued", "duplicate", "rejected", "unavailable":
			rep.Admissions[o.Admission]++
		default:
			rep.Admissions["unknown"]++
		}
		if linked {
			c := claim(key)
			c.observed = true
			c.recordTerminal(state)
		}
	}
	for _, c := range claims {
		if !c.observed {
			rep.UnlinkedSettlements++
			continue
		}
		rep.ReferencedClaims++
		if c.terminal == "" || c.conflicting {
			rep.Outcomes["unresolved"]++
		} else {
			rep.Outcomes[c.terminal]++
		}
	}
	if rep.HookObservations == 0 && rep.UnlinkedSettlements == 0 {
		return nil
	}
	return &rep
}

func printScannerCoverage(w io.Writer, rep *scannerCoverageView) {
	if rep == nil {
		return
	}
	fmt.Fprintf(w, "\nScanner coverage: %d hook observations (%d legacy, %d unresolved after pending), %d referenced scans.\n",
		rep.HookObservations, rep.LegacyObservations, rep.LegacyPendingUnresolved, rep.ReferencedClaims)
	printScannerCounts(w, "Admissions", rep.Admissions)
	printScannerCounts(w, "Observed states", rep.ObservedStates)
	printScannerCounts(w, "Known outcomes for referenced scans", rep.Outcomes)
	if rep.UnlinkedSettlements > 0 {
		fmt.Fprintf(w, "%d worker settlements had no matching hook observation in this window.\n", rep.UnlinkedSettlements)
	}
}

func printScannerCounts(w io.Writer, title string, counts map[string]int) {
	if len(counts) == 0 {
		return
	}
	items := make([]string, 0, len(counts))
	for key, count := range counts {
		items = append(items, fmt.Sprintf("%d %s", count, key))
	}
	slices.Sort(items)
	fmt.Fprintf(w, "%s: %s.\n", title, strings.Join(items, ", "))
}
