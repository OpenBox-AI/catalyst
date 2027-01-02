package codex

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
)

// maxFailedCallsBytes bounds how much of the end of the session log is read
// for the outcome of earlier commands. It is read before every call that an
// earlier-calls rule may check, so an outcome is found while it is recent.
const maxFailedCallsBytes = 4 << 20

// failedCalls are the identifiers of the calls near the end of the session
// log at path that Codex recorded with a non-zero exit code. Its PostToolUse
// hook carries the output alone, but the log keeps the header its runner puts
// before the output. A command that went on in the background fails when the
// later read of its session reports the exit code. An unreadable log reports
// nothing.
func failedCalls(path string) []string {
	if path == "" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	start := max(fi.Size()-maxFailedCallsBytes, 0)
	raw, err := io.ReadAll(io.NewSectionReader(f, start, maxFailedCallsBytes))
	if err != nil {
		return nil
	}
	if start > 0 {
		_, raw, _ = bytes.Cut(raw, []byte("\n")) // The first line is a part.
	}
	var failed []string
	started := map[string]string{} // execution session -> the call that began it
	reads := map[string]string{}   // write_stdin call -> its execution session
	for line := range bytes.Lines(raw) {
		if !bytes.Contains(line, []byte(`"call_id"`)) {
			continue
		}
		var rec struct {
			Type    string `json:"type"`
			Payload struct {
				Type      string          `json:"type"`
				Name      string          `json:"name"`
				CallID    string          `json:"call_id"`
				Arguments string          `json:"arguments"`
				Output    json.RawMessage `json:"output"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Type != "response_item" || rec.Payload.CallID == "" {
			continue
		}
		p := rec.Payload
		switch p.Type {
		case "function_call":
			var args struct {
				Session json.Number `json:"session_id"`
			}
			if p.Name == "write_stdin" && json.Unmarshal([]byte(p.Arguments), &args) == nil {
				reads[p.CallID] = args.Session.String()
			}
		case "function_call_output", "custom_tool_call_output":
			exit, session := runnerHeader(p.Output)
			if session != "" && reads[p.CallID] == "" {
				started[session] = p.CallID
			}
			if exit == 0 {
				continue
			}
			failed = append(failed, p.CallID)
			if began := started[reads[p.CallID]]; began != "" {
				failed = append(failed, began)
			}
		}
	}
	return failed
}

// runnerHeader reads the exit code and the execution session from the header
// Codex puts before a command's output. The output itself can contain
// look-alike text and is never read. A header with neither gives 0 and "".
func runnerHeader(output json.RawMessage) (exit int, session string) {
	var text string
	if json.Unmarshal(output, &text) != nil {
		return 0, ""
	}
	// Older releases keep an object, as text.
	var object struct {
		Metadata struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
	}
	if json.Unmarshal([]byte(text), &object) == nil && object.Metadata.ExitCode != nil {
		return *object.Metadata.ExitCode, ""
	}
	bounded := false
	for _, line := range strings.SplitN(text, "\n", 9) {
		if strings.HasPrefix(line, "Output:") || strings.HasPrefix(line, "Final output:") {
			bounded = true
			break
		}
		for _, prefix := range []string{"Process exited with code ", "Exit code: "} {
			if code, ok := strings.CutPrefix(line, prefix); ok {
				exit, _ = strconv.Atoi(strings.TrimSpace(code))
			}
		}
		if id, ok := strings.CutPrefix(line, "Process running with session ID "); ok {
			session = strings.TrimSpace(id)
		}
	}
	if !bounded {
		return 0, "" // No header: all of it is output.
	}
	return exit, session
}
