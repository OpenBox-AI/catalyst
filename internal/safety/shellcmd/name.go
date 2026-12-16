package shellcmd

import "strings"

// pathExts are the executable suffixes a command name may carry without
// naming a different program: the Windows PATHEXT set. They are dropped on
// every platform, because a case-insensitive disk (macOS, Windows) resolves
// GIT and git.exe to the same program and a rule keyed on "git" must see both.
var pathExts = []string{".exe", ".com", ".bat", ".cmd", ".ps1"}

// NormalName is the one place a program name is normalised: it sets Call.Name,
// and is exported so other guards (the self-protection guard for openbox and
// openbox.exe) compare names the same way. It returns the name a rule compares
// for an executable word: the last
// element of its path (either separator, so a Windows path reads on any
// platform), lower-cased, with one executable suffix removed. A word that is
// only a suffix keeps it.
func NormalName(word string) string {
	if t := strings.TrimRight(word, `/\`); t != "" {
		word = t
	}
	if i := strings.LastIndexAny(word, `/\`); i >= 0 && i+1 < len(word) {
		word = word[i+1:]
	}
	word = strings.ToLower(word)
	for _, ext := range pathExts {
		if len(word) > len(ext) && strings.HasSuffix(word, ext) {
			return word[:len(word)-len(ext)]
		}
	}
	return word
}
