package shellcmd

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// curlWrites are the files curl saves: each -o file ("-" is standard
// output) and, with -O or --remote-name-all, each URL's last path segment,
// all under --output-dir when one is given. A name the server chooses (-J)
// or a URL the parser cannot read is unknown.
func curlWrites(c Call) ([]check.FileChange, bool) {
	dir, ok := outputDir(c, "output-dir")
	if !ok {
		return nil, false
	}
	var out []check.FileChange
	for i, o := range c.FlagArgs["output"] {
		if o == "-" {
			continue
		}
		if !c.FlagArgLiteral("output", i) {
			return nil, false
		}
		fc, ok := changeUnder(c, dir, o)
		if !ok {
			return nil, false
		}
		out = append(out, fc)
	}
	if !c.Flags["remote-name"] && !c.Flags["remote-name-all"] {
		return out, true
	}
	if c.Flags["J"] || c.Flags["remote-header-name"] {
		return nil, false
	}
	urls, ok := downloadURLs(c)
	if !ok {
		return nil, false
	}
	for _, u := range urls {
		name, ok := urlFileName(u, false)
		switch {
		case !ok, !c.Flags["g"] && !c.Flags["globoff"] && strings.ContainsAny(name, "{["):
			return nil, false // a name curl's URL globbing expands
		case name == "":
			continue // curl refuses a URL with no file name
		}
		fc, ok := changeUnder(c, dir, name)
		if !ok {
			return nil, false
		}
		out = append(out, fc)
	}
	return out, true
}

// wgetWrites are the files wget saves: its -o log, then the -O document
// ("-" is standard output) or, with none, each URL's last path segment
// (index.html for a directory) under -P; a recursive or mirroring fetch
// writes the tree under -P or the working directory. A name the server
// chooses (--content-disposition, --trust-server-names), URLs read from a
// file (-i) or a URL the parser cannot read is unknown.
func wgetWrites(c Call) ([]check.FileChange, bool) {
	var out []check.FileChange
	if logs := c.FlagArgs["output-file"]; len(logs) > 0 && logs[len(logs)-1] != "-" {
		got, ok := flagPath(c, "output-file", check.OpWrite)
		if !ok {
			return nil, false
		}
		out = got
	}
	if docs := c.FlagArgs["output-document"]; len(docs) > 0 {
		if docs[len(docs)-1] == "-" {
			return out, true
		}
		got, ok := flagPath(c, "output-document", check.OpWrite)
		if !ok {
			return nil, false
		}
		return append(out, got...), true
	}
	if c.Flags["spider"] {
		return out, true
	}
	if c.Flags["content-disposition"] || c.Flags["trust-server-names"] || len(c.FlagArgs["input-file"]) > 0 {
		return nil, false
	}
	dir, ok := outputDir(c, "directory-prefix")
	if !ok {
		return nil, false
	}
	if c.Flags["recursive"] || c.Flags["m"] || c.Flags["mirror"] || c.Flags["p"] || c.Flags["page-requisites"] ||
		c.Flags["x"] || c.Flags["force-directories"] {
		fc, ok := changeUnder(c, dir, ".")
		if !ok {
			return nil, false
		}
		return append(out, fc), true
	}
	urls, ok := downloadURLs(c)
	if !ok {
		return nil, false
	}
	for _, u := range urls {
		name, ok := urlFileName(u, true)
		switch {
		case !ok:
			return nil, false
		case name == "":
			name = "index.html"
		}
		fc, ok := changeUnder(c, dir, name)
		if !ok {
			return nil, false
		}
		out = append(out, fc)
	}
	return out, true
}

// outputDir is the value of a download's directory flag ("" for the
// working directory); ok is false when it cannot be read.
func outputDir(c Call, flag string) (string, bool) {
	vals := c.FlagArgs[flag]
	if len(vals) == 0 {
		return "", true
	}
	if !c.FlagArgLiteral(flag, len(vals)-1) {
		return "", false
	}
	return vals[len(vals)-1], true
}

// changeUnder is a write of name under dir, or of name itself when dir is
// empty or name is absolute.
func changeUnder(c Call, dir, name string) (check.FileChange, bool) {
	if dir != "" && !filepath.IsAbs(name) {
		name = filepath.Join(dir, name)
	}
	return change(c, name, check.OpWrite)
}

// downloadURLs are the URLs a download fetches: its operands and any --url
// values; ok is false when one cannot be read.
func downloadURLs(c Call) ([]string, bool) {
	var urls []string
	for i, o := range c.Operands {
		if !c.OperandLiteral(i) {
			return nil, false
		}
		urls = append(urls, o)
	}
	for i, u := range c.FlagArgs["url"] {
		if !c.FlagArgLiteral("url", i) {
			return nil, false
		}
		urls = append(urls, u)
	}
	return urls, true
}

// urlFileName is the file name a download saves u under: the last segment
// of its path, without the fragment, and without the query unless
// keepQuery (wget keeps it). "" is a URL that names a directory or no path.
// ok is false for a name the downloader may rewrite (a percent escape, which
// wget decodes) or one that walks out of the directory.
func urlFileName(u string, keepQuery bool) (string, bool) {
	if i := strings.IndexByte(u, '#'); i >= 0 {
		u = u[:i]
	}
	query := ""
	if i := strings.IndexByte(u, '?'); i >= 0 {
		u, query = u[:i], u[i:]
	}
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	i := strings.IndexByte(u, '/')
	if i < 0 {
		return "", true
	}
	p := u[i+1:]
	if p == "" || strings.HasSuffix(p, "/") {
		return "", true
	}
	name := path.Base(p)
	if keepQuery {
		name += query
	}
	switch {
	case name == "." || name == "..":
		return "", false
	case keepQuery && strings.ContainsRune(name, '%'):
		return "", false
	}
	return name, true
}
