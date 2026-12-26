package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"
)

func checksReviewMain(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("openbox checks review", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print the rule review as JSON")
	mode := noIngestFlag(fs)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, checksUsage)
		return exitUsage
	}
	db, state, err := openHomeIndex(now, mode())
	if err != nil {
		fmt.Fprintln(stderr, "checks review:", err)
		return exitError
	}
	defer db.Close()
	report, err := db.AuditSummary(now)
	if err != nil {
		fmt.Fprintln(stderr, "checks review:", err)
		return exitError
	}
	if *asJSON {
		if err := indexedDocument(stdout, report, state); err != nil {
			fmt.Fprintln(stderr, "checks review:", err)
			return exitError
		}
		return exitOK
	}
	fmt.Fprintln(stdout, "Rule review · last 7 days · up to 8,192 local observations")
	fmt.Fprintln(stdout, "A disagreement needs review. It does not change the original decision.")
	for _, r := range report.Rows {
		rate := "no scores"
		if r.AgreementRate != nil {
			rate = fmt.Sprintf("%.1f%% agreement", 100**r.AgreementRate)
		}
		fmt.Fprintf(stdout, "%s  %s  %d agreed  %d disagreed  %d missed\n", r.RowID, rate, r.Agreed, r.Disagreed, r.Missed)
	}
	for _, reason := range slices.Sorted(maps.Keys(report.MissReasons)) {
		fmt.Fprintf(stdout, "Missed  %s  %d\n", reason, report.MissReasons[reason])
	}
	fmt.Fprintf(stdout, "Disagreements shown %d of %d\n", len(report.Items), report.TotalItems)
	for _, a := range report.Items {
		fmt.Fprintf(stdout, "%s  %s  %s  %s  %s  Jev %s\n", a.At.Format(time.RFC3339), a.DecisionID, a.RowID, a.RuleID, a.Action, a.Jev)
	}
	return exitOK
}
