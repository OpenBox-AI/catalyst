package celcheck

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// placeToken is a folder, file or glob as a rule names it.
const placeToken = `([A-Za-z0-9_*][A-Za-z0-9._*/-]*[A-Za-z0-9_*/])`

var (
	// placePhrase is a place after a preposition, optionally followed by a
	// word saying it is a folder.
	placePhrase = regexp.MustCompile(`(?i)\b(?:in|under|inside|within|on|to|from)\s+(?:the\s+)?(?:(?:folder|directory)\s+)?` +
		placeToken + `(\s+(?:folder|directory|dir|repo|repository)\b)?`)
	// verbPlace is a place right after a verb that changes files.
	verbPlace = regexp.MustCompile(`(?i)\b(?:change|edit|modify|touch|delete|remove|alter|update|write)\s+(?:the\s+)?` +
		placeToken + `(\s+(?:folder|directory|dir|repo|repository)\b)?`)
	fileExtension = regexp.MustCompile(`\.[A-Za-z0-9]{1,8}$`)
	// listNext is the next item of a list of places: ", X", "and X", "or X".
	listNext = regexp.MustCompile(`(?i)^\s*(?:,\s*(?:and\s+|or\s+)?|\s(?:and|or|nor)\s+)(?:the\s+)?(\S+?)[.,;:!?)]*(\s+(?:folder|directory|dir|repo|repository)\b)?(?:\s|$|[.,;:!?)])`)
)

// PlaceGlobs lists the repository-relative globs a rule's text names as
// places: "in example-fe" and "the example-fe folder" give example-fe/**, a
// file name gives the file, a glob stays as written. A bare word names a
// place only when the text calls it a folder; other words ("in the PR",
// "in cents") are not places.
//
// complete is false when a list of places goes on with an item that is not
// a place OpenBox can name ("example-backend or the billing module"): the
// globs then cover only part of what the rule means.
func PlaceGlobs(text string) (globs []string, complete bool) {
	complete = true
	add := func(g string) {
		if !slices.Contains(globs, g) {
			globs = append(globs, g)
		}
	}
	for _, re := range []*regexp.Regexp{placePhrase, verbPlace} {
		for _, loc := range re.FindAllStringSubmatchIndex(text, -1) {
			g := placeGlob(text[loc[2]:loc[3]], loc[4] >= 0)
			if g == "" {
				continue
			}
			add(g)
			for rest := text[loc[1]:]; ; {
				m := listNext.FindStringSubmatchIndex(rest)
				if m == nil {
					break
				}
				next := placeGlob(rest[m[2]:m[3]], m[4] >= 0)
				if next == "" {
					complete = false
					break
				}
				add(next)
				rest = rest[m[3]:]
				if m[5] > m[3] {
					rest = rest[m[5]-m[3]:]
				}
			}
		}
	}
	return globs, complete
}

func placeGlob(token string, calledFolder bool) string {
	token = strings.TrimRight(token, "/")
	if token == "" || strings.Contains(token, "://") || strings.HasPrefix(token, "/") || strings.Contains(token, "..") {
		return ""
	}
	pathLike := strings.ContainsAny(token, "/-_*") || calledFolder
	last := path.Base(token)
	isFile := !calledFolder && fileExtension.MatchString(last) && strings.Trim(last, ".") != ""
	switch {
	case strings.Contains(token, "*"):
		if validGlob(token) != nil {
			return ""
		}
		return token
	case isFile:
		return token
	case !pathLike:
		return ""
	}
	g := token + "/**"
	if validGlob(g) != nil {
		return ""
	}
	return g
}
