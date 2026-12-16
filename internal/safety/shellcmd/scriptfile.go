package shellcmd

// ScriptFile reports a shell or interpreter call whose program is the file
// named by Operands[0]: bash x.sh, python3 x.py, node x.js, perl x.pl or
// ruby x.rb. A call whose program is an inline script (-c, -e, --eval), a
// module (python -m) or its input (a pipe, a here-document, "-") runs no
// file. The caller checks OperandLiteral(0) before reading the path.
func ScriptFile(c Call) bool {
	if !IsInterpreter(c.Name) || len(c.Operands) == 0 || c.Operands[0] == "-" || ReadsScriptFromStdin(c) || inlineScript(c) {
		return false
	}
	set := func(names ...string) bool {
		for _, name := range names {
			if c.Flags[name] || len(c.FlagArgs[name]) > 0 {
				return true
			}
		}
		return false
	}
	if isShell(c.Name) {
		return !set("c", "s")
	}
	switch baseInterpreter(c.Name) {
	case "python":
		return !set("c", "m")
	case "node":
		return !set("eval", "print")
	case "perl":
		return !set("e", "E")
	case "ruby":
		return !set("e")
	}
	return false
}
