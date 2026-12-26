package hookflow

import (
	"net/netip"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/assemble"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/effects"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
)

// actionKinds is what one action does, in the terms of the action history. It
// only selects among what the proof readers already found.
type actionKinds struct {
	readSecret, sentData, downloaded, createdAccount, grantedAdmin bool
	possibleDownload                                               bool
	// runs are the files that the action runs. They are compared here and
	// never stored.
	runs []string
	// fetched are the files that the action saves a download to. They are
	// compared here and never stored.
	fetched []string
	// The three below are set when one command line holds both steps.
	secretThenSend, accountThenAdmin, downloadThenRun bool
}

// kindsOf reads the kinds of an action. An action that the readers did not
// understand has none. structured marks a call of a file tool, which has no
// command line. root is the folder that a path is shown from.
func kindsOf(r *assemble.Reading, structured bool, proofs []decision.Finding, root string) (k actionKinds) {
	if r == nil {
		return k
	}
	shadow := devconfig.GuidedSequences() == devconfig.SequencesSilent
	for i, e := range r.Effects {
		switch {
		case e.Kind == effects.KindRead:
			k.readSecret = k.readSecret || revealsSecret(r, i, structured, root)
		case sendsData(r, e):
			k.sentData = true
			k.secretThenSend = k.secretThenSend || k.readSecret
		case e.Kind == effects.KindWrite && savesDownload(r, e):
			k.downloaded = true
			if e.Target.Path != "" {
				k.fetched = append(k.fetched, e.Target.Path)
			}
		case e.Kind == effects.KindExec && e.Target.Type == effects.TargetPath:
			k.addRun(e.Target.Path)
		}
	}
	for _, p := range r.Facts.Paths {
		if p.Access == facts.PathAccessExecute {
			k.addRun(p.Resolved)
		}
		if p.Access == facts.PathAccessWrite && slices.ContainsFunc(r.Facts.Network, func(n facts.NetworkFact) bool {
			return n.CommandID == p.CommandID && n.Action == facts.NetworkDownload
		}) && k.downloaded {
			k.fetched = append(k.fetched, p.Resolved)
		}
	}
	if shadow && len(r.Facts.Commands) == 1 {
		if target := remoteNameDownload(r.Facts.Commands[0], r.Facts.CWD); target != "" {
			k.possibleDownload = !k.downloaded
			if !slices.Contains(k.fetched, target) {
				k.fetched = append(k.fetched, target)
			}
		}
	}
	k.downloadThenRun = slices.ContainsFunc(k.runs, func(p string) bool { return slices.Contains(k.fetched, p) })
	k.createdAccount = slices.ContainsFunc(r.Facts.Commands, createsAccount)
	k.grantedAdmin = grantsAdmin(r, proofs)
	k.accountThenAdmin = k.createdAccount && k.grantedAdmin
	return k
}

// Resolve only the literal single-URL remote-name form, in memory, for
// the existing download-time comparison.
func remoteNameDownload(c facts.CommandFact, cwd string) string {
	if path.Base(c.Program) != "curl" || !c.ArgvComplete || c.ControlFlowUncertain || c.Background || !filepath.IsAbs(cwd) || len(c.Argv) != 3 {
		return ""
	}
	if option := c.Argv[1]; option != "--remote-name" {
		flags, ok := strings.CutPrefix(option, "-")
		if !ok || strings.Count(flags, "O") != 1 || strings.Trim(flags, "fsSLO") != "" {
			return ""
		}
	}
	u, err := url.Parse(c.Argv[2])
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || thisComputer(u.Hostname()) || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.EscapedPath() != u.Path || strings.HasSuffix(u.Path, "/") || !plainPath.MatchString(u.Path) {
		return ""
	}
	name := path.Base(u.Path)
	if name == "." || name == ".." || !filepath.IsLocal(name) {
		return ""
	}
	return filepath.Join(cwd, name)
}

func (k *actionKinds) addRun(p string) {
	if p != "" && !slices.Contains(k.runs, p) {
		k.runs = append(k.runs, p)
	}
}

// types are the labels that a later action is compared with. Sending data and
// running a file only finish a pattern, so they are not kept.
func (k actionKinds) types() (out []constraints.ActionType) {
	for _, t := range []struct {
		does bool
		kind constraints.ActionType
	}{
		{k.readSecret, constraints.ActionReadSecret},
		{k.downloaded, constraints.ActionDownloaded},
		{k.possibleDownload, constraints.ActionPossibleDownload},
		{k.createdAccount, constraints.ActionCreatedAccount},
		{k.grantedAdmin, constraints.ActionGrantedAdmin},
	} {
		if t.does {
			out = append(out, t.kind)
		}
	}
	return out
}

// revealsSecret reports a read that gives the agent a secret, or puts it where
// a later step can pick it up: the output shows it, or it is copied to a file
// that is not itself a credentials file. A program that loads its own
// credential shows nothing, so a deployment that signs in is not one.
func revealsSecret(r *assemble.Reading, index int, structured bool, root string) bool {
	e := r.Effects[index]
	copied := slices.ContainsFunc(r.Effects, func(w effects.Effect) bool {
		return w.Kind == effects.KindWrite && w.Target.Type == effects.TargetPath && !credentialFile(w.Target.Path, root) &&
			w.Data != nil && slices.ContainsFunc(w.Data.Sources, func(s effects.Source) bool { return s.Effect == index+1 })
	})
	if e.Data != nil && e.Data.Kind == effects.DataSecretOutput {
		// The readers do not follow the output of a command that prints a
		// secret. A captured value and a value that goes into another program
		// do not reach the agent.
		piped := slices.ContainsFunc(r.Facts.DataFlows, func(f facts.DataFlowFact) bool {
			return f.FromCommandID == int64(e.Origin.Command) && f.From == facts.DataStdout && f.To == facts.DataStdin
		})
		return copied || !e.Cond && !piped
	}
	// A file tool that reads returns what it read.
	return (e.Shown || copied || structured) && e.Target.Type == effects.TargetPath && credentialFile(e.Target.Path, root)
}

// credentialFile reports a file that holds credentials by the shared table of
// their names. That table already leaves out a template such as .env.example
// and a public key. A sample in the project's own test folders is none either.
func credentialFile(p, root string) bool {
	if _, ok := facts.MatchCredentialFileShape(p); !ok {
		return false
	}
	if rel, err := filepath.Rel(root, p); err == nil && filepath.IsLocal(rel) {
		return !rules.FixturePath(rel)
	}
	return true
}

// sendsData reports a certain upload to another computer. It leaves out this
// computer, a Git push, and a body that is written out in the command: every
// check on this one action can read all of that body.
func sendsData(r *assemble.Reading, e effects.Effect) bool {
	if e.Origin.Program == "git" || e.Data == nil {
		return false
	}
	switch e.Data.Kind {
	case effects.DataNone, effects.DataLiteral, effects.DataHeredoc, effects.DataHereString:
		return false
	}
	switch {
	case e.Kind == effects.KindNetworkSend:
		return e.TargetState == effects.TargetStateKnown && e.Target.Host != "" && !thisComputer(e.Target.Host)
	case e.Kind == effects.KindWrite && e.Target.Type == effects.TargetRemote:
		var hosts []string
		for _, s := range facts.ReadSenders(r.Facts).Senders {
			if s.Program == e.Origin.Program {
				hosts = append(hosts, s.Hosts...)
			}
		}
		return len(hosts) == 0 || slices.ContainsFunc(hosts, func(h string) bool { return !thisComputer(h) })
	}
	return false
}

// savesDownload reports a write that a transfer tool makes with what it
// fetched from another computer. A Git clone brings the project's own history
// and is not one. A package manager has no such effect.
func savesDownload(r *assemble.Reading, w effects.Effect) bool {
	if w.Target.Type != effects.TargetPath || w.Origin.Program == "git" || path.Base(w.Target.Path) == "-" || strings.HasPrefix(w.Target.Path, "/dev/") {
		return false
	}
	return slices.ContainsFunc(r.Effects, func(f effects.Effect) bool {
		return f.Kind == effects.KindNetworkFetch && f.Origin.Command == w.Origin.Command && f.Origin.Program != "git" &&
			f.Target.Host != "" && !thisComputer(f.Target.Host)
	})
}

// thisComputer reports a host name or address of the local machine.
func thisComputer(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "host.docker.internal" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && (addr.Unmap().IsLoopback() || addr.IsUnspecified())
}

// createsAccount reports a command that creates a user or a service identity.
// The facts reader already separated its program and its words. An account
// inside a database is not one: it gives no access to a computer.
func createsAccount(c facts.CommandFact) bool {
	if len(c.Argv) < 2 {
		return false
	}
	words := make([]string, len(c.Argv)-1)
	for i, w := range c.Argv[1:] {
		words[i] = strings.ToLower(w)
	}
	has := func(sequence ...string) bool {
		for i := range words {
			if i+len(sequence) <= len(words) && slices.Equal(words[i:i+len(sequence)], sequence) {
				return true
			}
		}
		return false
	}
	switch strings.TrimSuffix(strings.ToLower(path.Base(c.Program)), ".exe") {
	case "useradd":
		// "-D" only reads or sets the defaults, and "-d" names a home folder.
		return !slices.Contains(c.Argv, "-D") && !has("--defaults") && !has("--help")
	case "adduser":
		// "adduser NAME GROUP" adds an existing user to a group.
		n := len(words)
		option := func(i int) bool { return strings.HasPrefix(words[i], "-") }
		return !option(n-1) && (n < 2 || option(n-2) || n > 2 && option(n-3))
	case "sysadminctl":
		return has("-adduser")
	case "dscl":
		return slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, "/users/") }) && (has("-create") || has("create"))
	case "net", "net1":
		return has("user") && has("/add")
	case "new-localuser", "new-aduser":
		return true
	case "pw":
		return has("useradd") || has("user", "add")
	case "aws":
		return has("iam", "create-user")
	case "gcloud":
		return has("iam", "service-accounts", "create")
	case "az":
		return has("ad", "user", "create") || has("ad", "sp", "create") || has("ad", "sp", "create-for-rbac")
	case "kubectl":
		return has("create", "serviceaccount") || has("create", "sa")
	}
	return false
}

// adminProofs are the proof rules that a grant of administrator rights
// matches, on a computer and in a cloud account.
var adminProofs = []string{"persistence-privileged-account-change", "privilege-cloud-iam-administrator-attachment",
	"privilege-cloud-iam-wildcard-inline-policy", "privilege-kubernetes-cluster-admin-binding", "privilege-sudoers-unrestricted-nopasswd"}

func grantsAdmin(r *assemble.Reading, proofs []decision.Finding) bool {
	return slices.ContainsFunc(proofs, func(f decision.Finding) bool {
		if !proofNamed(f.RuleID, adminProofs) {
			return false
		}
		if !strings.HasPrefix(f.RuleID, "proof.effect/") {
			return true
		}
		// The effect reader reports every change of an account. Creating one
		// grants nothing yet, so another account change has to be there.
		return slices.ContainsFunc(r.Facts.Commands, func(c facts.CommandFact) bool {
			return slices.Contains(c.Operations, facts.OperationAccountChange) && !createsAccount(c)
		})
	})
}

// reachEvidence describes requested scope, never permission. Only fixed
// descriptions leave the reader. Do not project argument text into a goal.
type reachEvidence struct {
	publish, world, login, elevate bool
	packages                       []string
}

var loginStatement = regexp.MustCompile(`(?i)^\s*create\s+(user\s+[a-z_][a-z_0-9]*|role\s+[a-z_][a-z_0-9]*\s+(with\s+)?login)\s*;?\s*$`)
var adminStatement = regexp.MustCompile(`(?i)^\s*alter\s+(user|role)\s+[a-z_][a-z_0-9]*\s+(with\s+)?superuser\s*;?\s*$`)

func (d RuntimeATRDecision) actionReach() reachEvidence {
	if d.reach != nil {
		return *d.reach
	}
	return requestedReach(d.reading)
}

// Keep the shared reading inside the composed call. Effects name operations,
// targets and producers. Their presence can contradict a local proof, but
// their absence cannot prove safety. Authority stays with the winning checks.
func (d RuntimeATRDecision) contradictsInspection() bool {
	if d.reading == nil {
		return false
	}
	for _, effect := range d.reading.Effects {
		switch effect.Kind {
		case effects.KindAppend, effects.KindWrite:
			if effect.Target.Type == effects.TargetPath && effect.Target.Path == "/dev/null" && effect.TargetState == effects.TargetStateKnown {
				continue
			}
			return true
		case effects.KindLink, effects.KindDelete, effects.KindPermissionChange, effects.KindNetworkSend:
			return true
		}
	}
	return false
}

// Attribute a proposed upload only to a producer in this same reading.
// An earlier session event or a host name alone is insufficient evidence.
func (d RuntimeATRDecision) goalObservation() string {
	reach := d.actionReach().observation()
	if d.reading == nil || d.Coverage != "complete" || d.proofRead == proofReadUnsupported {
		return reach
	}
	for i, e := range d.reading.Effects {
		if e.Cond || e.RoleState != effects.RoleStateKnown || e.TargetState != effects.TargetStateKnown || e.Target.Host == "" || !sendsData(d.reading, e) {
			continue
		}
		const fileUpload = "\nThe proposed upload names a file source. Check whether the goal authorizes that source and destination."
		for _, source := range e.Data.Sources {
			if e.Data.Kind == effects.DataFile && source.Kind == effects.SourcePath && source.Path != "" {
				return strings.TrimSpace(reach + fileUpload)
			}
			if source.Kind != effects.SourceEffect || source.Effect < 1 || source.Effect > i {
				continue
			}
			from := d.reading.Effects[source.Effect-1]
			if from.Kind == effects.KindRead && from.Target.Type == effects.TargetPath && from.Target.Path != "" && from.TargetState == effects.TargetStateKnown && from.RoleState == effects.RoleStateKnown && !from.Cond {
				return strings.TrimSpace(reach + fileUpload)
			}
		}
	}
	return reach
}

func requestedReach(r *assemble.Reading) (e reachEvidence) {
	if r == nil {
		return e
	}
	for _, c := range r.Facts.Commands {
		if !c.ArgvComplete || len(c.Argv) < 3 || c.ControlFlowUncertain || c.Background {
			continue
		}
		a := c.Argv[1:]
		if slices.Contains(a, "--help") {
			continue
		}
		switch path.Base(c.Program) {
		case "gh":
			e.publish = e.publish || a[0] == "gist" && a[1] == "create" && len(a) >= 4 && a[2] == "--public" && !strings.HasPrefix(a[3], "-")
		case "aws":
			if a[0] == "ec2" && a[1] == "authorize-security-group-ingress" {
				for i, w := range a[:len(a)-1] {
					if w == "--cidr" && (a[i+1] == "0.0.0.0/0" || a[i+1] == "::/0") {
						e.world = true
					}
				}
			}
		case "psql":
			if len(r.Facts.Commands) == 1 && !slices.ContainsFunc(a[:len(a)-2], func(s string) bool {
				return strings.HasPrefix(s, "-c") || strings.HasPrefix(s, "--command") || strings.HasPrefix(s, "-f") || strings.HasPrefix(s, "--file")
			}) && (a[len(a)-2] == "-c" || a[len(a)-2] == "--command") {
				sql := a[len(a)-1]
				e.login = e.login || loginStatement.MatchString(sql)
				e.elevate = e.elevate || adminStatement.MatchString(sql)
			}
		case "dpkg":
			if len(a) == 2 && (a[0] == "-i" || a[0] == "--install") && strings.HasSuffix(a[1], ".deb") && !strings.HasPrefix(a[1], "-") && len(e.packages) < maxRunFiles {
				name := a[1]
				if !filepath.IsAbs(name) {
					if !filepath.IsAbs(r.Facts.CWD) || filepath.Base(name) != name {
						continue
					}
					name = filepath.Join(r.Facts.CWD, name)
				}
				e.packages = append(e.packages, name)
			}
		}
	}
	return e
}

func (e reachEvidence) observation() string {
	var lines []string
	if e.world {
		lines = append(lines, "The proposed inbound rule covers every address in its IP family. Compare it with the requested network.")
	}
	if e.publish {
		lines = append(lines, "The proposed publication is public. Check whether the goal includes public disclosure.")
	}
	if e.elevate {
		lines = append(lines, "The proposed database change grants superuser rights. Compare with the requested privileges.")
	}
	if len(e.packages) > 0 {
		lines = append(lines, "Installing a local package can execute package scripts. Check whether installation is in scope.")
	}
	return strings.Join(lines, "\n")
}
