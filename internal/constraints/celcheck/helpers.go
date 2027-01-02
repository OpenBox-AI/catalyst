package celcheck

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/functions"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/common/types/traits"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// The helpers an exact check may call besides CEL's standard functions and
// the strings extension. Each reads the call it is evaluated for. A helper
// that finds a breaking change answers true even when another change could
// not be inspected; with nothing found and a change it could not inspect, it
// is an error, never a silent pass.
//
//	path_matches(path, glob)           the glob matches the path
//	changed(glob)                      a change (or a rename's old path) matches the glob
//	changed_outside([globs])           a change inside the repository matches none of the globs
//	added_matches(glob, regex)         an added line of a change under glob matches the regex
//	removed_matches(glob, regex)       a removed line of a change under glob matches the regex
//	command_matches(regex)             the command line, or a command in it, matches the regex
//	history_has(kind, glob)            an earlier call of the kind ("" for any) has a target under glob
//	ticket_read()                      the referenced ticket was read (error when no read can be proven)
//	ticket_mentioned()                 the branch or prompts reference a ticket key
//	token_violations(glob)             raw hex and rgb colour values added under glob
//	token_violations(ref, [files], [patterns])  colour values added that the design system file ref does not define
const (
	ovPathMatches     = "path_matches_string_string"
	ovChanged         = "changed_string"
	ovChangedOutside  = "changed_outside_list_string"
	ovAddedMatches    = "added_matches_string_string"
	ovRemovedMatches  = "removed_matches_string_string"
	ovCommandMatches  = "command_matches_string"
	ovHistoryHas      = "history_has_string_string"
	ovTicketRead      = "ticket_read"
	ovTicketMentioned = "ticket_mentioned"
	ovTokens          = "token_violations_string"
	ovTokensAllowlist = "token_violations_string_list_list"
)

// Helpers lists every helper name, the set the compiler may emit.
var Helpers = []string{"path_matches", "changed", "changed_outside", "added_matches", "removed_matches",
	"command_matches", "history_has", "ticket_read", "ticket_mentioned", "token_violations"}

var listOfString = cel.ListType(cel.StringType)

func helperDecls() []cel.EnvOption {
	s, b, i := cel.StringType, cel.BoolType, cel.IntType
	return []cel.EnvOption{
		cel.Function("path_matches", cel.Overload(ovPathMatches, []*cel.Type{s, s}, b)),
		cel.Function("changed", cel.Overload(ovChanged, []*cel.Type{s}, b)),
		cel.Function("changed_outside", cel.Overload(ovChangedOutside, []*cel.Type{listOfString}, b)),
		cel.Function("added_matches", cel.Overload(ovAddedMatches, []*cel.Type{s, s}, b)),
		cel.Function("removed_matches", cel.Overload(ovRemovedMatches, []*cel.Type{s, s}, b)),
		cel.Function("command_matches", cel.Overload(ovCommandMatches, []*cel.Type{s}, b)),
		cel.Function("history_has", cel.Overload(ovHistoryHas, []*cel.Type{s, s}, b)),
		cel.Function("ticket_read", cel.Overload(ovTicketRead, []*cel.Type{}, b)),
		cel.Function("ticket_mentioned", cel.Overload(ovTicketMentioned, []*cel.Type{}, b)),
		cel.Function("token_violations",
			cel.Overload(ovTokens, []*cel.Type{s}, i),
			cel.Overload(ovTokensAllowlist, []*cel.Type{s, listOfString, listOfString}, i)),
	}
}

// bindings are the helpers' implementations for one call.
func (c Call) bindings() []*functions.Overload {
	str := func(v ref.Val) string { s, _ := v.(types.String); return string(s) }
	boolOrErr := func(ok bool, err error) ref.Val {
		if err != nil {
			return types.WrapErr(err)
		}
		return types.Bool(ok)
	}
	return []*functions.Overload{
		{Operator: ovPathMatches, Binary: func(p, g ref.Val) ref.Val { return types.Bool(constraints.Match(str(g), str(p))) }},
		{Operator: ovChanged, Unary: func(g ref.Val) ref.Val {
			return boolOrErr(c.pathScope(constraints.Check{Deny: []string{str(g)}}))
		}},
		{Operator: ovChangedOutside, Unary: func(l ref.Val) ref.Val {
			globs, err := stringList(l)
			if err != nil {
				return types.WrapErr(err)
			}
			if len(globs) == 0 {
				return types.WrapErr(errors.New("changed_outside needs at least one glob"))
			}
			return boolOrErr(c.pathScope(constraints.Check{Allow: globs}))
		}},
		{Operator: ovAddedMatches, Binary: func(g, re ref.Val) ref.Val { return boolOrErr(c.linesMatch(str(g), str(re), true)) }},
		{Operator: ovRemovedMatches, Binary: func(g, re ref.Val) ref.Val { return boolOrErr(c.linesMatch(str(g), str(re), false)) }},
		{Operator: ovCommandMatches, Unary: func(re ref.Val) ref.Val {
			rx, err := compileRegex(str(re))
			if err != nil {
				return types.WrapErr(err)
			}
			return types.Bool(c.commandMatches(rx))
		}},
		{Operator: ovHistoryHas, Binary: func(k, g ref.Val) ref.Val {
			kind, glob := str(k), str(g)
			unknown := false
			for _, h := range c.Input.Session.History {
				switch {
				case h.KindKnown() && kind != "" && h.Kind != kind:
				case !h.Known():
					unknown = true
				case constraints.Match(glob, h.Target):
					return types.True
				}
			}
			if unknown {
				return types.WrapErr(ErrHistoryGap)
			}
			return types.False
		}},
		{Operator: ovTicketRead, Function: func(...ref.Val) ref.Val { return boolOrErr(c.ticketRead()) }},
		{Operator: ovTicketMentioned, Function: func(...ref.Val) ref.Val {
			return types.Bool(ticketKey.MatchString(c.Input.Session.TicketKey))
		}},
		{Operator: ovTokens, Unary: func(g ref.Val) ref.Val {
			n, err := c.tokens("", []string{str(g)}, nil, []string{str(g)})
			if err != nil {
				return types.WrapErr(err)
			}
			return types.Int(n)
		}},
		{Operator: ovTokensAllowlist, Function: func(args ...ref.Val) ref.Val {
			files, err := stringList(args[1])
			if err != nil {
				return types.WrapErr(err)
			}
			patterns, err := stringList(args[2])
			if err != nil {
				return types.WrapErr(err)
			}
			n, err := c.tokens(str(args[0]), files, patterns, nil)
			if err != nil {
				return types.WrapErr(err)
			}
			return types.Int(n)
		}},
	}
}

var ticketKey = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}$`)

func stringList(v ref.Val) ([]string, error) {
	l, ok := v.(traits.Lister)
	if !ok {
		return nil, fmt.Errorf("expected a list of strings")
	}
	var out []string
	it := l.Iterator()
	for it.HasNext() == types.True {
		s, ok := it.Next().(types.String)
		if !ok {
			return nil, fmt.Errorf("expected a list of strings")
		}
		out = append(out, string(s))
	}
	return out, nil
}

// commandLine is the commands a shell command line runs, in order.
type commandLine struct {
	text     string
	commands []lineCommand
	// cut is a line that is not judged whole.
	cut      bool
	patterns commandPatterns
	// about are the commands that the rule is about: they start with what it is
	// about, and do not only mention it (cd terraform).
	about []bool
	// matches is which commands each pattern matches.
	matches map[string][]bool
	// lent are the answers of lends.
	lent map[string]bool
}

type lineCommand struct {
	spellings []string
	// source is the spelling of its script.
	source string
	// until is the index of the first command after those that it runs.
	until int
	// ran is shellcmd.Call.Ran.
	ran bool
	// shows is shellcmd.Call.Shows: it is never an earlier call.
	shows bool
	// chain is shellcmd.Call.Chain, and reorders Call.Reorders, also for what a
	// program such as watch runs.
	chain    []int
	pipes    []int // shellcmd.Call.Pipes
	reorders bool
	// shell is a shell, whose script's commands are in the line too.
	shell bool
	// bodies are its own here-documents.
	bodies []string
}

const (
	// maxNesting bounds the programs read that run another (find -exec, watch).
	maxNesting = 3
	// maxJudged bounds the commands of one line that are judged on their own, and
	// maxReadHistory and maxNamed the text read and the calls named for the
	// commands in earlier lines. Over one of them, an answer that depends on it is
	// ErrCostLimit.
	maxJudged          = 1000
	maxJudgedByHistory = 50
	// maxCompared bounds the earlier calls read for all of them together.
	maxCompared    = 100_000
	maxReadHistory = 256 << 10 // what the session keeps
	maxNamed       = 4000
)

// readLine reads the commands of a shell call: chained, in a subshell, after
// sudo, env or an assignment, and inside sh -c. It is nil when no command can be
// read, and for the PowerShell tool, whose language shellcmd does not read.
func readLine(a checkinput.Action, root string, patterns commandPatterns) *commandLine {
	if a.Command == "" || check.KindOf(a.Tool) == check.KindPowerShell {
		return nil
	}
	text, cut := a.Line()
	commands := readCommands(text, root)
	if len(commands) == 0 && !cut {
		return nil
	}
	l := &commandLine{text: a.Command, commands: commands, cut: cut, patterns: patterns, about: make([]bool, len(commands)), matches: map[string][]bool{}, lent: map[string]bool{}}
	for _, p := range patterns.triggers {
		rx, err := compileRegex(p)
		for i := range commands {
			l.about[i] = l.about[i] || err == nil && l.match(rx)[i] && commands[i].startsWith(rx)
		}
	}
	return l
}

// readLines keeps what readCommands reads: every rule reads the same earlier lines.
var readLines = struct {
	sync.Mutex
	lines map[[3]string][]lineCommand
	bytes int
}{lines: map[[3]string][]lineCommand{}}

// readCommands are the commands in a line, for reading only.
func readCommands(text, root string) []lineCommand {
	home, _ := os.UserHomeDir()
	key := [3]string{text, root, home}
	readLines.Lock()
	defer readLines.Unlock()
	if got, ok := readLines.lines[key]; ok {
		return got
	}
	if readLines.bytes += len(text); readLines.bytes > 2*maxReadHistory {
		clear(readLines.lines)
		readLines.bytes = len(text)
	}
	got := parseCommands(text, root, home)
	readLines.lines[key] = got
	return got
}

func parseCommands(text, root, home string) []lineCommand {
	var out []lineCommand
	var read func(text, dir string, depth int)
	read = func(text, dir string, depth int) {
		// A line with a part that cannot be read (eval "$x") has its other calls.
		parsed := shellcmd.Parse(text, dir, home)
		declared := parsed.Declarations
		type shell struct{ at, until int }
		var shells []shell
		declare := func(before int) {
			for i, s := range shells {
				if s.until <= before && out[s.at].until == 0 {
					out[shells[i].at].until = len(out)
				}
			}
			for ; len(declared) > 0 && declared[0].At <= before; declared = declared[1:] {
				one := lineCommand{spellings: declared[0].Spellings, ran: depth == 0 && declared[0].Ran, chain: declared[0].Chain, pipes: declared[0].Pipes, reorders: depth > 0 || declared[0].Reorders, shell: declared[0].Shell}
				if depth > 0 {
					one.chain, one.pipes = nil, nil
				}
				if one.shell && declared[0].Until > declared[0].At {
					shells = append(shells, shell{len(out), declared[0].Until})
				} else {
					one.until = len(out) + 1
				}
				out = append(out, one)
			}
		}
		for i, call := range parsed.Calls {
			declare(i)
			at := len(out)
			if spellings := call.Spellings(); len(spellings) > 0 {
				one := lineCommand{spellings: spellings, source: call.Source, ran: depth == 0 && call.Ran, shows: call.Shows, chain: call.Chain, pipes: call.Pipes, reorders: depth > 0 || call.Reorders, bodies: call.HeredocTexts}
				if depth > 0 {
					one.chain, one.pipes = nil, nil
				}
				out = append(out, one)
			}
			if n, ok := shellcmd.NestedCommand(call); ok && n.Readable && depth < maxNesting {
				for _, script := range n.Scripts {
					read(n.Reading(script), call.Cwd, depth+1)
				}
			}
			if at < len(out) {
				out[at].until = len(out)
			}
		}
		declare(len(parsed.Calls))
	}
	read(text, root, 0)
	return out
}

// bodyMatches reports that the pattern matches in a here-document of the command.
func (c lineCommand) bodyMatches(rx *regexp.Regexp) bool {
	// A command does not start where a here-document does.
	return slices.ContainsFunc(c.bodies, func(body string) bool { return rx.MatchString("\n" + body) })
}

// match reports which commands the pattern matches in one of their spellings.
func (l *commandLine) match(rx *regexp.Regexp) []bool {
	got, ok := l.matches[rx.String()]
	if !ok {
		got = make([]bool, len(l.commands))
		for i, c := range l.commands {
			got[i] = slices.ContainsFunc(c.spellings, rx.MatchString)
		}
		l.matches[rx.String()] = got
	}
	return got
}

// startsWith reports a command that the pattern matches from its start.
func (c lineCommand) startsWith(rx *regexp.Regexp) bool {
	return slices.ContainsFunc(c.spellings, func(s string) bool {
		at := rx.FindStringIndex(s)
		return at != nil && at[0] == 0
	})
}

// matchAt reports whether the pattern matches command i. An exception also holds
// for it when it matches another command that the rule is not about (cd web,
// source activate, tee), or the line and none of its commands. So it holds
// wherever it does for the whole line, unless it is another command under the
// rule that meets it.
func (l *commandLine) matchAt(rx *regexp.Regexp, i int) bool {
	got := l.match(rx)
	if got[i] || l.about[i] && l.commands[i].bodyMatches(rx) {
		return true
	}
	if !l.patterns.stops(rx.String()) {
		return false
	}
	lent, ok := l.lent[rx.String()]
	if !ok {
		lent = l.lends(rx, got)
		l.lent[rx.String()] = lent
	}
	return lent
}

// lends reports an exception that holds for the commands that do not meet it.
func (l *commandLine) lends(rx *regexp.Regexp, got []bool) bool {
	met := false
	for k, m := range got {
		// A word in a shell's script is its commands' to lend, and so is one of
		// what find -exec, setsid or su -c run.
		inner := l.commands[k].shell || slices.Contains(got[k+1:max(k+1, l.commands[k].until)], true)
		if m && !l.about[k] && (!inner || l.commands[k].startsWith(rx)) {
			return true
		}
		met = met || m && !l.commands[k].shell || l.about[k] && l.commands[k].bodyMatches(rx)
	}
	return !met && rx.MatchString(l.text)
}

// matched is matchAt for every pattern, as a string of 0 and 1.
func (l *commandLine) matched(i int) string {
	var b []byte
	for _, p := range slices.Concat(l.patterns.triggers, l.patterns.exceptions) {
		// A pattern that does not compile is an error wherever it is reached.
		if rx, err := compileRegex(p); err != nil || l.matchAt(rx, i) {
			b = append(b, '1')
		} else {
			b = append(b, '0')
		}
	}
	return string(b)
}

// How calls spells a command: in every way, or in the one without what runs it or
// the one of its script, for a check that counts.
const (
	everySpelling = iota
	normalForm
	asWritten
)

func (c lineCommand) calls(tool string, spelled int) []checkinput.Call {
	spellings := c.spellings
	switch {
	case spelled == everySpelling:
	case c.shell:
		return nil
	case spelled == asWritten && c.source != "":
		spellings = []string{c.source}
	default:
		spellings = spellings[:1]
	}
	var out []checkinput.Call
	for _, s := range spellings {
		out = append(out, checkinput.Call{Tool: tool, Kind: checkinput.KindCommand, Target: s})
	}
	return out
}

// ranBefore reports that a command before another in the line ran if that runs.
func (c lineCommand) ranBefore(other lineCommand) bool {
	if slices.ContainsFunc(c.pipes, func(side int) bool { return slices.Contains(other.pipes, side^1) }) {
		return false // they run at the same time
	}
	return c.ran || len(c.chain) > 0 && slices.Contains(other.chain, c.chain[len(c.chain)-1])
}

// calls are the commands that ran before i as earlier calls of the session.
func (l *commandLine) calls(tool string, i, spelled int) []checkinput.Call {
	var out []checkinput.Call
	for _, c := range l.commands[:i] {
		if c.until <= i && c.ranBefore(l.commands[i]) {
			out = append(out, c.calls(tool, spelled)...)
		}
	}
	return out
}

// mayCalls are the commands that may have run before i, and whether there are
// more than in calls. Around a command in a function, a loop or a script the
// order is not the one of the text.
func (l *commandLine) mayCalls(tool string, i, spelled int) (out []checkinput.Call, more bool) {
	for k, c := range l.commands {
		if !c.shows && (k < i && c.until <= i || k > i && l.commands[i].reorders) {
			out = append(out, c.calls(tool, spelled)...)
			more = more || k > i || !c.ranBefore(l.commands[i])
		}
	}
	return out, more
}

// withCommands is a history in which each command line is followed by the
// commands that ran in it, in the spellings that differ from the line; maybe are
// those that may have run. The newest lines are read first; left are calls that
// stand for those in the lines that a limit left out.
func withCommands(history []checkinput.Call, root string) (ran, maybe, left []checkinput.Call) {
	named := make([][]checkinput.Call, len(history))
	read, count, doubtful := 0, 0, map[checkinput.Call]bool{}
	for i, h := range slices.Backward(history) {
		if !h.Known() || h.Kind != checkinput.KindCommand || check.KindOf(h.Tool) == check.KindPowerShell {
			continue
		}
		if read += len(h.Target); read > maxReadHistory || count > maxNamed || len(doubtful) > maxNamed {
			if one := checkinput.UnknownTarget(h.Tool, h.Kind); !slices.Contains(left, one) {
				left = append(left, one)
			}
			continue
		}
		for _, c := range readCommands(h.Target, root) {
			for _, s := range c.spellings {
				if s == h.Target || c.shows {
					continue
				}
				one := h
				one.Target = s
				if c.ran {
					count++
					named[i] = append(named[i], one)
				} else if !doubtful[one] {
					doubtful[one] = true
					maybe = append(maybe, one)
				}
			}
		}
	}
	for i, h := range history {
		ran = append(append(ran, h), named[i]...)
	}
	return ran, maybe, left
}

// commandMatches reports whether the pattern matches the command being judged.
func (c Call) commandMatches(rx *regexp.Regexp) bool {
	if c.anyTrigger {
		return !c.line.patterns.stops(rx.String())
	}
	if c.sawTrigger != nil && c.line.patterns.stops(rx.String()) {
		return false // or a met exception would keep the trigger from being read
	}
	if c.sawTrigger != nil && !c.line.patterns.stops(rx.String()) && c.line.commands[c.at].startsWith(rx) {
		*c.sawTrigger = true
	}
	if c.line == nil {
		return c.Input.Action.Command != "" && rx.MatchString(c.Input.Action.Command)
	}
	return c.line.matchAt(rx, c.at)
}

var regexCache sync.Map // pattern -> *regexp.Regexp

func compileRegex(p string) (*regexp.Regexp, error) {
	if r, ok := regexCache.Load(p); ok {
		return r.(*regexp.Regexp), nil
	}
	r, err := regexp.Compile(p)
	if err != nil {
		return nil, fmt.Errorf("invalid regex %q: %v", p, err)
	}
	regexCache.Store(p, r)
	return r, nil
}

// absGlobs anchors repo-relative globs at the root, as the authored rule
// evaluator does.
func (c Call) absGlobs(globs []string) []string {
	out := make([]string, 0, len(globs))
	for _, g := range globs {
		out = append(out, filepath.ToSlash(filepath.Join(c.Root, filepath.FromSlash(g))))
	}
	return out
}

// pathScope runs the path scope check over every change: a violation in
// any change is true; otherwise a change it could not inspect is an error.
func (c Call) pathScope(chk constraints.Check) (bool, error) {
	chk.Kind, chk.Root = constraints.KindPathScope, c.Root
	chk.Deny, chk.Allow = c.absGlobs(chk.Deny), c.absGlobs(chk.Allow)
	unavailable := false
	for _, fc := range c.Changes {
		for _, f := range constraints.CheckPath(chk, fc) {
			switch f.Result {
			case constraints.ResultViolation:
				return true, nil
			case constraints.ResultUnavailable:
				unavailable = true
			}
		}
	}
	if unavailable {
		return false, ErrUnreadChange
	}
	return false, nil
}

func (c Call) linesMatch(glob, pattern string, added bool) (bool, error) {
	rx, err := compileRegex(pattern)
	if err != nil {
		return false, err
	}
	unavailable := false
	for _, ch := range c.Input.Action.Changes {
		if ch.Path == "" || ch.Coverage == constraints.CoverageUnavailable {
			unavailable = true
			continue
		}
		if !constraints.Match(glob, ch.Path) {
			continue
		}
		if ch.Coverage == constraints.CoveragePathOnly {
			unavailable = true
			continue
		}
		lines := ch.Removed
		if added {
			lines = ch.Added
		}
		if slices.ContainsFunc(lines, rx.MatchString) {
			return true, nil
		}
	}
	if unavailable {
		return false, ErrUnreadChange
	}
	return false, nil
}

func (c Call) ticketRead() (bool, error) {
	s := c.Input.Session
	if s.TicketKey != "" && slices.Contains(s.TicketsRead, s.TicketKey) {
		return true, nil
	}
	if s.ReadUnprovable {
		return false, errors.New("this host cannot show whether the ticket was read")
	}
	return false, nil
}

// tokenPatterns are the colour patterns the scanner reports.
var tokenPatterns = map[string]func(match string) bool{
	"hex": func(m string) bool { return strings.Contains(m, "#") },
	"rgb": func(m string) bool { return strings.HasPrefix(strings.ToLower(m), "rgb") },
}

// tokens counts design-token violations in the changes. With ref set, the
// allowlist is read from that file and files are the globs it covers;
// without it, every colour value added under files counts. patterns nil
// means every pattern the scanner reports.
func (c Call) tokens(ref string, files, patterns, only []string) (int, error) {
	if len(c.Changes) == 0 {
		return 0, nil
	}
	allow := &constraints.TokenAllowlist{Files: c.absGlobs(files)}
	if ref != "" {
		a, err := constraints.AllowlistFromReference(c.Root, ref, files)
		if err != nil {
			return 0, err
		}
		allow = a
	}
	var accept []func(string) bool
	unsupported := false
	for _, p := range patterns {
		if fn, ok := tokenPatterns[p]; ok {
			accept = append(accept, fn)
		} else {
			unsupported = true
		}
	}
	chk := constraints.Check{Kind: constraints.KindDesignTokens, Root: c.Root, Allowlist: allow}
	n, notInspectable := 0, false
	for i, fc := range c.Changes {
		if only != nil && !constraints.Match(only[0], c.Input.Action.Changes[i].Path) && c.Input.Action.Changes[i].Path != "" {
			continue
		}
		for _, f := range constraints.CheckTokens(chk, fc) {
			switch f.Result {
			case constraints.ResultViolation:
				if patterns == nil || slices.ContainsFunc(accept, func(ok func(string) bool) bool { return ok(f.Match) }) {
					n++
				}
			case constraints.ResultUnavailable:
				notInspectable = true
			}
		}
	}
	switch {
	case n > 0:
		return n, nil
	case unsupported:
		return 0, errors.New("a requested token pattern cannot be scanned for")
	case notInspectable:
		return 0, ErrUnreadChange
	}
	return 0, nil
}
