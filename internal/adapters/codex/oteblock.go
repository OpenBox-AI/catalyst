package codex

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// otelEnvironmentMarker identifies an [otel] table this installer owns.
// Codex's own `environment` field is free text (any value the user chose), so
// pinning it to this exact value is a PARSED ownership
// check -- decoding the table and comparing one field -- never a substring
// scan of the raw file, the same rule writeHooks holds for hooks.json.
const otelEnvironmentMarker = "openbox-shift-left"

// otelExporterProtocol matches the shape Codex itself wrote when probed:
// OTLP/HTTP, protocol "binary", pointed at a loopback receiver.
const otelExporterProtocol = "binary"

// otelLogUserPrompt is pinned false: the lane's content posture is decided by
// the single content_capture gate downstream, never a second Codex-specific
// switch that could let a prompt egress this surface uninspected.
const otelLogUserPrompt = false

// otelBeginMarker and otelEndMarker bracket the exact byte range this
// installer ever writes into config.toml. TOML comments are invisible to
// toml.Unmarshal, so they cost nothing in the parsed ownership check
// (isOpenBoxOtel still looks only at the `environment` field), but they let
// WriteOtel/RemoveOtel locate and splice their own region by text instead of
// decoding the whole document into a map and re-encoding it canonically --
// which is what used to silently discard every comment and key ordering a
// developer had in the rest of config.toml. Whatever is outside this range
// never gets rebuilt, so it survives byte-for-byte.
const (
	otelBeginMarker = "# openbox-shift-left: managed [otel] block below -- `openbox init --provider codex` rewrites it, `openbox uninstall` removes it"
	otelEndMarker   = "# openbox-shift-left: end managed [otel] block"
)

// ConfigTOMLPath is ~/.codex/config.toml, honouring CODEX_HOME the same way
// defaultHooksPath does. Exported so an uninstall or doctor can look where
// the install wrote without duplicating the resolution.
func ConfigTOMLPath() string {
	return filepath.Join(defaultCodexHome(), "config.toml")
}

// WriteOtel merges an OpenBox-owned [otel] block into config.toml, pointing
// Codex's own OTLP/HTTP exporter at the loopback telemetry lane. Ownership-
// aware: an existing [otel] table without the OpenBox marker is foreign, and
// this refuses to overwrite it -- exactly as writeHooks refuses an
// unparsable hooks.json rather than guess which entries are ours.
//
// Everything outside OpenBox's own marker-delimited region is spliced
// through untouched -- comments, blank-line grouping, foreign key order --
// rather than decoded into a map and re-encoded canonically. Re-running with
// the same endpoint reproduces the exact same region, so the whole file is
// byte-idempotent.
func WriteOtel(path, endpoint string) error {
	raw, err := readRawFile(path)
	if err != nil {
		return err
	}
	doc, err := decodeTOMLDoc(raw, path)
	extra := map[string]any{}
	if err != nil {
		// Earlier versions could add a second [otel] table to a file whose
		// markers were gone. Only that damage is undone here.
		fixed, kept, ok := withoutRepeatedOtel(raw)
		if !ok {
			return err
		}
		raw, extra = fixed, kept
	} else if existing, ok := doc["otel"]; ok {
		if !isOpenBoxOtel(existing) {
			return fmt.Errorf("codex install: %s already has a foreign [otel] block; refusing to overwrite it", path)
		}
		extra = otherOtelSettings(existing)
	}
	blockText, err := renderOtelBlock(endpoint, extra)
	if err != nil {
		return err
	}
	out, ok := mergeOwnedBlock(raw, blockText)
	if !ok || !onlyOwnOtelChanged(raw, out, true, extra) {
		return fmt.Errorf("codex install: OpenBox cannot replace its [otel] settings in %s without changing other settings; "+
			"the file was not changed. Remove the [otel] settings whose environment is %q and try again", path, otelEnvironmentMarker)
	}
	return commitTOMLFile(path, out)
}

// otelExporterTopKey is the exporter table's key, named once so the writer
// and the ownership check can never spell it two different ways.
const otelExporterTopKey = "exporter"

func otelBlockFor(endpoint string) map[string]any {
	return map[string]any{
		"otlp-http": map[string]any{
			"endpoint": endpoint,
			"protocol": otelExporterProtocol,
		},
	}
}

// renderOtelBlock marshals ONLY the [otel] table OpenBox owns, never the
// surrounding document -- the piece mergeOwnedBlock splices in. extra is what
// somebody else set in that table, such as an exporter for traces.
func renderOtelBlock(endpoint string, extra map[string]any) ([]byte, error) {
	table := maps.Clone(extra)
	if table == nil {
		table = map[string]any{}
	}
	table["environment"] = otelEnvironmentMarker
	table["log_user_prompt"] = otelLogUserPrompt
	table[otelExporterTopKey] = otelBlockFor(endpoint)
	out, err := toml.Marshal(map[string]any{"otel": table})
	if err != nil {
		return nil, fmt.Errorf("codex install: marshal otel block: %w", err)
	}
	return out, nil
}

// otherOtelSettings is what an [otel] table holds beside the three settings
// OpenBox writes. It belongs to the developer and outlives OpenBox's own.
func otherOtelSettings(table any) map[string]any {
	other := map[string]any{}
	doc, _ := table.(map[string]any)
	for key, value := range doc {
		if key != "environment" && key != "log_user_prompt" && key != otelExporterTopKey {
			other[key] = value
		}
	}
	return other
}

// RepairOtel undoes the damage an earlier version could leave: OpenBox's own
// [otel] table in config.toml more than once, which Codex cannot read. It
// reports whether it changed the file. Every other file is left as it is.
func RepairOtel(path string) (bool, error) {
	endpoint, ok := repeatedOtelEndpoint(path)
	if !ok {
		return false, nil
	}
	if err := WriteOtel(path, endpoint); err != nil {
		return false, err
	}
	return true, nil
}

// NeedsOtelRepair reports whether RepairOtel would change path.
func NeedsOtelRepair(path string) bool {
	_, ok := repeatedOtelEndpoint(path)
	return ok
}

// repeatedOtelEndpoint is the address the last of the repeated tables names,
// which is the one that was written last.
func repeatedOtelEndpoint(path string) (string, bool) {
	raw, err := readRawFile(path)
	if err != nil {
		return "", false
	}
	if _, err := decodeTOMLDoc(raw, path); err == nil {
		return "", false
	}
	if _, _, ok := withoutRepeatedOtel(raw); !ok {
		return "", false
	}
	_, block, _ := splitOwnedBlock(raw)
	tables := otelTables(block)
	var doc struct {
		Otel struct {
			Exporter struct {
				HTTP struct {
					Endpoint string `toml:"endpoint"`
				} `toml:"otlp-http"`
			} `toml:"exporter"`
		} `toml:"otel"`
	}
	if toml.Unmarshal(tables[len(tables)-1], &doc) != nil || doc.Otel.Exporter.HTTP.Endpoint == "" {
		return "", false
	}
	return doc.Otel.Exporter.HTTP.Endpoint, true
}

// RemoveOtel removes only an OpenBox-owned [otel] block, leaving a foreign
// one (or none at all) untouched. removed reports whether anything was
// actually deleted, so uninstall can report truthfully instead of claiming a
// removal that never happened. Like WriteOtel, this splices the owned region
// out of the raw bytes rather than decoding and re-encoding the document, so
// a write-then-remove round-trips to the original bytes exactly.
func RemoveOtel(path string) (removed bool, err error) {
	raw, err := readRawFile(path)
	if err != nil {
		return false, err
	}
	doc, err := decodeTOMLDoc(raw, path)
	var out []byte
	var extra map[string]any
	var ok bool
	if err != nil {
		if out, extra, ok = withoutRepeatedOtel(raw); !ok {
			return false, err
		}
		raw = out
	} else {
		existing, exists := doc["otel"]
		if !exists || !isOpenBoxOtel(existing) {
			return false, nil
		}
		extra = otherOtelSettings(existing)
		out, _, ok = splitOwnedBlock(raw)
	}
	if ok {
		out, ok = withOtherOtelSettings(out, extra)
	}
	if !ok || !onlyOwnOtelChanged(raw, out, false, extra) {
		// The table is ours, but it is written in a form that cannot be cut
		// out on its own (an inline table, for one). Refuse rather than guess
		// a byte range to delete.
		return false, fmt.Errorf("codex uninstall: %s's [otel] settings are OpenBox's but cannot be removed without changing other settings; the file was not changed", path)
	}
	if err := commitTOMLFile(path, out); err != nil {
		return false, err
	}
	return true, nil
}

// HasOwnedOtel reports whether config.toml carries an OpenBox-owned [otel]
// block, for doctor and uninstall's inventory to check without writing
// anything. A file that does not parse only because that block is in it more
// than once has one, so uninstall takes it out. Any other read failure
// (unparsable file, permissions) reads as "no", which is the fail-open
// direction a reporting-only check must take.
func HasOwnedOtel(path string) bool {
	raw, err := readRawFile(path)
	if err != nil {
		return false
	}
	doc, err := decodeTOMLDoc(raw, path)
	if err != nil {
		_, _, repeated := withoutRepeatedOtel(raw)
		return repeated
	}
	existing, ok := doc["otel"]
	return ok && isOpenBoxOtel(existing)
}

// isOpenBoxOtel is the one parsed ownership check both the writer and the
// remover use, so they can never disagree about what counts as "ours".
func isOpenBoxOtel(v any) bool {
	table, ok := v.(map[string]any)
	if !ok {
		return false
	}
	env, _ := table["environment"].(string)
	return env == otelEnvironmentMarker
}

// readRawFile is os.ReadFile with the same absent-file tolerance readTOMLDoc
// gives a parsed document: nil, nil rather than an error, so a caller
// splicing bytes never has to special-case "config.toml does not exist yet".
func readRawFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("codex install: read %s: %w", path, err)
	}
	return raw, nil
}

// decodeTOMLDoc parses raw into a plain map for the ownership check ONLY --
// never re-marshaled back over the file, which is what used to discard every
// comment and key ordering. A pre-existing file this parser cannot read is a
// hard error -- never clobber a file we cannot understand, the same rule
// writeHooks holds for hooks.json -- and an empty/absent document reads as an
// empty map rather than an error, matching Codex's own tolerance for a
// config.toml that does not exist yet.
func decodeTOMLDoc(raw []byte, path string) (map[string]any, error) {
	doc := map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return doc, nil
	}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("codex install: refusing to modify unparsable %s: %w", path, err)
	}
	return doc, nil
}

// readTOMLDoc reads and parses path in one step, for the callers that only
// need the parsed ownership view.
func readTOMLDoc(path string) (map[string]any, error) {
	raw, err := readRawFile(path)
	if err != nil {
		return nil, err
	}
	return decodeTOMLDoc(raw, path)
}

// ownedBlockSpan locates the byte range in raw occupied by OpenBox's whole
// managed region: the blank separator line immediately before the begin
// marker (when mergeOwnedBlock added one), the begin marker, everything
// through the end marker, and its own trailing newline. This is exactly, and
// only, what mergeOwnedBlock ever inserts, which is what makes
// splitOwnedBlock's deletion of it an exact inverse.
func ownedBlockSpan(raw []byte) (start, end int, ok bool) {
	beginBytes := []byte(otelBeginMarker)
	beginIdx := bytes.Index(raw, beginBytes)
	if beginIdx < 0 {
		return 0, 0, false
	}
	endBytes := []byte(otelEndMarker)
	endIdx := bytes.Index(raw[beginIdx:], endBytes)
	if endIdx < 0 {
		return 0, 0, false
	}
	end = beginIdx + endIdx + len(endBytes)
	if end < len(raw) && raw[end] == '\n' {
		end++
	}
	start = beginIdx
	// A blank separator line immediately precedes the marker when there was
	// content before it: "...<content>\n" + "\n" (the blank line) + marker.
	// Both newlines land right before start, so folding one of them into the
	// span is what makes it exactly what was inserted.
	if start >= 2 && raw[start-1] == '\n' && raw[start-2] == '\n' {
		start--
	}
	return start, end, true
}

// ownedRegion renders the bytes mergeOwnedBlock ever inserts for one write:
// an optional leading blank line (when something precedes it), the begin
// marker, the block itself, the end marker, each on its own line.
func ownedRegion(precededByContent bool, blockText []byte) []byte {
	var buf bytes.Buffer
	if precededByContent {
		buf.WriteByte('\n')
	}
	buf.WriteString(otelBeginMarker)
	buf.WriteByte('\n')
	buf.Write(blockText)
	if len(blockText) == 0 || blockText[len(blockText)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.WriteString(otelEndMarker)
	buf.WriteByte('\n')
	return buf.Bytes()
}

// mergeOwnedBlock returns raw with OpenBox's managed region replaced by a
// freshly rendered one (when an owned region already exists) or appended at
// the end (when it does not). Every byte outside that region -- including
// comments and key order the whole-document decode/re-encode used to lose --
// is copied through unchanged. ok is false when raw has an [otel] table that
// cannot be cut out.
func mergeOwnedBlock(raw, blockText []byte) (out []byte, ok bool) {
	var buf bytes.Buffer
	if start, end, ok := cleanSpan(raw); ok {
		buf.Write(raw[:start])
		buf.Write(ownedRegion(start > 0, blockText))
		buf.Write(raw[end:])
		return buf.Bytes(), true
	}
	rest, _, ok := splitOwnedBlock(raw)
	if !ok {
		return nil, false
	}
	buf.Write(rest)
	if len(rest) > 0 && rest[len(rest)-1] != '\n' {
		buf.WriteByte('\n')
	}
	buf.Write(ownedRegion(buf.Len() > 0, blockText))
	return buf.Bytes(), true
}

// cleanSpan is ownedBlockSpan when the marked region holds the document's
// whole [otel] table and nothing else. Codex and its app rewrite this file:
// they can drop the markers, or add their own tables before the end marker,
// and those tables must never be replaced or removed with ours.
func cleanSpan(raw []byte) (start, end int, ok bool) {
	start, end, ok = ownedBlockSpan(raw)
	if !ok {
		return 0, 0, false
	}
	inside, err := decodeTOMLDoc(raw[start:end], "")
	if err != nil || len(inside) != 1 || !isOpenBoxOtel(inside["otel"]) {
		return 0, 0, false
	}
	outside, err := decodeTOMLDoc(slices.Concat(raw[:start], raw[end:]), "")
	if err != nil || outside["otel"] != nil {
		return 0, 0, false
	}
	return start, end, true
}

// splitOwnedBlock cuts the [otel] table and OpenBox's markers out of raw.
// block is the text of the table without the markers. For a region as
// mergeOwnedBlock wrote it, rest is an exact inverse: whatever preceded the
// region, byte for byte. Otherwise the table is found by its headers. ok is
// false when it is not written under headers of its own. The caller has
// checked that the table is OpenBox's.
func splitOwnedBlock(raw []byte) (rest, block []byte, ok bool) {
	if start, end, ok := cleanSpan(raw); ok {
		body := bytes.TrimSpace(raw[start:end])
		body = bytes.TrimPrefix(body, []byte(otelBeginMarker))
		body = bytes.TrimSuffix(body, []byte(otelEndMarker))
		return slices.Concat(raw[:start], raw[end:]), bytes.TrimSpace(body), true
	}
	lineStart := func(at int) int { return bytes.LastIndexByte(raw[:at], '\n') + 1 }
	lineEnd := func(at int) int {
		if i := bytes.IndexByte(raw[at:], '\n'); i >= 0 {
			return at + i + 1
		}
		return len(raw)
	}
	type span struct{ start, end int }
	var tables []span
	var p unstable.Parser
	p.Reset(raw)
	inOtel, atTop := false, true
	for p.NextExpression() {
		node := p.Expression()
		if node.Kind != unstable.Table && node.Kind != unstable.ArrayTable && node.Kind != unstable.KeyValue {
			continue
		}
		key := node.Key()
		if !key.Next() {
			return nil, nil, false
		}
		first := key.Node()
		at := int(first.Raw.Offset)
		if node.Kind == unstable.KeyValue {
			if atTop && string(first.Data) == "otel" {
				return nil, nil, false
			}
			if inOtel {
				tables[len(tables)-1].end = lineEnd(int(node.Raw.Offset + node.Raw.Length))
			}
			continue
		}
		atTop, inOtel = false, string(first.Data) == "otel"
		if inOtel {
			tables = append(tables, span{lineStart(at), lineEnd(at)})
		}
	}
	if p.Error() != nil {
		return nil, nil, false
	}
	var out, cut bytes.Buffer
	from := 0
	for _, t := range tables {
		out.Write(raw[from:t.start])
		cut.Write(raw[t.start:t.end])
		from = t.end
	}
	out.Write(raw[from:])
	// A marker left behind would later bracket somebody else's settings.
	var kept bytes.Buffer
	for line := range bytes.Lines(out.Bytes()) {
		if text := string(bytes.TrimSpace(line)); text != otelBeginMarker && text != otelEndMarker {
			kept.Write(line)
		}
	}
	return kept.Bytes(), bytes.TrimSpace(cut.Bytes()), true
}

// withOtherOtelSettings puts what somebody else set in [otel] back into a
// document its table was cut out of.
func withOtherOtelSettings(rest []byte, extra map[string]any) ([]byte, bool) {
	if len(extra) == 0 {
		return rest, true
	}
	text, err := toml.Marshal(map[string]any{"otel": extra})
	if err != nil {
		return nil, false
	}
	out := bytes.Clone(rest)
	if len(out) > 0 {
		if out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		out = append(out, '\n')
	}
	return append(out, text...), true
}

// otelTables splits the text of [otel] tables at each [otel] header.
func otelTables(block []byte) [][]byte {
	var tables [][]byte
	for line := range bytes.Lines(block) {
		if len(tables) == 0 || bytes.HasPrefix(bytes.TrimSpace(line), []byte("[otel]")) {
			tables = append(tables, nil)
		}
		tables[len(tables)-1] = append(tables[len(tables)-1], line...)
	}
	return tables
}

// withoutRepeatedOtel removes every [otel] table from a file that does not
// parse because OpenBox's own is in it more than once, and returns the other
// settings those tables held. ok is false when the file has any other error,
// when one of the tables is not OpenBox's, or when they disagree about
// somebody else's setting.
func withoutRepeatedOtel(raw []byte) (out []byte, extra map[string]any, ok bool) {
	rest, block, ok := splitOwnedBlock(raw)
	if !ok {
		return nil, nil, false
	}
	if doc, err := decodeTOMLDoc(rest, ""); err != nil || doc["otel"] != nil {
		return nil, nil, false
	}
	tables := otelTables(block)
	extra = map[string]any{}
	for _, table := range tables {
		doc, err := decodeTOMLDoc(table, "")
		if err != nil || !isOpenBoxOtel(doc["otel"]) {
			return nil, nil, false
		}
		for key, value := range otherOtelSettings(doc["otel"]) {
			if was, exists := extra[key]; exists && !reflect.DeepEqual(was, value) {
				return nil, nil, false
			}
			extra[key] = value
		}
	}
	return rest, extra, len(tables) > 1
}

// onlyOwnOtelChanged reports that after still parses, differs from before in
// OpenBox's own [otel] settings alone, keeps extra in that table, and has
// OpenBox's settings exactly when owned says so. Nothing is written to
// config.toml that has not passed it: Codex does not start with a file it
// cannot parse.
func onlyOwnOtelChanged(before, after []byte, owned bool, extra map[string]any) bool {
	was, err := decodeTOMLDoc(before, "")
	if err != nil {
		return false
	}
	now, err := decodeTOMLDoc(after, "")
	if err != nil {
		return false
	}
	otel, exists := now["otel"]
	if owned != (exists && isOpenBoxOtel(otel)) || exists != (owned || len(extra) > 0) {
		return false
	}
	other := otherOtelSettings(otel)
	if len(other) != len(extra) || len(extra) > 0 && !reflect.DeepEqual(other, extra) {
		return false
	}
	delete(was, "otel")
	delete(now, "otel")
	return reflect.DeepEqual(was, now)
}

// commitTOMLFile writes content the way writeHooksFile does: one trailing
// newline, the permissions it had (0600 for a new file), atomic rename via hookflow's writer, so a partially
// written config.toml is never a state a crash can leave behind.
func commitTOMLFile(path string, content []byte) error {
	return writeHooksFile(path, content, "codex install: commit "+path)
}

// MergeOtel undoes one recorded change to config.toml that the developer
// edited since, in either direction: Pause took the OpenBox table out, setup
// put one in or changed it. Only that table moves, so their comments and
// layout stay. A table or exporter of their own is kept and reported as a
// conflict; removable says that recovery can go on once it is gone. ok is
// false when the change is not one of this table alone, or current does not
// parse.
func MergeOtel(before, after, current []byte) (out []byte, conflict, removable, ok bool) {
	was, err := decodeTOMLDoc(before, "config.toml")
	if err != nil {
		return nil, false, false, false
	}
	wrote, err := decodeTOMLDoc(after, "config.toml")
	if err != nil {
		return nil, false, false, false
	}
	had, left := isOpenBoxOtel(was["otel"]), isOpenBoxOtel(wrote["otel"])
	if had && !left {
		out, conflict, ok = mergePausedOtel(before, after, current)
		return out, conflict, true, ok
	}
	out, conflict, ok = mergeWrittenOtel(before, after, current, had, left)
	return out, conflict, !had, ok
}

// mergeWrittenOtel undoes a change that left an OpenBox table in the file: it
// goes, or holds again what it held before.
func mergeWrittenOtel(before, after, current []byte, had, left bool) ([]byte, bool, bool) {
	split := func(raw []byte, owned bool) (rest, block []byte, ok bool) {
		if !owned {
			return raw, nil, true
		}
		return splitOwnedBlock(raw)
	}
	beforeRest, want, beforeOK := split(before, had)
	afterRest, wrote, afterOK := split(after, left)
	if !beforeOK || !afterOK || !bytes.Equal(bytes.TrimRight(beforeRest, "\r\n"), bytes.TrimRight(afterRest, "\r\n")) {
		return nil, false, false
	}
	doc, err := decodeTOMLDoc(current, "config.toml")
	if err != nil {
		return nil, false, false
	}
	_, exists := doc["otel"]
	_, _, marked := ownedBlockSpan(current)
	switch {
	case !left:
		return current, false, true
	case !exists:
		return current, had || marked, true
	case !isOpenBoxOtel(doc["otel"]):
		return current, true, true
	}
	// Values, not bytes: Codex drops the markers when it rewrites the file.
	holds := func(block []byte) bool {
		table, err := decodeTOMLDoc(block, "")
		return err == nil && reflect.DeepEqual(table["otel"], doc["otel"])
	}
	out, _, ok := splitOwnedBlock(current)
	switch {
	case had && holds(want):
		return current, false, true
	case !ok || !holds(wrote):
		return current, true, true
	}
	var extra map[string]any
	if had {
		extra = otherOtelSettings(doc["otel"])
		out, ok = mergeOwnedBlock(current, want)
	}
	if !ok || !onlyOwnOtelChanged(current, out, had, extra) {
		return nil, false, false
	}
	return out, false, true
}

// mergePausedOtel restores only the exact previously owned region into a
// TOML document edited while paused. A foreign exporter stays untouched.
func mergePausedOtel(before, after, current []byte) ([]byte, bool, bool) {
	was, err := decodeTOMLDoc(before, "config.toml")
	if err != nil || !isOpenBoxOtel(was["otel"]) {
		return nil, false, false
	}
	extra := otherOtelSettings(was["otel"])
	withoutBlock, block, found := splitOwnedBlock(before)
	if found {
		withoutBlock, found = withOtherOtelSettings(withoutBlock, extra)
	}
	if !found || !bytes.Equal(bytes.TrimRight(withoutBlock, "\r\n"), bytes.TrimRight(after, "\r\n")) {
		return mergeWholePausedRegion(before, after, current)
	}
	doc, err := decodeTOMLDoc(current, "config.toml")
	if err != nil {
		return nil, false, false
	}
	_, _, marked := ownedBlockSpan(current)
	if otel, exists := doc["otel"]; exists && !(len(extra) > 0 && reflect.DeepEqual(otel, any(extra))) {
		_, now, ok := splitOwnedBlock(current)
		return current, !marked || !ok || !bytes.Equal(now, block), true
	}
	if marked {
		return current, true, true
	}
	out, ok := mergeOwnedBlock(current, block)
	if !ok || !onlyOwnOtelChanged(current, out, true, extra) {
		return nil, false, false
	}
	return out, false, true
}

// mergeWholePausedRegion resumes a pause that 0.3.4 or 0.4.0-rc.1 began. Those
// versions cut everything between the markers, with any table another program
// had put there, so all of it goes back.
func mergeWholePausedRegion(before, after, current []byte) ([]byte, bool, bool) {
	start, end, marked := ownedBlockSpan(before)
	if !marked || !bytes.Equal(bytes.TrimRight(slices.Concat(before[:start], before[end:]), "\r\n"), bytes.TrimRight(after, "\r\n")) {
		return nil, false, false
	}
	doc, err := decodeTOMLDoc(current, "config.toml")
	if err != nil {
		return nil, false, false
	}
	region := bytes.TrimSpace(before[start:end])
	curStart, curEnd, marked := ownedBlockSpan(current)
	if _, exists := doc["otel"]; exists {
		match := marked && bytes.Equal(bytes.TrimSpace(current[curStart:curEnd]), region)
		return current, !match, true
	}
	if marked {
		return current, true, true
	}
	body := bytes.TrimSuffix(bytes.TrimPrefix(region, []byte(otelBeginMarker)), []byte(otelEndMarker))
	out := bytes.Clone(current)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	out = append(out, ownedRegion(len(out) > 0, bytes.TrimSpace(body))...)
	// A table that was added again during the pause cannot be in it twice.
	if now, err := decodeTOMLDoc(out, ""); err != nil || !isOpenBoxOtel(now["otel"]) {
		return nil, false, false
	}
	return out, false, true
}
