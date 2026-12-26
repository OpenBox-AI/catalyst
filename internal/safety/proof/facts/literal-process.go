package facts

import "strings"

// LiteralProcess is positive, in-memory evidence only. An argv element is
// data even when it contains shell punctuation. A shell source is code.
// Neither representation establishes that the parent is safe to execute.
type LiteralProcess struct {
	Argv  []string
	Shell string
}

// ProcessChildren accepts the entire source or none of it. Retain the
// ordinary opaque interpreter reading regardless of the result.
func ProcessChildren(argv []string) ([]LiteralProcess, bool) {
	if len(argv) != 3 || len(argv[2]) > 4096 || strings.ContainsAny(argv[2], "\x00\r\n\\") {
		return nil, false
	}
	node := argv[0] == "node" && argv[1] == "-e"
	if !node && !((argv[0] == "python3" || argv[0] == "python") && argv[1] == "-c") {
		return nil, false
	}
	tokens, ok := lexInlineProgram(argv[2], "process")
	if !ok {
		return nil, false
	}
	p := inlineParser{tokens: tokens}

	var module, member string
	if node && p.consumeIdent("const") {
		destructured := p.consumeSymbol("{")
		name := p.take()
		if name.kind != inlineTokenIdent || name.text == "require" {
			return nil, false
		}
		if destructured {
			if !p.consumeSymbol("}") {
				return nil, false
			}
			member = name.text
		} else {
			module = name.text
		}
		if !p.consumeSymbol("=") || !p.processModule() || !p.consumeSymbol(";") {
			return nil, false
		}
	}
	var result []LiteralProcess
	for len(result) < 4 {
		method, ok := p.processMethod(node, module, member)
		if !ok {
			return nil, false
		}
		child, ok := p.processArguments(node, method)
		if !ok {
			return nil, false
		}
		result = append(result, child)
		separated := p.consumeSymbol(";")
		if p.atEOF() {
			return result, true
		}
		if !node || !separated {
			return nil, false
		}
	}
	return nil, false
}

func (p *inlineParser) processModule() bool {
	if !p.consumeIdent("require") || !p.consumeSymbol("(") {
		return false
	}
	mod := p.take()
	return mod.kind == inlineTokenString && (mod.text == "child_process" || mod.text == "node:child_process") && p.consumeSymbol(")")
}

func (p *inlineParser) processMethod(node bool, module, member string) (string, bool) {
	if node {
		if member == "" {
			if module == "" && !p.processModule() || module != "" && !p.consumeIdent(module) || !p.consumeSymbol(".") {
				return "", false
			}
		}
		op := p.take()
		if op.kind != inlineTokenIdent || member != "" && member != op.text {
			return "", false
		}
		switch op.text {
		case "exec", "execSync", "spawn", "spawnSync", "execFile", "execFileSync":
			return op.text, true
		}
		return "", false
	}
	var method string
	if !p.consumeIdent("import") {
		return "", false
	}
	mod := p.take()
	if mod.kind != inlineTokenIdent || !p.consumeSymbol(";") || !p.consumeIdent(mod.text) || !p.consumeSymbol(".") {
		return "", false
	}
	switch mod.text {
	case "os":
		if !p.consumeIdent("system") {
			return "", false
		}
		method = "exec"
	case "subprocess":
		if !p.consumeIdent("run") && !p.consumeIdent("check_call") && !p.consumeIdent("call") {
			return "", false
		}
		method = "run"
	default:
		return "", false
	}

	return method, true
}
func (p *inlineParser) processArguments(node bool, method string) (LiteralProcess, bool) {
	var none LiteralProcess
	if !p.consumeSymbol("(") {
		return none, false
	}
	child := LiteralProcess{}
	if method == "exec" || method == "execSync" {
		code := p.take()
		if code.kind != inlineTokenString || code.text == "" {
			return none, false
		}
		child.Shell = code.text
	} else {
		if node {
			file := p.take()
			if file.kind != inlineTokenString || !p.consumeSymbol(",") {
				return none, false
			}
			child.Argv = []string{file.text}
		}
		if !p.consumeSymbol("[") {
			return none, false
		}
		if !p.consumeSymbol("]") {
			for {
				a := p.take()
				if a.kind != inlineTokenString || len(child.Argv) >= maxInlineInterpreterCollection {
					return none, false
				}
				child.Argv = append(child.Argv, a.text)
				if p.consumeSymbol("]") {
					break
				}
				if !p.consumeSymbol(",") {
					return none, false
				}
			}
		}
		if len(child.Argv) == 0 || child.Argv[0] == "" {
			return none, false
		}
	}
	if node && p.consumeSymbol(",") {
		if !p.consumeSymbol("{") || !p.consumeIdent("stdio") || !p.consumeSymbol(":") {
			return none, false
		}
		v := p.take()
		if v.kind != inlineTokenString || v.text != "inherit" || !p.consumeSymbol("}") {
			return none, false
		}
	}
	if !p.consumeSymbol(")") {
		return none, false
	}
	return child, true
}
