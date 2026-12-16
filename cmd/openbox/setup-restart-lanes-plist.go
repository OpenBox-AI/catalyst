package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
)

type lanePlistString struct {
	value      string
	start, end int
}

type launchAgentDefinition struct {
	xml      []byte
	label    string
	program  lanePlistString
	argv     []lanePlistString
	disabled bool
}

// Read the top-level execution keys and keep byte ranges for the only values
// migration may edit. Other keys, nested values, comments and formatting survive.
func readLaunchAgent(raw []byte) (launchAgentDefinition, error) {
	if bytes.HasPrefix(raw, []byte("bplist00")) {
		cmd := exec.Command("/usr/bin/plutil", "-convert", "xml1", "-o", "-", "--", "-")
		cmd.Stdin = bytes.NewReader(raw)
		converted, err := cmd.Output()
		if err != nil {
			return launchAgentDefinition{}, errors.New("could not decode binary launch agent plist")
		}
		raw = converted
	}
	def := launchAgentDefinition{xml: raw}
	d := xml.NewDecoder(bytes.NewReader(raw))
	invalid := errors.New("invalid or ambiguous launch agent plist")
	var stack []string
	var key string
	seen := make(map[string]bool)
	rootClosed := false
	for {
		start := int(d.InputOffset())
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return def, invalid
		}
		switch t := token.(type) {
		case xml.StartElement:
			name := t.Name.Local
			if t.Name.Space != "" || rootClosed {
				return def, invalid
			}
			switch strings.Join(stack, "/") {
			case "":
				if name != "plist" {
					return def, invalid
				}
			case "plist":
				if name != "dict" || len(seen) != 0 {
					return def, invalid
				}
			case "plist/dict":
				if key == "" {
					if name != "key" || d.DecodeElement(&key, &t) != nil || key == "" || seen[key] {
						return def, invalid
					}
					seen[key] = true
					continue
				}
				switch key {
				case "Label", "Program":
					var s string
					if name != "string" || d.DecodeElement(&s, &t) != nil || s == "" {
						return def, invalid
					}
					if key == "Label" {
						def.label = s
					} else {
						def.program = lanePlistString{s, start, int(d.InputOffset())}
					}
					key = ""
					continue
				case "ProgramArguments":
					if name != "array" {
						return def, invalid
					}
				case "Disabled":
					if name != "true" && name != "false" {
						return def, invalid
					}
					def.disabled = name == "true"
				case "BundleProgram":
					return def, invalid
				}
			case "plist/dict/array":
				if key == "ProgramArguments" {
					var arg string
					if name != "string" || d.DecodeElement(&arg, &t) != nil {
						return def, invalid
					}
					def.argv = append(def.argv, lanePlistString{arg, start, int(d.InputOffset())})
					continue
				}
			}
			stack = append(stack, name)
		case xml.EndElement:
			if len(stack) < 1 {
				return def, invalid
			}
			if len(stack) == 3 {
				key = ""
			}
			stack = stack[:len(stack)-1]
			rootClosed = len(stack) == 0
		}
	}
	if !rootClosed || key != "" || def.label == "" || len(def.argv) < 2 {
		return def, invalid
	}
	return def, nil
}

func (d launchAgentDefinition) executable() string {
	if d.program.value != "" {
		return d.program.value
	}
	return d.argv[0].value
}

func (d launchAgentDefinition) retarget(bin string) []byte {
	replace := func(raw []byte, span lanePlistString) []byte {
		var b bytes.Buffer
		b.Write(raw[:span.start])
		b.WriteString("<string>")
		_ = xml.EscapeText(&b, []byte(bin))
		b.WriteString("</string>")
		b.Write(raw[span.end:])
		return b.Bytes()
	}
	if d.program.value == "" {
		return replace(d.xml, d.argv[0])
	}
	// An explicit Program makes argv[0] independent. Retarget it too only if
	// the original definition named the same OpenBox program there.
	if filepath.Clean(d.program.value) != filepath.Clean(d.argv[0].value) {
		return replace(d.xml, d.program)
	}
	first, second := d.program, d.argv[0]
	if first.start > second.start {
		first, second = second, first
	}
	return replace(replace(d.xml, second), first)
}
