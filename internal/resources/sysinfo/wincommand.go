package sysinfo

import (
	"encoding/base64"
	"encoding/binary"
	"path"
	"strings"
	"unicode/utf16"
)

// SplitWindowsCommand splits a command line into arguments, by the rules most Windows programs
// use (CommandLineToArgvW).
func SplitWindowsCommand(line string) []string {
	line = strings.TrimLeft(line, " \t")
	if line == "" {
		return nil
	}
	var out []string
	// The program's own name has no escapes.
	if line[0] == '"' {
		name, rest, _ := strings.Cut(line[1:], `"`)
		out, line = append(out, name), rest
	} else {
		i := strings.IndexAny(line, " \t")
		if i < 0 {
			return []string{line}
		}
		out, line = append(out, line[:i]), line[i:]
	}
	for {
		line = strings.TrimLeft(line, " \t\r\n")
		if line == "" {
			return out
		}
		var arg strings.Builder
		quoted, i := false, 0
		for i < len(line) {
			c := line[i]
			if !quoted && (c == ' ' || c == '\t') {
				break
			}
			slashes := 0
			for i < len(line) && line[i] == '\\' {
				slashes++
				i++
			}
			switch {
			case slashes > 0 && i < len(line) && line[i] == '"':
				arg.WriteString(strings.Repeat(`\`, slashes/2))
				if slashes%2 == 1 {
					arg.WriteByte('"')
					i++
				}
			case slashes > 0:
				arg.WriteString(strings.Repeat(`\`, slashes))
			case c == '"' && quoted && i+1 < len(line) && line[i+1] == '"':
				arg.WriteByte('"')
				i += 2
			case c == '"':
				quoted = !quoted
				i++
			default:
				arg.WriteByte(c)
				i++
			}
		}
		out, line = append(out, arg.String()), line[i:]
	}
}

// WindowsShellArgv is SplitWindowsCommand with what a shell was told to run as the last argument, in
// clear text: PowerShell and cmd take it in several words, and PowerShell also encoded.
func WindowsShellArgv(line string) []string {
	argv := SplitWindowsCommand(line)
	if len(argv) < 3 {
		return argv
	}
	name := strings.TrimSuffix(strings.ToLower(path.Base(strings.ReplaceAll(argv[0], `\`, "/"))), ".exe")
	for i := 1; i < len(argv)-1; i++ {
		flag, rest := strings.ToLower(argv[i]), strings.Join(argv[i+1:], " ")
		switch name {
		case "cmd":
			if flag == "/c" || flag == "/k" {
				return append(argv[:i+1:i+1], rest)
			}
		case "powershell", "pwsh":
			flag = strings.TrimLeft(flag, "-/")
			switch {
			case flag == "":
			case strings.HasPrefix("command", flag):
				return append(argv[:i+1:i+1], withoutEncoding(rest))
			case flag == "ec" || strings.HasPrefix("encodedcommand", flag):
				if s, ok := decodeUTF16(argv[i+1]); ok {
					return append(argv[:i+1:i+1], withoutEncoding(s))
				}
				return argv
			}
		}
	}
	return argv
}

// withoutEncoding drops the statement that Codex puts before a PowerShell command to have its
// output in UTF-8.
func withoutEncoding(script string) string {
	if first, rest, ok := strings.Cut(script, ";"); ok && strings.HasPrefix(strings.TrimSpace(first), "[Console]::OutputEncoding") {
		return strings.TrimSpace(rest)
	}
	return script
}

func decodeUTF16(s string) (string, bool) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b)%2 != 0 {
		return "", false
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u)), true
}
