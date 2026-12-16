package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ToolDef is one tool definition sent to the model.
type ToolDef struct {
	// Wire is the name the model sees; Server and Tool split an
	// mcp__<server>__<tool> name ("" server for a built-in tool).
	Wire, Server, Tool string
	// Digest is the SHA-256 of the canonical definition without cache markers.
	Digest string
	// Fields holds a digest per tracked field, "" when the field is absent.
	Fields map[string]string
	// Def is the canonical definition, nil when over maxDefBytes.
	Def          json.RawMessage
	DefTruncated bool
	// Description is the definition's description text, for the scanner.
	// It is never written to the facts file.
	Description string
}

// secretHit is one secret found in a message, kept by message digest so a
// message is scanned once. It holds no matched text.
type secretHit struct {
	rule, category, checkpoint, fp, keyID, tool string
	truncated                                   bool
}

// Drift fact bounds.
const (
	factsFile        = "drift-facts.jsonl"
	sessionRootsDir  = "session-roots"
	maxDefBytes      = 64 << 10
	factsRebuildTail = 4 << 20
	factsRotateBytes = 8 << 20
	maxFactSessions  = 256
	maxProjectRoot   = 4096
)

// trackedFields are the per-field digests a fact carries, and the wire keys
// each is read from (Responses calls the input schema "parameters").
var trackedFields = []struct {
	name string
	keys []string
}{
	{"name", []string{"name"}},
	{"title", []string{"title"}},
	{"description", []string{"description"}},
	{"input_schema", []string{"input_schema", "parameters", "inputSchema"}},
	{"output_schema", []string{"output_schema", "outputSchema"}},
	{"annotations", []string{"annotations"}},
}

// DigestTools digests every tool definition of p. A definition that is not
// a JSON object is skipped.
func DigestTools(p Parsed) []ToolDef {
	out := make([]ToolDef, 0, len(p.Tools))
	for _, t := range p.Tools {
		canon, err := CanonicalJSON(StripCacheControl(bytes.TrimSpace(t.Def)))
		if err != nil {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(canon, &obj) != nil {
			continue
		}
		d := ToolDef{Wire: t.Wire, Digest: Digest(canon), Fields: map[string]string{}}
		d.Server, d.Tool = splitWire(t.Wire)
		for _, f := range trackedFields {
			d.Fields[f.name] = ""
			for _, k := range f.keys {
				if v, ok := obj[k]; ok {
					d.Fields[f.name] = Digest(v) // already canonical
					break
				}
			}
		}
		if raw, ok := obj["description"]; ok {
			_ = json.Unmarshal(raw, &d.Description)
		}
		if len(canon) > maxDefBytes {
			d.DefTruncated = true
		} else {
			d.Def = canon
		}
		out = append(out, d)
	}
	return out
}

// splitWire reads mcp__<server>__<tool>; anything else is a built-in tool.
func splitWire(wire string) (server, tool string) {
	rest, ok := strings.CutPrefix(wire, "mcp__")
	if !ok {
		return "", wire
	}
	s, t, ok := strings.Cut(rest, "__")
	if !ok || s == "" || t == "" {
		return "", wire
	}
	return s, t
}

// factKey identifies one tool's baseline: drift is scoped to the project a
// session runs in, so a same-named server in two projects never flaps.
type factKey struct{ provider, root, server, tool string }

type factLine struct {
	V            int               `json:"v"`
	TS           string            `json:"ts"`
	Kind         string            `json:"kind"`
	Provider     string            `json:"provider"`
	Session      string            `json:"session"`
	ProjectRoot  string            `json:"project_root"`
	Server       string            `json:"server"`
	Tool         string            `json:"tool"`
	WireName     string            `json:"wire_name"`
	Digest       string            `json:"digest"`
	PrevDigest   string            `json:"prev_digest,omitempty"`
	Fields       map[string]string `json:"fields,omitempty"`
	Def          json.RawMessage   `json:"def,omitempty"`
	DefTruncated bool              `json:"def_truncated,omitempty"`
}

type prevTool struct{ wire, digest string }

// FactWriter appends drift facts (schema v1) to <dir>/drift-facts.jsonl: one
// line per tool definition that is new, changed or removed for its
// (provider, project root, server, tool). It is used by one goroutine.
type FactWriter struct {
	dir  string
	last map[factKey]string
	// prev is each session's previous tool set, for removals.
	prev map[string]map[factKey]prevTool
	// Now and RotateBytes are overridable for tests.
	Now         func() time.Time
	RotateBytes int64
}

// OpenFacts opens the facts file in dir, rebuilding the last digest of every
// key from the newest 4 MiB of facts (the rotated file first).
func OpenFacts(dir string) (*FactWriter, error) {
	w := &FactWriter{dir: dir, last: map[factKey]string{}, prev: map[string]map[factKey]prevTool{},
		Now: time.Now, RotateBytes: factsRotateBytes}
	path := filepath.Join(dir, factsFile)
	budget := int64(factsRebuildTail)
	cur, err := tail(path, budget)
	if err != nil {
		return nil, err
	}
	var old []byte
	if rest := budget - int64(len(cur)); rest > 0 {
		if old, err = tail(path+".1", rest); err != nil {
			return nil, err
		}
	}
	for _, chunk := range [][]byte{old, cur} {
		sc := bufio.NewScanner(bytes.NewReader(chunk))
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var l factLine
			if json.Unmarshal(sc.Bytes(), &l) != nil || l.V != 1 {
				continue
			}
			k := factKey{l.Provider, l.ProjectRoot, l.Server, l.Tool}
			if l.Kind == "removed" {
				delete(w.last, k)
			} else {
				w.last[k] = l.Digest
			}
		}
	}
	return w, nil
}

// tail reads at most n bytes from the end of path, starting at a line
// boundary. A missing file is empty.
func tail(path string, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("proxy: open %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("proxy: stat %s: %w", path, err)
	}
	off := fi.Size() - n
	if off < 0 {
		off = 0
	}
	b, err := io.ReadAll(io.NewSectionReader(f, off, fi.Size()-off))
	if err != nil {
		return nil, fmt.Errorf("proxy: read %s: %w", path, err)
	}
	if off > 0 {
		if i := bytes.IndexByte(b, '\n'); i >= 0 {
			b = b[i+1:]
		} else {
			b = nil
		}
	}
	return b, nil
}

// projectRoot is the root phase-3's hook recorded for a session at
// SessionStart, "" for a hookless or unknown session.
func (w *FactWriter) projectRoot(sessionRef string) string {
	if strings.HasPrefix(sessionRef, "conv-") {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(w.dir, sessionRootsDir, sessionRef))
	if err != nil || len(b) > maxProjectRoot {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Observe records defs, the tool definitions of one request of sessionRef.
func (w *FactWriter) Observe(provider, sessionRef string, defs []ToolDef) error {
	root := w.projectRoot(sessionRef)
	ts := w.Now().UTC().Format(time.RFC3339)
	var lines []factLine
	cur := map[factKey]prevTool{}
	servers := map[string]bool{}
	for _, d := range defs {
		k := factKey{provider, root, d.Server, d.Tool}
		cur[k] = prevTool{wire: d.Wire, digest: d.Digest}
		if d.Server != "" {
			servers[d.Server] = true
		}
		l := factLine{V: 1, TS: ts, Provider: provider, Session: sessionRef, ProjectRoot: root, Server: d.Server,
			Tool: d.Tool, WireName: d.Wire, Digest: d.Digest, Fields: d.Fields, Def: d.Def, DefTruncated: d.DefTruncated}
		switch last, ok := w.last[k]; {
		case !ok:
			l.Kind = "seen"
		case last != d.Digest:
			l.Kind, l.PrevDigest = "changed", last
		default:
			continue
		}
		w.last[k] = d.Digest
		lines = append(lines, l)
	}
	// A tool of a server the previous request carried, absent now while that
	// server still answers with other tools, was removed. A server that is
	// absent altogether (deferred or disconnected) logs nothing.
	for k, p := range w.prev[sessionRef] {
		if _, still := cur[k]; still || k.server == "" || !servers[k.server] || k.root != root {
			continue
		}
		delete(w.last, k)
		lines = append(lines, factLine{V: 1, TS: ts, Kind: "removed", Provider: provider, Session: sessionRef,
			ProjectRoot: root, Server: k.server, Tool: k.tool, WireName: p.wire, Digest: p.digest})
	}
	if _, ok := w.prev[sessionRef]; !ok && len(w.prev) >= maxFactSessions {
		for ref := range w.prev {
			delete(w.prev, ref)
			break
		}
	}
	w.prev[sessionRef] = cur
	return w.append(lines)
}

func (w *FactWriter) append(lines []factLine) error {
	if len(lines) == 0 {
		return nil
	}
	sortRemovedLast(lines)
	var buf bytes.Buffer
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			return fmt.Errorf("proxy: encode drift fact: %w", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		return fmt.Errorf("proxy: create %s: %w", w.dir, err)
	}
	path := filepath.Join(w.dir, factsFile)
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 && fi.Size()+int64(buf.Len()) > w.RotateBytes {
		if err := os.Rename(path, path+".1"); err != nil {
			return fmt.Errorf("proxy: rotate drift facts: %w", err)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("proxy: open drift facts: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return fmt.Errorf("proxy: chmod drift facts: %w", err)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return fmt.Errorf("proxy: append drift facts: %w", err)
	}
	return f.Close()
}

// sortRemovedLast keeps the order of seen and changed facts (request order)
// and puts removals after them sorted by tool, so the file is deterministic.
func sortRemovedLast(lines []factLine) {
	n := 0
	for _, l := range lines {
		if l.Kind != "removed" {
			n++
		}
	}
	removed := lines[n:]
	for i := 1; i < len(removed); i++ {
		for j := i; j > 0 && removed[j].Server+"/"+removed[j].Tool < removed[j-1].Server+"/"+removed[j-1].Tool; j-- {
			removed[j], removed[j-1] = removed[j-1], removed[j]
		}
	}
}
