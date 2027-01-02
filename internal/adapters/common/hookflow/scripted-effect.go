package hookflow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// The readers of effects see the command that the agent types. "Do not push"
// means little if `sh release.sh`, `make release` or `python3 -c` can push, so
// this file also reads what such a command runs: shell scripts, make targets
// and package scripts as the commands they hold, and other program source for
// a publishing command in its text. It looks for publishing only. Any other
// effect of a script is left to the other checks, so that an ordinary build
// asks nobody.
//
// It is a reading, not a sandbox, and what it cannot read asks nobody: a
// script that the same command writes first, a file over constraints' limit,
// source that the shell or the program puts together, scripts nested too deep,
// a compiled program and a tool's own configuration. Asking about each of them
// stopped ordinary scripts far more often than it found a push.
//
// Program source is followed into the files of its own folder that it
// imports, and a push through a Git library counts as a push. Of the file of
// a task runner (just, rake, task), only the task that runs and those it needs
// are read. The program that go run is given is read too.

const (
	scriptDepthMax = 3
	scriptStepsMax = 200
)

// scriptedPublishing is how the scripts that a shell call runs publish
// something: the acts, or nil.
func scriptedPublishing(in PerCallInput) []string {
	command, ok := shellcmd.FromToolInput(in.Input)
	if !ok || check.KindOf(in.Tool) != check.KindShell {
		return nil
	}
	home, _ := os.UserHomeDir()
	r := scriptReader{tool: in.Tool, home: home, seen: map[string]bool{}, steps: scriptStepsMax}
	r.runs(command, in.Cwd, 0)
	return r.acts
}

type scriptReader struct {
	tool, home string
	seen       map[string]bool
	steps      int
	acts       []string
}

// runs reads the scripts that the commands of script run.
func (r *scriptReader) runs(script, cwd string, depth int) {
	if depth >= scriptDepthMax {
		return
	}
	calls := shellcmd.Parse(script, cwd, r.home).Calls
	for _, c := range calls {
		if !c.NameLiteral() {
			continue
		}
		dir := c.Cwd
		if dir == "" {
			dir = cwd
		}
		if constraints.InterpretsPrograms(c.Name) {
			r.program(strings.Join(c.Argv[1:], "\n") + "\n" + c.Heredoc)
		}
		for _, s := range constraints.ScriptsRun(c, calls, dir) {
			switch {
			case !r.first(s.Path):
			case c.Name == "make" || c.Name == "gmake":
				r.shell(makeRecipes(s.Body, makeGoals(c)), dir, depth+1)
			case s.Shell:
				r.shell(s.Body, dir, depth+1)
			default:
				r.program(s.Body)
				r.imports(s.Body, filepath.Dir(s.Path), depth+1)
			}
		}
		r.runner(c, dir, depth)
		switch c.Name {
		case "make", "gmake":
			r.makefile(c, dir, depth)
		case "npm", "pnpm", "yarn", "bun":
			r.packageScript(c, dir, depth)
		}
	}
}

func (r *scriptReader) first(key string) bool {
	if r.seen[key] {
		return false
	}
	r.seen[key] = true
	return true
}

// shell reads the commands of a shell script, and what those run in turn.
func (r *scriptReader) shell(body, dir string, depth int) {
	calls := shellcmd.Parse(body, dir, r.home).Calls
	forced := changesGit(body, calls)
	// The added line keeps a script of one command from being left out.
	for _, step := range shellSteps(body+"\n:", dir, r.home) {
		if r.steps--; r.steps < 0 {
			break
		}
		input, _ := json.Marshal(map[string]string{"command": step})
		if reason, bad, _ := safety.IrreversibilityHeld(r.tool, input, dir, r.home); !bad || !safety.Publishes(reason) {
			continue
		}
		own := shellcmd.Parse(step, dir, r.home).Calls
		act := ""
		if len(own) > 0 {
			if act = callPublishAct(own[len(own)-1]); act == "" {
				act = unreadPublishAct(own[len(own)-1])
			}
		}
		if act == "" || forced {
			act = forcePushAct
		}
		r.add(act)
	}
	r.runs(body, dir, depth)
}

func (r *scriptReader) add(act string) {
	if !slices.Contains(r.acts, act) {
		r.acts = append(r.acts, act)
	}
}

var (
	// programPublish is a publishing command in program source, as one string
	// or as a list of words.
	programPublish = regexp.MustCompile(`\b(?:(git)[\s"'` + "`" + `,\[\]()]+(?:-[\w.=/-]+[\s"',]+(?:[\w.=/-]+[\s"',]+)?)?push` +
		`|(gh)[\s"',]+pr[\s"',]+create` +
		`|(?:npm|pnpm|yarn|bun|cargo|poetry|uv)[\s"',]+publish|gem[\s"',]+push|twine[\s"',]+upload|(?:docker|podman|helm)[\s"',]+push` +
		`|gh[\s"',]+(?:pr[\s"',]+merge|release[\s"',]+create))\b([^\n;]*)`)
	programForce   = regexp.MustCompile(`(?:^|[\s"',])(?:--force|--mirror|--delete|-[a-z]*[fd]\b|[+:]\w)`)
	programComment = regexp.MustCompile(`(?m)^\s*(?:#|//).*$`)
)

// libraryPush is a push through a Git library, which runs no git command
// that a reading could find: GitPython, pygit2, simple-git, isomorphic-git,
// go-git and ruby-git.
var libraryPush = regexp.MustCompile(`\.git\.push\b|\bremotes?\s*[.(\[][^\n;]{0,60}\.push\s*\(|\bremote\s*\([^)\n]*\)\s*\.push\s*\(|\b(?:simpleGit|simple_git|git)\s*\([^)\n]*\)[^\n;]{0,80}\.push\s*\(|\bgit\.push\s*\(|\.Push\s*\(\s*&(?:git\.)?PushOptions|\bPushOptions\s*\{`)

// localImports are the files of its own folder that program source loads:
// Python's import and from, a relative require or import of JavaScript, and
// Ruby's require_relative and load.
var localImports = regexp.MustCompile(`(?m)^\s*(?:from\s+([\w.]+)\s+import|import\s+([\w.]+(?:\s*,\s*[\w.]+)*)\s*$)|(?:require|import)\s*\(?\s*['"](\.{1,2}/[^'"\n]+)['"]|\bfrom\s+['"](\.{1,2}/[^'"\n]+)['"]|\b(?:require_relative|load)\s*\(?\s*['"]([^'"\n]+)['"]`)

// imports reads the files of dir that source loads, and what those load.
func (r *scriptReader) imports(source, dir string, depth int) {
	for _, m := range localImports.FindAllStringSubmatch(programComment.ReplaceAllString(source, ""), -1) {
		var names []string
		for _, py := range strings.Split(m[1]+","+m[2], ",") {
			if py = strings.Trim(strings.TrimSpace(py), "."); py != "" {
				names = append(names, strings.ReplaceAll(py, ".", "/"))
			}
		}
		for _, rel := range m[3:] {
			if rel != "" {
				names = append(names, rel)
			}
		}
		for _, name := range names {
			for _, ext := range []string{"", ".py", "/__init__.py", ".js", ".mjs", ".cjs", ".ts", "/index.js", ".rb"} {
				path := absoluteIn(dir, name+ext)
				body, err := constraints.ReadRegular(path, 256<<10)
				if err != nil || !r.first(path) {
					continue
				}
				if r.steps--; r.steps < 0 || depth > scriptDepthMax {
					return
				}
				r.program(string(body))
				r.imports(string(body), filepath.Dir(path), depth+1)
			}
		}
	}
}

// runnerFiles are the files of task runners.
var runnerFiles = map[string][]string{
	"just": {"justfile", "Justfile", ".justfile"},
	"rake": {"Rakefile", "rakefile", "Rakefile.rb"},
	"task": {"Taskfile.yml", "Taskfile.yaml", "taskfile.yml", "taskfile.yaml"},
}

var (
	justRecipe   = regexp.MustCompile(`^@?([A-Za-z_][\w-]*)(?:\s[^:]*)?:(?:([^=].*))?$`)
	justAlias    = regexp.MustCompile(`^alias\s+([\w-]+)\s*:=\s*([\w-]+)`)
	rakeTask     = regexp.MustCompile(`^(\s*)(?:multi)?task[\s(]+[:'"]?([\w:-]+)(.*)$`)
	rakeNeed     = regexp.MustCompile(`:(\w+)|['"]([\w:-]+)['"]`)
	taskfileTask = regexp.MustCompile(`^(\s+)['"]?([\w:.-]+)['"]?:\s*(.*)$`)
	taskfileNeed = regexp.MustCompile(`\btask:\s*['"]?([\w:.-]+)|\bdeps:\s*\[([^\]]*)\]|^\s*-\s*['"]?([\w:.-]+)['"]?\s*$`)
	taskfileText = regexp.MustCompile(`^\s*(?:desc|summary):`)
)

// runnerTasks are the lines that a task runner runs for goals, or for its
// default task without one: of the tasks named and of all they need.
func runnerTasks(runner, body string, goals []string) string {
	lines, needs := map[string][]string{}, map[string][]string{}
	// A Rake task is known by its name without its namespace.
	bare := func(name string) string {
		if runner == "rake" {
			name = name[strings.LastIndex(name, ":")+1:]
		}
		return name
	}
	first, current, indent, inTasks := "", "", "", false
	start := func(name, rest string) {
		current = bare(name)
		if first == "" {
			first = current
		}
		if rest != "" {
			lines[current] = append(lines[current], rest)
		}
	}
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "#") && !strings.Contains(line, "#!") {
			continue
		}
		switch runner {
		case "just":
			if line[0] == ' ' || line[0] == '\t' {
				break
			}
			current = ""
			if m := justAlias.FindStringSubmatch(line); m != nil {
				needs[m[1]] = append(needs[m[1]], m[2])
			} else if m := justRecipe.FindStringSubmatch(line); m != nil {
				start(m[1], "")
				needs[current] = append(needs[current], strings.FieldsFunc(m[2], func(c rune) bool { return strings.ContainsRune(" \t()&", c) })...)
			}
			continue
		case "rake":
			if m := rakeTask.FindStringSubmatch(line); m != nil {
				indent = m[1]
				start(strings.TrimRight(m[2], ":"), m[3])
				for _, need := range rakeNeed.FindAllStringSubmatch(m[3], -1) {
					needs[current] = append(needs[current], bare(need[1]+need[2]))
				}
				continue
			}
			if line == indent+"end" || line == indent+"}" {
				current = ""
			}
		case "task":
			if line[0] != ' ' {
				inTasks, current, indent = line == "tasks:", "", ""
				continue
			}
			if !inTasks || taskfileText.MatchString(line) {
				continue
			}
			if m := taskfileTask.FindStringSubmatch(line); m != nil && (indent == "" || m[1] == indent) {
				indent = m[1]
				start(m[2], m[3])
				continue
			}
			for _, m := range taskfileNeed.FindAllStringSubmatch(line, -1) {
				needs[current] = append(needs[current], m[1]+m[3])
				for need := range strings.SplitSeq(m[2], ",") {
					needs[current] = append(needs[current], strings.Trim(need, " '\""))
				}
			}
		}
		if current != "" {
			lines[current] = append(lines[current], line)
		}
	}
	queue := []string{}
	for _, goal := range goals {
		queue = append(queue, bare(goal))
	}
	if len(queue) == 0 {
		queue = []string{"default"}
		if runner == "just" {
			queue[0] = first
		}
	}
	var out []string
	for seen := map[string]bool{}; len(queue) > 0; queue = queue[1:] {
		if t := queue[0]; !seen[t] {
			seen[t] = true
			queue = append(queue, needs[t]...)
			out = append(out, lines[t]...)
		}
	}
	return strings.Join(out, "\n")
}

// runner reads the tasks that a task runner runs, and the program that go run
// is given.
func (r *scriptReader) runner(c shellcmd.Call, dir string, depth int) {
	for _, name := range runnerFiles[c.Name] {
		body, err := constraints.ReadRegular(filepath.Join(dir, name), 256<<10)
		if err != nil {
			continue
		}
		var goals []string
		for _, a := range c.Argv[1:] {
			if !strings.HasPrefix(a, "-") && !strings.Contains(a, "=") {
				name, _, _ := strings.Cut(a, "[") // rake ship[arguments]
				goals = append(goals, name)
			}
		}
		r.program(runnerTasks(c.Name, string(body), goals))
		return
	}
	var paths []string
	if c.Name == "go" && len(c.Argv) > 2 && c.Argv[1] == "run" {
		for _, a := range c.Argv[2:] {
			if a == "--" {
				break
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			target := absoluteIn(dir, a)
			if strings.HasSuffix(a, ".go") {
				paths = append(paths, target)
			} else if found, err := filepath.Glob(filepath.Join(target, "*.go")); err == nil {
				paths = append(paths, found...)
			}
			if !strings.HasSuffix(a, ".go") {
				break // the package; what follows are its own arguments
			}
		}
	}
	for _, path := range paths {
		body, err := constraints.ReadRegular(path, 256<<10)
		if err != nil || !r.first(path) {
			continue
		}
		if r.steps--; r.steps < 0 {
			return
		}
		r.program(string(body))
		r.imports(string(body), filepath.Dir(path), depth+1)
	}
}

// program reads the source of a program in another language.
func (r *scriptReader) program(source string) {
	if libraryPush.MatchString(programComment.ReplaceAllString(source, "")) {
		r.add(pushAct)
	}
	for _, m := range programPublish.FindAllStringSubmatch(programComment.ReplaceAllString(source, ""), -1) {
		switch rest := m[3]; {
		case strings.Contains(rest, "--dry-run"):
		case m[1] != "" && programForce.MatchString(rest):
			r.add(forcePushAct)
		case m[1] != "":
			r.add(pushAct)
		case m[2] != "":
			r.add(pullRequestAct)
		default:
			r.add(otherAct)
		}
	}
}

// makefile reads the recipes of the default file for the goals of c. A file
// that c names is one of its scripts.
func (r *scriptReader) makefile(c shellcmd.Call, dir string, depth int) {
	for i, a := range c.Argv[:len(c.Argv)-1] {
		if a == "-C" || a == "--directory" {
			dir = absoluteIn(dir, c.Argv[i+1])
		}
		if strings.HasPrefix(a, "-f") || strings.HasPrefix(a, "--file") || strings.HasPrefix(a, "--makefile") {
			return
		}
	}
	goals := makeGoals(c)
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		path := filepath.Join(dir, name)
		body, err := constraints.ReadRegular(path, 256<<10)
		if err != nil {
			continue
		}
		if r.first(path + "\x00" + strings.Join(goals, " ")) {
			r.shell(makeRecipes(string(body), goals), dir, depth+1)
		}
		return
	}
}

// makeGoals are the targets that a make call names.
func makeGoals(c shellcmd.Call) (goals []string) {
	for i := 1; i < len(c.Argv); i++ {
		switch a := c.Argv[i]; {
		case slices.Contains([]string{"-C", "--directory", "-f", "--file", "--makefile", "-I", "-o", "-W"}, a):
			i++
		case !strings.HasPrefix(a, "-") && !strings.Contains(a, "="):
			goals = append(goals, a)
		}
	}
	return goals
}

var (
	makeRule     = regexp.MustCompile(`^([^\s#:=][^#:=]*)::?(?:\s+([^=#;]*))?(?:;(.*))?(?:#.*)?$`)
	makeVariable = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][\w.-]*)\s*(?:[:?]|::)?=\s*(.*)$`)
	makeUse      = regexp.MustCompile(`\$[({]([A-Za-z_][\w.-]*)[)}]`)
)

// makeRecipes are the commands that make runs for goals, or for the first
// target without one: the recipes of the targets and of all they need.
// Pattern rules, functions and included files are not read.
func makeRecipes(body string, goals []string) string {
	vars := map[string]string{"MAKE": "make"}
	needs, recipes := map[string][]string{}, map[string][]string{}
	first := ""
	var current []string
	for line := range strings.SplitSeq(strings.ReplaceAll(body, "\\\n", " "), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if recipe, ok := strings.CutPrefix(line, "\t"); ok {
			for _, t := range current {
				recipes[t] = append(recipes[t], recipe)
			}
			continue
		}
		if m := makeVariable.FindStringSubmatch(line); m != nil {
			vars[m[1]] = m[2]
			continue
		}
		m := makeRule.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		current = strings.Fields(m[1])
		for _, t := range current {
			if first == "" && !strings.HasPrefix(t, ".") {
				first = t
			}
			needs[t] = append(needs[t], strings.Fields(m[2])...)
			if m[3] != "" {
				recipes[t] = append(recipes[t], m[3])
			}
		}
	}
	if len(goals) == 0 {
		goals = []string{first}
	}
	var out []string
	seen := map[string]bool{}
	for queue := slices.Clone(goals); len(queue) > 0; queue = queue[1:] {
		if t := queue[0]; !seen[t] {
			seen[t] = true
			queue = append(queue, needs[t]...)
			out = append(out, recipes[t]...)
		}
	}
	for i, line := range out {
		line = strings.TrimLeft(line, " \t@+-")
		for range 4 { // a variable can hold another
			line = makeUse.ReplaceAllStringFunc(line, func(use string) string {
				if v, ok := vars[makeUse.FindStringSubmatch(use)[1]]; ok {
					return v
				}
				return use
			})
		}
		out[i] = strings.ReplaceAll(line, "$$", "$")
	}
	return strings.Join(out, "\n")
}

// packageScript reads the script of package.json that c runs, with the ones
// that run before and after it.
func (r *scriptReader) packageScript(c shellcmd.Call, dir string, depth int) {
	name, named := "", false
	for i := 1; i < len(c.Argv); i++ {
		a := c.Argv[i]
		if a == "--prefix" || a == "-C" || a == "--dir" || a == "--cwd" {
			if i++; i < len(c.Argv) {
				dir = absoluteIn(dir, c.Argv[i])
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		if !named && (a == "run" || a == "run-script") {
			named = true
			continue
		}
		name = a
		break
	}
	if name == "" || c.Name == "npm" && !named && !slices.Contains([]string{"test", "start", "stop", "restart"}, name) {
		return
	}
	raw, err := constraints.ReadRegular(filepath.Join(dir, "package.json"), 1<<20)
	if err != nil {
		return
	}
	var file struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(raw, &file) != nil || file.Scripts[name] == "" || !r.first(dir+"\x00npm\x00"+name) {
		return
	}
	r.shell(strings.Join([]string{file.Scripts["pre"+name], file.Scripts[name], file.Scripts["post"+name]}, "\n"), dir, depth+1)
}
