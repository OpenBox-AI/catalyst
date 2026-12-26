package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func init() { RegisterVerb("safetycheck", runSafetyCheck) }

// runSafetyCheck evaluates a local ATR example.
func runSafetyCheck(args []string) int {
	dir := ""
	if home, err := devconfig.Home(); err == nil {
		dir = store.Dir(home)
	}
	return safetyCheckIn(args, os.Stdout, os.Stderr, dir)
}

func safetyCheck(args []string, stdout, stderr io.Writer) int {
	return safetyCheckIn(args, stdout, stderr, "")
}

func safetyCheckIn(args []string, stdout, stderr io.Writer, dir string) int {
	var f struct {
		tool, input, prompt string
		asJSON              bool
	}
	fs := flag.NewFlagSet("safetycheck", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&f.tool, "tool", "", "tool name the agent called (Bash, Read, Write, mcp__server__tool, …)")
	fs.StringVar(&f.input, "input", "{}", "the tool input as JSON")
	fs.StringVar(&f.prompt, "prompt", "", "a typed prompt to check instead of a tool call")
	fs.String("cwd", ".", "accepted for compatibility; the ATR example does not resolve local files")
	fs.BoolVar(&f.asJSON, "json", false, "print results as JSON")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: openbox safetycheck --tool T [--input JSON] [--json]")
		fmt.Fprintln(stderr, "       openbox safetycheck --prompt TEXT [--json]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	usage := func(msg string) int {
		fmt.Fprintln(stderr, "openbox safetycheck: "+msg)
		fs.Usage()
		return exitUsage
	}
	if fs.NArg() > 0 {
		return usage("unexpected argument " + fs.Arg(0))
	}
	switch {
	case f.tool == "" && f.prompt == "":
		return usage("--tool or --prompt is required")
	case f.tool != "" && f.prompt != "":
		return usage("--tool and --prompt are mutually exclusive")
	case f.tool != "" && !json.Valid([]byte(f.input)):
		return usage("--input is not valid JSON")
	}

	decision := hookflow.EvaluateATRExampleWithJournal(context.Background(), f.tool, json.RawMessage(f.input), f.prompt, dir)
	result := struct {
		Baseline atr.Verdict `json:"baseline"`
		Final    atr.Verdict `json:"final"`
		Source   string      `json:"source"`
		Coverage string      `json:"coverage"`
		Corpus   string      `json:"corpus"`
		RuleIDs  []string    `json:"rule_ids"`
	}{
		Baseline: decision.Baseline, Final: decision.Final, Source: decision.Source,
		Coverage: decision.Coverage, Corpus: decision.CorpusVersion, RuleIDs: decision.RuleIDs,
	}
	if result.RuleIDs == nil {
		result.RuleIDs = []string{}
	}
	if f.asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			fmt.Fprintln(stderr, "openbox safetycheck:", err)
			return exitError
		}
		return exitOK
	}

	fmt.Fprintf(stdout, "baseline=%s final=%s source=%s coverage=%s corpus=%s\n",
		result.Baseline, result.Final, result.Source, result.Coverage, result.Corpus)
	for _, id := range result.RuleIDs {
		fmt.Fprintf(stdout, "rule=%s\n", id)
	}
	return exitOK
}
