// Command atr-catalogue generates third_party/atr/rules.json, the catalogue of
// the vendored Agent Threat Rules corpus: one row per rule with the fields the
// backend imports and the coverage map reads. Run it after vendoring a new tag,
// and again with -lanes once the ATR engine has measured each rule's lane.
//
//	go run ./tools/atr-catalogue -rules third_party/atr/rules -tag third_party/atr/TAG \
//	  -source third_party/atr/SOURCE [-lanes <lanes json>] -out third_party/atr/rules.json
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	var opts Options
	flag.StringVar(&opts.RulesDir, "rules", "", "directory of vendored rule YAML files (required)")
	flag.StringVar(&opts.TagFile, "tag", "", "file holding the pinned tag (required)")
	flag.StringVar(&opts.SourceFile, "source", "", "SOURCE provenance file with a commit= line (required)")
	flag.StringVar(&opts.LanesFile, "lanes", "", "measured lanes file; without it the lane is a provisional compile probe")
	out := flag.String("out", "", "output path (required; /dev/stdout prints)")
	flag.Parse()

	if opts.RulesDir == "" || opts.TagFile == "" || opts.SourceFile == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "atr-catalogue: -rules, -tag, -source and -out are required")
		flag.Usage()
		os.Exit(2)
	}
	b, err := Generate(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "atr-catalogue:", err)
		os.Exit(1)
	}
	if err := writeOutput(*out, b); err != nil {
		fmt.Fprintln(os.Stderr, "atr-catalogue:", err)
		os.Exit(1)
	}
}

// writeOutput writes through a temporary file and a rename for a regular
// path, so a failed run never leaves a half-written catalogue; a device such
// as /dev/stdout is written directly.
func writeOutput(path string, b []byte) error {
	if fi, err := os.Stat(path); err == nil && !fi.Mode().IsRegular() {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if _, err := f.Write(b); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
