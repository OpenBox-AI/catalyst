package hookflow

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/pii"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// A hard block's release is confirmed in a system prompt that shows the
// action itself, so the developer need not rely on the agent's description
// of it. The hook derives that subject from the action it holds and signs it
// with the question (constraints.AskCatalyst); the prompt shows it first,
// within constraints.MaxCatalystSubject runes:
//
//   - a command, redacted, whole when it fits, otherwise its head and its
//     tail with the cut marked and the command's full size in bytes;
//   - a native file tool, every file it names, or as many as fit and how
//     many more, the files a protection holds it for first;
//   - any other tool, its input the same way as a command;
//   - and the directory it runs in (a shell tool's own workdir when it
//     names one).
//
// A secret or personal-data value is replaced where it occurs and the rest
// is shown; a URL's user information is replaced and its host kept. Only
// when the session itself is private (an excluded or unrecorded session, a
// private turn: the activity was private before its content was checked)
// does the subject show structural labels alone: the tool, how many calls
// or files, the folder they are under and the directory.

// Bounds within constraints.MaxCatalystSubject, in runes.
const (
	maxSubjectTool     = 32
	maxSubjectWhere    = 36
	maxSubjectLabelDir = 23
	maxSubjectFile     = 40
	// maxSubjectScan bounds the command text redacted whole; a longer one is
	// redacted as a head and a tail window, of which only the ends are shown.
	maxSubjectScan   = 64 << 10
	subjectWindow    = 16 << 10
	redactedSecret   = "[redacted secret]"
	redactedPersonal = "[redacted personal data]"
	redactedUserinfo = "[redacted]"
	subjectCut       = " … "
	// subjectUnresolved marks a workdir shown as written because it could
	// not be resolved to a folder.
	subjectUnresolved = " (unresolved)"
)

// redactedPlaceholder is the secret redactor's placeholder, shown in a
// subject as the shorter redactedSecret.
var redactedPlaceholder = regexp.MustCompile(`\$\{OPENBOX_REDACTED_[A-Z0-9_]*\}`)

// catalystChatSubject is what the developer confirms a hard block's release
// for in the system prompt. security tells whether the activity was private
// before its content was checked (RuntimeATRDecision.actionShown): only then
// are structural labels shown instead of the redacted action.
func catalystChatSubject(in PerCallInput, ev CatalystActionEvaluation, security RuntimeATRDecision) string {
	tool := headRunes(structuralLabel(in.Tool), maxSubjectTool)
	if tool == "" {
		tool = "tool"
	}
	// A shell tool with its own workdir (Muse's bash) runs there, not in
	// the session's directory; self-protection checks it there too. A
	// workdir that cannot be resolved is shown as written and marked so,
	// never as a folder it may not be.
	dir, resolved := constraints.ShellRunDir(in.Tool, in.Input, in.Cwd)
	where := ""
	switch {
	case dir == "":
	case resolved:
		where = " in " + tailRunes(subjectRedact(filepath.Clean(dir)), maxSubjectWhere)
	default:
		where = " in " + tailRunes(subjectRedact(dir), maxSubjectWhere) + subjectUnresolved
	}
	if !resolved {
		dir = ""
	}
	if !ev.describe && !security.actionShown {
		return catalystSubjectLabels(in, dir, tool, where)
	}
	room := constraints.MaxCatalystSubject - runeLen(tool) - 1 - runeLen(where)
	body := ""
	if kind := check.KindOf(in.Tool); kind == check.KindFile || kind == check.KindFileWrite {
		if paths := catalystInputPaths(in.Input); len(paths) > 0 {
			ordered, unchecked := catalystProtectedFirst(in, paths)
			// Only the first files can fit; the rest are counted.
			head := ordered[:min(len(ordered), room/3+1)]
			body = fitFileList(catalystShownPaths(in.Cwd, head), len(ordered), unchecked, room)
		}
	}
	if body == "" {
		text, ok := shellcmd.FromToolInput(in.Input)
		if !ok {
			var compact bytes.Buffer
			if json.Compact(&compact, in.Input) == nil {
				text = compact.String()
			} else {
				text = string(in.Input)
			}
		}
		body = fitCommand(text, room)
	}
	// A cut can leave a fragment the redactor now reads as a value; it is
	// replaced too, never shown.
	return subjectRedact(tool + " " + body + where)
}

// catalystActText is a held action in one short line for the list of waiting
// questions: a command, or the files of an edit without their content. Secret
// and personal-data values, passwords given to known programs, and the text
// of a program or a file are left out first. A private action has none, and
// neither has another tool, whose input can be content.
func catalystActText(in PerCallInput, ev CatalystActionEvaluation) string {
	if !ev.describe || !devconfig.GuidedRouting() {
		return ""
	}
	if kind := check.KindOf(in.Tool); kind != check.KindShell {
		var paths []string
		if kind == check.KindFile || kind == check.KindFileWrite {
			paths = catalystInputPaths(in.Input)
		} else {
			// A provider's own edit tool names its file in its own way.
			for _, c := range classifyCall(in.Scope, in.Cwd, in.Tool, in.Input).Changes {
				if c.Path != "" {
					paths = append(paths, c.Path)
				}
			}
		}
		if len(paths) == 0 {
			return ""
		}
		paths, _ = catalystProtectedFirst(in, paths)
		more := ""
		if len(paths) > 1 {
			more = " (+" + strconv.Itoa(len(paths)-1) + " more)"
		}
		return cutMiddle(actLine(subjectRedact(catalystShownPaths(in.Cwd, paths[:1])[0])), constraints.MaxCatalystAct-len(more)) + more
	}
	text, ok := shellcmd.FromToolInput(in.Input)
	if !ok {
		return ""
	}
	// The shell removes a backslash at the end of a line, so a value can go on
	// in the next one.
	text = continuedLine.ReplaceAllString(text, "")
	whole, full := len(text) <= maxSubjectScan, text
	if whole {
		if text, ok = withoutHiddenWords(text, in.Cwd); !ok {
			return actNotShown
		}
	}
	before := text
	text, steps := withoutWrittenSecrets(text)
	text = TruncateBytes(text, maxSubjectScan)
	redacted := subjectRedact(text)
	steps = steps || lostParts(text, redacted)
	text = strings.TrimSpace(redacted)
	if !whole {
		// The end of the part that was read can be a part of a value.
		text = TruncateBytes(text, constraints.MaxCatalystAct/2) + " …"
	}
	if first, _, long := strings.Cut(text, "\n"); long && inlineDocument.MatchString(text) {
		// The next lines can be the content of a file.
		text = first + " …"
	}
	// A cut can leave a fragment that the redactor now reads as a value.
	line := redactedTwice.ReplaceAllLiteralString(actLine(subjectRedact(actLine(text))), redactedSecret)
	var calls []shellcmd.Call
	if whole {
		home, _ := os.UserHomeDir()
		calls = shellcmd.Parse(full, in.Cwd, home).Calls
	}
	fit := func(room int) (string, string) {
		if len(line) <= room {
			return line, alsoRuns(calls, before, line, in.Cwd, whole, steps)
		}
		shown := cutMiddle(redactedTwice.ReplaceAllLiteralString(actLine(subjectRedact(cutMiddle(line, room))), redactedSecret), room)
		return shown, alsoRuns(calls, before, shown, in.Cwd, whole, true)
	}
	short, more := fit(constraints.MaxCatalystAct)
	if more == "" {
		return short
	}
	// The note needs room, which can cut more programs away.
	if short, more = fit(constraints.MaxCatalystAct - len(more)); len(short)+len(more) > constraints.MaxCatalystAct {
		short, more = fit(constraints.MaxCatalystAct - maxActNote)
	}
	return short + more
}

// alsoRuns names the programs of a command that its short form does not show,
// such as one in a left-out part or on a left-out line. before is the text
// with its passwords. A word that deletes is named too, because it can be
// inside the argument of another program, or in what looks like a password.
func alsoRuns(calls []shellcmd.Call, before, shown, cwd string, whole, cut bool) string {
	if !whole {
		return " (not fully shown)"
	}
	home, _ := os.UserHomeDir()
	text := strings.ReplaceAll(strings.ReplaceAll(shown, strings.TrimSpace(actBreak), "\n"), redactedSecret, "…")
	seen := map[string]int{}
	for _, c := range shellcmd.Parse(documentMark.ReplaceAllString(text, ""), cwd, home).Calls {
		seen[c.Name]++
	}
	var names []string
	runs := false
	for _, c := range calls {
		// A program that runs inside a container is an argument here.
		runs = runs || shellcmd.RunsText(c) || slices.Contains(c.Argv, "exec")
		if seen[c.Name]--; seen[c.Name] >= 0 {
			continue
		}
		name := c.Name
		if !programName.MatchString(name) {
			name = "another program"
		}
		if slices.Contains(names, name) {
			continue
		}
		// The first names are kept, so the ones that can do harm come first.
		if slices.Contains(quietPrograms, name) {
			names = append(names, name)
		} else {
			names = slices.Insert(names, 0, name)
		}
	}
	left := map[string]int{}
	for _, w := range deletingWord.FindAllString(shown, -1) {
		left[strings.ToLower(w)]++
	}
	for _, w := range deletingWord.FindAllString(before, -1) {
		if w = strings.ToLower(w); left[w] > 0 {
			left[w]--
		} else if !slices.Contains(names, w) {
			names, cut = slices.Insert(names, 0, w), true
		}
	}
	unseen := inlineDocument.MatchString(shown) || savedText.MatchString(shown)
	switch {
	case len(names) > 3:
		names = append(names[:3], "more")
	case len(names) == 0 && runs && unseen:
		return " (runs text that is not shown)"
	case len(names) == 0 && cut:
		return " (not fully shown)"
	case len(names) == 0:
		return ""
	}
	if cut {
		return " (not fully shown: " + strings.Join(names, ", ") + ")"
	}
	return " (also runs " + strings.Join(names, ", ") + ")"
}

// quietPrograms only print or look around.
var quietPrograms = []string{"echo", "printf", "ls", "cat", "cd", "pwd", "true", "test", "grep", "head", "tail", "sleep", "date", "wc", "sort"}

// maxActNote is the longest note of alsoRuns.
const maxActNote = 80

const (
	// actBreak shows where a line ends. Without it, a later line would look
	// like a part of the comment or the text before it.
	actBreak = " ⏎ "
	// actNotShown stands for a command that has a part to leave out which
	// could not be found in its text.
	actNotShown = "[not shown]"
)

var (
	// inlineDocument is the start of a shell document that the command carries.
	inlineDocument = regexp.MustCompile(`<<|@['"]`)
	documentMark   = regexp.MustCompile(`<<-?\s*['"]?[\w-]+['"]?`)
	hereString     = regexp.MustCompile(`<<<\s*(?:"[^"]*"|'[^']*'|[^\s;|&]+)`)
	savedText      = regexp.MustCompile(`\b(?:echo|printf) …`)
	programName    = regexp.MustCompile(`^[a-z0-9][a-z0-9_.+-]{0,15}$`)
	// secretAssignment gives a value to a name that says it is a secret.
	secretAssignment = regexp.MustCompile(`(?i)\b([a-z0-9_]*(?:pass|pwd|secret|token|key|cred)[a-z0-9_]*)=("[^"$]*"|'[^']*'|[^\s;|&)$'"]+)`)
	continuedLine    = regexp.MustCompile(`\\\r?\n`)
	// redactedTwice is a mark that the redactor read as a value again.
	redactedTwice = regexp.MustCompile(`\[redacted secret\](?: secret\])+`)
	lineEnd       = regexp.MustCompile("[ \t]*[\r\n\v\f\u0085\u2028\u2029][\\s\u0085\u2028\u2029]*")
)

// withoutWrittenSecrets replaces the text of a here-string and the values that
// an assignment, a statement, a header or the command of another computer
// gives as a password. steps is set when a replaced part is more than one plain
// word: quotes inside quotes can make a command look like a value.
func withoutWrittenSecrets(text string) (shown string, steps bool) {
	replace := func(re *regexp.Regexp, with func(string) string) {
		text = re.ReplaceAllStringFunc(text, func(m string) string {
			out := with(m)
			steps = steps || lostParts(m, out)
			return out
		})
	}
	replace(hereString, func(m string) string {
		// The mark adds a space, so the text is compared alone.
		steps = steps || lostParts(strings.TrimSpace(strings.TrimPrefix(m, "<<<")), "")
		return "<<< …"
	})
	replace(secretAssignment, func(m string) string { return secretAssignment.ReplaceAllString(m, "${1}="+redactedSecret) })
	for _, re := range writtenSecrets {
		replace(re, func(m string) string { return re.ReplaceAllString(m, "${1}"+redactedSecret) })
	}
	replace(askedPassword, func(m string) string {
		p := askedPassword.FindStringSubmatch(m)
		if p[2] == "…" || shellcmd.RunsText(shellcmd.Call{Name: p[4], Argv: []string{p[4]}}) {
			return m // the text can be a script
		}
		return p[1] + redactedSecret + p[3] + p[4]
	})
	replace(storedSecrets, func(m string) string { return givenValue.ReplaceAllString(m, "="+redactedSecret) })
	return text, steps
}

// lostParts reports a replacement that removed more than one plain word.
func lostParts(before, after string) bool {
	count := func(s string) (n int) {
		for _, r := range redactedMark.ReplaceAllLiteralString(s, "") {
			if unicode.IsSpace(r) || strings.ContainsRune(";|&<>$`(){}", r) {
				n++
			}
		}
		return n
	}
	return count(before) > count(after)
}

// redactedMark stands in a text for a value that was removed.
var redactedMark = regexp.MustCompile(`\[redacted [a-z ]+\]`)

const writtenValue = `(?:"[^"]*"|'[^']*'|[^\s;|&'"\[]+)`

var (
	writtenSecrets = []*regexp.Regexp{
		regexp.MustCompile(`(?i)((?:\b(?:user|role|login|with|set)\b[^;|&\n]*?\bpassword\b(?:\s+for\s+\S+)?|\bidentified\s+(?:with\s+\S+\s+)?by)\s*=?\s*)(?:'[^']*'|"[^"]*")`),
		regexp.MustCompile(`(?i)(\bauthorization:\s*(?:(?:bearer|basic|token)\s+)?)[^\s'"\[]+`),
		regexp.MustCompile(`(--from-literal[= ][^\s=]+=)` + writtenValue),
		regexp.MustCompile(`(?i)(_authToken[=\s]+)` + writtenValue),
		regexp.MustCompile(`(\b(?:mysql|mariadb|mysqldump|mysqladmin)\b[^|;&\n]*?\s-p)(?:'[^'\n]*'|[^\s'"|;&\[]+)`),
	}
	// askedPassword is what sudo reads as the password.
	askedPassword = regexp.MustCompile(`(\b(?:echo|printf)\s+)([^|;&\n]*?)([ \t]*\|[ \t]*sudo[ \t]+(?:-[A-Za-z]*S[A-Za-z]*|--stdin)[ \t]+)([^\s'"|;&]+)`)
	storedSecrets = regexp.MustCompile(`\bsecrets?\s+(?:set|put)\b[^|;&]*`)
	givenValue    = regexp.MustCompile(`=` + writtenValue + `(?:$|\b)`)
	deletingWord  = regexp.MustCompile(`(?i)\b(?:rm|rmdir|unlink|shred|mkfs|drop|delete|truncate|destroy|purge)\b`)
)

// actLine is s on one line, with a mark for each line that ended.
func actLine(s string) string {
	return strings.Join(strings.Fields(lineEnd.ReplaceAllString(strings.TrimSpace(s), actBreak)), " ")
}

// withoutHiddenWords replaces the parts of a command that a short form leaves
// out. ok is false when the command cannot be read, or a part is not found as
// it is written: the short form then shows nothing.
func withoutHiddenWords(text, cwd string) (shown string, ok bool) {
	home, _ := os.UserHomeDir()
	p := shellcmd.Parse(text, cwd, home)
	if p.Unavailable {
		return "", false
	}
	hidden := shellcmd.HiddenWords(p.Calls)
	// The later calls come first, so that the places of the earlier ones stay
	// right. The calls of a nested script have no place of their own.
	order := make([]int, len(p.Calls))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return p.Calls[b].DirectNameEnd - p.Calls[a].DirectNameEnd })
	for _, i := range order {
		from := p.Calls[i].DirectNameEnd
		if len(p.Calls[i].Vars) > 0 {
			from = 0
		}
		for _, w := range hidden[i] {
			mark := "…"
			if w.Secret {
				mark = redactedSecret
			}
			before := strings.TrimSuffix(w.Word, w.Value)
			word := regexp.MustCompile(`(^|[\s'"=;|&(])(` + regexp.QuoteMeta(before) + `)(['"]?)` + regexp.QuoteMeta(w.Value) + `(['"]?)($|[\s'";|&)<>])`)
			at := word.FindStringSubmatchIndex(text[from:])
			if at == nil {
				return "", false
			}
			end := from + at[10]
			text = text[:from+at[6]] + mark + text[end:]
			from += at[6] + len(mark)
		}
	}
	return repeatedMark.ReplaceAllString(text, "…"), true
}

var repeatedMark = regexp.MustCompile(`…(?:\s+…)+`)

// cutMiddle is s within max bytes: whole, or its start and its end around a
// marked cut.
func cutMiddle(s string, max int) string {
	if len(s) <= max {
		return s
	}
	room := max - len(subjectCut)
	if room <= 0 {
		return ""
	}
	head := TruncateBytes(s, room*3/5)
	return head + subjectCut + lastBytes(s, room-len(head))
}

// catalystSubjectLabels is the subject of a private session's action:
// structural labels only, never content. dir is the directory the action
// runs in.
func catalystSubjectLabels(in PerCallInput, dir, tool, where string) string {
	label := "tool call"
	switch kind := check.KindOf(in.Tool); {
	case kind == check.KindFile || kind == check.KindFileWrite:
		verb := "edit"
		if kind == check.KindFile {
			verb = "read"
		}
		paths := catalystShownPaths(in.Cwd, catalystInputPaths(in.Input))
		label = verb + " of " + countNoun(len(paths), "file")
		if dir := commonDir(paths); dir != "" && dir != "." {
			label += " under " + tailRunes(dir, maxSubjectLabelDir)
		}
	case kind == check.KindShell:
		label = "shell command"
		if command, ok := shellcmd.FromToolInput(in.Input); ok {
			home, _ := os.UserHomeDir()
			if p := shellcmd.Parse(command, dir, home); !p.Unavailable && len(p.Calls) > 0 {
				label += ", " + countNoun(len(p.Calls), "call")
			}
		}
	}
	return tool + ": " + label + where + " (private)"
}

// urlUserinfo is a URL's scheme and user information: what comes before the
// last @ of its authority (user, or user:password). The personal-data
// redactor would read user@host as an email address and hide the host, the
// part of a held command the developer most needs to see.
var urlUserinfo = regexp.MustCompile("(?i)\\b([a-z][a-z0-9+.-]*://)[^\\s/?#\\\\\"'`<>]+@")

// subjectRedact replaces every secret and personal-data value in s and
// keeps the rest. A URL's user information is replaced whole, before the
// other redactions, and its host stays shown.
func subjectRedact(s string) string {
	s = urlUserinfo.ReplaceAllString(s, "${1}"+redactedUserinfo+"@")
	s = redactedPlaceholder.ReplaceAllLiteralString(redact(s), redactedSecret)
	s, _ = pii.Redact(s, redactedPersonal)
	return s
}

// subjectLine is s redacted, on one line.
func subjectLine(s string) string { return strings.Join(strings.Fields(subjectRedact(s)), " ") }

// fitCommand is text, redacted and quoted, within room runes: whole when it
// fits, otherwise its head and its tail around a marked cut, followed by the
// text's full size in bytes.
func fitCommand(text string, room int) string {
	head, tail := "", ""
	if len(text) <= maxSubjectScan {
		head = subjectLine(text)
		tail = head
		if q := strconv.Quote(head); runeLen(q) <= room {
			return q
		}
	} else {
		head = subjectLine(TruncateBytes(text, subjectWindow))
		tail = subjectLine(lastBytes(text, subjectWindow))
	}
	note := " (cut, " + strconv.Itoa(len(text)) + " bytes)"
	n := room - runeLen(note) - 2 - runeLen(subjectCut)
	for n > 0 {
		h := n * 3 / 5
		q := strconv.Quote(headRunes(head, h) + subjectCut + lastRunes(tail, n-h))
		if over := runeLen(q) + runeLen(note) - room; over > 0 {
			n -= over
			continue
		}
		return q + note
	}
	return strings.TrimSpace(note)
}

// fitFileList is the files of a list of total, quoted, within room runes:
// every one, or as many of the first as fit and how many more. paths holds
// the first of them, at least as many as room can show. unchecked counts
// the files no protection check reached (catalystProtectedFirst), and the
// list says so.
func fitFileList(paths []string, total, unchecked, room int) string {
	if total == 1 && len(paths) == 1 {
		return strconv.Quote(tailRunes(paths[0], max(room-2, 8)))
	}
	prefix := strconv.Itoa(total) + " files"
	if unchecked > 0 {
		prefix += " (" + strconv.Itoa(unchecked) + " not checked)"
	}
	more := func(n int) string {
		if n == 0 {
			return ""
		}
		return ", … (+" + strconv.Itoa(n) + " more)"
	}
	for _, limit := range []int{0, maxSubjectFile, maxSubjectFile / 2} {
		// A longer list never fits where a shorter one does not, apart from
		// the "more" note it drops when every file is shown.
		quoted := make([]string, 0, len(paths))
		best, n := 0, runeLen(prefix)+2
		for shown := 1; shown <= len(paths); shown++ {
			p := paths[shown-1]
			if limit > 0 {
				p = tailRunes(p, limit)
			}
			quoted = append(quoted, strconv.Quote(p))
			if shown > 1 {
				n += 2
			}
			if n += runeLen(quoted[shown-1]); n > room {
				break
			}
			if n+runeLen(more(total-shown)) <= room {
				best = shown
			}
		}
		if best > 0 {
			return prefix + ": " + strings.Join(quoted[:best], ", ") + more(total-best)
		}
	}
	return prefix
}

// catalystInputPaths are the files a native file tool's input names: its
// path field, and every file its apply_patch body adds, updates, deletes or
// moves to, in order and once each. The body is the one the classifier
// reads (constraints.PatchBody), so the files listed are the files the
// protections checked.
func catalystInputPaths(input json.RawMessage) []string {
	var args map[string]json.RawMessage
	if json.Unmarshal(input, &args) != nil {
		return nil
	}
	var paths []string
	seen := map[string]bool{}
	add := func(p string) {
		if p = strings.TrimSpace(p); p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, key := range []string{"file_path", "path", "notebook_path", "filePath"} {
		var v string
		if json.Unmarshal(args[key], &v) == nil {
			add(v)
		}
	}
	if body, ok := constraints.PatchBody(input); ok {
		for _, line := range strings.Split(body, "\n") {
			if p, _, ok := patchLinePath(line); ok {
				add(p)
			}
		}
	}
	return paths
}

// patchLinePath is the path an apply_patch line names, and whether the line
// starts a file's section (every header but Move to, which renames the
// section's file).
func patchLinePath(line string) (path string, starts, ok bool) {
	line = strings.TrimRight(line, "\r")
	for _, prefix := range []string{"*** Add File: ", "*** Update File: ", "*** Delete File: ", "*** Move to: "} {
		if v, found := strings.CutPrefix(line, prefix); found {
			if v = strings.TrimSpace(v); v != "" {
				return v, prefix != "*** Move to: ", true
			}
			return "", false, false
		}
	}
	return "", false, false
}

// catalystPatchFile is one file's section of an apply_patch: the paths it
// names and its lines.
type catalystPatchFile struct {
	paths []string
	body  string
}

// catalystPatchFiles splits the apply_patch body of a tool input, the one
// the classifier reads (constraints.PatchBody), into its files' sections,
// in order.
func catalystPatchFiles(input json.RawMessage) []catalystPatchFile {
	text, ok := constraints.PatchBody(input)
	if !ok {
		return nil
	}
	var files []catalystPatchFile
	var paths, body []string
	flush := func() {
		if len(paths) > 0 {
			files = append(files, catalystPatchFile{paths: paths, body: strings.Join(body, "\n")})
		}
		paths, body = nil, nil
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		p, starts, ok := patchLinePath(line)
		switch {
		case ok && starts:
			flush()
			paths = []string{p}
		case strings.TrimSpace(line) == "*** End Patch":
			flush()
			continue
		case len(paths) == 0:
			continue
		case ok:
			paths = append(paths, p)
		}
		body = append(body, line)
	}
	flush()
	return files
}

// catalystPatchInput is an apply_patch input of files' sections alone.
func catalystPatchInput(files []catalystPatchFile) json.RawMessage {
	var b strings.Builder
	b.WriteString("*** Begin Patch\n")
	for _, f := range files {
		b.WriteString(f.body)
		b.WriteString("\n")
	}
	b.WriteString("*** End Patch\n")
	raw, _ := json.Marshal(map[string]string{"input": b.String()})
	return raw
}

// Bounds on the protection checks that order a patch's files, counted in
// sections checked. A check costs about the same per section whether it
// covers one or many (it resolves each path's links), plus a little per
// check, so the bounds keep the ordering of the largest patch to about a
// second, well within the hook's time. They are counts, not a clock, so the
// same action always gets the same subject: the question asked for it is
// matched on its subject.
const (
	// protectedChunk is how many sections are first checked together.
	protectedChunk = 128
	// maxProtectedScan bounds the sections checked at all.
	maxProtectedScan = 8 << 10
	// maxProtectedSplit bounds the sections checked again to find which
	// files of a held chunk the protection holds: about 16 files, more than
	// a subject can show.
	maxProtectedSplit = 4 << 10
)

// How likely a file is to be one a protection holds the patch for, in the
// order a subject lists them.
const (
	tierHeld      = iota // a check of its section alone holds it
	tierHeldGroup        // a check of a group it is in holds it, not resolved further
	tierUnchecked        // past maxProtectedScan: no check reached it
	tierClean            // a check of a group it is in holds nothing
)

// catalystProtectedFirst is paths with the files a protection holds the
// action for listed first, then the rest in order, and how many of them no
// check reached. The agent orders a patch's files, so it could otherwise
// push the very file a hard block is for into "(+N more)". A patch's
// sections are checked by the checks that hold an action for the files it
// changes: self-protection (as the safety gate runs it, with the repository
// rule files of standalone mode, so a rule file is listed early either way)
// and the session's protected paths. Sections that leave the working folder
// are checked first, where OpenBox's own files are, so a patch too large to
// check whole still has them checked.
func catalystProtectedFirst(in PerCallInput, paths []string) ([]string, int) {
	if len(paths) < 2 {
		return paths, 0
	}
	files := catalystPatchFiles(in.Input)
	if len(files) < 2 {
		return paths, 0
	}
	home, _ := devconfig.Home()
	state, err := constraints.Load(in.Scope)
	sessionRules := err == nil && state.Recovery == nil
	noRead := func(string) ([]byte, error) { return nil, fs.ErrNotExist }
	held := func(group []catalystPatchFile) bool {
		input := catalystPatchInput(group)
		if hit, _ := constraints.SelfTamperViolation(in.Tool, input, in.Cwd, home, true, localcore.ProtectedRepoRulePath); hit {
			return true
		}
		if !sessionRules {
			return false
		}
		changes := constraints.ClassifyCall(in.Tool, input, in.Cwd, noRead, nil).ProtectionChanges()
		return len(constraints.CheckProtection(state, changes)) > 0
	}
	return protectedOrder(paths, catalystScanOrder(in.Cwd, files), held)
}

// catalystScanOrder is files with the sections that name a path outside cwd
// (absolute elsewhere, under ~, or climbing out with ..) first, each part in
// order.
func catalystScanOrder(cwd string, files []catalystPatchFile) []catalystPatchFile {
	outside := func(p string) bool {
		if strings.HasPrefix(p, "~") {
			return true
		}
		if filepath.IsAbs(p) {
			rel, err := filepath.Rel(filepath.Clean(cwd), filepath.Clean(p))
			return cwd == "" || err != nil || !filepath.IsLocal(rel)
		}
		return !filepath.IsLocal(p)
	}
	ordered := make([]catalystPatchFile, 0, len(files))
	for _, first := range []bool{true, false} {
		for _, f := range files {
			if slices.ContainsFunc(f.paths, outside) == first {
				ordered = append(ordered, f)
			}
		}
	}
	return ordered
}

// protectedOrder lists paths by the tier held gives their sections (files),
// in order within a tier. Sections are checked in chunks; a chunk held is
// halved until the sections held alone are found. A file named by several
// sections takes its most-held tier. The work is bounded (maxProtectedScan,
// maxProtectedSplit), and what the bound leaves unresolved is listed ahead
// of what a check cleared: a held group's files as possibly held, the
// sections never reached as unchecked, and counted so the subject says so.
func protectedOrder(paths []string, files []catalystPatchFile, held func([]catalystPatchFile) bool) ([]string, int) {
	tier := map[string]int{}
	mark := func(group []catalystPatchFile, t int) {
		for _, f := range group {
			for _, p := range f.paths {
				if cur, ok := tier[p]; !ok || t < cur {
					tier[p] = t
				}
			}
		}
	}
	split := maxProtectedSplit
	var resolve func(group []catalystPatchFile)
	resolve = func(group []catalystPatchFile) {
		if len(group) == 1 {
			mark(group, tierHeld)
			return
		}
		if split < len(group) {
			mark(group, tierHeldGroup)
			return
		}
		split -= len(group)
		mid := len(group) / 2
		left, right := held(group[:mid]), held(group[mid:])
		for _, half := range []struct {
			group []catalystPatchFile
			held  bool
		}{{group[:mid], left}, {group[mid:], right}} {
			if half.held {
				resolve(half.group)
			} else {
				mark(half.group, tierClean)
			}
		}
		// Held together and in neither half alone.
		if !left && !right {
			mark(group, tierHeldGroup)
		}
	}
	scanned := files[:min(len(files), maxProtectedScan)]
	for start := 0; start < len(scanned); start += protectedChunk {
		chunk := scanned[start:min(start+protectedChunk, len(scanned))]
		if held(chunk) {
			resolve(chunk)
		} else {
			mark(chunk, tierClean)
		}
	}
	mark(files[len(scanned):], tierUnchecked)
	ordered := make([]string, 0, len(paths))
	unchecked := 0
	for _, t := range []int{tierHeld, tierHeldGroup, tierUnchecked, tierClean} {
		for _, p := range paths {
			pt, ok := tier[p]
			if !ok {
				// A path field outside the patch: no section names it.
				pt = tierClean
			}
			if pt == t {
				ordered = append(ordered, p)
				if t == tierUnchecked {
					unchecked++
				}
			}
		}
	}
	return ordered, unchecked
}

// catalystShownPaths are paths as a subject shows them, redacted: relative
// to cwd when inside it, the home folder as ~ otherwise.
func catalystShownPaths(cwd string, paths []string) []string {
	home, _ := os.UserHomeDir()
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if cwd != "" && filepath.IsAbs(p) {
			if rel, err := filepath.Rel(filepath.Clean(cwd), filepath.Clean(p)); err == nil && filepath.IsLocal(rel) {
				p = rel
			}
		}
		if filepath.IsAbs(p) {
			p = check.StructuralPath(filepath.Clean(p), home)
		}
		out = append(out, subjectLine(p))
	}
	return out
}

// commonDir is the folder every path is in, "" when they share none.
func commonDir(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	within := func(p, dir string) bool {
		if dir == "." {
			return !filepath.IsAbs(p) && !strings.HasPrefix(p, "~") && p != ".." && !strings.HasPrefix(p, ".."+string(filepath.Separator))
		}
		return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
	}
	dir := filepath.Dir(paths[0])
	for _, p := range paths[1:] {
		for !within(filepath.Dir(p), dir) {
			parent := filepath.Dir(dir)
			if parent == dir {
				return ""
			}
			dir = parent
		}
	}
	// Climbing to the working directory can leave a path outside it.
	for _, p := range paths {
		if !within(filepath.Dir(p), dir) {
			return ""
		}
	}
	return dir
}

func countNoun(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// headRunes is s cut to its first n runes.
func headRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if runeLen(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// lastRunes is s cut to its last n runes.
func lastRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

// tailRunes is s cut to its last n runes behind a leading ellipsis: the end
// of a path names it best.
func tailRunes(s string, n int) string {
	if runeLen(s) <= n {
		return s
	}
	return "…" + lastRunes(s, n-1)
}

// lastBytes is s cut to its last n bytes at a character boundary.
func lastBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}
