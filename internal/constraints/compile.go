package constraints

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Check kinds: path_scope and design_tokens deny; judged and advisory never
// do until a judge exists.
const (
	KindCEL          = "cel"
	KindPathScope    = "path_scope"
	KindDesignTokens = "design_tokens"
	KindJudged       = "judged"
	KindAdvisory     = "advisory"
)

// DeveloperAdvisoryReason is the reason of an advisory check the developer
// set on a constraint (`openbox session constraint check --kind advisory`).
// Every other advisory check was a compiler fallback from before session
// rules were judged.
const DeveloperAdvisoryReason = "set by the developer: re-told to the agent, not checked"

// Check statuses: a compiled check is proposed until the developer confirms
// it with `openbox session constraint check --confirm`. Both enforce.
const (
	CheckProposed  = "proposed"
	CheckConfirmed = "confirmed"
)

// CheckApplicability is the scope derived from a compiled CEL condition.
type CheckApplicability struct {
	Kinds []string `json:"kinds,omitempty"`
	Paths []string `json:"paths,omitempty"`
}

// Check stores the compiled rule and its enforcement parameters.
type Check struct {
	Expr       string             `json:"expr,omitempty"`
	AppliesTo  CheckApplicability `json:"applies_to,omitzero"`
	Kind       string             `json:"kind"`
	Status     string             `json:"status"`
	Root       string             `json:"root,omitempty"`
	Deny       []string           `json:"deny,omitempty"`
	Allow      []string           `json:"allow,omitempty"`
	NeedsJudge bool               `json:"needs_judge,omitempty"`
	Allowlist  *TokenAllowlist    `json:"allowlist,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	// Applicability is what compilation said of the rule (action, workflow
	// or unclear) and CommandTriggers the command prefixes an action rule is
	// limited to. Both are optional: an older engine ignores them and a
	// check without them is not classified.
	Applicability   string   `json:"applicability,omitempty"`
	Subject         string   `json:"subject,omitempty"`
	CommandTriggers []string `json:"command_triggers,omitempty"`
}

// TokenAllowlist is a design_tokens check's ground truth: the normalised
// literal values the design system defines (Values), the files they were read
// from (Sources), and the absolute globs of the files the check covers.
type TokenAllowlist struct {
	Sources []string `json:"sources"`
	Values  []string `json:"values"`
	Files   []string `json:"files"`
}

// Enforcing reports whether the check can deny a call: a path_scope with at
// least one glob, or a design_tokens with an allowlist. judged and advisory
// never deny before a judge exists.
func (c Check) Enforcing() bool {
	switch c.Kind {
	case KindPathScope:
		return len(c.Deny)+len(c.Allow) > 0
	case KindDesignTokens:
		return c.Allowlist != nil && len(c.Allowlist.Files) > 0
	}
	return false
}

// checkAsker is the one helper call compilation needs; *lms.Client is one.
type checkAsker interface {
	Do(ctx context.Context, sess lms.Session, op string, payload any) (lms.Result, error)
}

// maxTargets bounds the target names one answer may carry.
const maxTargets = 64

// Compile asks the local model what kind of check constraint k is and which
// directories it names, then grounds the answer in the file system under
// root: names become existing directories, design_tokens gets an allowlist.
// It always returns a check: one that could not be compiled is advisory and
// says why. It runs in the detached extraction child, never on a hook path.
func Compile(ctx context.Context, c *lms.Client, sess lms.Session, k Constraint, root string) Check {
	if c == nil {
		c = &lms.Client{}
	}
	chk, err := compile(ctx, c, sess, k, root)
	if err != nil {
		return advisory(root, "the local model could not classify it ("+errorCode(err)+")")
	}
	return chk
}

func compile(ctx context.Context, a checkAsker, sess lms.Session, k Constraint, root string) (Check, error) {
	rev := k.Revision
	if rev < 1 {
		rev = 1
	}
	raw, err := a.Do(ctx, sess, lms.OpExtract, lms.ExtractPayload{
		Schema:   lms.SchemaConstraintCheck,
		Revision: rev,
		Prompts:  []string{k.Text},
	})
	if err != nil {
		return Check{}, err
	}
	var res lms.ConstraintCheckResult
	if err := raw.Decode(&res); err != nil {
		return Check{}, &lms.Error{Code: lms.CodeUnparseable, Message: err.Error()}
	}
	return buildCheck(res, root), nil
}

// ErrCompileRetry means a temporary inference failure left at least one
// active rule pending. State store failures are returned without this marker.
var ErrCompileRetry = errors.New("rule classification interrupted")

// retryableCompileFailure only retries temporary inference failures. A
// canceled caller, inaccessible queue, or incompatible helper stays pending.
func retryableCompileFailure(err error) bool {
	if u, ok := lms.AsUnavailable(err); ok {
		return u.Code == lms.UnavailableDeadline || u.Code == lms.UnavailableNoHelper
	}
	var le *lms.Error
	return errors.As(err, &le) || errors.Is(err, context.DeadlineExceeded)
}

// CompilePending compiles unchecked, active constraints sequentially and
// persists each result before starting the next rule. An optional prompt
// revision stops a worker when newer intent supersedes it.
func CompilePending(ctx context.Context, scope Scope, classify func(context.Context, lms.Session, Constraint, string) (Check, error), revision ...int) error {
	tool, sid := scope.Provider, scope.SessionID
	s, err := Load(scope)
	if err != nil {
		return err
	}
	currentRevision := func(st State) bool {
		return len(revision) == 0 || st.PromptRevision == revision[0]
	}
	if !currentRevision(s) {
		return nil
	}
	for _, k := range active(s) {
		if k.Check != nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("%w: %w", ErrCompileRetry, err)
			}
			return err
		}
		cctx, cancel := context.WithTimeout(ctx, lms.ExtractionDeadline)
		chk, err := classify(cctx, LMSSession(s), k, s.ProjectRoot)
		requestErr := cctx.Err()
		cancel()
		if errors.Is(requestErr, context.Canceled) {
			return requestErr
		}
		if err == nil {
			err = requestErr
		}
		if err != nil {
			if retryableCompileFailure(err) {
				return fmt.Errorf("constraints: compile %s: %w: %w", k.ID, ErrCompileRetry, err)
			}
			return fmt.Errorf("constraints: compile %s: %w", k.ID, err)
		}
		applied := false
		superseded := false
		if _, err := Update(scope, func(st *State) error {
			if !currentRevision(*st) {
				superseded = true
				return nil
			}
			m, i := st.constraint(k.ID)
			if m != nil {
				cur := &m.Constraints[i]
				if cur.UID == k.UID && !cur.Released && cur.Check == nil {
					cur.Check = &chk
					applied = true
				}
			}
			return nil
		}); err != nil {
			return err
		}
		outcome := "skipped"
		if applied {
			outcome = "applied"
		}
		lmstrace.Emit(trace.Record{Provider: tool, SessionID: sid, Stage: "lms.constraint.compile", Outcome: outcome,
			Summary: fmt.Sprintf("%s kind=%s enforcing=%t", k.ID, chk.Kind, chk.Enforcing()),
			Detail:  map[string]any{"constraint": k.Text, "check": chk}})
		if superseded {
			return nil
		}
	}
	return nil
}

func advisory(root, reason string) Check {
	return Check{Kind: KindAdvisory, Status: CheckProposed, Root: root, Reason: reason}
}

// buildCheck grounds a model answer in the file system under root.
func buildCheck(res lms.ConstraintCheckResult, root string) Check {
	if !targetsFit(res.DenyTargets) || !targetsFit(res.AllowTargets) {
		return advisory(root, "model targets exceed transport bounds; no partial scope was compiled")
	}
	deny, allow := res.DenyTargets, res.AllowTargets
	switch res.Kind {
	case lms.CheckKindPathScope:
		if root == "" {
			return advisory(root, "the session has no project root to resolve directories against")
		}
		if len(deny)+len(allow) == 0 {
			return advisory(root, "the constraint names no directory")
		}
		c := Check{Kind: KindPathScope, Status: CheckProposed, Root: root, NeedsJudge: res.NeedsJudge}
		for _, side := range []struct {
			names []string
			out   *[]string
		}{{deny, &c.Deny}, {allow, &c.Allow}} {
			for _, name := range side.names {
				dirs := resolveTarget(root, name)
				if len(dirs) == 0 {
					return advisory(root, fmt.Sprintf("target %q does not name a directory under %s or beside it", name, root))
				}
				for _, d := range dirs {
					*side.out = appendUnique(*side.out, filepath.ToSlash(d)+"/**")
				}
			}
		}
		return c
	case lms.CheckKindDesignTokens:
		return designTokensCheck(append(allow, deny...), root)
	case lms.CheckKindJudged:
		c := advisory(root, "the selected model judges each change against it and asks you when it may be broken; it never blocks")
		c.Kind, c.NeedsJudge = KindJudged, true
		return c
	case lms.CheckKindAdvisory:
		return advisory(root, "not a rule about paths or design tokens; it is re-told to the agent but not checked")
	}
	return advisory(root, fmt.Sprintf("the local model answered an unknown kind %q", res.Kind))
}

func targetsFit(targets []string) bool {
	if len(targets) > maxTargets {
		return false
	}
	for _, target := range targets {
		if strings.TrimSpace(target) == "" || len([]rune(target)) > 200 {
			return false
		}
	}
	return true
}

func appendUnique(list []string, v string) []string {
	for _, have := range list {
		if have == v {
			return list
		}
	}
	return append(list, v)
}

// ---- target resolution ----

var (
	fillerWords   = map[string]bool{"the": true, "a": true, "an": true, "our": true, "code": true, "repo": true, "repository": true, "folder": true, "directory": true, "dir": true, "project": true, "service": true, "package": true, "module": true, "files": true, "codebase": true}
	frontendWords = map[string]bool{"frontend": true, "front-end": true, "fe": true, "ui": true, "web": true, "client": true}
	// frontendNameHints prefer, among several React/Vue/Svelte repos, the
	// ones whose name says they are the frontend (example-fe over a docs site).
	frontendNameHints = map[string]bool{"fe": true, "frontend": true, "web": true, "ui": true, "client": true, "dashboard": true, "app": true}
	frontendSubdirs   = []string{"src", "app", "web"}
	skipDirs          = map[string]bool{"node_modules": true, ".git": true, "dist": true, "build": true, ".next": true, "out": true, "coverage": true, "vendor": true, ".turbo": true, ".cache": true}
)

// resolveTarget turns a target name into existing directories (canonical):
// a path under root or beside it, a child or sibling repo named (case
// folded, filler words dropped, or by one dash-separated segment when only
// one directory carries it), or for "frontend" the known frontend
// directories. Anything else is nil: the caller makes the check advisory.
func resolveTarget(root, name string) []string {
	if root == "" {
		return nil
	}
	name = strings.Trim(strings.TrimSpace(name), "\"'`")
	name = strings.TrimSuffix(strings.TrimSuffix(filepath.ToSlash(name), "/**"), "/")
	if name == "" {
		return nil
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return nil
		}
	}
	if filepath.IsAbs(name) {
		if isDir(name) {
			return []string{Canonical(name)}
		}
		return nil
	}
	parent := filepath.Dir(root)
	hasSibling := parent != root
	if strings.Contains(name, "/") {
		for _, base := range []string{root, parent} {
			if d := filepath.Join(base, filepath.FromSlash(name)); isDir(d) && (base == root || hasSibling) {
				return []string{Canonical(d)}
			}
		}
		return nil
	}
	if d := childNamed(root, name); d != "" {
		return []string{d}
	}
	if hasSibling && !strings.EqualFold(filepath.Base(root), name) {
		if d := childNamed(parent, name); d != "" {
			return []string{d}
		}
	}
	var kept []string
	for _, w := range strings.Fields(strings.ToLower(strings.ReplaceAll(name, "_", " "))) {
		if !fillerWords[w] {
			kept = append(kept, w)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	joined := strings.Join(kept, "-")
	if frontendWords[joined] {
		return frontendDirs(root)
	}
	if d := childNamed(root, joined); d != "" {
		return []string{d}
	}
	if hasSibling {
		if d := childNamed(parent, joined); d != "" && filepath.Base(d) != filepath.Base(Canonical(root)) {
			return []string{d}
		}
	}
	if len(kept) == 1 {
		if d := childBySegment(root, kept[0]); d != "" {
			return []string{d}
		}
		if hasSibling {
			if d := childBySegment(parent, kept[0]); d != "" && d != Canonical(root) {
				return []string{d}
			}
		}
	}
	return nil
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func childDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, ".") || skipDirs[n] || !isDir(filepath.Join(dir, n)) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// childNamed is dir's child directory called name, exact first, then case
// folded, with the name as it is on disk.
func childNamed(dir, name string) string {
	children := childDirs(dir)
	for _, c := range children {
		if c == name {
			return Canonical(filepath.Join(dir, c))
		}
	}
	for _, c := range children {
		if strings.EqualFold(c, name) {
			return Canonical(filepath.Join(dir, c))
		}
	}
	return ""
}

func nameSegments(n string) []string {
	return strings.FieldsFunc(strings.ToLower(n), func(r rune) bool { return r == '-' || r == '_' || r == '.' })
}

// childBySegment is the one child of dir with word as a name segment
// ("backend" -> example-backend); empty when none or several match.
func childBySegment(dir, word string) string {
	found := ""
	for _, c := range childDirs(dir) {
		for _, seg := range nameSegments(c) {
			if seg == word {
				if found != "" {
					return ""
				}
				found = c
				break
			}
		}
	}
	if found == "" {
		return ""
	}
	return Canonical(filepath.Join(dir, found))
}

// pkgInfo is what a package.json says about the frontend framework.
type pkgInfo struct {
	react, vue, svelte bool
}

func (p pkgInfo) frontend() bool { return p.react || p.vue || p.svelte }

func readPkg(dir string) (pkgInfo, bool) {
	b, err := readChangeFile(filepath.Join(dir, "package.json"))
	if err != nil || len(b) > MaxChangeBody {
		return pkgInfo{}, false
	}
	var p struct {
		Dependencies     map[string]any `json:"dependencies"`
		DevDependencies  map[string]any `json:"devDependencies"`
		PeerDependencies map[string]any `json:"peerDependencies"`
	}
	if json.Unmarshal(b, &p) != nil {
		return pkgInfo{}, false
	}
	has := func(names ...string) bool {
		for _, n := range names {
			for _, deps := range []map[string]any{p.Dependencies, p.DevDependencies, p.PeerDependencies} {
				if _, ok := deps[n]; ok {
					return true
				}
			}
		}
		return false
	}
	return pkgInfo{react: has("react", "next"), vue: has("vue", "nuxt"), svelte: has("svelte", "@sveltejs/kit")}, true
}

// frontendDirs are the frontend directories for root: its src/, app/ or
// web/ when root is a React, Vue or Svelte repo; such a subdirectory with
// its own package.json; else the child repos that are, preferring the ones
// named as the frontend.
func frontendDirs(root string) []string {
	if p, ok := readPkg(root); ok && p.frontend() {
		var out []string
		for _, sub := range frontendSubdirs {
			if d := filepath.Join(root, sub); isDir(d) {
				out = append(out, Canonical(d))
			}
		}
		if len(out) == 0 {
			out = []string{Canonical(root)}
		}
		return out
	}
	var out []string
	for _, sub := range frontendSubdirs {
		if p, ok := readPkg(filepath.Join(root, sub)); ok && p.frontend() {
			out = append(out, Canonical(filepath.Join(root, sub)))
		}
	}
	if len(out) > 0 {
		return out
	}
	var all, preferred []string
	for _, c := range childDirs(root) {
		if p, ok := readPkg(filepath.Join(root, c)); ok && p.frontend() {
			d := Canonical(filepath.Join(root, c))
			all = append(all, d)
			for _, seg := range nameSegments(c) {
				if frontendNameHints[seg] {
					preferred = append(preferred, d)
					break
				}
			}
		}
	}
	if len(preferred) > 0 {
		return preferred
	}
	return all
}

// ---- design tokens ----

const designSystemFile = ".openbox/design-system.yaml"

// designTokensCheck builds the allowlist for the named (or, by default, the
// frontend) directories: .openbox/design-system.yaml in the repo, else every
// @theme block in the repo's CSS. With neither it is advisory and needs a
// judge.
func designTokensCheck(targets []string, root string) Check {
	if root == "" {
		c := advisory(root, "the session has no project root to look for a design system in")
		c.NeedsJudge = true
		return c
	}
	var dirs []string
	for _, t := range targets {
		for _, d := range resolveTarget(root, t) {
			dirs = appendUnique(dirs, d)
		}
	}
	if len(dirs) == 0 {
		dirs = resolveTarget(root, "frontend")
	}
	if len(dirs) == 0 {
		dirs = []string{Canonical(root)}
	}
	merged := &TokenAllowlist{}
	values := map[string]bool{}
	for _, dir := range dirs {
		repo := repoOf(dir)
		a, err := allowlistFor(repo, dir)
		if err != nil {
			c := advisory(root, err.Error())
			c.NeedsJudge = true
			return c
		}
		if a == nil {
			continue
		}
		for _, s := range a.Sources {
			merged.Sources = appendUnique(merged.Sources, s)
		}
		for _, f := range a.Files {
			merged.Files = appendUnique(merged.Files, f)
		}
		for _, v := range a.Values {
			values[v] = true
		}
	}
	if len(merged.Sources) == 0 {
		c := advisory(root, "no design-system allowlist found: add "+designSystemFile+" (token_files, allow_values, files) or an @theme block to the repo's CSS")
		c.NeedsJudge = true
		return c
	}
	for v := range values {
		merged.Values = append(merged.Values, v)
	}
	sort.Strings(merged.Values)
	return Check{Kind: KindDesignTokens, Status: CheckProposed, Root: root, Allowlist: merged}
}

// repoOf is the package root a directory belongs to: itself, or its parent
// for a src/, app/ or web/ directory, when that holds the package.json.
func repoOf(dir string) string {
	if fileExists(filepath.Join(dir, "package.json")) {
		return dir
	}
	if parent := filepath.Dir(dir); fileExists(filepath.Join(parent, "package.json")) {
		return parent
	}
	return dir
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

// defaultTokenFiles is the glob of files a design_tokens check covers when
// the design system does not say: the source directory's TypeScript (else
// JavaScript), framework component and CSS files.
func defaultTokenFiles(repo, dir string) string {
	base := dir
	if dir == repo && isDir(filepath.Join(repo, "src")) {
		base = filepath.Join(repo, "src")
	}
	p, _ := readPkg(repo)
	var exts []string
	if fileExists(filepath.Join(repo, "tsconfig.json")) {
		exts = append(exts, "ts", "tsx")
	} else {
		exts = append(exts, "js", "jsx")
	}
	if p.vue {
		exts = append(exts, "vue")
	}
	if p.svelte {
		exts = append(exts, "svelte")
	}
	exts = append(exts, "css")
	return filepath.ToSlash(base) + "/**/*.{" + strings.Join(exts, ",") + "}"
}

// allowlistFor reads the repo's design system: the yaml file when present
// (an unreadable one is an error, not a silent fallback), else the @theme
// blocks. nil when there is neither.
func allowlistFor(repo, dir string) (*TokenAllowlist, error) {
	yamlPath := filepath.Join(repo, filepath.FromSlash(designSystemFile))
	if raw, err := readChangeFile(yamlPath); err == nil {
		return yamlAllowlist(repo, dir, yamlPath, string(raw))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s is unreadable: %v", designSystemFile, err)
	}
	a := themeAllowlist(repo)
	if a == nil {
		return nil, nil
	}
	a.Files = []string{defaultTokenFiles(repo, dir)}
	return a, nil
}

func yamlAllowlist(repo, dir, yamlPath, raw string) (*TokenAllowlist, error) {
	doc, err := parseSimpleYAML(raw)
	if err != nil {
		return nil, fmt.Errorf("%s did not parse: %v", designSystemFile, err)
	}
	a := &TokenAllowlist{Sources: []string{yamlPath}}
	values := map[string]bool{}
	for _, f := range doc["token_files"] {
		p := f
		if !filepath.IsAbs(p) {
			p = filepath.Join(repo, filepath.FromSlash(f))
		}
		b, err := readChangeFile(p)
		if err != nil {
			return nil, fmt.Errorf("%s names token file %s, which is unreadable: %v", designSystemFile, f, err)
		}
		a.Sources = append(a.Sources, p)
		for _, v := range declaredValues(string(b)) {
			values[v] = true
		}
	}
	for _, v := range doc["allow_values"] {
		values[NormaliseTokenValue(v)] = true
	}
	if len(doc["token_files"])+len(doc["allow_values"]) == 0 {
		return nil, fmt.Errorf("%s has neither token_files nor allow_values", designSystemFile)
	}
	for _, g := range doc["files"] {
		if !filepath.IsAbs(g) {
			g = filepath.ToSlash(filepath.Join(repo, filepath.FromSlash(g)))
		}
		a.Files = appendUnique(a.Files, g)
	}
	if len(a.Files) == 0 {
		a.Files = []string{defaultTokenFiles(repo, dir)}
	}
	for v := range values {
		a.Values = append(a.Values, v)
	}
	sort.Strings(a.Values)
	return a, nil
}

// maxThemeScan bounds the directory walk for CSS files with @theme blocks.
const maxThemeScan = 5000

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	themeOpen  = regexp.MustCompile(`@theme\b[^{;]*\{`)
	cssDecl    = regexp.MustCompile(`--[\w-]+\s*:\s*([^;}]+)`)
	cssValue   = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|[0-9]*\.?[0-9]+px\b|rgba?\([^)]*\)`)
)

// themeAllowlist collects the literal values declared in every @theme block
// of the repo's CSS (dependencies and build output skipped).
func themeAllowlist(repo string) *TokenAllowlist {
	a := &TokenAllowlist{}
	values := map[string]bool{}
	seen := 0
	_ = filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if seen++; seen > maxThemeScan {
			return filepath.SkipAll
		}
		if d.IsDir() {
			if p != repo && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".css") {
			return nil
		}
		b, err := readChangeFile(p)
		if err != nil {
			return nil
		}
		blocks := themeBlocks(string(b))
		if len(blocks) == 0 {
			return nil
		}
		a.Sources = append(a.Sources, p)
		for _, blk := range blocks {
			for _, v := range declaredValues(blk) {
				values[v] = true
			}
		}
		return nil
	})
	if len(a.Sources) == 0 {
		return nil
	}
	for v := range values {
		a.Values = append(a.Values, v)
	}
	sort.Strings(a.Values)
	return a
}

// themeBlocks returns the bodies of the @theme blocks in a stylesheet.
func themeBlocks(css string) []string {
	css = cssComment.ReplaceAllString(css, "")
	var out []string
	for _, loc := range themeOpen.FindAllStringIndex(css, -1) {
		depth, start := 1, loc[1]
		for i := start; i < len(css); i++ {
			switch css[i] {
			case '{':
				depth++
			case '}':
				depth--
			}
			if depth == 0 {
				out = append(out, css[start:i])
				break
			}
		}
	}
	return out
}

// declaredValues are the normalised literal values (hex, px, rgb) in the
// custom-property declarations of a CSS fragment.
func declaredValues(css string) []string {
	css = cssComment.ReplaceAllString(css, "")
	var out []string
	for _, m := range cssDecl.FindAllStringSubmatch(css, -1) {
		for _, v := range cssValue.FindAllString(m[1], -1) {
			out = append(out, NormaliseTokenValue(v))
		}
	}
	return out
}

// parseSimpleYAML reads the subset of YAML a design-system file needs:
// top-level keys holding a block list ("- item"), a flow list ("[a, b]") or
// one scalar; # comments; quoted or plain items. Anything else is an error.
func parseSimpleYAML(text string) (map[string][]string, error) {
	out := map[string][]string{}
	key := ""
	for n, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(stripYAMLComment(line), " \t")
		if strings.TrimSpace(line) == "" || strings.TrimSpace(line) == "---" {
			continue
		}
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed != line && strings.HasPrefix(trimmed, "-") {
			if key == "" {
				return nil, fmt.Errorf("line %d: a list item outside a key", n+1)
			}
			if item := unquoteYAML(strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))); item != "" {
				out[key] = append(out[key], item)
			}
			continue
		}
		colon := strings.IndexByte(line, ':')
		if trimmed != line || colon <= 0 {
			return nil, fmt.Errorf("line %d: expected `key:` or `  - item`", n+1)
		}
		key = strings.TrimSpace(line[:colon])
		rest := strings.TrimSpace(line[colon+1:])
		out[key] = out[key][:0:0]
		switch {
		case rest == "":
		case strings.HasPrefix(rest, "["):
			if !strings.HasSuffix(rest, "]") {
				return nil, fmt.Errorf("line %d: unterminated flow list", n+1)
			}
			for _, item := range splitFlowList(rest[1 : len(rest)-1]) {
				if item = unquoteYAML(strings.TrimSpace(item)); item != "" {
					out[key] = append(out[key], item)
				}
			}
		default:
			out[key] = append(out[key], unquoteYAML(rest))
		}
	}
	return out, nil
}

// stripYAMLComment cuts a # comment: one at the line start or after
// whitespace, outside quotes (so "#ff5a1f" quoted is a value).
func stripYAMLComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return line[:i]
		}
	}
	return line
}

// splitFlowList splits a flow list body on commas outside quotes and
// braces (a glob's {a,b} stays whole).
func splitFlowList(s string) []string {
	var out []string
	var quote byte
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '{':
			depth++
		case c == '}':
			depth--
		case c == ',' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func unquoteYAML(s string) string {
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

// ---- developer edits ----

// CheckEdit is the developer's correction of one constraint's check. Kind
// "" keeps the kind. Deny and Allow replace their lists only when SetDeny or
// SetAllow is true (an empty list clears it); each entry is a glob, a path,
// or a target name resolved like the model's. Confirm marks the check
// confirmed.
type CheckEdit struct {
	Kind              string
	Deny, Allow       []string
	SetDeny, SetAllow bool
	Confirm           bool
}

// ValidKind reports whether k is a check kind.
func ValidKind(k string) bool {
	switch k {
	case KindPathScope, KindDesignTokens, KindJudged, KindAdvisory:
		return true
	}
	return false
}

// EditCheck applies e to constraint id's check in s and returns the
// constraint as changed. It never calls the model: a design_tokens kind is
// grounded from the repo's files alone.
func EditCheck(s *State, id string, e CheckEdit) (Constraint, error) {
	m, idx := s.constraint(id)
	if m == nil {
		return Constraint{}, fmt.Errorf("no constraint %s in this session", id)
	}
	k := &m.Constraints[idx]
	if k.Released {
		return Constraint{}, fmt.Errorf("%s is released; it has no check", id)
	}
	root := s.ProjectRoot
	var cur *Check
	if k.Check != nil {
		cc := *k.Check
		cur = &cc
	}
	if e.Kind != "" {
		if !ValidKind(e.Kind) {
			return Constraint{}, fmt.Errorf("unknown check kind %q (one of: %s, %s, %s, %s)", e.Kind, KindPathScope, KindDesignTokens, KindJudged, KindAdvisory)
		}
		if cur == nil || cur.Kind != e.Kind {
			status := CheckProposed
			if cur != nil {
				status = cur.Status
			}
			var next Check
			switch e.Kind {
			case KindDesignTokens:
				next = designTokensCheck(nil, root)
			case KindPathScope:
				next = Check{Kind: KindPathScope, Root: root}
			case KindJudged:
				next = Check{Kind: KindJudged, Root: root, NeedsJudge: true, Reason: "set by the developer; checked once the local judge exists"}
			default:
				next = Check{Kind: KindAdvisory, Root: root, Reason: DeveloperAdvisoryReason}
			}
			next.Status = status
			cur = &next
		}
	}
	if e.SetDeny || e.SetAllow {
		if cur == nil {
			cur = &Check{Kind: KindPathScope, Status: CheckProposed, Root: root}
		}
		if cur.Kind != KindPathScope {
			return Constraint{}, fmt.Errorf("%s: --deny and --allow apply to a path_scope check; add --kind %s", id, KindPathScope)
		}
		for _, side := range []struct {
			set   bool
			globs []string
			out   *[]string
		}{{e.SetDeny, e.Deny, &cur.Deny}, {e.SetAllow, e.Allow, &cur.Allow}} {
			if !side.set {
				continue
			}
			var resolved []string
			for _, g := range side.globs {
				rs, err := resolveGlob(root, g)
				if err != nil {
					return Constraint{}, fmt.Errorf("%s: %v", id, err)
				}
				for _, r := range rs {
					resolved = appendUnique(resolved, r)
				}
			}
			*side.out = resolved
		}
		cur.Reason = ""
	}
	if cur == nil {
		if e.Confirm {
			return Constraint{}, fmt.Errorf("%s has no check yet (one is proposed after the next prompt); set it with --kind, --deny or --allow", id)
		}
		return *k, nil
	}
	if cur.Kind == KindPathScope && len(cur.Deny)+len(cur.Allow) == 0 {
		return Constraint{}, fmt.Errorf("%s: a path_scope check needs --deny or --allow", id)
	}
	if e.Confirm {
		cur.Status = CheckConfirmed
	} else if cur.Status == "" {
		cur.Status = CheckProposed
	}
	promote := e.Confirm && m == &s.Extracted
	if !promote && reflect.DeepEqual(cur, k.Check) {
		return *k, nil
	}
	k.Check = cur
	k.Revision = s.MemoryRevision() + 1
	delete(s.Pending, id)
	if promote {
		accepted := *k
		s.Accepted.Goal.Revision = k.Revision
		s.Accepted.Constraints = append(s.Accepted.Constraints, accepted)
		s.Extracted.Constraints = slices.Delete(s.Extracted.Constraints, idx, idx+1)
		return accepted, nil
	}
	m.Goal.Revision = k.Revision
	return *k, nil
}

// resolveGlob turns one developer-given scope into absolute globs: a glob
// as written (relative ones under root), else a name or path resolved to
// existing directories, else the path itself, each as <dir>/**.
func resolveGlob(root, g string) ([]string, error) {
	g = strings.TrimSpace(g)
	if g == "" {
		return nil, errors.New("an empty glob")
	}
	if strings.ContainsAny(g, "*?[{") {
		if !filepath.IsAbs(g) {
			if root == "" {
				return nil, fmt.Errorf("relative glob %q with no project root", g)
			}
			g = filepath.Join(root, g)
		}
		return []string{filepath.ToSlash(g)}, nil
	}
	if dirs := resolveTarget(root, g); len(dirs) > 0 {
		out := make([]string, len(dirs))
		for i, d := range dirs {
			out[i] = filepath.ToSlash(d) + "/**"
		}
		return out, nil
	}
	p, err := absolute(root, g)
	if err != nil {
		return nil, err
	}
	return []string{filepath.ToSlash(p) + "/**"}, nil
}

// Summary is the one-line form `openbox session show` prints: path_scope
// globs absolute (exactly what is enforced), design-token files relative to
// the project root.
func (c Check) Summary() string {
	rel := func(p string) string {
		if r := relativeTo(filepath.FromSlash(p), c.Root); r != "" {
			return r
		}
		if r := relativeTo(filepath.FromSlash(p), Canonical(c.Root)); r != "" {
			return r
		}
		return p
	}
	var b strings.Builder
	b.WriteString(c.Kind)
	switch c.Kind {
	case KindPathScope:
		if len(c.Deny) > 0 {
			b.WriteString(" deny " + strings.Join(c.Deny, ", "))
		}
		if len(c.Allow) > 0 {
			b.WriteString(" allow " + strings.Join(c.Allow, ", "))
		}
	case KindDesignTokens:
		if a := c.Allowlist; a != nil {
			var src, files []string
			for _, s := range a.Sources {
				src = append(src, rel(s))
			}
			for _, f := range a.Files {
				files = append(files, rel(f))
			}
			fmt.Fprintf(&b, " allowlist from %s (%d values), files %s", strings.Join(src, ", "), len(a.Values), strings.Join(files, ", "))
		}
	}
	if c.Reason != "" {
		b.WriteString(": " + c.Reason)
	}
	b.WriteString(" (" + c.Status + ")")
	return b.String()
}

// AllowlistFromReference builds a design_tokens allowlist from one
// repo-relative reference an organization's rule names: a design-system YAML
// file (token_files / allow_values) or a CSS file whose custom-property
// declarations are the allowed values. files are repo-relative globs of the
// files the check covers. An unreadable or unsupported reference is an
// error: the caller reports the check unavailable, never a pass.
func AllowlistFromReference(repo, ref string, files []string) (*TokenAllowlist, error) {
	refPath := filepath.Join(repo, filepath.FromSlash(ref))
	raw, err := readChangeFile(refPath)
	if err != nil {
		return nil, fmt.Errorf("allowlist reference %s is unreadable: %v", ref, err)
	}
	var a *TokenAllowlist
	switch strings.ToLower(filepath.Ext(ref)) {
	case ".yaml", ".yml":
		if a, err = yamlAllowlist(repo, repo, refPath, string(raw)); err != nil {
			return nil, err
		}
	case ".css":
		a = &TokenAllowlist{Sources: []string{refPath}}
		seen := map[string]bool{}
		for _, v := range declaredValues(string(raw)) {
			if !seen[v] {
				seen[v] = true
				a.Values = append(a.Values, v)
			}
		}
		sort.Strings(a.Values)
	default:
		return nil, fmt.Errorf("allowlist reference %s is not a YAML or CSS file", ref)
	}
	a.Files = nil
	for _, g := range files {
		a.Files = appendUnique(a.Files, filepath.ToSlash(filepath.Join(repo, filepath.FromSlash(g))))
	}
	return a, nil
}
