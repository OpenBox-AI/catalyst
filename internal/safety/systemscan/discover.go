package systemscan

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
)

type Sources struct {
	InventoryDir string
	// RecentRoots are the folders agents worked in lately, newest first.
	RecentRoots             []string
	StructuralScan          StructuralScanner
	StructuralScanRequested bool
	StructuralRules         *StructuralRules
	Executable              func(provider.Name) bool
	Descriptors             func(provider.Name, []string) ([]ArtifactDescriptor, []string, error)
}

type artifactKey struct {
	id   fileIdentity
	kind ArtifactKind
	hash [32]byte
}

type discovery struct {
	artifacts []artifact
	index     map[artifactKey]int
	result    Result
	roots     []string
	deep      bool // the structural rules were asked for
}

func discover(reader *SafeReader, src Sources) (discovery, error) {
	d := discovery{index: make(map[artifactKey]int), deep: src.StructuralScanRequested, result: Result{
		Scope: Scope{Limits: reader.limits}, Providers: []ProviderState{}, Findings: []Finding{}, Skips: []Skip{},
		NotCovered: []Uncovered{}, IncompleteKinds: []ArtifactKind{},
	}}
	inv, reason := reader.loadInventory(src.InventoryDir)
	if reason != "" && reason != Absent {
		d.skip(nil, "", Location{Scope: "system", Label: "OpenBox inventory"}, reason, "")
	}
	var issues []SkipReason
	d.roots, d.result.Scope.RootsOmitted, issues = reader.knownRoots(inv, src.RecentRoots)
	d.result.Scope.KnownRoots = len(d.roots)
	for _, issue := range issues {
		d.skip(nil, "", Location{Scope: "project", Label: "Known project roots"}, issue, "")
	}
	for _, name := range provider.Supported() {
		p := ProviderState{Name: provider.Name(name)}
		if src.Executable != nil {
			p.Installed = src.Executable(p.Name)
		}
		descriptors, gaps, err := src.Descriptors(p.Name, d.roots)
		if err != nil {
			return discovery{}, err
		}
		for _, item := range descriptors {
			if item.Scope != "project" && !item.Shared {
				d.inspect(reader, &p, item)
			}
		}
		if p.Installed || p.Governed {
			for _, item := range descriptors {
				if item.Scope == "project" || item.Shared {
					d.inspect(reader, &p, item)
				}
			}
			for _, gap := range gaps {
				d.notCovered(p.Name, gap)
			}
			d.storedDefinitions(reader, &p, inv)
		} else if p.EvidenceUnknown {
			d.result.incomplete("") // the agent may be here, and its other files were not read
		}
		d.result.Providers = append(d.result.Providers, p)
	}
	d.result.Scope.BytesRead = reader.bytes
	return d, nil
}

func (d *discovery) locate(p *ProviderState, descriptor ArtifactDescriptor) Location {
	loc := Location{Provider: p.Name, Scope: descriptor.Scope, Label: descriptor.Label}
	loc.Path, loc.DetailsUnavailable = localPath(descriptor.Path)
	if loc.Scope == "project" {
		for i, root := range d.roots {
			rel, err := filepath.Rel(root, descriptor.Path)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				loc.RootOrdinal = i + 1
			}
		}
	}
	return loc
}

func (d *discovery) inspect(r *SafeReader, p *ProviderState, descriptor ArtifactDescriptor) {
	loc := d.locate(p, descriptor)
	if descriptor.Folder != "" {
		d.inspectFolder(r, p, descriptor)
		return
	}
	if descriptor.SkillRoot {
		names, reason := r.children(descriptor.Path)
		if reason != "" {
			d.readIssue(p, descriptor.Kind, loc, reason, descriptor.Scope != "project" && !descriptor.Shared)
			return
		}
		for i, name := range names {
			child := descriptor
			child.Path = filepath.Join(descriptor.Path, name, "SKILL.md")
			child.Label = fmt.Sprintf("%s/skill-%d/SKILL.md", strings.TrimSuffix(descriptor.Label, "/*/SKILL.md"), i+1)
			child.Kind, child.SkillRoot = Skill, false
			d.inspect(r, p, child)
			if r.ctx.Err() != nil {
				break
			}
		}
		return
	}
	text := descriptor.Parse == nil || descriptor.Text
	raw := r.read(descriptor.Path, !text)
	if raw.present && (descriptor.Evidence || (text && descriptor.Scope == "user" && !descriptor.Shared)) &&
		(descriptor.Scope != "managed" || raw.reason != "") {
		p.Installed = true
	}
	if raw.reason != "" {
		d.readIssue(p, descriptor.Kind, loc, raw.reason, descriptor.Evidence || (descriptor.Scope == "user" && !descriptor.Shared))
		return
	}
	if descriptor.Parse == nil {
		d.add(p, raw.id, loc, descriptor.Kind, string(raw.data), raw.truncated)
		return
	}
	items, err := descriptor.Parse(raw.data)
	if err != nil {
		if descriptor.Evidence {
			p.Installed = true
		}
		d.readIssue(p, descriptor.Kind, loc, Malformed, descriptor.Evidence)
		return
	}
	managedMarker := false
	for i, item := range items {
		entry := loc
		if item.Root != "" {
			entry.RootOrdinal = slices.Index(d.roots, filepath.Clean(item.Root)) + 1
		}
		entry.Label = fmt.Sprintf("%s (entry %d)", loc.Label, i+1)
		entry.Selector = localText(item.Selector, maxLabelBytes)
		if r.ctx.Err() != nil {
			d.readIssue(p, descriptor.Kind, entry, TimeBudget, descriptor.Evidence)
			break
		}
		if item.Gap != "" {
			d.skip(p, item.Kind, entry, UnsupportedSurface, item.Gap)
			continue
		}
		if item.Kind == HookCommand && descriptor.OwnsHook != nil && descriptor.OwnsHook(item.Text) {
			p.Governed = true
			managedMarker = true
		}
		d.add(p, raw.id, entry, item.Kind, item.Text, raw.truncated)
	}
	// An OpenBox-managed file can outlive the executable. Its marker is
	// governance evidence; a separate provider config or artifact can prove presence.
	if descriptor.Evidence && descriptor.Scope == "managed" && !managedMarker {
		p.Installed = true
	}
}

// maxFolderDepth is how far below a folder its files are read.
const maxFolderDepth = 5

// inspectFolder reads every file of one kind in a folder and the folders in it.
func (d *discovery) inspectFolder(r *SafeReader, p *ProviderState, descriptor ArtifactDescriptor) {
	number, left := 0, r.limits.DirectoryEntries
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		loc := d.locate(p, descriptor)
		if depth > maxFolderDepth {
			d.skip(p, descriptor.Kind, loc, EntryBudget, "")
			return
		}
		dirs, files, count, reason := r.folder(dir, descriptor.Folder, left)
		left -= count
		if reason != "" {
			d.readIssue(p, descriptor.Kind, loc, reason, false)
			return
		}
		for _, name := range files {
			if r.ctx.Err() != nil {
				d.skip(p, descriptor.Kind, loc, TimeBudget, "")
				return
			}
			number++
			file := descriptor
			file.Path, file.Folder = filepath.Join(dir, name), ""
			file.Label = fmt.Sprintf("%s/file-%d%s", strings.TrimSuffix(descriptor.Label, "/*"+descriptor.Folder), number, descriptor.Folder)
			d.inspect(r, p, file)
		}
		for _, name := range dirs {
			walk(filepath.Join(dir, name), depth+1)
		}
	}
	walk(descriptor.Path, 1)
}

func (d *discovery) readIssue(p *ProviderState, kind ArtifactKind, loc Location, reason SkipReason, evidence bool) {
	if reason == Absent {
		return
	}
	if evidence {
		p.EvidenceUnknown = true
	}
	d.skip(p, kind, loc, reason, "")
}

func (d *discovery) add(p *ProviderState, id fileIdentity, loc Location, kind ArtifactKind, content string, truncated bool) {
	if kind.evaluator() == "" {
		d.skip(p, kind, loc, UnsupportedSurface, "")
		return
	}
	if content == "" && !truncated {
		return
	}
	key := artifactKey{id, kind, sha256.Sum256([]byte(content))}
	if i, ok := d.index[key]; ok {
		a := &d.artifacts[i]
		if !slices.Contains(a.locations, loc) {
			if !slices.ContainsFunc(a.locations, func(x Location) bool { return x.Provider == p.Name }) {
				p.Discovered++
			}
			a.locations = append(a.locations, loc)
		}
		a.truncated = a.truncated || truncated
		return
	}
	d.result.Summary.Discovered++
	p.Discovered++
	if len(d.artifacts) == d.result.Scope.Limits.Artifacts {
		d.skip(p, kind, loc, ArtifactBudget, "")
		return
	}
	d.index[key] = len(d.artifacts)
	d.artifacts = append(d.artifacts, artifact{kind: kind, locations: []Location{loc}, content: content, truncated: truncated})
}

func (d *discovery) storedDefinitions(r *SafeReader, p *ProviderState, inv *inventory.Inventory) {
	if inv == nil || p.Name == provider.Muse {
		return
	}
	number := 0
	for _, key := range sortedKeys(inv.Servers) {
		s := inv.Servers[key]
		if s == nil || s.Provider != string(p.Name) {
			continue
		}
		ordinal := slices.Index(d.roots, filepath.Clean(s.ProjectRoot)) + 1
		if s.ProjectRoot != "" && ordinal == 0 {
			continue
		}
		for _, key := range sortedKeys(s.Tools) {
			tool := s.Tools[key]
			if tool == nil || tool.State == inventory.StateRemoved {
				continue
			}
			number++
			loc := Location{Provider: p.Name, Scope: "inventory", Label: fmt.Sprintf("Stored MCP tool %d", number), RootOrdinal: ordinal}
			loc.Selector = localText(fmt.Sprintf("Server %q · tool %q · project %q", s.Name, key, s.ProjectRoot), maxLabelBytes)
			if r.ctx.Err() != nil {
				d.skip(p, MCPToolDefinition, loc, TimeBudget, "")
				return
			}
			if int64(len(tool.Def)) > r.limits.ToolDefinitionBytes ||
				(len(tool.Def) == 0 && (tool.Fields["description"] != "" || tool.Fields["input_schema"] != "")) {
				d.result.Summary.Unavailable++
				p.Unavailable++
				d.skip(p, MCPToolDefinition, loc, DefinitionUnavailable, "")
				continue
			}
			if len(tool.Def) > 0 {
				// Stored tools are distinct records even if their definition bytes match.
				id := fileIdentity{record: fmt.Sprintf("%s:%d", p.Name, number)}
				d.add(p, id, loc, MCPToolDefinition, string(tool.Def), false)
			}
		}
	}
}

// notCovered records a surface this scan does not read, once for each agent.
func (d *discovery) notCovered(name provider.Name, surface string) {
	gap := Uncovered{Provider: name, Surface: surface}
	if !slices.Contains(d.result.NotCovered, gap) {
		d.result.NotCovered = append(d.result.NotCovered, gap)
	}
}

// skip records something left out of a kind of artifact, or, for "", of any.
func (d *discovery) skip(p *ProviderState, kind ArtifactKind, loc Location, reason SkipReason, detail string) {
	d.result.incomplete(kind)
	d.result.Summary.Skipped++
	if p != nil {
		p.Skipped++
	}
	if len(d.result.Skips) == d.result.Scope.Limits.SkipDetails {
		d.result.Summary.SkipsOmitted++
		return
	}
	loc.Path, loc.Selector, loc.DetailsUnavailable = "", "", false
	d.result.Skips = append(d.result.Skips, Skip{Location: loc, Reason: reason, Detail: detail})
}
