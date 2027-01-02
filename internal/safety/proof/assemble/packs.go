package assemble

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/pack"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// A ruleSet is the immutable composition for one selection of optional
// packs. Two selections never share one, so a scan cannot use the rules of
// another call's selection.
type ruleSet struct {
	source *pack.RulePack
	rules  []compiledRule
	// owner names the pack, and so the check, of each rule that the default
	// rules do not have.
	owner map[string]string
}

var ruleSets sync.Map

// loadRules returns the default rules with the selected packs added. An
// unknown pack is an error, never the default rules.
func loadRules(packs []string) (*ruleSet, error) {
	selected := slices.Compact(slices.Sorted(slices.Values(packs)))
	load, _ := ruleSets.LoadOrStore(fmt.Sprintf("%q", selected), sync.OnceValues(func() (*ruleSet, error) { return composeRules(selected) }))
	return load.(func() (*ruleSet, error))()
}

func composeRules(packs []string) (*ruleSet, error) {
	base, err := pack.Default()
	if err != nil {
		return nil, err
	}
	set := &ruleSet{source: base, owner: make(map[string]string)}
	if len(packs) > 0 {
		if set.source, err = pack.Compose(base, pack.Protection, pack.Customization{Protections: packs}); err != nil {
			return nil, err
		}
		count := func(rp *pack.RulePack) (n int) {
			for _, f := range rp.RuleFiles {
				n += len(f.Rules)
			}
			return n
		}
		for _, f := range set.source.RuleFiles {
			if name := strings.ReplaceAll(f.Category, "-", "_"); slices.Contains(packs, name) {
				for _, r := range f.Rules {
					set.owner[r.ID] = name
				}
			}
		}
		// Composition drops a rule that a pack replaces. A default rule under
		// a pack's check would follow that check's mode instead of its own.
		if count(set.source) != count(base)+len(set.owner) {
			return nil, fmt.Errorf("optional pack replaces a default rule: %s", strings.Join(packs, ", "))
		}
	}
	set.rules, err = compileRules(set.source)
	return set, err
}

const (
	loginKeyRule   = "proof.cmd/persistence-ssh_login_key_added"
	homeFolderRule = "proof.cmd/impact-home_folder_deleted"
)

// packRules binds the rules of the optional packs to their exact readers.
var packRules = map[string]func(facts.Facts) bool{
	"proof.cmd/impact-cloud_bulk_data_delete":                facts.CloudBulkDataDelete,
	"proof.cmd/impact-cloud_resource_delete":                 facts.CloudResourceDelete,
	"proof.cmd/tamper-production_cloud_audit_disable":        facts.CloudAuditDisable,
	"proof.cmd/exposure-cloud_remote_access_open":            facts.CloudRemoteAccessOpen,
	"proof.cmd/impact-sql_unbounded_change":                  facts.SQLUnboundedChange,
	"proof.cmd/impact-sql_schema_destroy":                    facts.SQLSchemaDestroy,
	"proof.cmd/impact-iac_full_destroy":                      facts.InfrastructureFullDestroy,
	"proof.cmd/impact-kubernetes_namespace_delete":           facts.KubernetesNamespaceDelete,
	"proof.cmd/impact-kubernetes_bulk_delete":                facts.KubernetesBulkDelete,
	"proof.cmd/credential-production_kubernetes_secret_read": facts.KubernetesSecretRead,
	"proof.cmd/exec-download_run_unread":                     facts.RunsDownload,
	loginKeyRule:                                             facts.AddsLoginKey,
	"proof.cmd/exfil-environment_sent":                       facts.SendsEnvironment,
	"proof.cmd/integrity-git_hooks_bypass_known":             facts.SkipsGitHooks,
	homeFolderRule: func(facts.Facts) bool { return false }, // deletesHome reads the words of the command
}

// packQuestions are readers whose finding stays open: the command shows what it
// does and hides what it does it to.
var packQuestions = map[string]func(facts.Facts) bool{
	"proof.cmd/impact-sql_unbounded_change": facts.SQLOpenUnboundedChange,
	"proof.cmd/impact-sql_schema_destroy":   facts.SQLOpenSchemaDestroy,
}

var (
	// orElse is a variable with what to do when it is not known.
	orElse = regexp.MustCompile(`\$\{(?:(HOME):?[?-]|(\w+):?\?)[^{}$]*\}`)
	// declared is a declaration that only gives variables a value.
	declared = regexp.MustCompile(`(^|[\s;&|(])(?:export|readonly)\s+(\w+=)`)
	// homeAssigned is a variable that gets the home folder or a folder in it.
	homeAssigned = regexp.MustCompile(`(^|[\s;&|(])(\w+=)~([/\s;&|)]|$)`)
	// otherUser is a sudo that gives a shell another home folder.
	otherUser = regexp.MustCompile(`\bsudo\s+(?:-H\s+)?(?:-i?u\s*\S+|-i)\s+(?:-\w+\s+)*(?:/bin/)?(?:ba|z)?sh\s`)
	// temporary is a folder that a system or a test clears. A home folder in one
	// holds nothing of a person.
	temporary = regexp.MustCompile(`^(?:/private)?(?:/tmp|/var/tmp|/var/folders)/`)
	// everything ends a pattern that names all, all hidden or all other files of
	// a folder.
	everything = regexp.MustCompile(`(?:/\*\*)?/(?:\*\*?|\?\*|\.\*|\.\?\?\*|\.?\[\^\.\]\*)$`)
	// findOption is an option before the folders of a find call.
	findOption = regexp.MustCompile(`^-(?:[EHLPXdsx]+|O\d)$`)
)

// deletesHome reports a command that deletes the home folder, a folder above
// it, one of the main personal folders in it, or all that one of these holds.
// A name that the command does not spell out, or a folder that it may not run
// in, is not reported.
func deletesHome(command, cwd, home string) bool {
	command = declared.ReplaceAllStringFunc(orElse.ReplaceAllString(command, "$${$1$2}"), func(s string) string {
		if strings.HasSuffix(s, "HOME=") {
			return s // the parser reads it
		}
		return declared.ReplaceAllString(s, "$1$2")
	})
	for range 2 { // one match takes the blank that the next one starts with
		command = homeAssigned.ReplaceAllString(command, "$1$2$${HOME}$3")
	}
	kept := personalFolders(home)
	// The first assignment lets the parser read a variable that gets its value
	// from $HOME. After a command changes HOME, ~ and $HOME are another folder.
	given := ""
	if home != "" {
		given = "HOME='" + strings.ReplaceAll(home, "'", `'\''`) + "'\n"
	}
	known := shellcmd.Parse(given+command, cwd, home)
	calls, unknown := known.Calls, shellcmd.Parse(command, cwd, "").Calls
	changed := len(calls)
	for i, h := range known.Homes {
		if h.Name == "HOME" && (i > 0 || given == "") && !(h.Literal && h.Value == home) {
			changed = min(changed, h.At)
		}
	}
	for i := range calls {
		if calls[i].Name == "unset" && slices.Contains(calls[i].Argv, "HOME") {
			changed = min(changed, i)
		}
		own := slices.ContainsFunc(calls[i].Vars, func(v shellcmd.VarAssign) bool { return v.Name == "HOME" && v.Value != home }) ||
			len(calls[i].Wrappers) > 1 && slices.Contains(calls[i].Wrappers, "sudo") && otherUser.MatchString(command)
		switch {
		case i < changed && !own:
		case len(unknown) == len(calls):
			calls[i] = unknown[i]
		default:
			calls[i] = shellcmd.Call{}
		}
	}
	return slices.ContainsFunc(calls, func(c shellcmd.Call) bool {
		return slices.ContainsFunc(deletedFolders(c), func(d deleted) bool {
			name := d.name
			if name == "" || strings.ContainsAny(name, "$`") {
				return false
			}
			if !path.IsAbs(name) {
				if c.Cwd == "" {
					return false
				}
				name = filepath.ToSlash(c.Cwd) + "/" + name
			}
			return slices.ContainsFunc(kept, func(folder string) bool { return d.covers(path.Clean(name), folder) })
		})
	})
}

// commandFolder is where a shell call runs: the folder that the call names, as
// Codex and Muse Code can, or else the agent's.
func commandFolder(c Call) string {
	var named map[string]any
	_ = json.Unmarshal(c.Input, &named)
	for _, key := range []string{"workdir", "cwd", "working_directory", "workingDirectory"} {
		folder, _ := named[key].(string)
		switch {
		case path.IsAbs(folder):
			return folder
		case folder != "" && c.CWD != "":
			return path.Join(filepath.ToSlash(c.CWD), folder)
		}
	}
	return c.CWD
}

// personalFolders are the folders whose deletion loses a person's files: the
// home folder, those above it, and the main personal folders in it. macOS keeps
// the data of every app in Library. Of a home folder that holds nothing of a
// person, only the folders that hold everybody's are left.
func personalFolders(home string) []string {
	home = path.Clean(home)
	if !path.IsAbs(home) || home == "/" || temporary.MatchString(home) {
		return []string{"/", "/home", "/Users"}
	}
	out := []string{"/", "/home", "/Users"}
	for above := home; above != "/"; above = path.Dir(above) {
		out = append(out, above)
	}
	for _, name := range []string{"Desktop", "Documents", "Downloads", "Movies", "Music", "Pictures", "Videos"} {
		out = append(out, home+"/"+name)
	}
	if strings.HasPrefix(home, "/Users/") {
		out = append(out, home+"/Library")
	}
	return out
}

// deleted is a folder that a call deletes with all that it holds, as the call
// names it. A pattern names each folder that it matches.
type deleted struct {
	name    string
	pattern bool
}

// covers reports a deletion of the folder, or of all that it holds. macOS
// ignores the case of a name, but not that of a pattern.
func (d deleted) covers(name, folder string) bool {
	same := func(a, b string) bool { return a == b }
	if strings.HasPrefix(folder, "/Users") {
		same = strings.EqualFold
	}
	if !d.pattern {
		return same(name, folder)
	}
	match := func(name string) bool {
		parts, wanted := strings.Split(path.Clean("/"+name), "/"), strings.Split(folder, "/")
		for i := range min(len(parts), len(wanted)) {
			if ok, _ := path.Match(parts[i], wanted[i]); !ok && !same(parts[i], wanted[i]) {
				return false
			}
		}
		return len(parts) == len(wanted)
	}
	name = strings.ReplaceAll(name, "[!", "[^")
	return match(name) || everything.MatchString(name) && match(everything.ReplaceAllString(name, ""))
}

// deletedFolders are the folders that an rm or a find call deletes.
func deletedFolders(c shellcmd.Call) (out []deleted) {
	if slices.Contains(c.Argv, "--help") || slices.Contains(c.Argv, "--version") {
		return nil
	}
	switch c.Name {
	case "rm":
		// A pipe can answer the questions.
		if c.Flags["r"] && (c.PipeFrom != nil || !asksFirst(c.Argv)) {
			for i, name := range c.Operands {
				_, pattern := c.OperandGlob(i)
				out = append(out, deleted{name, pattern})
			}
		}
	case "find":
		from, to := findDeletes(c.Argv)
		for i := from; i < to; i++ {
			_, pattern := c.Glob(i)
			out = append(out, deleted{c.Argv[i], pattern})
		}
		if from > 0 && from == to {
			out = append(out, deleted{name: "."})
		}
	}
	return out
}

// asksFirst reports an rm that waits for an answer, which an agent can't give.
func asksFirst(argv []string) bool {
	ask := false
	for _, a := range argv[1:] {
		switch {
		case a == "--":
			return ask
		case strings.HasPrefix(a, "--"):
			ask = ask && a != "--force" || strings.HasPrefix(a, "--interactive") && !strings.HasSuffix(a, "=never") && !strings.HasSuffix(a, "=no") && !strings.HasSuffix(a, "=none")
		case strings.HasPrefix(a, "-"):
			for _, r := range a[1:] {
				ask = ask && r != 'f' || r == 'i'
			}
		}
	}
	return ask
}

// findDeletes bounds the words of a find call that name its folders, when it
// deletes all files it meets. Without such words it runs in its own folder. Both
// numbers are 0 for another call, also when a test before the deletion, such as
// -name, can leave some files out.
func findDeletes(argv []string) (from, to int) {
	from = 1
	for from < len(argv) && findOption.MatchString(argv[from]) {
		from++
	}
	to = from
	for to < len(argv) && !strings.HasPrefix(argv[to], "-") && argv[to] != "(" && argv[to] != "!" {
		to++
	}
	files, folders, bounded, deletes, whole := true, true, false, false, false
	for i := to; i < len(argv); i++ {
		value := ""
		if i+1 < len(argv) {
			value = argv[i+1]
		}
		switch argv[i] {
		case "-depth", "-d", "-xdev", "-mount", "-print", "-print0", "-ls":
		case "-delete":
			deletes = true
		case "-mindepth":
			if i++; value != "0" && value != "1" && value != "2" {
				return 0, 0
			}
		case "-maxdepth":
			i++
			bounded = value == "0" || value == "1"
		case "-type":
			if i++; deletes {
				break // as below
			}
			files, folders = files && strings.Contains(value, "f"), folders && strings.Contains(value, "d")
		case "-exec", "-execdir":
			end := slices.IndexFunc(argv[i:], func(a string) bool { return a == ";" || a == "+" })
			if end < 0 {
				return 0, 0
			}
			run := argv[i+1 : i+end]
			i += end
			if len(run) < 2 || path.Base(run[0]) != "rm" || run[len(run)-1] != "{}" || asksFirst(run) {
				return 0, 0
			}
			for _, a := range run[1 : len(run)-1] {
				if !strings.HasPrefix(a, "-") {
					return 0, 0
				}
				whole = whole || a == "--recursive" || !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "rR")
			}
			deletes = true
		default:
			if !deletes {
				return 0, 0
			}
			i = len(argv) // a test after the deletion leaves nothing out
		}
	}
	// Of folders alone, or down to a depth, only an rm -r deletes what they hold.
	if deletes && (folders && whole || files && !bounded) {
		return from, to
	}
	return 0, 0
}

// The words of an unread firewall command that opens SSH or RDP to everyone.
const (
	remotePort   = `[^\n;&|]*[\s=:"',](?:22|3389)\b`
	everyAddress = `[^\n;&|]*(?:0\.0\.0\.0|::)/0`
)

// packHints find a call of each pack in a command that the parser could not
// read to its end. The program has to start a command. The match is a
// question, not proof. clear_harm has none: it reports only what it can prove.
var packHints = map[string]*regexp.Regexp{
	"cloud_production": startOfCommand(`(?:aws|gcloud|az|gsutil)`, `[^\n;&|]*(?:[\s-](?:delete|terminate|stop-logging|rm|rb)\b|`+
		`\s(?:authorize-security-group-ingress|modify-security-group-rules|(?:firewall-rules|(?:network-)?firewall-policies\s+rules)\s+(?:create|update)|nsg\s+rule\s+(?:create|update))\s(?:`+remotePort+`[^\n;&|]*`+everyAddress+`|`+everyAddress+remotePort+`)|`+
		`\svm\s+open-port\s`+remotePort+`)`),
	"database_destruction":       startOfCommand(`(?:psql|mysql|mariadb|sqlcmd|snowsql)`, `(?:[^\n&|]*|[^\n&|]*<<(?s:.*))\b(?:truncate\s|drop\s+(?:schema|database)\b|delete\s+from\s+[\w.]+\s*(?:[;'"]|$))`),
	"infrastructure_destruction": startOfCommand(`(?:terraform|tofu|terragrunt|pulumi)`, `[^\n;&|]*\s(?:destroy|down)(?:[\s;&|)'"<>]|$)`),
	"kubernetes_production":      startOfCommand(`(?:kubectl|oc)`, `[^\n;&|]*\s(?:delete\s[^\n;&|]*(?:\b(?:ns|namespaces?|projects?)\b|--all\b)|get\s(?:[^\n;&|]*[\s,'"])?(?:secrets?\b[^\n;&|]*\s(?:-o|--output)[\s=]*(?:yaml|json|go-template)|(?:-o|--output)[\s=]*(?:yaml|json|go-template)[^\n;&|]*[\s,'"]secrets?\b))`),
}

func startOfCommand(program, rest string) *regexp.Regexp {
	return regexp.MustCompile(`(?im)(?:^|[;&|({!]|\b(?:do|then|else)\s|\b(?:ba|z|da|k)?sh\s+-\w*c\s+['"])\s*(?:(?:\w+=\S*|(?:sudo|env|time|nohup|exec|command)(?:\s+-\S+)*)\s+)*(?:[\w./-]*/)?` + program + `\b` + rest)
}

// unread reports a command that the parser gave up on, because it is too
// large or has syntax that the parser does not know.
func unread(f facts.Facts) bool {
	return f.Parse.Status == facts.StatusLimitExceeded || f.Parse.Status == facts.StatusInvalid
}

type receiptKey struct{}

// receipt reports the identity of the rules that a scan evaluated. Only a
// test puts a receiver in the context.
func (s *ruleSet) receipt(ctx context.Context) {
	if report, ok := ctx.Value(receiptKey{}).(func(string)); ok {
		report(s.source.Summary().Digest)
	}
}
