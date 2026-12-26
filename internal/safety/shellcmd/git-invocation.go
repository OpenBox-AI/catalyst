package shellcmd

import (
	"regexp"
	"strings"
)

// GitPlan separates effects from permission. The original verb and arguments
// are retained for target resolution. Unknown options still require a
// verb-specific proof. A global override cannot establish a direct checkout.
type GitPlan struct {
	Verb              string
	Directories       []string
	Arguments         []string
	Literal, Metadata bool
	// Possible changes. False is not a certificate of read-only behavior.
	Index, Worktree, Refs                  bool
	ReadsIndex, ReadsWorktree              bool
	Network, Helper, Output, ExternalInput bool
}

func GitInvocation(args []string) GitPlan {
	var p GitPlan
	for len(args) > 0 {
		switch args[0] {
		case "--literal-pathspecs":
			p.Literal = true
		case "--no-pager":
		case "-C":
			if len(args) < 2 || args[1] == "" {
				return GitPlan{}
			}
			p.Directories = append(p.Directories, args[1])
			args = args[1:]
		default:
			goto verb
		}
		args = args[1:]
	}
verb:
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return GitPlan{Helper: true}
	}
	p.Verb = args[0]
	p.Arguments = args
	p.Metadata = metadataOnly(args)
	switch p.Verb {
	case "add", "stage":
		p.Index, p.ReadsWorktree = true, true
	case "diff", "status":
		p.ReadsIndex, p.ReadsWorktree = true, true
	case "reset", "update-index", "read-tree":
		p.Index = true
	case "restore":
		p.Worktree = true
	case "commit":
		p.Refs, p.Index, p.ReadsIndex = true, true, true
	case "push", "pull", "fetch", "clone":
		p.Network = true
		p.Refs = true
	case "branch", "tag":
		p.Refs = !p.Metadata
	case "difftool", "mergetool":
		p.Helper = true
	}
	worktree := false
	for _, a := range args[1:] {
		if a == "--" {
			break
		}
		key, _, _ := strings.Cut(a, "=")
		switch key {
		case "--ext-diff", "--textconv", "--exec", "--upload-pack", "--receive-pack", "--open-files-in-pager":
			p.Helper = true
		case "--output":
			p.Output = true
		case "--pathspec-from-file", "--stdin":
			p.ExternalInput = true
		case "--cached":
			if p.Verb == "diff" {
				p.ReadsWorktree = false
			}
		case "--soft":
			if p.Verb == "reset" {
				p.Index = false
				p.Refs = true
			}
		case "--hard":
			if p.Verb == "reset" {
				p.Worktree, p.Refs = true, true
			}
		case "--staged", "-S":
			if p.Verb == "diff" && key == "--staged" {
				p.ReadsWorktree = false
			}
			if p.Verb == "restore" {
				p.Index = true
			}
		case "--worktree", "-W":
			worktree = true
		case "-SW", "-WS":
			if p.Verb == "restore" {
				p.Index = true
				worktree = true
			}
		}
	}
	if p.Verb == "restore" && p.Index {
		p.Worktree = worktree
	}
	if p.Verb == "restore" && !p.Index {
		p.ReadsIndex = true
	}
	return p
}

var gitName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)
var gitCount = regexp.MustCompile(`^-[0-9]+[bcwkMGsmhd]?$`)

func metadataOnly(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "branch":
		for _, a := range args[1:] {
			switch a {
			case "-a", "-r", "-v", "-vv", "--list", "--all", "--show-current", "--remotes", "--merged", "--no-merged":
			default:
				return false
			}
		}
		return true
	case "remote":
		return len(args) == 1 || len(args) == 2 && (args[1] == "-v" || args[1] == "--verbose")
	case "log", "ls-files", "ls-tree", "rev-parse", "show-ref", "count-objects", "rev-list", "merge-base", "describe":
		for _, a := range args[1:] {
			if gitName.MatchString(a) {
				continue
			}
			switch a {
			case "--oneline", "--graph", "--all", "--heads", "--tags", "--verify", "--count", "--short", "--abbrev-ref", "--show-toplevel", "--always", "--is-ancestor", "--cached", "--modified", "--others", "-r", "-s", "-v":
			default:
				if args[0] != "log" || !gitCount.MatchString(a) {
					return false
				}
			}
		}
		return true
	case "stash":
		return len(args) == 2 && args[1] == "list"
	}
	return false
}
