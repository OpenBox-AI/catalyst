package shellcmd

import "strings"

// flagTable canonicalises one command's flags: short letters and long names
// map to one canonical name, and the table says which names consume a value.
type flagTable struct {
	short map[byte]string
	long  map[string]string
	takes map[string]bool
	// attached names a short flag whose optional value may only be attached
	// (`sed -i.bak`): the rest of the word is its value, never more flags.
	attached map[string]bool
	// modeOperands: a dash word holding a letter the table does not know is an
	// operand (`chmod -x file`, `chmod -R go-w dir`).
	modeOperands bool
	// operandsLast: the program reads no option after its first operand (BSD
	// getopt), so every later word is an operand.
	operandsLast bool
	// abbrev: the program takes a unique prefix of a long option for the
	// option (GNU getopt_long, git, Python's optparse and argparse).
	abbrev bool
}

// newTable builds a table from three space-separated lists: short letters
// ("r R=r f" maps R to r), long names ("recursive=r force") and the canonical
// names that take a value.
func newTable(short, long, takes string) *flagTable {
	t := &flagTable{short: map[byte]string{}, long: map[string]string{}, takes: map[string]bool{}, attached: map[string]bool{}}
	for _, f := range strings.Fields(short) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			v = k
		}
		t.short[k[0]] = v
	}
	for _, f := range strings.Fields(long) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			v = k
		}
		t.long[k] = v
	}
	for _, f := range strings.Fields(takes) {
		t.takes[f] = true
	}
	return t
}

// longName is the canonical name a long option spells: the exact name, or,
// for a program that takes abbreviations, a prefix of the table's long names
// that leaves one canonical name, as GNU getopt_long and git read it (--recur
// is --recursive). An ambiguous or unknown name is not one: ok is false.
func (t *flagTable) longName(name string) (canon string, ok bool) {
	if c, exact := t.long[name]; exact {
		return c, true
	}
	if name == "" || !t.abbrev {
		return "", false
	}
	for k, c := range t.long {
		if !strings.HasPrefix(k, name) {
			continue
		}
		if canon != "" && canon != c {
			return "", false
		}
		canon = c
	}
	return canon, canon != ""
}

func (t *flagTable) withAttached(names ...string) *flagTable {
	for _, n := range names {
		t.attached[n] = true
	}
	return t
}

func (t *flagTable) withModeOperands() *flagTable {
	t.modeOperands = true
	return t
}

func (t *flagTable) withOperandsLast() *flagTable {
	t.operandsLast = true
	return t
}

func (t *flagTable) withAbbrev() *flagTable {
	t.abbrev = true
	return t
}

// abbreviatingPrograms read their long options with GNU getopt_long or
// Python's optparse, which take a unique prefix for the option; git's
// option parser does too. Every other program's
// parser (curl, npm's and uv's, a Rust or Go CLI) takes a long option only
// in full, so a prefix is an unknown flag there.
var abbreviatingPrograms = []string{"rm", "rmdir", "chmod", "chown", "cp", "mv", "install", "ln", "truncate", "mkdir", "touch", "tee", "sed", "wget", "pip"}

func init() {
	for _, name := range abbreviatingPrograms {
		tables[name].withAbbrev()
	}
	gitGlobal.withAbbrev()
	for _, t := range gitSub {
		t.withAbbrev()
	}
}

var pipTable = newTable("r=requirement c=constraint e=editable i=index-url t=target U=upgrade q v f=find-links",
	"requirement constraint editable index-url extra-index-url target prefix find-links trusted-host python-version platform root user upgrade=U no-deps pre force-reinstall no-cache-dir break-system-packages quiet=q verbose=v",
	"requirement constraint editable index-url extra-index-url target prefix find-links trusted-host python-version platform root")

var shellTable = newTable("c s l i e x u v n f h m p E B C H P T k t a b o O", "login=l norc noprofile rcfile init-file posix", "o O rcfile init-file")

// tables are the commands whose flags are canonicalised. Every other command
// keeps its flags verbatim.
var tables = map[string]*flagTable{
	"rm":    newTable("r R=r f i I v d", "recursive=r force=f interactive=i verbose=v dir=d one-file-system no-preserve-root preserve-root", ""),
	"rmdir": newTable("p v", "parents=p verbose=v", ""),
	"chmod": newTable("R=r f v h H L P", "recursive=r silent=f quiet=f verbose=v reference", "reference").withModeOperands(),
	"chown": newTable("R=r f v h H L P", "recursive=r silent=f quiet=f verbose=v reference", "reference"),
	"cp": newTable("r R=r a f i n p v L P H l s u x t T",
		"recursive=r archive=a force=f interactive=i no-clobber=n verbose=v target-directory=t no-target-directory=T link=l symbolic-link=s update=u preserve parents", "t"),
	"mv":       newTable("f i n v t T u", "force=f interactive=i no-clobber=n verbose=v target-directory=t no-target-directory=T update=u", "t"),
	"install":  newTable("m o g t d D c b C v s p", "mode=m owner=o group=g target-directory=t directory=d verbose=v", "m o g t"),
	"ln":       newTable("s f n v t T i b L P r", "symbolic=s force=f no-dereference=n verbose=v target-directory=t relative=r", "t"),
	"truncate": newTable("s r c o", "size=s reference=r no-create=c io-blocks=o", "s r"),
	"mkdir":    newTable("p v m", "parents=p verbose=v mode=m", "m"),
	"touch":    newTable("a m c h t d r f", "date=d reference=r time no-create=c", "t d r time"),
	"tee":      newTable("a i p", "append=a ignore-interrupts=i", ""),
	"sed": newTable("i I=i e f E r n s u z l a b", "in-place=i expression=e file=f regexp-extended=E quiet=n silent=n separate=s null-data=z zero-terminated=z unbuffered=u line-length=l binary=b posix debug sandbox follow-symlinks", "e f l").
		withAttached("i"),
	"curl": newTable("F=form d=data T=upload-file o=output H=header X=request u=user A=user-agent e=referer b=cookie c=cookie-jar x=proxy w=write-out m=max-time K=config E=cert r=range Y=speed-limit y=speed-time z=time-cond C=continue-at Q=quote U=proxy-user t=telnet-option s=silent S=show-error L=location f=fail k=insecure v=verbose O=remote-name I=head i=include G=get N=no-buffer g=globoff q j J R B l n p M V h a 0 1 2 3 4 6",
		"form form-string data data-binary data-raw data-urlencode data-ascii json upload-file output header request user user-agent referer cookie cookie-jar proxy noproxy url write-out max-time config cert key cacert range connect-timeout retry retry-delay retry-max-time resolve connect-to output-dir unix-socket interface limit-rate max-filesize oauth2-bearer proxy-user continue-at quote telnet-option speed-limit speed-time time-cond silent show-error location fail insecure verbose remote-name head include get no-buffer globoff compressed",
		"form form-string data data-binary data-raw data-urlencode data-ascii json upload-file output header request user user-agent referer cookie cookie-jar proxy noproxy url write-out max-time config cert key cacert range connect-timeout retry retry-delay retry-max-time resolve connect-to output-dir unix-socket interface limit-rate max-filesize oauth2-bearer proxy-user continue-at quote telnet-option speed-limit speed-time time-cond"),
	"wget": newTable("O=output-document o=output-file q=quiet v=verbose c=continue N=timestamping P=directory-prefix U=user-agent i=input-file b=background r=recursive l=level e=execute t=tries T=timeout w=wait",
		"post-file post-data body-file body-data method header user password output-document output-file directory-prefix user-agent input-file quiet verbose continue timeout tries wait execute level no-check-certificate recursive",
		"post-file post-data body-file body-data method header user password output-document output-file directory-prefix user-agent input-file timeout tries wait execute level"),
	"security":  newTable("a s l c C D j r t T k w g i v d p P G", "", "a s l c C D j r t T k G"),
	"launchctl": newTable("w F S D", "", "S D"),
	"npm": newTable("D=save-dev S=save g=global E=save-exact O=save-optional P=save-prod w=workspace y=yes f=force",
		"save-dev save save-prod save-optional save-exact global workspace prefix registry tag cache before omit include legacy-peer-deps force yes package",
		"workspace prefix registry tag cache before omit include package"),
	"pnpm": newTable("D=save-dev P=save-prod O=save-optional E=save-exact g=global w=workspace-root C=dir r=recursive F=filter",
		"save-dev save-prod save-optional save-exact global workspace-root dir recursive filter registry", "dir filter registry"),
	"yarn":   newTable("D=dev P=peer O=optional E=exact T=tilde W=ignore-workspace-root-check", "dev peer optional exact tilde cwd registry", "cwd registry"),
	"bun":    newTable("d=dev D=dev g=global E=exact y=yarn p=production", "dev global exact optional production registry cwd", "registry cwd"),
	"pip":    pipTable,
	"pip3":   pipTable,
	"uv":     newTable("r=requirements p=python q v", "dev group optional index default-index extra-index-url requirements editable python package directory project", "group optional index default-index extra-index-url requirements python package directory project"),
	"pipx":   newTable("", "python pip-args index-url suffix include-deps force spec", "python pip-args index-url suffix spec"),
	"uvx":    newTable("p=python w=with", "from with python", "from with python"),
	"npx":    newTable("p=package y=yes c=call", "package yes call", "package call"),
	"bunx":   newTable("p=package", "package", "package"),
	"python": newTable("c m W X u B E I O q s S v b d i x h V", "", "c m W X"),
	"node":   newTable("e=eval p=print r=require i v h c", "eval print require import input-type check interactive", "eval print require import input-type"),
	"perl":   newTable("e E n p l w M I a s T t W X c x i v", "", "e E M I").withAttached("i"),
	"ruby":   newTable("e r I n p w W c d v l a s x", "", "e r I"),
	"sh":     shellTable, "bash": shellTable, "zsh": shellTable, "dash": shellTable, "ksh": shellTable,
	"nc":    newTable("l p=port s w=timeout U u v z n k 4 6 N q", "", "port s timeout q"),
	"scp":   newTable("r=recursive P=port i=identity o=option F=config p q v C 3 4 6 B l=limit S c J", "", "port identity option config limit S c J"),
	"rsync": newTable("a r v z n P e=rsh u h", "archive=a recursive=r verbose=v compress=z dry-run=n rsh=e delete exclude include exclude-from include-from", "rsh exclude include exclude-from include-from"),
}

// interpreter names whose own name, after a version suffix, matches.
func baseInterpreter(name string) string {
	switch {
	case name == "python" || strings.HasPrefix(name, "python3") || strings.HasPrefix(name, "python2"):
		return "python"
	case name == "node" || name == "nodejs":
		return "node"
	case name == "perl" || strings.HasPrefix(name, "perl5"):
		return "perl"
	case name == "ruby" || strings.HasPrefix(name, "ruby") && name[4] >= '0' && name[4] <= '9':
		return "ruby"
	}
	return ""
}

func isShell(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh":
		return true
	}
	return false
}

func tableFor(name string) *flagTable {
	if t, ok := tables[name]; ok {
		return t
	}
	if b := baseInterpreter(name); b != "" {
		return tables[b]
	}
	if strings.HasPrefix(name, "pip3") {
		return pipTable
	}
	return nil
}

// flagResult is what parseFlags returns: canonical flags, their values,
// operands and which argv indexes each came from.
type flagResult struct {
	flags      map[string]bool
	flagArgs   map[string][]string
	flagArgIdx map[string][]int
	operands   []string
	opIdx      []int
}

func (r *flagResult) addFlag(name string) {
	if r.flags == nil {
		r.flags = map[string]bool{}
	}
	r.flags[name] = true
}

func (r *flagResult) addArg(name, val string, idx int) {
	if r.flagArgs == nil {
		r.flagArgs, r.flagArgIdx = map[string][]string{}, map[string][]int{}
	}
	r.flagArgs[name] = append(r.flagArgs[name], val)
	r.flagArgIdx[name] = append(r.flagArgIdx[name], idx)
}

func (r *flagResult) addOperand(val string, idx int) {
	r.operands = append(r.operands, val)
	r.opIdx = append(r.opIdx, idx)
}

// parseFlags reads words (argv after the command name; base is the argv index
// of words[0]) with table t. A nil table keeps flags verbatim. A non-literal
// word is always an operand: nothing can say it is a flag.
func parseFlags(t *flagTable, words []string, lit []bool, base int, into *flagResult) {
	endFlags := false
	for i := 0; i < len(words); i++ {
		w := words[i]
		idx := base + i
		if !lit[i] || endFlags || w == "-" || !strings.HasPrefix(w, "-") {
			into.addOperand(w, idx)
			endFlags = endFlags || t != nil && t.operandsLast
			continue
		}
		if w == "--" {
			into.addFlag("--")
			endFlags = true
			continue
		}
		if t == nil {
			into.addFlag(w)
			continue
		}
		if strings.HasPrefix(w, "--") {
			name, val, hasVal := strings.Cut(w[2:], "=")
			canon, known := t.longName(name)
			if !known {
				canon = name
			}
			into.addFlag(canon)
			switch {
			case hasVal:
				into.addArg(canon, val, idx)
			case t.takes[canon] && i+1 < len(words):
				into.addArg(canon, words[i+1], idx+1)
				i++
			}
			continue
		}
		if t.modeOperands && hasUnknownShort(t, w[1:]) {
			into.addOperand(w, idx)
			continue
		}
		for j := 1; j < len(w); j++ {
			canon := t.short[w[j]]
			if canon == "" {
				canon = string(w[j])
			}
			into.addFlag(canon)
			if t.attached[canon] {
				if j+1 < len(w) {
					into.addArg(canon, w[j+1:], idx)
				}
				break
			}
			if t.takes[canon] {
				if j+1 < len(w) {
					into.addArg(canon, w[j+1:], idx)
				} else if i+1 < len(words) {
					into.addArg(canon, words[i+1], idx+1)
					i++
				}
				break
			}
		}
	}
}

func hasUnknownShort(t *flagTable, letters string) bool {
	for i := 0; i < len(letters); i++ {
		if _, ok := t.short[letters[i]]; !ok {
			return true
		}
	}
	return false
}

// git: global options before the subcommand, then one table per subcommand.
var (
	gitOutputTable = newTable("", "output", "output")
	gitGlobal      = newTable("C c p=paginate P=no-pager", "git-dir work-tree namespace exec-path no-pager paginate bare super-prefix config-env", "C c git-dir work-tree namespace super-prefix config-env")
	gitSub         = map[string]*flagTable{
		"push": newTable("f=force u=set-upstream d=delete n=dry-run q v o=push-option",
			"force force-with-lease force-if-includes set-upstream delete dry-run all mirror tags follow-tags no-verify push-option repo atomic prune quiet verbose", "push-option repo"),
		"reset":    newTable("q p=patch N", "hard soft mixed keep merge quiet patch", ""),
		"clean":    newTable("f=force d x X n=dry-run i q e=exclude", "force dry-run interactive quiet exclude", "exclude"),
		"checkout": newTable("b B f=force q p m t l", "force quiet patch merge track ours theirs orphan detach overlay no-overlay pathspec-from-file pathspec-file-nul", "b B orphan pathspec-from-file"),
		"switch":   newTable("c C f=force d=detach t", "create force-create force discard-changes detach track", "c C create force-create"),
		"restore":  newTable("s=source S=staged W=worktree p q", "source staged worktree patch quiet ours theirs pathspec-from-file pathspec-file-nul", "source pathspec-from-file"),
		"stash":    newTable("u=include-untracked a=all k=keep-index p=patch q m=message S=staged", "include-untracked all keep-index patch quiet message staged pathspec-from-file pathspec-file-nul", "message pathspec-from-file"),
		"branch":   newTable("D d=delete f=force m=move M c=copy C r=remotes a=all l=list v q u t", "delete force move copy remotes all list verbose quiet set-upstream-to track", "u set-upstream-to"),
		"commit":   newTable("m=message F=file a am C c q v s n", "message file all amend author date quiet verbose signoff no-verify reuse-message reedit-message fixup squash", "message file author date C c reuse-message reedit-message fixup squash"),
		"rm":       newTable("r f n q", "cached force recursive dry-run quiet", ""),
		"mv":       newTable("f n k v", "force dry-run verbose", ""),
		"apply":    newTable("R=reverse v 3 p", "reverse verbose index cached check directory exclude include", "p directory exclude include"),
		"clone":    newTable("b=branch o=origin c=config q v n", "branch origin config depth single-branch recursive recurse-submodules quiet verbose", "branch origin config depth"),
		"config":   newTable("f=file l=list e=edit", "file global system local list edit get unset add", "file"),
		// log, diff and show print, unless --output names a file to write.
		"log":  gitOutputTable,
		"diff": gitOutputTable,
		"show": gitOutputTable,
	}
)
