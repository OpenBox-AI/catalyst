package main

import (
	"flag"
	"fmt"
	"io"

	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

func storageAction(st *storage.Store, verb string, args []string, out, stderr io.Writer) int {
	fs := flag.NewFlagSet("storage "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Bool("json", false, "print JSON")
	pos, code, ok := parseInterspersed(fs, args)
	if !ok {
		return code
	}
	var token string
	switch {
	case verb == "preview" && len(pos) == 2:
	case verb == "apply" && len(pos) == 3 && len(pos[2]) == 64:
		token = pos[2]
	default:
		fmt.Fprintln(stderr, "storage: expected preview ACTION KEY or apply ACTION KEY TOKEN")
		return exitUsage
	}
	result, err := st.Action(pos[0], pos[1], token)
	if err != nil {
		fmt.Fprintln(stderr, "storage:", err)
		return exitError
	}
	return printJSON(out, stderr, result)
}
