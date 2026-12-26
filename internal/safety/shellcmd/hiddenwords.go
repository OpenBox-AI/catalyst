package shellcmd

import (
	"regexp"
	"slices"
	"strings"
)

// HiddenWord is a part of a call that is left out when a person is shown the
// call in short: a password, or the text of a program or a file. Word is the
// whole argument and Value its part that is left out.
type HiddenWord struct {
	Word, Value string
	// Secret is set for a password, a key or a token.
	Secret bool
}

var (
	secretName = regexp.MustCompile(`(?i)pass(?:word|wd|phrase|in|out|wort)?$|secret|token|api-?key|access-?key|credential|storepass|keypass|bearer`)
	secretVar  = regexp.MustCompile(`(?i)pass|pwd|secret|token|key|cred`)
	// secretOptions are the options that take a password and whose name does
	// not say so. A colon marks one that takes only a joined value.
	secretOptions = map[string]string{
		"mysql": "-p:", "mariadb": "-p:", "mysqldump": "-p:", "mariadb-dump": "-p:", "mysqladmin": "-p:", "sshpass": "-p", "openssl": "-k -K -pass -passin -passout",
		"curl": "-u --user -U --proxy-user -E --cert -b --cookie -H --header", "redis-cli": "-a", "mongosh": "-p", "mongo": "-p", "mongodump": "-p", "sqlcmd": "-P", "bcp": "-P",
		"zip": "-P", "unzip": "-P", "7z": "-p:", "ldapsearch": "-w", "ldapmodify": "-w", "smbclient": "-U", "security": "-w -p", "az": "-p", "wget": "--header", "ssh-keygen": "-N -P", "twine": "-p", "lftp": "-u", "useradd": "-p", "usermod": "-p",
	}
	runners = []string{"sh", "bash", "zsh", "dash", "ksh", "fish", "xargs", "parallel", "at", "batch", "source", ".", "eval", "ssh", "psql", "mysql", "mariadb", "sqlite3", "sqlcmd",
		"mongosh", "redis-cli", "make", "osascript", "pwsh", "powershell"}
	// curlCluster is several short options of curl in one word, the last of
	// which takes a password or a header.
	curlCluster = regexp.MustCompile(`^-[fsSLgkvIiNOqRZ#0-9]+[uUEbH]`)
	// passwordCluster is several short options in one word, the last of which
	// has a password joined to it.
	passwordCluster = map[string]*regexp.Regexp{"mysql": regexp.MustCompile(`^-[vNBstn]+p`), "mariadb": regexp.MustCompile(`^-[vNBstn]+p`), "zip": regexp.MustCompile(`^-[rjq9m]+P`)}
	// registryClients take a password only for their login.
	registryClients = []string{"docker", "podman", "nerdctl", "buildah", "skopeo", "helm", "oras", "crane"}
	// codeOptions are the options of an interpreter that take a program.
	codeOptions = map[string]string{"python": "-c", "node": "-e -p --eval --print", "perl": "-e -E", "ruby": "-e", "php": "-r", "osascript": "-e", "deno": "eval"}
)

// RunsText reports a program that can run the text of its input or of a file.
func RunsText(c Call) bool {
	return slices.Contains(runners, c.Name) || baseInterpreter(c.Name) != "" || strings.ContainsRune(strings.Join(c.Argv[:min(1, len(c.Argv))], ""), '/')
}

// HiddenWords are the parts of the calls that a short form leaves out, for
// each call in order.
func HiddenWords(calls []Call) [][]HiddenWord {
	out := make([][]HiddenWord, len(calls))
	for i, c := range calls {
		// A file gets what echo and printf print. So does a program that asks
		// for a password. Any other program can run the text, so it is shown.
		saved := slices.ContainsFunc(c.Redirects, Redirect.Output)
		for _, next := range calls[i+1:] {
			saved = saved || next.PipeFrom != nil && slices.Equal(next.PipeFrom.Argv, c.Argv) && (next.Name == "tee" ||
				slices.ContainsFunc(next.Argv, func(a string) bool {
					return strings.HasSuffix(a, "-stdin") || a == "--with-token" || a == "--passphrase-fd" || a == "stdin" || a == "chpasswd"
				}) ||
				slices.Contains(next.Wrappers, "sudo") && !RunsText(next))
		}
		out[i] = hiddenWords(c, saved)
	}
	return out
}

func hiddenWords(c Call, saved bool) (out []HiddenWord) {
	for _, v := range c.Vars {
		if v.Literal && v.Value != "" && secretVar.MatchString(v.Name) {
			out = append(out, HiddenWord{v.Name + "=" + v.Value, v.Value, true})
		}
	}
	if len(c.Argv) == 0 {
		return out
	}
	secrets := strings.Fields(secretOptions[c.Name])
	if slices.Contains(registryClients, c.Name) && slices.Contains(c.Operands, "login") {
		secrets = []string{"-p"}
	}
	if c.Name == "gh" && slices.Contains(c.Argv, "secret") {
		secrets = []string{"-b", "--body"}
	}
	if slices.Contains([]string{"docker", "podman", "kubectl"}, c.Name) && slices.Contains(c.Argv, "exec") {
		// The program inside the container has its own options.
		for _, a := range c.Argv[1:] {
			if own := secretOptions[a]; own != "" {
				secrets = strings.Fields(own)
			}
		}
	}
	codes := strings.Fields(codeOptions[c.Name])
	if b := baseInterpreter(c.Name); b != "" {
		codes = strings.Fields(codeOptions[b])
	}
	hide := func(i, from int, secret bool) {
		if i < len(c.Argv) && from < len(c.Argv[i]) && !c.nonLit[i] {
			out = append(out, HiddenWord{c.Argv[i], c.Argv[i][from:], secret})
		} else if !secret && i < len(c.Argv) {
			// The text of a program in double quotes can hold a variable.
			out = append(out, HiddenWord{c.Argv[i], c.Argv[i], false})
		}
	}
	for i := 1; i < len(c.Argv); i++ {
		w := c.Argv[i]
		if saved && (c.Name == "echo" || c.Name == "printf") {
			hide(i, 0, false)
			continue
		}
		at, next, secret := hiddenValue(w, secrets, codes)
		switch cluster := curlCluster.FindString(w); {
		case c.Name == "curl" && cluster != "":
			at, next, secret = len(cluster), cluster == w, true
		case passwordCluster[c.Name] != nil && passwordCluster[c.Name].MatchString(w):
			at, next, secret = len(passwordCluster[c.Name].FindString(w)), false, true
		case c.Name == "htpasswd" && i == len(c.Argv)-1 && i > 2,
			c.Name == "vault" && i == 2 && c.Argv[1] == "login",
			c.Name == "aws" && i == 4 && c.Argv[1] == "configure" && secretVar.MatchString(c.Argv[3]):
			hide(i, 0, true)
			continue
		case c.Name == "vault" && i > 2 && at == 0 && !next && strings.Contains(w, "=") && !strings.HasPrefix(w, "-"):
			at, secret = strings.Index(w, "=")+1, true
		}
		switch {
		case next:
			i++
			hide(i, 0, secret)
		case at > 0:
			hide(i, at, secret)
		}
	}
	return out
}

// hiddenValue reads one argument: the place in it where the value starts, or
// next when the value is the next argument.
func hiddenValue(w string, secrets, codes []string) (at int, next, secret bool) {
	name, _, joined := strings.Cut(w, "=")
	if strings.HasPrefix(w, "-") && len(w) > 2 && secretName.MatchString(name) {
		if joined {
			return len(name) + 1, false, true
		}
		return 0, !strings.HasSuffix(name, "-stdin") && !strings.HasSuffix(name, "-file"), true
	}
	for n, list := range [][]string{secrets, codes} {
		secret = n == 0
		for _, o := range list {
			o, only := strings.CutSuffix(o, ":")
			switch {
			case w == o:
				return 0, !only, secret
			case strings.HasPrefix(o, "--") && name == o:
				return len(o) + 1, false, secret
			case len(o) == 2 && strings.HasPrefix(w, o):
				return 2, false, secret
			case !secret && len(o) == 2 && perlCluster.MatchString(w) && w[len(w)-1] == o[1]:
				return 0, true, false
			}
		}
	}
	return 0, false, false
}

// perlCluster is several short options in one word (perl -ne 'program').
var perlCluster = regexp.MustCompile(`^-[A-Za-z0-9]+$`)
