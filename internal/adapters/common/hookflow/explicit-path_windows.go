//go:build windows

package hookflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/assemble"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// Only explicit session observations use this lookup. In particular, it
// cannot exclude a saved rule or clear a security finding. FileInfo on
// Windows lacks the link count, so check the opened, rooted file itself.
func explicitFileIdentity(root, rel string) (id string, dir, ok bool) {
	rel = filepath.FromSlash(rel)
	if !filepath.IsAbs(root) || len(filepath.VolumeName(root)) != 2 ||
		!filepath.IsLocal(rel) || filepath.Clean(rel) != rel || strings.ContainsAny(rel, ":~<>|*?\"") {
		return "", false, false
	}
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if part != "." && strings.TrimRight(part, ". ") != part {
			return "", false, false
		}
	}
	base, err := os.Lstat(root)
	if err != nil || !base.IsDir() || reparsePoint(base) {
		return "", false, false
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return "", false, false
	}
	defer r.Close()
	at := "."
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		next := filepath.Join(at, part)
		info, err := r.Lstat(next)
		if os.IsNotExist(err) {
			return "", false, exactPath(root, at)
		}
		if err != nil || reparsePoint(info) {
			return "", false, false
		}
		at = next
		if info.IsDir() {
			continue
		}
		if next != rel || !info.Mode().IsRegular() || !exactPath(root, next) {
			return "", false, false
		}
		file, opened, err := devconfig.OpenRegularInRoot(r, next)
		if err != nil {
			return "", false, false
		}
		defer file.Close()
		var attrs windows.ByHandleFileInformation
		if !os.SameFile(info, opened) || windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &attrs) != nil ||
			attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs.NumberOfLinks != 1 {
			return "", false, false
		}
		return "file", false, true
	}
	return "directory", true, exactPath(root, at)
}

func reparsePoint(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return !ok || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// EvalSymlinks restores the on-disk spelling on Windows. A case alias
// or short name must never prove that two paths are different.
func exactPath(root, rel string) bool {
	name := filepath.Join(root, rel)
	full, err := filepath.EvalSymlinks(name)
	return err == nil && full == name
}

// explicitTarget requires the literal, absolute path of an ordinary
// checkout entry. Do not try another root or a case-insensitive alias.
func explicitTarget(root, name string, remove bool) (scopeTarget, bool) {
	name = filepath.FromSlash(name)
	rel, err := filepath.Rel(root, name)
	if err != nil || !filepath.IsLocal(rel) || filepath.Join(root, rel) != name ||
		strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r > '~' }) {
		return scopeTarget{}, false
	}
	id, dir, ok := explicitFileIdentity(root, rel)
	if !ok {
		return scopeTarget{}, false
	}
	return scopeTarget{rel: filepath.ToSlash(rel), delete: remove, dir: dir, id: id}, true
}

func explicitFileFact(root string, t scopeTarget) catalystFact {
	return catalystFact{t.id + " " + t.rel, func(context.Context) string {
		id, _, ok := explicitFileIdentity(root, t.rel)
		if !ok {
			return "linked " + t.rel
		}
		return id + " " + t.rel
	}}
}

// Only native tool changes can establish the full scope of a Windows edit.
// A shell mutation can demonstrate a conflict, but never prove compliance.
func explicitScopeFacts(in PerCallInput, f perCallFrame, _ string) (scopeFacts, bool) {
	if in.Activity.ContentPrivate || f.native != nil || f.commandGap || f.external != nil ||
		!filepath.IsAbs(in.Cwd) || !filepath.IsAbs(f.call.Root) || climbs(in) || !unambiguousToolInput(in.Input) {
		return scopeFacts{}, false
	}
	var s scopeFacts
	add := func(name string, remove bool) bool {
		t, ok := explicitTarget(f.call.Root, name, remove)
		if !ok || t.dir {
			return false
		}
		s.changes = append(s.changes, t)
		return true
	}
	if nativeFileChange(in, f) {
		if in.Tool == "apply_patch" && !plainPatch(in.Input) {
			return scopeFacts{}, false
		}
		for _, ch := range f.call.Changes {
			if ch.Coverage == constraints.CoverageUnavailable || !add(ch.Path, ch.Op == constraints.OpDelete) ||
				ch.OldPath != "" && !add(ch.OldPath, true) {
				return scopeFacts{}, false
			}
		}
		s.local = true
	} else {
		cmd, dir, ok := scopeCommand(in, f)
		// Only simple literal words with at most one output redirect.
		// Keep the original command for both existing readers.
		left, right, redirected := strings.Cut(cmd, ">")
		if !ok || dir != f.call.Root || !operationWords.MatchString(strings.TrimSpace(left)) ||
			strings.ContainsAny(cmd, "\r\n") ||
			redirected && !plainPath.MatchString(strings.TrimSpace(strings.TrimPrefix(right, ">"))) {
			return scopeFacts{}, false
		}
		p := shellcmd.Parse(cmd, dir, "")
		if !plainCommand(cmd, p) || len(p.Calls) != 1 || !plainWriter(p.Calls[0], dir) {
			return scopeFacts{}, false
		}
		changes, known := assemble.Changed(assemble.Call{Tool: in.Tool, Command: cmd, CWD: dir})
		if !known {
			return scopeFacts{}, false
		}
		for _, ch := range changes {
			if ch.Subtree || !add(ch.Path, ch.Delete) {
				return scopeFacts{}, false
			}
		}
		s.shell = &p
	}
	s.changesKnown = len(s.changes) > 0
	return s, s.changesKnown
}
