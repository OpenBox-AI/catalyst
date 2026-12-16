package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func init() { RegisterVerb("atr", runATR) }

// Exit codes of `openbox atr`.
const (
	exitParity      = 4 // parity below a threshold, or a harness mismatch
	exitUnreachable = 3 // --via-scanner found no scanner
)

func runATR(args []string) int { return atrMain(args, os.Stdout, os.Stderr) }

func atrMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		atrUsage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "test":
		return atrTest(args[1:], stdout, stderr)
	case "scan":
		return atrScan(args[1:], stdout, stderr)
	case "coverage":
		return atrCoverage(args[1:], stdout, stderr)
	}
	atrUsage(stderr)
	return exitUsage
}

func atrUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: openbox atr <command> [flags]

Commands:
  test       replay the TypeScript engine's oracle and print parity per engine lane
  scan       show which Agent Threat Rules a checkpoint would match on a file
  coverage   report candidate checkpoints for the pinned runtime corpus
`)
}

func atrFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("atr "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func atrTest(args []string, stdout, stderr io.Writer) int {
	fs := atrFlagSet("test", stderr)
	oraclePath := fs.String("oracle", "", "the oracle file (third_party/atr/oracle/<tag>.json)")
	heldoutPath := fs.String("heldout", "", "the held-out file (third_party/atr/oracle/heldout-<tag>.json)")
	writeLanes := fs.String("write-lanes", "", "choose the regexp2 options per rule on the tuning rows and write the lane table here")
	report := fs.String("report", "", "write the parity report (markdown) here")
	asJSON := fs.Bool("json", false, "print one JSON object instead of the summary lines")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *oraclePath == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "atr test: --oracle is required and takes no arguments")
		return exitUsage
	}
	atr.InitBacktracking()
	corpus, err := atr.Load()
	if err != nil {
		fmt.Fprintln(stderr, "atr test:", err)
		return exitError
	}
	oracle, err := atr.ReadOracle(*oraclePath)
	if err != nil {
		fmt.Fprintln(stderr, "atr test:", err)
		return exitError
	}
	var heldout *atr.OracleFile
	if *heldoutPath != "" {
		if heldout, err = atr.ReadOracle(*heldoutPath); err != nil {
			fmt.Fprintln(stderr, "atr test:", err)
			return exitError
		}
	}
	rep, err := atr.Replay(corpus, oracle, heldout, atr.ReplayOptions{SelectOptions: *writeLanes != ""})
	if err != nil {
		fmt.Fprintln(stderr, "atr test:", err)
		return exitError
	}
	if *writeLanes != "" {
		b, err := rep.Table.Marshal()
		if err == nil {
			err = os.WriteFile(*writeLanes, b, 0o644)
		}
		if err != nil {
			fmt.Fprintln(stderr, "atr test: write lanes:", err)
			return exitError
		}
	}
	if *report != "" {
		f, err := os.Create(*report)
		if err == nil {
			err = rep.WriteReport(f, corpus.Tag, atrCommit())
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
		if err != nil {
			fmt.Fprintln(stderr, "atr test: write report:", err)
			return exitError
		}
	}
	if *asJSON {
		if err := writeParityJSON(stdout, rep); err != nil {
			fmt.Fprintln(stderr, "atr test:", err)
			return exitError
		}
	} else {
		fmt.Fprintf(stdout, "rows=%d evaluable=%d harness_mismatch=%d\n", rep.Rows, rep.Evaluable, rep.HarnessMismatch)
		fmt.Fprintf(stdout, "overall=%.2f%% re2=%.2f%% regexp2=%.2f%% regexp2_tuning=%.2f%%\n",
			rep.Overall.Parity(), rep.RE2.Parity(), rep.Regexp2.Parity(), rep.Regexp2Tuning.Parity())
		fmt.Fprintf(stdout, "engine_gap=%d deviation=%d oracle_defect=%d\n",
			rep.Classes[atr.ClassEngineGap], rep.Classes[atr.ClassDeviation], rep.Classes[atr.ClassOracleDefect])
	}
	for _, h := range rep.HarnessRows {
		fmt.Fprintln(stderr, "harness mismatch:", h)
	}
	if !rep.Pass() {
		return exitParity
	}
	return exitOK
}

func atrCommit() string {
	if cat, err := atr.LoadCatalogue(); err == nil {
		return cat.Commit
	}
	return ""
}

// parityJSON is the --json shape phase 9's bump tool reads.
type parityJSON struct {
	Overall         float64        `json:"overall"`
	RE2             float64        `json:"re2"`
	Regexp2         float64        `json:"regexp2"`
	Regexp2Tuning   float64        `json:"regexp2_tuning"`
	Rows            int            `json:"rows"`
	Evaluable       int            `json:"evaluable"`
	HarnessMismatch int            `json:"harness_mismatch"`
	Lanes           map[string]int `json:"lanes"`
	Mismatches      []mismatchJSON `json:"mismatches"`
}

type mismatchJSON struct {
	RuleID string `json:"rule_id"`
	Case   string `json:"case"`
	Class  string `json:"class"`
}

func round2(f float64) float64 { return float64(int64(f*100+0.5)) / 100 }

func writeParityJSON(w io.Writer, rep *atr.Report) error {
	out := parityJSON{
		Overall: round2(rep.Overall.Parity()), RE2: round2(rep.RE2.Parity()), Regexp2: round2(rep.Regexp2.Parity()),
		Regexp2Tuning: round2(rep.Regexp2Tuning.Parity()), Rows: rep.Rows, Evaluable: rep.Evaluable,
		HarnessMismatch: rep.HarnessMismatch,
		Lanes:           map[string]int{atr.LaneRE2: rep.Lanes[atr.LaneRE2], atr.LaneRegexp2: rep.Lanes[atr.LaneRegexp2]},
		Mismatches:      []mismatchJSON{},
	}
	for _, m := range rep.Mismatches {
		out.Mismatches = append(out.Mismatches, mismatchJSON{RuleID: m.RuleID, Case: m.Case, Class: m.Class})
	}
	enc := json.NewEncoder(w)
	return enc.Encode(out)
}

// scanInput is `atr scan`'s file: a hook-shaped JSON object, or plain text.
type scanInput struct {
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolResponse json.RawMessage `json:"tool_response"`
	Prompt       string          `json:"prompt"`
	Content      string          `json:"content"`
}

// rawText is a JSON value as text: a string as itself, anything else as JSON.
func rawText(m json.RawMessage) string {
	if len(m) == 0 || string(m) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(m, &s) == nil {
		return s
	}
	return string(m)
}

// scanBlocks maps an input file to a checkpoint's blocks.
func scanBlocks(cp string, raw []byte) (tool string, blocks []atr.Block) {
	var in scanInput
	isJSON := json.Unmarshal(raw, &in) == nil && strings.HasPrefix(strings.TrimSpace(string(raw)), "{")
	if !isJSON {
		text := string(raw)
		field := map[string]string{
			atr.CheckpointToolCall: "tool_args", atr.CheckpointToolResult: "tool_response",
			atr.CheckpointAIRequest: "user_input", atr.CheckpointInventory: "content",
		}[cp]
		return "", []atr.Block{{Field: field, Text: text}}
	}
	add := func(field, text string) {
		if text != "" {
			blocks = append(blocks, atr.Block{Field: field, Text: text})
		}
	}
	add("tool_name", in.ToolName)
	add("tool_args", rawText(in.ToolInput))
	add("tool_response", rawText(in.ToolResponse))
	add("user_input", in.Prompt)
	add("content", in.Content)
	return in.ToolName, blocks
}

func atrScan(args []string, stdout, stderr io.Writer) int {
	fs := atrFlagSet("scan", stderr)
	cp := fs.String("checkpoint", "", "ai_request, tool_call, tool_result or inventory")
	toolFlag := fs.String("tool", "", "the tool name (overrides the file's tool_name)")
	session := fs.String("session", "atr-scan", "session_ref for --via-scanner findings")
	viaScanner := fs.Bool("via-scanner", false, "hand the content to the running scanner and print the findings it writes")
	asJSON := fs.Bool("json", false, "print the matches as JSON")
	safetyDir := fs.String("safety-dir", "", "the scanner's safety directory (default: the lane directory)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	switch *cp {
	case atr.CheckpointAIRequest, atr.CheckpointToolCall, atr.CheckpointToolResult, atr.CheckpointInventory:
	default:
		fmt.Fprintln(stderr, "atr scan: --checkpoint must be ai_request, tool_call, tool_result or inventory")
		return exitUsage
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "atr scan: exactly one input file")
		return exitUsage
	}
	raw, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "atr scan:", err)
		return exitError
	}
	tool, blocks := scanBlocks(*cp, raw)
	if *toolFlag != "" {
		tool = *toolFlag
	}
	atr.InitBacktracking()
	corpus, err := atr.LoadRuntime()
	if err != nil {
		fmt.Fprintln(stderr, "atr scan:", err)
		return exitError
	}
	eng := atr.New(corpus, atr.Options{Workers: 4})
	if *viaScanner {
		return atrScanViaScanner(*cp, tool, *session, *safetyDir, blocks, eng, *asJSON, stdout, stderr)
	}
	budget := atr.NewBudget(scanner.DefaultRegexp2Budget)
	ctx := atr.WithBudget(context.Background(), budget)
	var ids []string
	for _, m := range eng.ScanCheckpoint(ctx, *cp, tool, blocks, nil) {
		if m.Unavailable {
			fmt.Fprintf(stderr, "%s\tunavailable\t%s\n", m.RuleID, m.Reason)
			continue
		}
		ids = append(ids, m.RuleID)
	}
	return printRuleLines(stdout, eng, ids, *asJSON)
}

// printRuleLines prints one tab-separated line per rule: id, category,
// severity, title, references.
func printRuleLines(w io.Writer, eng *atr.Engine, ids []string, asJSON bool) int {
	if asJSON {
		rows := []atr.CatalogueRule{}
		for _, id := range ids {
			row, _ := eng.CatalogueRule(id)
			rows = append(rows, row)
		}
		if err := json.NewEncoder(w).Encode(rows); err != nil {
			return exitError
		}
		return exitOK
	}
	for _, id := range ids {
		r, ok := eng.CatalogueRule(id)
		if !ok {
			fmt.Fprintf(w, "%s\t-\t-\t-\trefs: -\n", id)
			continue
		}
		refs := append(append(append([]string{}, r.References.OwaspLLM...), r.References.OwaspAgentic...), r.References.MitreAtlas...)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\trefs: %s\n", r.ID, r.Category, r.Severity, r.Title, strings.Join(refs, ", "))
	}
	return exitOK
}

// atrScanFindings is every finding recorded under the safety directory dir,
// read right after the scan that wrote them. The store ingests first, since
// those findings are seconds old. A directory the store does not ingest (a
// --dir of its own) is read as its files.
func atrScanFindings(dir string) ([]store.Record, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	if dir != store.Dir(home) {
		return store.ReadAll(dir, time.Time{})
	}
	var recs []store.Record
	err = withStore(readindex.ForceIngest, func(db *readindex.DB) error {
		var err error
		recs, err = readFindings(db, time.Time{})
		return err
	})
	return recs, err
}

func atrScanViaScanner(cp, tool, session, dirFlag string, blocks []atr.Block, eng *atr.Engine, asJSON bool, stdout, stderr io.Writer) int {
	if !store.ValidSessionRef(session) {
		fmt.Fprintln(stderr, "atr scan: --session must match ^[A-Za-z0-9._-]{1,128}$")
		return exitUsage
	}
	dir := dirFlag
	if dir == "" {
		home, err := devconfig.Home()
		if err != nil {
			fmt.Fprintln(stderr, "atr scan:", err)
			return exitError
		}
		dir = scannerLaneDir(home)
	}
	req := scanner.Request{ID: scanner.NewRequestID(), SessionRef: session, Provider: "other", Checkpoint: cp,
		Source: "scan", Tool: tool}
	for _, b := range blocks {
		text, truncated := b.Text, false
		if utf8.RuneCountInString(text) > scanner.MaxBlockText {
			text, truncated = string([]rune(text)[:scanner.MaxBlockText]), true
		}
		req.Blocks = append(req.Blocks, scanner.Block{Field: b.Field, Text: text, Truncated: truncated})
	}
	c := &scanner.Client{Socket: store.SocketPath(dir), Deadline: time.Second, AckWait: 5 * time.Second}
	ctx := context.Background()
	if _, err := c.Enqueue(ctx, req); err != nil {
		if errors.Is(err, scanner.ErrUnreachable) {
			fmt.Fprintln(stderr, "scanner: unreachable")
			return exitUnreachable
		}
		fmt.Fprintln(stderr, "atr scan:", err)
		return exitError
	}
	if err := c.Drain(ctx, "", 60*time.Second); err != nil {
		fmt.Fprintln(stderr, "atr scan:", err)
		return exitError
	}
	recs, err := atrScanFindings(dir)
	if err != nil {
		fmt.Fprintln(stderr, "atr scan:", err)
		return exitError
	}
	var ids []string
	for _, r := range recs {
		if r.SessionRef != session || r.RequestID != req.ID {
			continue
		}
		id, _ := r.Safety["rule_id"].(string)
		if r.Safety["outcome"] == "unavailable" {
			fmt.Fprintf(stderr, "%s\tunavailable\n", id)
			continue
		}
		ids = append(ids, id)
	}
	return printRuleLines(stdout, eng, ids, asJSON)
}

func atrCoverage(args []string, stdout, stderr io.Writer) int {
	fs := atrFlagSet("coverage", stderr)
	asJSON := fs.Bool("json", false, "print every rule's row as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	corpus, err := atr.LoadRuntime()
	if err != nil {
		fmt.Fprintln(stderr, "atr:", err)
		return exitError
	}
	s := atr.CoverageMatrix(corpus)
	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(s); err != nil {
			return exitError
		}
		return exitOK
	}
	fmt.Fprintf(stdout, "corpus=%s effective=%d live=%d scan_only=%d not_covered=%d engine_gap=%d\n",
		s.CorpusVersion, s.Effective, s.Live, s.ScanOnly, s.NotCovered, s.EngineGap)
	return exitOK
}
