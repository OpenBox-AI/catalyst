package systemscan

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Adapted from PanGuard panguard-skill-auditor and panguard-scan, 83b16f80.
// Copyright (c) 2025-2026 Panguard AI Team. See third_party/panguard/LICENSE.
const (
	skillMaxDepth       = 8
	skillMaxScriptBytes = 256 << 10
	skillMaxScripts     = 200
	skillMaxScriptTotal = 2 << 20
	skillMaxSecretBytes = 500 << 10
	skillMaxASTBytes    = 1000000
	skillMaxBytecode    = 2 << 20
)

var (
	skillScriptExt       = strings.Fields(".py .pyw .js .mjs .cjs .ts .mts .cts .sh .bash .zsh .ps1 .psm1 .bat .cmd .vbs .rb .pl .php")
	skillSecretExt       = strings.Fields(".ts .tsx .js .jsx .mjs .cjs .py .go .java .php .rb .cs .rs .cpp .c .h .yaml .yml .json .toml .ini .cfg .conf .properties .xml .pem .key .crt .cert")
	skillScriptExclude   = strings.Fields(".git node_modules __pycache__ .venv venv site-packages vendor")
	skillSecretExclude   = strings.Fields("node_modules .git dist build coverage vendor .next __pycache__")
	skillASTExclude      = strings.Fields("node_modules .git dist build out vendor .venv venv __pycache__")
	skillBytecodeExclude = []string{".git", "node_modules"}
	skillFirstDirs       = strings.Fields("scripts bin hooks src lib")
	skillLastDirs        = strings.Fields("dist build .next target coverage")
)

// SourceFile is a bounded copy of a regular file from a skill or project.
type SourceFile struct {
	RelativePath string
	Content      []byte
}

// StructuralHit carries rule metadata and source line without matched text.
type StructuralHit struct {
	RelativePath, RuleID, Title string
	Severity                    Severity
	Line                        int
}

// StructuralScanner is an optional local evaluator. It reports false
// when its input could not be fully inspected.
type StructuralScanner func(context.Context, []SourceFile) ([]StructuralHit, bool)

type skillWalkMask uint8

const (
	skillScript skillWalkMask = 1 << iota
	skillSecrets
	skillBytecode
	skillAST
)

type skillFiles struct {
	scripts, secrets, bytecode, ast  []SourceFile
	scriptIncomplete, deepIncomplete bool
	rootOpened                       bool
}

func (d *discovery) auditSkillBundles(ctx context.Context, engine scanEngine, r *SafeReader, structural StructuralScanner, a artifact, matched map[string]Severity) {
	byDir := make(map[string][]Location)
	for _, loc := range a.locations {
		if loc.Path == "" {
			d.skipSkillLocations([]Location{loc}, "The skill directory could not be addressed safely.")
		} else if strings.EqualFold(filepath.Base(loc.Path), "SKILL.md") {
			dir := filepath.Dir(loc.Path)
			byDir[dir] = append(byDir[dir], loc)
		}
	}
	for _, dir := range sortedKeys(byDir) {
		locations := byDir[dir]
		mask := skillScript | skillSecrets | skillBytecode
		if structural != nil {
			mask |= skillAST
		}
		files := r.collectSourceFiles(dir, mask)
		add := func(rel, id, title, category string, severity Severity, evidence *Evidence) {
			d.recordSkillFinding(Finding{Kind: Skill, Locations: skillFileLocations(locations, dir, rel),
				RuleID: id, Title: title, Category: category, Severity: severity, Evidence: evidence}, matched, false)
		}
		if scanBundledScripts(ctx, engine, files.scripts, add) || files.scriptIncomplete {
			files.scriptIncomplete = true
			add("", "atr-scripts-incomplete", "Some bundled scripts were not scanned", "atr", High, unavailableSkillEvidence())
		}
		for i, file := range files.bytecode {
			severity, title := auditCompiledBytecode(file)
			add(file.RelativePath, fmt.Sprintf("code-compiled-bytecode-%d", i+1), title, "code", severity, unavailableSkillEvidence())
		}
		for _, file := range files.secrets {
			auditBundledSecrets(file, "secret-", add)
		}
		if structural == nil && !d.deep {
			// Only a deep scan runs the structural rules, so a standard one missed nothing.
			d.eachProvider(locations, func(p *ProviderState) { d.notCovered(p.Name, "skill_deep_scan") })
		} else if structural == nil {
			d.skipSkillLocations(locations, "Semgrep structural analysis was unavailable.")
		} else {
			hits, complete := structural(ctx, files.ast)
			for _, hit := range hits {
				evidence := &Evidence{Mapping: "source", Line: hit.Line, EndLine: hit.Line}
				add(hit.RelativePath, "code-"+hit.RuleID, hit.Title, "code", hit.Severity, evidence)
			}
			if !complete {
				d.skipSkillLocations(locations, "Semgrep did not complete structural analysis.")
			}
		}
		if files.scriptIncomplete || files.deepIncomplete {
			d.skipSkillLocations(locations, "Some skill source files could not be inspected within the scan limits.")
		}
	}
}

type skillFindingWriter func(relativePath, id, title, category string, severity Severity, evidence *Evidence)

func scanBundledScripts(ctx context.Context, engine scanEngine, scripts []SourceFile, add skillFindingWriter) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	seen := make(map[string]bool)
	incomplete := false
	for _, file := range scripts {
		if ctx.Err() != nil {
			return true
		}
		for _, hit := range engine.ScanSkill(ctx, string(file.Content)) {
			if hit.Unavailable {
				incomplete = true
				continue
			}
			rule := engine.Rule(hit.RuleID)
			if rule == nil || seen[hit.RuleID] || !(strings.EqualFold(rule.Maturity, "stable") || strings.EqualFold(rule.Maturity, "test")) {
				continue
			}
			seen[hit.RuleID] = true
			add(file.RelativePath, rule.ID, rule.Title, rule.Category, Severity(rule.Severity), unavailableSkillEvidence())
		}
	}
	return incomplete || ctx.Err() != nil
}

func (d *discovery) skipSkillLocations(locations []Location, detail string) {
	d.eachProvider(locations, func(p *ProviderState) { p.Skipped++ })
	d.skip(nil, Skill, locations[0], SkillDeepScanUnavailable, detail)
}

func unavailableSkillEvidence() *Evidence { return &Evidence{Mapping: "unavailable"} }

func skillFileLocations(locations []Location, dir, relativePath string) []Location {
	if relativePath == "" {
		return locations
	}
	local := slices.Clone(locations)
	for i := range local {
		local[i].Path, local[i].DetailsUnavailable = localPath(filepath.Join(dir, filepath.FromSlash(relativePath)))
		local[i].Selector = localText(relativePath, maxLabelBytes)
	}
	return local
}

func (d *discovery) auditProjectStructure(ctx context.Context, r *SafeReader, structural StructuralScanner) {
	loc := Location{Scope: "project", Label: "Project source"}
	if len(d.roots) == 0 {
		d.skip(nil, ProjectSource, loc, ProjectDeepScanUnavailable, "No known project roots were available for structural analysis.")
		return
	}
	for i, root := range d.roots {
		loc.RootOrdinal = i + 1
		d.result.Summary.Discovered++
		mask := skillSecrets
		if structural != nil {
			mask |= skillAST
		}
		files := r.collectSourceFiles(root, mask)
		add := func(rel, id, title, category string, severity Severity, evidence *Evidence) {
			d.recordFinding(Finding{Kind: ProjectSource, Locations: skillFileLocations([]Location{loc}, root, rel),
				RuleID: id, Title: title, Category: category, Severity: severity, Evidence: evidence})
		}
		for _, file := range files.secrets {
			auditBundledSecrets(file, "", add)
		}
		if files.rootOpened {
			d.result.Summary.Scanned++
		}
		if structural == nil {
			d.skip(nil, ProjectSource, loc, ProjectDeepScanUnavailable, "Semgrep and both local rule packs are required for structural analysis.")
		} else {
			hits, complete := structural(ctx, files.ast)
			for _, hit := range hits {
				add(hit.RelativePath, hit.RuleID, hit.Title, "code", hit.Severity,
					&Evidence{Mapping: "source", Line: hit.Line, EndLine: hit.Line})
			}
			if !complete {
				d.skip(nil, ProjectSource, loc, ProjectDeepScanUnavailable, "Semgrep did not complete structural analysis.")
			}
		}
		if files.deepIncomplete {
			d.skip(nil, ProjectSource, loc, ProjectDeepScanUnavailable, "Some project source files could not be inspected within the scan limits.")
		}
	}
}

func (r *SafeReader) collectSourceFiles(root string, mask skillWalkMask) skillFiles {
	type dirEntry struct {
		dir   string
		mask  skillWalkMask
		depth int
	}
	queue := []dirEntry{{root, mask, 0}}
	entryBudget := r.limits.DirectoryEntries
	var out skillFiles
	var scriptBytes int64
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if r.ctx.Err() != nil || entryBudget == 0 {
			out.scriptIncomplete, out.deepIncomplete = true, true
			break
		}
		dir, err := r.open(next.dir, true, false)
		if err != nil {
			out.scriptIncomplete, out.deepIncomplete = true, true
			continue
		}
		if next.depth == 0 {
			out.rootOpened = true
		}
		items, err := dir.ReadDir(entryBudget + 1)
		dir.Close()
		if (err != nil && err != io.EOF) || len(items) > entryBudget {
			out.scriptIncomplete, out.deepIncomplete = true, true
			break
		}
		entryBudget -= len(items)
		slices.SortFunc(items, func(a, b fs.DirEntry) int {
			if next.depth == 0 {
				if order := cmp.Compare(skillDirRank(a.Name()), skillDirRank(b.Name())); order != 0 {
					return order
				}
			}
			return strings.Compare(a.Name(), b.Name())
		})
		for _, item := range items {
			path := filepath.Join(next.dir, item.Name())
			if item.Type()&fs.ModeSymlink != 0 {
				out.deepIncomplete = true
				continue
			}
			if item.IsDir() {
				childMask := includeSkillDir(next.mask, item.Name())
				switch {
				case childMask == 0:
				case next.depth == skillMaxDepth:
					out.scriptIncomplete = out.scriptIncomplete || childMask&skillScript != 0
					out.deepIncomplete = true
				default:
					queue = append(queue, dirEntry{path, childMask, next.depth + 1})
				}
				continue
			}
			if !item.Type().IsRegular() || strings.EqualFold(item.Name(), "SKILL.md") {
				continue
			}
			scan := includeSkillFile(next.mask, item.Name())
			if next.mask&skillScript != 0 && strings.HasSuffix(strings.ToLower(item.Name()), ".min.js") {
				out.scriptIncomplete = true
			}
			if scan == 0 {
				continue
			}
			relative, err := filepath.Rel(root, path)
			if err != nil {
				out.deepIncomplete = true
				continue
			}
			f, size, ok := r.readSourceFile(path, filepath.ToSlash(relative), scan)
			if scan&skillScript != 0 {
				if !ok || !utf8.Valid(f.Content) || bytes.IndexByte(f.Content, 0) >= 0 ||
					len(out.scripts) >= skillMaxScripts || size > skillMaxScriptBytes || scriptBytes+size > skillMaxScriptTotal {
					out.scriptIncomplete = true
				} else {
					out.scripts = append(out.scripts, f)
					scriptBytes += size
				}
			}
			if scan&skillBytecode != 0 {
				out.bytecode = append(out.bytecode, f)
			}
			if scan&skillSecrets != 0 && ok && size <= skillMaxSecretBytes {
				out.secrets = append(out.secrets, f)
			}
			if scan&skillAST != 0 {
				if ok && size <= skillMaxASTBytes {
					out.ast = append(out.ast, f)
				} else {
					out.deepIncomplete = true
				}
			}
			out.deepIncomplete = out.deepIncomplete || !ok
		}
	}
	return out
}

func includeSkillDir(mask skillWalkMask, name string) skillWalkMask {
	for _, rule := range []struct {
		bit      skillWalkMask
		excluded []string
	}{
		{skillScript, skillScriptExclude}, {skillSecrets, skillSecretExclude},
		{skillAST, skillASTExclude}, {skillBytecode, skillBytecodeExclude},
	} {
		if slices.Contains(rule.excluded, name) {
			mask &^= rule.bit
		}
	}
	return mask
}

func includeSkillFile(in skillWalkMask, file string) skillWalkMask {
	ext, name := strings.ToLower(filepath.Ext(file)), strings.ToLower(file)
	var mask skillWalkMask
	if slices.Contains(skillScriptExt, ext) && !strings.HasSuffix(name, ".min.js") {
		mask |= skillScript
	}
	if slices.Contains(skillSecretExt, ext) || isPanGuardEnvironmentFile(file) {
		mask |= skillSecrets
	}
	if ext == ".pyc" || ext == ".pyo" {
		mask |= skillBytecode
	} else if !strings.HasSuffix(name, ".min.js") && ext != ".map" && ext != ".lock" {
		mask |= skillAST
	}
	return in & mask
}

func skillDirRank(name string) int {
	if i := slices.Index(skillFirstDirs, name); i >= 0 {
		return i
	}
	if slices.Contains(skillLastDirs, name) {
		return len(skillFirstDirs) + 1
	}
	return len(skillFirstDirs)
}

func (r *SafeReader) readSourceFile(path, relative string, mask skillWalkMask) (SourceFile, int64, bool) {
	result := SourceFile{RelativePath: relative}
	if r.ctx.Err() != nil {
		return result, 0, false
	}
	f, err := r.open(path, false, false)
	if err != nil {
		return result, 0, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return result, 0, false
	}
	maxBytes := int64(skillMaxScriptBytes)
	if mask&skillBytecode != 0 {
		maxBytes = skillMaxBytecode
	} else if mask&skillAST != 0 {
		maxBytes = skillMaxASTBytes
	} else if mask&skillSecrets != 0 {
		maxBytes = skillMaxSecretBytes
	}
	size := info.Size()
	if size > min(maxBytes, r.limits.TotalBytes-r.bytes) {
		return result, size, false
	}
	data, err := io.ReadAll(io.LimitReader(f, size))
	r.bytes += int64(len(data))
	after, statErr := f.Stat()
	if err != nil || statErr != nil || size != int64(len(data)) || size != after.Size() || info.ModTime() != after.ModTime() || r.ctx.Err() != nil {
		return result, size, false
	}
	result.Content = data
	return result, size, true
}
