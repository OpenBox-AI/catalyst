package shellcmd

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// stdinOperand stands for the arguments xargs reads from its input.
const stdinOperand = "<stdin>"

type words struct {
	val  []string
	lit  []bool
	subs [][]string
	// glob is, per word, the directory a glob word's matches lie in; nil
	// for a word that is not one.
	glob []*string
	// carried is, per word, its source when it expands a carried local
	// (state.carried), empty otherwise.
	carried []string
}

func (ws *words) len() int { return len(ws.val) }

// callExpr turns one simple command into a Call, or into the calls of the
// script it hands to a nested shell or eval.
func (w *walker) callExpr(ce *syntax.CallExpr, redirs []*syntax.Redirect, st *state) *Call {
	w.visited[ce] = true
	wrappers := slices.Clone(st.wrappers)
	bare := len(ce.Args) == 0
	assignState := st
	if len(ce.Assigns) > 0 && (!bare || len(redirs) > 0) {
		assignState = st.copy()
	}
	// homes are the home variables this call alone is given (a prefix
	// assignment, an env wrapper).
	var homes []HomeAssign
	// own are the variables this call is given on its command line.
	var own []VarAssign
	for _, a := range ce.Assigns {
		if a.Name != nil && slices.Contains(HomeVars, a.Name.Value) {
			h := HomeAssign{Name: a.Name.Value, Exported: len(ce.Args) > 0 || a.Name.Value == "HOME", At: len(w.calls)}
			if a.Value == nil {
				// NAME= sets the variable to the empty string, which a tool reads
				// as unset: it is a value like any other, and not a usable home.
				h.Literal = true
			} else {
				h.Value, h.Literal = w.homeValue(a.Value, st)
			}
			if len(ce.Args) > 0 {
				homes = append(homes, h)
			} else {
				w.homes = append(w.homes, h)
			}
		}
		value, read := w.localAssign(a, assignState)
		if a.Name != nil {
			if len(ce.Args) > 0 {
				own = append(own, VarAssign{Name: a.Name.Value, Value: value, Literal: read})
			} else {
				w.vars = append(w.vars, VarAssign{Name: a.Name.Value, Value: value, Literal: read})
			}
			w.assign(a.Name.Value)
			if len(ce.Args) > 0 {
				wrappers = append(wrappers, a.Name.Value+"=")
			}
		}
	}
	if len(ce.Args) == 0 && len(ce.Assigns) > 0 {
		w.declare(ce, st)
	}
	var launched []string
	// xr is set once an xargs wrapper was stripped: what follows it runs with
	// the arguments (or, with -I, the script text) xargs reads from its input.
	var xr *xargsRun
	if text := st.source(ce, redirs); len(ce.Args) > 0 && text != "" {
		// A command that is only what its script runs is declared.
		at, start := len(w.declarations), len(w.calls)
		shell := Declaration{At: start, Ran: w.ran(st), Chain: w.chain(st), Pipes: st.pipes, Reorders: st.reorders(), Shell: true}
		defer func() {
			if !slices.ContainsFunc(w.calls[start:], func(c *Call) bool { return c.Source == text }) {
				shell.Until = len(w.calls)
				if xr != nil {
					shell.Ran, shell.Chain = false, nil
				}
				shell.Spellings = append([]string{text}, launched...)
				w.declarations = slices.Insert(w.declarations, at, shell)
			}
		}()
	}
	ws := &words{}
	// nameWords is how many words the first argument made: a command name
	// that came out of a brace expansion has no span of its own.
	nameWords := 0
	// starts are where the words begin in the script.
	var starts []syntax.Pos
	for n, arg := range ce.Args {
		v, lit, subs, globs := w.argWords(arg, st)
		starts = append(starts, slices.Repeat([]syntax.Pos{arg.Pos()}, len(v))...)
		ws.val, ws.lit, ws.subs, ws.glob = append(ws.val, v...), append(ws.lit, lit...), append(ws.subs, subs...), append(ws.glob, globs...)
		source := ""
		if st.readsCarried(arg) {
			source = printWord(arg)
		}
		for range v {
			ws.carried = append(ws.carried, source)
			if at := len(ws.carried) - 1; at == 0 && source != "" {
				ws.val[at], ws.lit[at], ws.glob[at] = source, false, nil
			}
		}
		if n == 0 {
			nameWords = len(v)
		}
	}
	if ws.len() == 0 {
		if len(redirs) > 0 {
			// Assignment-only commands with redirections have ordering and
			// failure cases outside the straight-line binding model.
			st.locals = nil
			return w.compoundRedirects(redirs, st)
		}
		return nil
	}
	defer st.afterCall(ws)

	cwd, cwdKnown := st.cwd, st.cwdKnown
	i := 0
	xargs := false
	// outputs are the files a stripped wrapper writes itself (script's
	// typescript, time -o); each becomes a write of its own.
	var outputs []flagValue
	// clearsEnv is set when an env wrapper removes every variable from the
	// environment of the command it runs (-i), unsets names the ones it
	// names (-u NAME).
	clearsEnv := false
	var unsets []string
	ends := false
	defer func() { w.unsure = w.unsure || ends }()
strip:
	for i < ws.len() && ws.lit[i] {
		name := NormalName(ws.val[i])
		ends = ends || slices.Contains(endings, name) || mayStop(name, ws, i+1)
		if len(launched) < 8 {
			words := normalWords(ws.val[i:], func(k int) bool { return ws.lit[i+k] })
			words[0] = name
			launched = append(launched, strings.Join(words, " "))
		}
		next := -1
		switch name {
		case "env":
			var split *envSplit
			next, split = skipEnv(ws, i+1, &cwd, &cwdKnown)
			cleared, names, unknown := envClears(ws, i+1, next)
			cleared = cleared || (split != nil && split.clears)
			clearsEnv = clearsEnv || cleared
			unsets = append(unsets, names...)
			// An env that clears the environment, removes a home variable, or
			// takes an option this model does not read (an abbreviated or
			// clustered flag, a computed name, -S) may run its command in a
			// home the text does not say: the whole command is one whose
			// homes cannot be accounted for.
			if cleared || unknown || slices.ContainsFunc(names, func(n string) bool { return slices.Contains(HomeVars, n) || slices.Contains(ShellInitVars, n) }) ||
				(next < ws.len() && ws.lit[next] && strings.HasPrefix(ws.val[next], "-")) || split != nil {
				w.homeEdits = true
			}
			for k := i + 1; k < next && k < ws.len(); k++ {
				if v := ws.val[k]; ws.lit[k] && !strings.HasPrefix(v, "-") && strings.Contains(v, "=") {
					name, value, _ := strings.Cut(v, "=")
					own = append(own, VarAssign{Name: name, Value: value, Literal: true})
					w.assign(name)
					if slices.Contains(HomeVars, name) {
						homes = append(homes, HomeAssign{Name: name, Value: value, Literal: value != "", Exported: true})
					}
				} else if !ws.lit[k] && strings.Contains(ws.val[k], "=") {
					// A home variable env sets to a value that cannot be read.
					name, value, _ := strings.Cut(ws.val[k], "=")
					if envVarName.MatchString(name) {
						own = append(own, VarAssign{Name: name, Value: value})
					}
					if slices.Contains(HomeVars, name) {
						homes = append(homes, HomeAssign{Name: name, Exported: true})
					}
				}
			}
			if split != nil {
				return w.splitString(ws, split, append(wrappers, "env -S"), redirs, st.withVars(own), cwd, cwdKnown, xr != nil)
			}
		case "timeout":
			next = skipFlags(ws, i+1, "s k", "signal kill-after", 1)
			// A duration that is not literal, followed by a word that is a
			// duration itself (timeout $u 5 cmd), may come out empty or as an
			// option: the command is not known to start after it.
			if d := next - 1; d > i && d < ws.len() && !ws.lit[d] && next < ws.len() && ws.lit[next] && durationWord.MatchString(ws.val[next]) {
				next = d
			}
		case "time":
			next = timeOptions.end(ws, i+1)
			outputs = append(outputs, timeOptions.outputs(ws, i+1, next)...)
		case "nice":
			next = skipNice(ws, i+1)
		case "nohup", "builtin", "noglob", "busybox":
			next = i + 1
		case "stdbuf":
			next = skipFlags(ws, i+1, "o e i", "output error input", 0)
		case "command":
			j := i + 1
			for j < ws.len() && ws.lit[j] && strings.HasPrefix(ws.val[j], "-") && ws.val[j] != "--" {
				if strings.ContainsAny(ws.val[j], "vV") {
					break strip // command -v names a command, it does not run one
				}
				j++
			}
			if j < ws.len() && ws.val[j] == "--" {
				j++
			}
			next = j
		case "exec":
			next = skipFlags(ws, i+1, "a", "", 0)
			if next > i+1 {
				w.homeEdits = true // exec -c and -l rebuild the environment
			}
		case "script":
			// script runs a command under a pseudo-terminal. BSD:
			// script [-adeFkpqr] [-F pipe] [-t time] [file [command ...]];
			// util-linux takes the command as one string, -c <command>.
			if c, handled := w.scriptCommand(ws, i, wrappers, redirs, st.withVars(own), cwd, cwdKnown); handled {
				return c
			}
			next = bsdScriptOptions.end(ws, i+1) + 1
			outputs = append(outputs, bsdScriptOptions.outputs(ws, i+1, next-1)...)
			if next-1 > i && next-1 < ws.len() {
				outputs = append(outputs, flagValue{at: next - 1}) // the typescript
			}
		case "sudo":
			next = skipSudo(ws, i+1)
			for ; next > i && next < ws.len(); next++ {
				name, value, is := strings.Cut(ws.val[next], "=")
				if !is || !envVarName.MatchString(name) {
					// Its options may also follow an assignment.
					after := skipSudo(ws, next)
					if after == next {
						break
					}
					next = after - 1
					if after < 0 {
						break
					}
					continue
				}
				own = append(own, VarAssign{Name: name, Value: value, Literal: ws.lit[next]})
				w.assign(name)
				if slices.Contains(HomeVars, name) {
					homes = append(homes, HomeAssign{Name: name, Value: value, Literal: ws.lit[next] && value != "", Exported: true})
				}
			}
			w.homeEdits = true // sudo resets HOME and most of the environment
		case "doas":
			next = skipFlags(ws, i+1, "u C", "", 0)
			w.homeEdits = true
		case "xargs":
			var repl []string
			next, repl = skipXargs(ws, i+1)
			if xr == nil {
				xr = &xargsRun{}
				// It may run nothing.
				plain := st.plain
				defer func() { st.plain = plain }()
				st.plain = false
			}
			xr.repl = append(xr.repl, repl...)
			if next > i && next < ws.len() {
				xargs = true
			}
		case "--":
			// time's own options end at -- (the keyword takes no other word
			// the parser would have stripped).
			if i == 0 && len(wrappers) > 0 && wrappers[len(wrappers)-1] == "time" && i+1 < ws.len() {
				i++
				continue strip
			}
			break strip
		case "eval":
			return w.eval(ws, i, wrappers, redirs, st.withVars(own), cwd, cwdKnown, xr != nil)
		default:
			if baseInterpreter(name) == "python" && i+2 < ws.len() && ws.lit[i+1] && ws.val[i+1] == "-m" && ws.lit[i+2] {
				next = i + 2 // python -m <module> runs the module as a command
				wrappers = append(wrappers, name+" -m")
				i = next
				continue
			}
			if isShell(name) {
				if c, handled := w.shellScript(ws, i, wrappers, redirs, st.withVars(own), cwd, cwdKnown, xr); handled {
					return c
				}
			}
			break strip
		}
		// -- ends the wrapper's options: the next word is the command.
		if next > i && next < ws.len() && ws.lit[next] && ws.val[next] == "--" && endsOptionsAtDashDash[name] {
			next++
		}
		if next <= i || next >= ws.len() {
			break // the wrapper runs nothing after it: it is the call
		}
		wrappers = append(wrappers, name)
		i = next
	}

	c := w.newCall(ws, i, wrappers, cwd, cwdKnown, xargs)
	ends = ends || !c.NameLiteral()
	if xr != nil {
		c.placeholders = xr.repl
	}
	c.InputScript = xr.feedsCommand(c)
	c.loaderSet = st.localsOpaque
	c.Homes = homes
	c.Vars = append(slices.Clone(st.vars), own...)
	c.ClearsEnv, c.UnsetVars = clearsEnv, unsets
	// A nested script's output is its shell's: where that goes, its own
	// calls' words do not say.
	c.Captured = st.captured || st.depth > 0
	c.Repeats, c.Reorders, c.Ran, c.Chain, c.Pipes = st.repeats, st.reorders(), w.ran(st), w.chain(st), st.pipes
	if shows, may := c.onlyShows(); shows || may {
		c.Ran, c.Chain, c.Shows = false, nil, shows
	}
	c.Source, c.launched = st.source(ce, redirs), launched
	if i < len(starts) {
		c.launched = append(c.launched, st.text(starts[i], ce.End()))
	}
	if st.depth == 0 && i == 0 && nameWords == 1 && len(wrappers) == 0 && c.NameLiteral() {
		c.DirectNameStart = int(ce.Args[0].Pos().Offset())
		c.DirectNameEnd = int(ce.Args[0].End().Offset())
	}
	w.redirects(c, redirs, st)
	c.Redirects = append(c.Redirects, wrapperOutputs(ws, outputs)...)
	switch c.Name {
	case "cd":
		w.cd(c, st)
	case "chdir":
		// zsh changes the folder; Bash has no such command and stays, so a
		// relative path still reads from here and PWD is not known.
		delete(st.locals, "PWD")
	case "pushd":
		w.pushd(c, st)
	case "popd":
		// The directory popd returns to is whatever an earlier pushd left on
		// the stack: not readable here.
		st.cwdKnown = false
		delete(st.locals, "PWD")
	case "source", ".":
		if len(c.Operands) == 0 || !c.OperandLiteral(0) || len(c.Substitutions) > 0 {
			w.fail(ReasonEval)
		}
	}
	w.calls = append(w.calls, c)
	if isShell(c.Name) && len(c.Operands) == 0 && hasHeredoc(c) {
		if c.Heredoc == "" {
			w.fail(ReasonNonLiteralDoc)
			return c
		}
		sub := st.with(c.Name + " <<")
		sub.notZsh = c.Name != "zsh"
		sub.vars = append(sub.vars, own...)
		sub.cwd, sub.cwdKnown = cwd, cwdKnown
		w.script(c.Heredoc, sub, st.depth+1)
	}
	return c
}

// source is the text of a simple command and its redirects, up to the word
// that names a here-document: what follows on that line is another command.
func (s *state) source(ce *syntax.CallExpr, redirs []*syntax.Redirect) string {
	from, to := ce.Pos().Offset(), ce.End().Offset()
	for _, r := range redirs {
		if r.Word != nil {
			from, to = min(from, r.Pos().Offset()), max(to, r.Word.End().Offset())
		}
	}
	if from > to || to > uint(len(s.src)) {
		return ""
	}
	return s.src[from:to]
}

// subcommands are the programs whose first operand is a subcommand that options
// may come before (npm --prefix app install), with the options that take the next
// word as their value there. git's are read by parseGit.
var subcommands = map[string]string{
	"npm":       "-C --prefix -w --workspace --registry --cache --userconfig --globalconfig --loglevel --script-shell --tag --before --omit --include --package --depth --otp --proxy --https-proxy --noproxy --cafile --scope --node-options --location",
	"pnpm":      "-C --dir -F --filter --reporter --loglevel --registry --store-dir --virtual-store-dir --config-dir",
	"yarn":      "--cwd --cache-folder --registry --modules-folder --network-timeout --mutex --use-yarnrc --preferred-cache-folder",
	"bun":       "--cwd -c --config --env-file --registry --cache-dir",
	"pip":       "--python --proxy --log --cache-dir --retries --timeout --trusted-host --cert --client-cert --exists-action --use-feature --use-deprecated --index-url --extra-index-url --keyring-provider",
	"uv":        "--color --directory --project --config-file --cache-dir --python-preference --allow-insecure-host",
	"go":        "-C",
	"cargo":     "-C -Z --config --color",
	"make":      "-C --directory -f --file --makefile -I -o -W",
	"docker":    "-H --host -c --context -l --log-level --config --tlscacert --tlscert --tlskey",
	"kubectl":   "-n --namespace --context --cluster --user --kubeconfig -s --server --token --as --as-group --as-uid --cache-dir --certificate-authority --client-certificate --client-key --log-flush-frequency --password --profile --profile-output --request-timeout --tls-server-name --username -v --kuberc",
	"gh":        "-R --repo --hostname",
	"terraform": "",
}

// noValue are options that take no value in any of them.
var noValue = strings.Fields("-s --silent -q --quiet -g --global --verbose -D --debug --offline --frozen-lockfile -y --yes --json -B -k -i -r -n --frozen --locked --tls --tlsverify --isolated -A -d -P --if-present --workspaces --include-workspace-root")

// runSubcommands are subcommands that take the name of something to run, which may be
// that of another subcommand (npm run install).
var runSubcommands = strings.Fields("run run-script exec test x dlx start get view list ls logs describe info show config help")

// maxSubcommands bounds the words that may be the subcommand.
const maxSubcommands = 8

// subcommandAt is where the subcommand may be in Argv when options come before
// it. After an option that is not known it is either of the next two words.
func (c Call) subcommandAt() (at []int) {
	if c.Name == "git" {
		for _, i := range c.opIdx[:min(len(c.opIdx), maxSubcommands)] {
			if at = append(at, i); !c.nonLit[i] {
				break
			}
		}
		return at
	}
	program := c.Name
	if strings.HasPrefix(program, "pip3") {
		program = "pip"
	}
	values, ok := subcommands[program]
	if !ok {
		return nil
	}
	valued, unknown := strings.Fields(values), false
	for i := 1; i < len(c.Argv); i++ {
		word := strings.TrimLeft(c.Argv[i], `"'`)
		switch {
		case program == "make" && makeDryRun(word):
			return nil
		case len(word) > 1 && word[0] == '-':
			unknown = false
			if len(word) > 2 && word[1] != '-' {
				continue // -j8, -nprod
			}
			if slices.Contains(valued, word) {
				i++
			} else if !strings.Contains(word, "=") && !slices.Contains(noValue, word) && !strings.HasPrefix(word, "--no-") {
				unknown = true
			}
		case program == "cargo" && strings.HasPrefix(word, "+"):
			// The toolchain.
		default:
			at = append(at, i)
			unread := c.nonLit[i] // $FLAGS
			if !unknown && !unread || len(at) == maxSubcommands || slices.Contains(runSubcommands, word) {
				return at
			}
			unknown = unread
		}
	}
	return at
}

// makeDryRun reports an option of make that has it run nothing. make has none
// that takes it back.
func makeDryRun(word string) bool {
	if strings.HasPrefix(word, "--") {
		return slices.Contains([]string{"--dry-run", "--just-print", "--recon", "--question", "--help", "--version"}, word)
	}
	if !strings.HasPrefix(word, "-") {
		return false
	}
	flags := word[1:]
	if i := strings.IndexAny(flags, "CfIoWEjlO"); i >= 0 {
		flags = flags[:i] // the rest may be a value
	}
	return strings.ContainsAny(flags, "nqhv")
}

// onlyShows reports a command whose options before the subcommand have it run
// nothing (shows), or a variable there that may (may). A later option can take
// that back, so a rule still holds for it.
func (c Call) onlyShows() (shows, may bool) {
	at := c.subcommandAt()
	if c.Name == "make" || len(at) == 0 {
		return false, false
	}
	return slices.ContainsFunc(c.Argv[1:at[0]], func(word string) bool {
		return slices.Contains([]string{"--dry-run", "--help", "-help", "-h", "--version", "-version", "-V"}, word) ||
			word == "-v" && slices.Contains([]string{"npm", "pnpm", "yarn", "bun", "docker"}, c.Name)
	}), len(at) > 1 && c.nonLit[at[0]]
}

// normalWords are words with one that holds a blank in double quotes.
func normalWords(words []string, literal func(int) bool) []string {
	words = slices.Clone(words)
	for i, w := range words {
		if literal(i) && (w == "" || strings.ContainsAny(w, " \t\r\n\"'")) {
			words[i] = `"` + w + `"`
		}
	}
	return words
}

// Spellings are the ways to write this one command, for a pattern over command
// text: as its script spells it, and with its words in a normal form (one blank
// between them, the program in lower case without its folder, a word that holds a blank in
// double quotes) without what runs it (sudo, env, NAME=value, sh -c), which is
// the first, with each part of that, and without the options before a
// subcommand. Nil for a call with no program.
func (c Call) Spellings() []string {
	if len(c.Argv) == 0 {
		return nil
	}
	words := normalWords(c.Argv, func(i int) bool { return !c.nonLit[i] })
	if c.NameLiteral() {
		words[0] = c.Name
	}
	all := strings.Join(words, " ")
	out := append([]string{c.Source}, c.launched...)
	var before []string
	wrappers := c.Wrappers
	for i, w := range wrappers {
		if w == "eval" || strings.HasSuffix(w, " -c") || strings.HasSuffix(w, " <<") {
			// What runs the script is a command of its own.
			wrappers = c.Wrappers[i+1:]
		}
	}
	if len(wrappers) == len(c.Wrappers) {
		for _, v := range c.Vars {
			before = append(before, v.Name+"="+v.Value)
		}
	}
	for _, w := range wrappers {
		if !strings.HasSuffix(w, "=") {
			before = append(before, w)
		}
	}
	forms := []string{all}
	for _, at := range c.subcommandAt() {
		if at > 1 {
			forms = append(forms, words[0]+" "+strings.Join(words[at:], " "))
		}
	}
	for i := range before[:min(len(before), 8)] {
		// Also without the first of them: python3 -m pytest in CI=1 python3 -m pytest.
		for _, form := range forms {
			out = append(out, strings.Join(before[i:], " ")+" "+form)
		}
	}
	out = append(out, forms[1:]...)
	slices.Sort(out)
	return append([]string{all}, slices.DeleteFunc(slices.Compact(out), func(s string) bool { return s == "" || s == all })...)
}

// withVars is the state a script a wrapper runs is walked in when the
// wrapper's call was given vars: a copy, so the caller's own state is not
// changed.
func (s *state) withVars(vars []VarAssign) *state {
	if len(vars) == 0 {
		return s
	}
	c := s.copy()
	c.vars = append(c.vars, vars...)
	return c
}

func hasHeredoc(c *Call) bool {
	for _, r := range c.Redirects {
		if r.Op == "<<" || r.Op == "<<-" {
			return true
		}
	}
	return false
}

// newCall builds the call from ws[i:].
func (w *walker) newCall(ws *words, i int, wrappers []string, cwd string, cwdKnown bool, xargs bool) *Call {
	argv := slices.Clone(ws.val[i:])
	lit := slices.Clone(ws.lit[i:])
	subs := slices.Clone(ws.subs[i:])
	if i < len(ws.carried) && ws.carried[i] != "" {
		// The program is unread, so its other carried words are too.
		for k, source := range ws.carried[i:] {
			if source != "" {
				argv[k], lit[k] = source, false
			}
		}
	}
	if xargs {
		// The arguments xargs reads from its input are unknown: one
		// non-literal operand stands for them.
		argv, lit, subs = append(argv, stdinOperand), append(lit, false), append(subs, nil)
	}
	c := &Call{Argv: argv, Wrappers: wrappers, Literal: true, nonLit: map[int]bool{}, home: w.home}
	if cwdKnown {
		c.Cwd = cwd
	}
	for k := i; k < len(ws.carried); k++ {
		if ws.carried[k] != "" && lit[k-i] {
			if c.carried == nil {
				c.carried = map[int]bool{}
			}
			c.carried[k-i] = true
		}
	}
	for k := i; k < len(ws.glob); k++ {
		if g := ws.glob[k]; g != nil && lit[k-i] {
			if c.globs == nil {
				c.globs = map[int]string{}
			}
			c.globs[k-i] = *g
		}
	}
	if _, ok := c.globs[0]; ok {
		// A program named by a pattern is whichever file it matches.
		lit[0] = false
		delete(c.globs, 0)
	}
	for k, l := range lit {
		if !l {
			c.Literal = false
			c.NonLiteral = append(c.NonLiteral, k)
			c.nonLit[k] = true
		}
		if len(subs[k]) > 0 {
			if c.Substitutions == nil {
				c.Substitutions = map[int][]string{}
			}
			c.Substitutions[k] = subs[k]
		}
	}
	c.parseArguments(lit)
	return c
}

func (c *Call) parseArguments(lit []bool) {
	argv := c.Argv
	if lit[0] {
		c.Name = NormalName(argv[0])
	}
	var fr flagResult
	switch c.Name {
	case "git":
		parseGit(c, argv, lit, &fr)
	case "find":
		parseFind(argv, lit, &fr)
	case "":
		for k := 1; k < len(argv); k++ {
			fr.addOperand(argv[k], k)
		}
	default:
		parseFlags(tableFor(c.Name), argv[1:], lit[1:], 1, &fr)
	}
	c.Flags, c.FlagArgs, c.Operands, c.opIdx, c.flagArgIdx = fr.flags, fr.flagArgs, fr.operands, fr.opIdx, fr.flagArgIdx
}

// LiteralCall applies the program's flag and operand rules to an argument
// vector already decoded by another shell. No shell syntax is interpreted.
func LiteralCall(argv []string, cwd, home string) Call {
	if len(argv) == 0 {
		return Call{}
	}
	c := Call{Argv: slices.Clone(argv), Literal: true, Cwd: cwd, home: home}
	lit := make([]bool, len(argv))
	for i := range lit {
		lit[i] = true
	}
	c.parseArguments(lit)
	return c
}

// parseGit consumes git's global options (-C changes the call's directory),
// then the subcommand, then the subcommand's flags. Operands[0] is the
// subcommand; global flags are recorded as "git:<name>".
func parseGit(c *Call, argv []string, lit []bool, fr *flagResult) {
	var global flagResult
	k := 1
	for k < len(argv) && strings.HasPrefix(argv[k], "-") && argv[k] != "--" {
		if !lit[k] {
			if !strings.Contains(argv[k], "=") && !(len(argv[k]) > 2 && argv[k][1] != '-') {
				break // not -Xvalue or --name=value: it could be the subcommand
			}
			// A global option whose value is not literal: -C$(…) leaves the
			// directory unknown.
			name, _, _ := strings.Cut(strings.TrimLeft(argv[k], "-"), "=")
			if !strings.HasPrefix(argv[k], "--") && name != "" { // -=$x names no option
				name = name[:1]
			}
			if strings.HasPrefix(argv[k], "-C") || name == "work-tree" {
				c.Cwd = ""
			}
			fr.addFlag("git:" + name)
			k++
			continue
		}
		end := k + 1
		w := argv[k]
		name, _, hasVal := strings.Cut(strings.TrimLeft(w, "-"), "=")
		canon := name
		if !strings.HasPrefix(w, "--") && len(name) == 1 {
			if s := gitGlobal.short[name[0]]; s != "" {
				canon = s
			}
		} else if c, ok := gitGlobal.longName(name); ok && strings.HasPrefix(w, "--") {
			canon = c
		}
		if gitGlobal.takes[canon] && !hasVal && (len(w) == 2 || strings.HasPrefix(w, "--")) && end < len(argv) {
			end++
		}
		parseFlags(gitGlobal, argv[k:end], lit[k:end], k, &global)
		k = end
	}
	for n, d := range global.flagArgs["C"] {
		switch {
		case !lit[global.flagArgIdx["C"][n]]:
			c.Cwd = ""
		case filepath.IsAbs(d):
			c.Cwd = filepath.Clean(d)
		case c.Cwd != "":
			c.Cwd = filepath.Join(c.Cwd, d)
		}
	}
	for name := range global.flags {
		fr.addFlag("git:" + name)
	}
	for name, vals := range global.flagArgs {
		for n, v := range vals {
			fr.addArg("git:"+name, v, global.flagArgIdx[name][n])
		}
	}
	if k >= len(argv) {
		return
	}
	fr.addOperand(argv[k], k)
	var t *flagTable
	if lit[k] {
		t = gitSub[argv[k]]
	}
	if t == nil {
		t = newTable("", "", "")
	}
	parseFlags(t, argv[k+1:], lit[k+1:], k+1, fr)
}

// parseFind reads find's roots (the operands before the expression) and the
// expression actions that matter: -delete, -exec/-execdir/-ok and -fprint.
func parseFind(argv []string, lit []bool, fr *flagResult) {
	k := 1
	for k < len(argv) && lit[k] && (argv[k] == "-H" || argv[k] == "-L" || argv[k] == "-P") {
		k++
	}
	for k < len(argv) {
		v := argv[k]
		if lit[k] && (strings.HasPrefix(v, "-") || v == "(" || v == "!") {
			break
		}
		fr.addOperand(v, k)
		k++
	}
	for ; k < len(argv); k++ {
		if !lit[k] {
			continue
		}
		switch v := argv[k]; v {
		case "-delete":
			fr.addFlag("delete")
		case "-exec", "-execdir", "-ok", "-okdir":
			fr.addFlag("exec")
			j := k + 1
			for j < len(argv) && argv[j] != ";" && argv[j] != "+" {
				j++
			}
			if k+1 < j {
				fr.addArg("exec", strings.Join(argv[k+1:j], " "), k+1)
				fr.addArg("exec-name", NormalName(argv[k+1]), k+1)
			}
			k = j
		case "-fprint", "-fprint0", "-fprintf", "-fls":
			if k+1 < len(argv) {
				fr.addFlag("fprint")
				fr.addArg("fprint", argv[k+1], k+1)
				k++
			}
		default:
			if findTakesValue[v] && k+1 < len(argv) {
				k++
			}
		}
	}
}

var findTakesValue = map[string]bool{
	"-name": true, "-iname": true, "-path": true, "-ipath": true, "-wholename": true, "-iwholename": true, "-regex": true, "-iregex": true,
	"-type": true, "-xtype": true, "-size": true, "-user": true, "-group": true, "-perm": true, "-mtime": true, "-mmin": true, "-atime": true,
	"-amin": true, "-ctime": true, "-cmin": true, "-newer": true, "-maxdepth": true, "-mindepth": true, "-printf": true, "-uid": true, "-gid": true,
	"-links": true, "-inum": true, "-samefile": true, "-fstype": true, "-used": true, "-context": true, "-newermt": true,
}

// envSplit is the string env -S (or --split-string) is given, which env
// splits into the command it runs.
type envSplit struct {
	// at is the index of the word that holds the string: the word after -S,
	// or the word that has it attached (-Sstring, -vSstring,
	// --split-string=string).
	at  int
	val string
	// clears reports an -i in the same cluster of options as the -S.
	clears bool
}

// skipEnv steps over env's options and assignments; -C changes directory. The
// index it returns is where the command starts; when env is given a split
// string it is the index of the word that holds it, and the split is returned.
func skipEnv(ws *words, j int, cwd *string, cwdKnown *bool) (int, *envSplit) {
	chdir := func(d string, lit bool) {
		switch {
		case !lit:
			*cwdKnown = false
		case filepath.IsAbs(d):
			*cwd, *cwdKnown = filepath.Clean(d), true
		case *cwdKnown:
			*cwd = filepath.Join(*cwd, d)
		}
	}
	for j < ws.len() {
		v := ws.val[j]
		if !ws.lit[j] {
			return j, nil
		}
		switch {
		case v == "--":
			return j + 1, nil
		case v == "-i" || v == "-" || v == "--ignore-environment" || v == "-0" || v == "--null" || v == "-v" || v == "--debug":
			j++
		case v == "-u" || v == "--unset":
			j += 2
		case strings.HasPrefix(v, "--unset="):
			j++
		case v == "-C" || v == "--chdir":
			if j+1 < ws.len() {
				chdir(ws.val[j+1], ws.lit[j+1])
			}
			j += 2
		case strings.HasPrefix(v, "--chdir="):
			chdir(strings.TrimPrefix(v, "--chdir="), true)
			j++
		case v == "--split-string":
			return j + 1, &envSplit{at: j + 1, val: wordAt(ws, j+1)}
		case strings.HasPrefix(v, "--split-string="):
			return j, &envSplit{at: j, val: strings.TrimPrefix(v, "--split-string=")}
		case !strings.HasPrefix(v, "-") && strings.Contains(v, "=") && !strings.HasPrefix(v, "="):
			j++
		case len(v) > 1 && v[0] == '-' && v[1] != '-':
			// A cluster of short options: -i -v -0 take no value; -u -C -P
			// take the rest of the word or the next word; -S takes the string.
			next, split, ok := envCluster(ws, j, chdir)
			if !ok {
				return j, nil
			}
			if split != nil {
				return split.at, split
			}
			j = next
		default:
			return j, nil
		}
	}
	return j, nil
}

func wordAt(ws *words, k int) string {
	if k < ws.len() {
		return ws.val[k]
	}
	return ""
}

// envCluster reads the cluster of short options at ws[j]. It returns the index
// after it, or the split string when the cluster ends in -S; ok is false for
// a letter env does not take.
func envCluster(ws *words, j int, chdir func(string, bool)) (next int, split *envSplit, ok bool) {
	letters := ws.val[j][1:]
	next = j + 1
	clears := false
	for k := 0; k < len(letters); k++ {
		switch ch := letters[k]; ch {
		case 'i':
			clears = true
		case 'v', '0':
		case 'u', 'C', 'P', 'S':
			rest := letters[k+1:]
			at, val := j, rest
			if rest == "" {
				at, val = j+1, wordAt(ws, j+1)
			}
			switch {
			case ch == 'S':
				return at, &envSplit{at: at, val: val, clears: clears}, true
			case ch == 'C' && at < ws.len():
				chdir(val, ws.lit[at])
			}
			if rest == "" {
				next++
			}
			return next, nil, true
		default:
			return 0, nil, false
		}
	}
	return next, nil, true
}

// skipFlags steps over a wrapper's flags (options.end): shortVal and longVal
// name the flags that take a value; positional is how many operands precede
// the command.
func skipFlags(ws *words, j int, shortVal, longVal string, positional int) int {
	return options{short: shortVal, long: longVal}.end(ws, j) + positional
}

// options are a getopt-style wrapper's flags that take a value, and those
// whose value is a file the wrapper writes. Each field is a space-separated
// list: of letters for the short flags, of names for the long ones.
type options struct {
	short    string // short flags that take a value
	optional string // short flags whose value is optional, so only attached (-tfile)
	long     string // long flags that take a value
	outShort string // short flags whose value is a file written
	outLong  string // long flags whose value is a file written
}

// flagValue is the value of a flag: the word at ws index at, from byte cut
// on. cut is 0 for a value that is a word of its own.
type flagValue struct{ at, cut int }

// shortValue reads a short-flag word as getopt does: its letters are flags
// (-ao is -a -o) up to the first that takes a value, which takes the rest
// of the word (cut is where that starts, len(v) when nothing is left).
func (o options) shortValue(v string) (letter string, cut int, ok bool) {
	for p := 1; p < len(v); p++ {
		if l := v[p : p+1]; listed(o.short, l) || listed(o.optional, l) {
			return l, p + 1, true
		}
	}
	return "", 0, false
}

// takesNext reports an option word whose value is the next word, whole:
// -o, -ao or --output, but not -ofile, --output=file or an optional value.
func (o options) takesNext(v string) bool {
	if name, ok := strings.CutPrefix(v, "--"); ok {
		return !strings.Contains(name, "=") && longListed(o.long, name)
	}
	l, cut, ok := o.shortValue(v)
	return ok && cut == len(v) && !listed(o.optional, l)
}

// end is the index of the first word after the options that start at
// ws[j]; a -- that ends them is stepped over.
func (o options) end(ws *words, j int) int {
	for j < ws.len() && ws.lit[j] && strings.HasPrefix(ws.val[j], "-") && ws.val[j] != "-" {
		if ws.val[j] == "--" {
			return j + 1
		}
		if o.takesNext(ws.val[j]) {
			j++
		}
		j++
	}
	return j
}

// outputs are the values of the output flags among ws[from:to], read as
// getopt reads them: a value attached to its flag (-ofile, -aofile,
// --output=file) is the rest of that word, and a value given as the next
// word is that word whole, so -o -x and -o -/../x name the files -x and
// -/../x. A long flag may be cut short, as getopt_long allows (--out); one
// that may stand for an output flag counts as one.
func (o options) outputs(ws *words, from, to int) []flagValue {
	var out []flagValue
	for k := from; k < to && k < ws.len(); k++ {
		v := ws.val[k]
		if !ws.lit[k] || !strings.HasPrefix(v, "-") || v == "-" {
			continue
		}
		if v == "--" {
			break
		}
		next := o.takesNext(v)
		if name, ok := strings.CutPrefix(v, "--"); ok {
			if name, _, attached := strings.Cut(name, "="); longListed(o.outLong, name) {
				if attached {
					out = append(out, flagValue{at: k, cut: len("--" + name + "=")})
				} else if next && k+1 < to && k+1 < ws.len() {
					out = append(out, flagValue{at: k + 1})
				}
			}
		} else if l, cut, ok := o.shortValue(v); ok && listed(o.outShort, l) {
			if cut < len(v) {
				out = append(out, flagValue{at: k, cut: cut})
			} else if next && k+1 < to && k+1 < ws.len() {
				out = append(out, flagValue{at: k + 1})
			}
		}
		if next {
			k++ // the value, whatever it starts with, is not a flag
		}
	}
	return out
}

// listed reports s in the space-separated list.
func listed(list, s string) bool {
	return slices.Contains(strings.Fields(list), s)
}

// longListed reports a long flag name that getopt_long may take for one in
// the list: the name itself, or any start of one.
func longListed(list, name string) bool {
	return name != "" && slices.ContainsFunc(strings.Fields(list), func(l string) bool { return strings.HasPrefix(l, name) })
}

func skipNice(ws *words, j int) int {
	for j < ws.len() && ws.lit[j] && strings.HasPrefix(ws.val[j], "-") {
		switch v := ws.val[j]; {
		case v == "--":
			return j + 1
		case v == "-n" || v == "--adjustment":
			j += 2
		default:
			j++
		}
	}
	return j
}

// skipSudo steps over sudo's options; a mode that runs no command (-l, -v,
// -k, -K, -e, -V, or -h alone) leaves sudo itself as the call.
func skipSudo(ws *words, j int) int {
	const valued = "ugpCrtDRTUh"
	for j < ws.len() && ws.lit[j] && strings.HasPrefix(ws.val[j], "-") {
		v := ws.val[j]
		if v == "--" {
			return j + 1
		}
		if strings.HasPrefix(v, "--") {
			name, _, hasVal := strings.Cut(v[2:], "=")
			switch name {
			case "list", "validate", "reset-timestamp", "remove-timestamp", "edit", "help", "version":
				return -1
			case "user", "group", "prompt", "close-from", "host", "role", "type", "chdir", "chroot", "command-timeout", "other-user":
				if !hasVal {
					j++
				}
			}
			j++
			continue
		}
		letters := v[1:]
		j++
		for k := 0; k < len(letters); k++ {
			c := letters[k]
			if strings.IndexByte("lvkKeV", c) >= 0 {
				return -1
			}
			if c == 'h' && k+1 == len(letters) && (j >= ws.len() || strings.HasPrefix(ws.val[j], "-")) {
				return -1 // -h alone is help; -h host takes a value
			}
			if strings.IndexByte(valued, c) >= 0 {
				if k+1 == len(letters) {
					j++
				}
				break
			}
		}
	}
	return j
}

// bashLongOptions are Bash's long options, which it also takes with one dash.
var bashLongOptions = strings.Fields("debug debugger dump-po-strings dump-strings help init-file login noediting noprofile norc posix pretty-print rcfile restricted verbose version")

// shellScript handles sh|bash|zsh with -c: the script is parsed as the calls
// it runs. It reports false when the shell has no -c, so the shell is a call.
func (w *walker) shellScript(ws *words, i int, wrappers []string, redirs []*syntax.Redirect, st *state, cwd string, cwdKnown bool, xr *xargsRun) (*Call, bool) {
	name := NormalName(ws.val[i])
	hasC := false
	j := i + 1
	for j < ws.len() && ws.lit[j] && (strings.HasPrefix(ws.val[j], "-") || strings.HasPrefix(ws.val[j], "+")) && ws.val[j] != "-" && ws.val[j] != "--" {
		v := ws.val[j]
		if name != "zsh" && slices.Contains(bashLongOptions, strings.TrimLeft(v, "-")) {
			w.homeEdits = true
			if strings.HasSuffix(v, "-rcfile") || strings.HasSuffix(v, "-init-file") {
				j++ // --rcfile and --init-file take a value
			}
			j++
			continue
		}
		if !strings.HasPrefix(v, "--") && strings.ContainsRune(v[1:], 'c') {
			hasC = true
		}
		// A login or interactive shell, and any long option (--login,
		// --rcfile, --init-file), runs the user's profile or rc file first.
		if strings.HasPrefix(v, "--") || (strings.HasPrefix(v, "-") && strings.ContainsAny(v[1:], "li")) {
			w.homeEdits = true
		}
		if !strings.HasPrefix(v, "--") {
			if name != "zsh" {
				j += strings.Count(strings.ToLower(v), "o") // -o pipefail, -euo pipefail
			} else if strings.HasSuffix(strings.ToLower(v), "o") {
				j++ // in zsh the rest of the word is the name: -oerrexit
			}
		}
		j++
	}
	if !hasC {
		return nil, false
	}
	if name == "zsh" {
		w.homeEdits = true // zsh reads $ZDOTDIR/.zshenv for every shell, -c included
	}
	if j < ws.len() && ws.lit[j] && (ws.val[j] == "--" || ws.val[j] == "-") {
		j++ // the end of the options
	}
	if j >= ws.len() || !ws.lit[j] {
		c := w.newCall(ws, i, wrappers, cwd, cwdKnown, false)
		c.Repeats, c.Reorders, c.Ran, c.Chain, c.Pipes = st.repeats, st.reorders(), w.ran(st), w.chain(st), st.pipes
		// With xargs and no script of its own, the shell's script is the
		// input's first word.
		c.InputScript = xr != nil && j >= ws.len()
		w.redirects(c, redirs, st)
		w.calls = append(w.calls, c)
		if j < ws.len() {
			w.fail(ReasonNonLiteralSh)
		}
		return c, true
	}
	sub := st.copy()
	sub.wrappers = append(slices.Clone(wrappers), name+" -c")
	sub.cwd, sub.cwdKnown = cwd, cwdKnown
	sub.notZsh = name != "zsh"
	start := len(w.calls)
	_, tail := w.script(ws.val[j], sub, st.depth+1)
	if xr.replaces(ws.val[j]) {
		w.markInputScript(start)
	}
	if len(redirs) > 0 {
		return w.wrapperRedirects(redirs, st, sub), true
	}
	return tail, true
}

// scriptCommand handles util-linux `script -c <command>`: the command is a
// shell script, parsed as sh -c's is. util-linux's getopt reorders its
// arguments, so a -c counts after the typescript too (script f -c cmd) and
// past a word that is not literal (which may come out empty). script then
// takes at most one operand: a -c with two or more literal ones around it
// (BSD's script t cmd -c x, where -c is the command's own) is not its.
// handled is false for any other form.
func (w *walker) scriptCommand(ws *words, i int, wrappers []string, redirs []*syntax.Redirect, st *state, cwd string, cwdKnown bool) (*Call, bool) {
	operands := 0
	for j := i + 1; j < ws.len() && !(ws.lit[j] && ws.val[j] == "--"); j++ {
		if !ws.lit[j] || !strings.HasPrefix(ws.val[j], "-") || ws.val[j] == "-" {
			if ws.lit[j] {
				operands++
			}
			continue
		}
		at, cut, ok := scriptCommandValue(ws.val[j], j)
		if !ok {
			if linuxScriptOptions.takesNext(ws.val[j]) {
				j++ // another option's value, which may start with -
			}
			continue
		}
		if operands+literalOperands(ws, max(at, j)+1) > 1 {
			return nil, false
		}
		if at >= ws.len() || !ws.lit[at] {
			c := w.newCall(ws, i, wrappers, cwd, cwdKnown, false)
			c.Repeats, c.Reorders, c.Ran, c.Chain, c.Pipes = st.repeats, st.reorders(), w.ran(st), w.chain(st), st.pipes
			w.redirects(c, redirs, st)
			w.calls = append(w.calls, c)
			w.fail(ReasonNonLiteralSh)
			return c, true
		}
		outs := wrapperOutputs(ws, scriptFiles(ws, i))
		sub := st.copy()
		sub.wrappers = append(slices.Clone(wrappers), "script -c")
		sub.cwd, sub.cwdKnown = cwd, cwdKnown
		sub.notZsh = false // script runs the command in $SHELL
		_, tail := w.script(ws.val[at][cut:], sub, st.depth+1)
		if len(redirs) > 0 || (tail == nil && len(outs) > 0) {
			tail = w.wrapperRedirects(redirs, st, sub)
		}
		if tail != nil {
			tail.Redirects = append(tail.Redirects, outs...)
		}
		return tail, true
	}
	return nil, false
}

// literalOperands counts the literal words from ws[j] on, up to a --, that
// util-linux script reads as operands: neither options nor their values.
func literalOperands(ws *words, j int) int {
	n := 0
	for ; j < ws.len() && !(ws.lit[j] && ws.val[j] == "--"); j++ {
		switch v := ws.val[j]; {
		case !ws.lit[j]:
		case strings.HasPrefix(v, "-") && v != "-":
			if at, _, ok := scriptCommandValue(v, j); ok && at == j+1 || !ok && linuxScriptOptions.takesNext(v) {
				j++
			}
		default:
			n++
		}
	}
	return n
}

// scriptCommandValue is where the value of util-linux script's -c is when
// the option word v, at ws index j, gives it: the next word (-c, -qc,
// --command, or a start of it), or the rest of v from byte cut (-ccmd,
// --command=cmd).
func scriptCommandValue(v string, j int) (at, cut int, ok bool) {
	if name, long := strings.CutPrefix(v, "--"); long {
		name, _, attached := strings.Cut(name, "=")
		switch {
		case !longListed("command", name):
			return 0, 0, false
		case attached:
			return j, len("--" + name + "="), true
		}
		return j + 1, 0, true
	}
	if l, cut, ok := linuxScriptOptions.shortValue(v); ok && l == "c" {
		if cut < len(v) {
			return j, cut, true
		}
		return j + 1, 0, true
	}
	return 0, 0, false
}

// splitString handles env -S: its string is split into words and, with the
// words after it, is the command env runs; it is parsed as a script. fromInput
// is set when xargs supplies more words to it.
func (w *walker) splitString(ws *words, split *envSplit, wrappers []string, redirs []*syntax.Redirect, st *state, cwd string, cwdKnown, fromInput bool) *Call {
	j := split.at
	if j >= ws.len() {
		return nil
	}
	parts := []string{split.val}
	for k := j; k < ws.len(); k++ {
		if !ws.lit[k] {
			w.fail(ReasonNonLiteralSh)
			return nil
		}
		if k > j {
			q, err := syntax.Quote(ws.val[k], syntax.LangBash)
			if err != nil {
				w.fail(ReasonNonLiteralSh)
				return nil
			}
			parts = append(parts, q)
		}
	}
	sub := st.copy()
	sub.wrappers = slices.Clone(wrappers)
	sub.cwd, sub.cwdKnown = cwd, cwdKnown
	sub.notZsh = true // env runs the words itself, with no shell
	start := len(w.calls)
	_, tail := w.script(strings.Join(parts, " "), sub, st.depth+1)
	if fromInput {
		w.markInputScript(start)
	}
	if len(redirs) > 0 {
		return w.wrapperRedirects(redirs, st, sub)
	}
	return tail
}

// eval runs its arguments as a script: literal arguments are parsed, anything
// else makes the parse unavailable.
func (w *walker) eval(ws *words, i int, wrappers []string, redirs []*syntax.Redirect, st *state, cwd string, cwdKnown, fromInput bool) *Call {
	allLit := true
	for k := i + 1; k < ws.len(); k++ {
		allLit = allLit && ws.lit[k]
	}
	if !allLit || i+1 >= ws.len() {
		c := w.newCall(ws, i, wrappers, cwd, cwdKnown, false)
		c.Repeats, c.Reorders, c.Ran, c.Chain, c.Pipes = st.repeats, st.reorders(), w.ran(st), w.chain(st), st.pipes
		c.InputScript = fromInput
		w.redirects(c, redirs, st)
		w.calls = append(w.calls, c)
		if !allLit {
			w.fail(ReasonEval)
		}
		return c
	}
	sub := st.copy()
	sub.wrappers = append(slices.Clone(wrappers), "eval")
	sub.cwd, sub.cwdKnown = cwd, cwdKnown
	start := len(w.calls)
	_, tail := w.script(strings.Join(ws.val[i+1:], " "), sub, st.depth+1)
	if fromInput {
		w.markInputScript(start)
	}
	if len(redirs) > 0 {
		return w.wrapperRedirects(redirs, st, sub)
	}
	return tail
}

// Outer redirects are performed by the calling shell, using its directory
// and variables even when a wrapper starts the command in a different one.
func (w *walker) wrapperRedirects(redirs []*syntax.Redirect, caller, child *state) *Call {
	outer := *caller
	outer.wrappers = child.wrappers
	return w.compoundRedirects(redirs, &outer)
}

// cd moves the state's directory for the calls joined after it.
func (w *walker) cd(c *Call, st *state) {
	delete(st.locals, "PWD")
	ops := c.Operands
	switch {
	case len(ops) == 0:
		if w.home != "" {
			st.cwd, st.cwdKnown = w.home, true
		} else {
			st.cwdKnown = false
		}
	case !c.OperandLiteral(0) || ops[0] == "-":
		st.cwdKnown = false
	default:
		if d, ok := st.resolveDir(ops[0]); ok {
			st.cwd, st.cwdKnown = d, true
		} else {
			st.cwdKnown = false
		}
	}
}

// pushd changes the directory as cd does when it names one. With no operand
// it swaps the top two stack entries, with +N or -N it rotates the stack and
// with -n it does not change directory at all: none of those is readable, so
// the directory is unknown after them.
func (w *walker) pushd(c *Call, st *state) {
	delete(st.locals, "PWD")
	if len(c.Operands) == 0 || len(c.Flags) > 0 {
		st.cwdKnown = false
		return
	}
	for _, op := range c.Operands {
		if strings.HasPrefix(op, "+") || strings.HasPrefix(op, "-") {
			st.cwdKnown = false
			return
		}
	}
	w.cd(c, st)
}

// The options of the wrappers that write files of their own.
var (
	// timeOptions are GNU time's and BSD time's: -o is the report's file,
	// GNU's -f its format.
	timeOptions = options{short: "o f", long: "output format", outShort: "o", outLong: "output"}
	// bsdScriptOptions are BSD script's: FreeBSD's -F names a pipe it
	// writes, and -T a file on util-linux.
	bsdScriptOptions = options{short: "F t T", outShort: "F T"}
	// linuxScriptOptions are util-linux script's: -I, -O, -B and -T name
	// its logs, -t[file] and --timing[=file] its timing file.
	linuxScriptOptions = options{
		short: "I O B T E o m c", optional: "t",
		long:     "log-in log-out log-io log-timing command echo output-limit logging-format",
		outShort: "I O B T t", outLong: "log-in log-out log-io log-timing timing",
	}
)

// scriptFiles are the files util-linux script writes when given -c: its
// logs, and its typescript, the first operand. Its options may follow
// its operands.
func scriptFiles(ws *words, i int) []flagValue {
	out := linuxScriptOptions.outputs(ws, i+1, ws.len())
	for k := i + 1; k < ws.len(); k++ {
		switch v := ws.val[k]; {
		case ws.lit[k] && v == "--":
			if k+1 < ws.len() {
				return append(out, flagValue{at: k + 1})
			}
			return out
		case ws.lit[k] && strings.HasPrefix(v, "-") && v != "-":
			if linuxScriptOptions.takesNext(v) {
				k++
			}
		default:
			return append(out, flagValue{at: k})
		}
	}
	return out
}

// wrapperOutputs are the files a wrapper writes (options.outputs) as
// output redirects of the call it runs.
func wrapperOutputs(ws *words, values []flagValue) []Redirect {
	var out []Redirect
	for _, f := range values {
		v := ws.val[f.at][f.cut:]
		if ws.lit[f.at] && ignoredDevice(v) {
			continue
		}
		out = append(out, Redirect{Op: ">", Target: v, Literal: ws.lit[f.at]})
	}
	return out
}

// envClears reads the env options among ws[from:to] that remove variables:
// whether it removes them all (-i, -, --ignore-environment), and the names
// it unsets (-u NAME, -uNAME, --unset NAME, --unset=NAME).
func envClears(ws *words, from, to int) (all bool, names []string, unknown bool) {
	name := func(k int) {
		if k < ws.len() && ws.lit[k] && envVarName.MatchString(ws.val[k]) {
			names = append(names, ws.val[k])
		} else {
			unknown = true // a computed name: it may be any variable, a home among them
		}
	}
	for k := from; k < to && k < ws.len(); k++ {
		v := ws.val[k]
		if !ws.lit[k] {
			unknown = true
			continue
		}
		switch {
		case v == "-" || v == "--ignore-environment":
			all = true
		case v == "-u" || v == "--unset":
			if k+1 < ws.len() {
				name(k + 1)
				k++
			} else {
				all = true
			}
		case strings.HasPrefix(v, "--unset="):
			names = append(names, strings.TrimPrefix(v, "--unset="))
			if !envVarName.MatchString(names[len(names)-1]) {
				unknown = true
			}
		case strings.HasPrefix(v, "-u") && !strings.HasPrefix(v, "--"):
			names = append(names, v[2:])
			if !envVarName.MatchString(v[2:]) {
				unknown = true
			}
		case v == "-C" || v == "--chdir":
			k++ // its value is a folder, not a variable
		case strings.HasPrefix(v, "-") && !strings.HasPrefix(v, "--") && strings.Contains(v, "i"):
			all = true
		case v == "--" || v == "-0" || v == "--null" || v == "-v" || v == "--debug":
		case strings.HasPrefix(v, "-"):
			unknown = true // an option, a cluster or an abbreviation this model does not read
		}
	}
	return all, names, unknown
}

// envVarName is a variable name as the shell spells one.
var envVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// durationWord is a duration timeout takes: a number with an optional
// unit.
var durationWord = regexp.MustCompile(`^[0-9]*\.?[0-9]+[smhd]?$`)

// markInputScript marks the calls read since w.calls had start entries as
// ones whose command line xargs builds from its input.
func (w *walker) markInputScript(start int) {
	for _, c := range w.calls[start:] {
		c.InputScript = true
	}
}

// xargsRun is an xargs wrapper that was stripped from a call: repl are the
// replacement strings it was given (-I, -J, -i, --replace), each of which
// stands, in the command it runs, for a line of its input. An empty one is a
// replacement string that is not literal and may be any text.
type xargsRun struct {
	repl []string
}

// replaces reports whether text holds a replacement string.
func (x *xargsRun) replaces(text string) bool {
	return x != nil && slices.ContainsFunc(x.repl, func(r string) bool { return strings.Contains(text, r) })
}

// feedsCommand reports whether the call, which xargs runs without a shell
// -c script of its own, takes its command line from the input: a shell given
// no script file (it reads the first word of the input as one), and cmd or
// PowerShell given the replacement string.
func (x *xargsRun) feedsCommand(c *Call) bool {
	if x == nil || !c.NameLiteral() {
		return false
	}
	switch {
	case isShell(c.Name):
		return len(c.Operands) > 0 && c.Operands[0] == stdinOperand
	case c.Name == "cmd" || c.Name == "pwsh" || c.Name == "powershell" || c.Name == "pwsh-preview":
		return slices.ContainsFunc(c.Argv[1:], x.replaces)
	}
	return false
}

// endsOptionsAtDashDash are the wrappers whose options end at a --, so that the
// word after it is the command they run.
var endsOptionsAtDashDash = map[string]bool{
	"nohup": true, "builtin": true, "timeout": true, "stdbuf": true, "exec": true, "nice": true, "time": true,
	"command": true, "env": true, "sudo": true, "doas": true, "xargs": true,
}

// skipXargs steps over xargs's options and returns the index of the command,
// and the replacement strings the options give: -I and -J (BSD) take one as
// the next word or attached, -i and --replace take one only attached and
// default to {}. The options that take a value are -n -L -I -P -s -d -E -a
// (and BSD -J -R -S); a cluster (-0I {}) is read letter by letter.
func skipXargs(ws *words, j int) (next int, repl []string) {
	for j < ws.len() && ws.lit[j] && strings.HasPrefix(ws.val[j], "-") && ws.val[j] != "-" {
		v := ws.val[j]
		j++
		if v == "--" {
			break
		}
		if strings.HasPrefix(v, "--") {
			name, val, hasVal := strings.Cut(v[2:], "=")
			switch name {
			case "replace":
				if !hasVal {
					val = "{}"
				}
				repl = append(repl, val)
			case "max-args", "max-procs", "max-chars", "delimiter", "arg-file", "process-slot-var":
				if !hasVal {
					j++
				}
			}
			continue
		}
		letters := v[1:]
		for k := 0; k < len(letters); k++ {
			switch ch := letters[k]; {
			case strings.IndexByte("nLIPsdEaJRS", ch) >= 0:
				val := letters[k+1:]
				if val == "" && j < ws.len() {
					val = ws.val[j]
					if !ws.lit[j] {
						val = "" // a replacement string that is not literal
					}
					j++
				}
				if ch == 'I' || ch == 'J' {
					repl = append(repl, val)
				}
				k = len(letters)
			case ch == 'i':
				val := letters[k+1:]
				if val == "" {
					val = "{}"
				}
				repl = append(repl, val)
				k = len(letters)
			case ch == 'e' || ch == 'l':
				k = len(letters) // an optional value, attached
			}
		}
	}
	return j, repl
}
