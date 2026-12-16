//go:build darwin || linux

package storage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	t     *testing.T
	store *Store
	repo  string
	tmp   string // a folder under the system temporary folder
}

const (
	prov = "claude-code"
	sid  = "11111111-2222-3333-4444-555555555555"
)

func newFixture(t *testing.T) *fixture {
	t.Helper()
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	mustMkdir(t, filepath.Join(repo, ".git"))
	tmp := filepath.Join(base, "tmp")
	mustMkdir(t, tmp)
	home := filepath.Join(base, "openbox-home")
	mustMkdir(t, home)
	st := Open(home)
	st.ScratchBase = filepath.Join(base, "scratch")
	f := &fixture{t: t, store: st, repo: resolveDir(repo), tmp: resolveDir(tmp)}
	if _, _, err := st.Begin(prov, sid, repo, repo); err != nil {
		t.Fatal(err)
	}
	return f
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func shell(id, cmd string) Call {
	in, _ := json.Marshal(map[string]string{"command": cmd})
	return Call{ToolUseID: id, Tool: "Bash", Input: in}
}

func (f *fixture) run(c Call, effect func(), response string) {
	f.t.Helper()
	if err := f.store.Pre(prov, sid, c); err != nil {
		f.t.Fatal(err)
	}
	effect()
	if response != "" {
		c.Response, _ = json.Marshal(map[string]string{"stdout": response})
	}
	if err := f.store.Post(prov, sid, c); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) entries() []Entry {
	f.t.Helper()
	sess, err := f.store.Session(prov, sid)
	if err != nil || sess == nil {
		f.t.Fatalf("session: %v %v", sess, err)
	}
	return sess.Entries
}

func TestBeginMakesAPrivateScratchAndRecordsTheRepository(t *testing.T) {
	f := newFixture(t)
	sess, _ := f.store.Session(prov, sid)
	info, err := os.Stat(sess.ScratchDir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("scratch %s: %v %v", sess.ScratchDir, info, err)
	}
	if len(sess.Roots) != 1 || sess.Roots[0] != f.repo {
		t.Fatalf("roots = %v, want %s", sess.Roots, f.repo)
	}
	if _, err := os.Stat(filepath.Join(sess.ScratchDir, "tmp")); err != nil {
		t.Fatalf("tmp folder: %v", err)
	}
}

func TestShellPathCreatedDuringTheCallIsAttributedToTheTopmostNewFolder(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(f.tmp, "build-out", "deep", "x.log")
	f.run(shell("t1", "mkdir -p "+filepath.Dir(target)+" && echo hi > "+target), func() {
		mustMkdir(t, filepath.Dir(target))
		mustWrite(t, target, "hi")
	}, "")
	es := f.entries()
	if len(es) != 1 || es[0].Path != filepath.Join(f.tmp, "build-out") || es[0].Kind != "dir" || es[0].Via != ViaShell {
		t.Fatalf("entries = %+v", es)
	}
}

func TestPathThatExistedBeforeTheCallIsNeverAttributed(t *testing.T) {
	f := newFixture(t)
	old := filepath.Join(f.tmp, "developers-file.txt")
	mustWrite(t, old, "mine")
	f.run(shell("t1", "echo more >> "+old), func() { mustWrite(t, old, "mine more") }, "")
	if es := f.entries(); len(es) != 0 {
		t.Fatalf("a pre-existing file was attributed: %+v", es)
	}
}

func TestPathTheCallNamedButDidNotCreateIsNotAttributed(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.tmp, "never")
	f.run(shell("t1", "test -e "+p), func() {}, "")
	if es := f.entries(); len(es) != 0 {
		t.Fatalf("entries = %+v", es)
	}
	sess, _ := f.store.Session(prov, sid)
	if len(sess.Pending) != 0 {
		t.Fatalf("pending left behind: %+v", sess.Pending)
	}
}

func TestRepositoryPathsAreNeverAttributedEvenUnderTmp(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.repo, "out.txt")
	in, _ := json.Marshal(map[string]string{"file_path": p})
	f.run(Call{ToolUseID: "w1", Tool: "Write", Input: in}, func() { mustWrite(t, p, "x") }, "")
	f.run(shell("t2", "touch "+filepath.Join(f.repo, "b")), func() { mustWrite(t, filepath.Join(f.repo, "b"), "") }, "")
	if es := f.entries(); len(es) != 0 {
		t.Fatalf("repository paths attributed: %+v", es)
	}
}

func TestWriteToolCreationIsAttributedAndRelativeApplyPatchAddsResolve(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.tmp, "notes.md")
	in, _ := json.Marshal(map[string]string{"file_path": p, "content": "x"})
	f.run(Call{ToolUseID: "w1", Tool: "Write", Input: in}, func() { mustWrite(t, p, "x") }, "")
	patch := "*** Begin Patch\n*** Add File: added.txt\n+hello\n*** End Patch\n"
	in2, _ := json.Marshal(map[string]string{"command": patch})
	added := filepath.Join(f.tmp, "added.txt")
	f.run(Call{ToolUseID: "p1", Tool: "apply_patch", Input: in2, Cwd: f.tmp}, func() { mustWrite(t, added, "hello") }, "")
	es := f.entries()
	if len(es) != 2 || es[0].Path != p || es[1].Path != added || es[0].Via != ViaWrite {
		t.Fatalf("entries = %+v", es)
	}
}

func TestMktempPrintedPathCountsOnlyWhenBornDuringTheCall(t *testing.T) {
	f := newFixture(t)
	old := filepath.Join(f.tmp, "tmp.OLD")
	mustMkdir(t, old)
	oldID, err := lstatIdent(old)
	if err != nil {
		t.Fatal(err)
	}
	if oldID.Birth.IsZero() {
		t.Skip("filesystem does not expose birth times")
	}
	// Place the call boundary just after the actual birth recorded by the
	// filesystem. Chtimes cannot supply an earlier creation time on Linux.
	start := oldID.Birth.Add(time.Nanosecond)
	f.store.Now = func() time.Time { return start }
	fresh := filepath.Join(f.tmp, "tmp.NEW")
	c := shell("m1", "d=$(mktemp -d) && echo $d")
	f.run(c, func() {
		deadline := time.Now().Add(3 * time.Second)
		for {
			mustMkdir(t, fresh)
			id, err := lstatIdent(fresh)
			if err != nil {
				t.Fatal(err)
			}
			if id.Birth.After(start) {
				f.store.Now = func() time.Time { return id.Birth }
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("filesystem creation clock did not advance")
			}
			if err := os.Remove(fresh); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
	}, fresh+"\n"+old+"\n")
	es := f.entries()
	if len(es) != 1 || es[0].Path != fresh || es[0].Via != ViaMktemp {
		t.Fatalf("entries = %+v (the older folder must not count)", es)
	}
}

func TestMissingToolUseIDRecordsNothing(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.tmp, "x")
	f.run(shell("", "touch "+p), func() { mustWrite(t, p, "") }, "")
	if es := f.entries(); len(es) != 0 {
		t.Fatalf("entries = %+v", es)
	}
}

func TestCollectMovesTempAndScratchAndRestoreBringsThemBack(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.tmp, "scratch-out")
	f.run(shell("t1", "mkdir "+p), func() { mustMkdir(t, p); mustWrite(t, filepath.Join(p, "a.txt"), "aaaa") }, "")
	sess, _ := f.store.Session(prov, sid)
	mustWrite(t, filepath.Join(sess.ScratchDir, "notes.txt"), "scratch")

	res, err := f.store.Collect(prov, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trashed) != 2 {
		t.Fatalf("trashed = %+v left = %+v", res.Trashed, res.Left)
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		t.Fatalf("%s still there: %v", p, err)
	}
	if _, err := os.Lstat(sess.ScratchDir); !os.IsNotExist(err) {
		t.Fatalf("scratch still there: %v", err)
	}
	st, err := f.store.Status()
	if err != nil || len(st.Trash) != 2 || st.TrashBytes != 4+7 {
		t.Fatalf("status = %+v %v", st, err)
	}
	for _, it := range res.Trashed {
		if _, err := f.store.Restore(it.ID); err != nil {
			t.Fatalf("restore %s: %v", it.OriginalPath, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(p, "a.txt")); err != nil || string(b) != "aaaa" {
		t.Fatalf("restored file: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(sess.ScratchDir, "notes.txt")); err != nil || string(b) != "scratch" {
		t.Fatalf("restored scratch: %q %v", b, err)
	}
	if items, _ := f.store.Items(); len(items) != 0 {
		t.Fatalf("trash not empty after restore: %+v", items)
	}
	// Restored means kept: a second end of the same session moves nothing.
	res, err = f.store.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 0 {
		t.Fatalf("restored paths moved again: %+v %v", res, err)
	}
}

func TestCollectLeavesAPathReplacedByAnotherFile(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.tmp, "swap.txt")
	f.run(shell("t1", "touch "+p), func() { mustWrite(t, p, "agent") }, "")
	// Someone replaces it with another file (another inode) under the same name.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(f.tmp, "other"), "developer")
	if err := os.Rename(filepath.Join(f.tmp, "other"), p); err != nil {
		t.Fatal(err)
	}
	res, err := f.store.Collect(prov, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trashed) != 0 || len(res.Left) != 1 {
		t.Fatalf("res = %+v", res)
	}
	if b, _ := os.ReadFile(p); string(b) != "developer" {
		t.Fatalf("the developer's file was touched: %q", b)
	}
}

func TestRewriteCannotRebindAReplacedPath(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.tmp, "output")
	input, _ := json.Marshal(map[string]string{"file_path": p})
	original := Call{ToolUseID: "w1", Tool: "Write", Input: input}
	f.run(original, func() { mustWrite(t, p, "agent") }, "")
	other := filepath.Join(f.tmp, "other")
	mustWrite(t, other, "developer")
	if err := os.Rename(other, p); err != nil {
		t.Fatal(err)
	}
	// Even a real later write to the same pathname does not create it.
	original.ToolUseID = "w2"
	f.run(original, func() { mustWrite(t, p, "developer edited") }, "")
	ask, err := f.store.CleanupAsk(prov, sid)
	if err != nil || len(ask) != 0 {
		t.Fatalf("asked for replacement: %+v, %v", ask, err)
	}
	res, err := f.store.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 0 || len(res.Left) != 1 {
		t.Fatalf("collect %+v, %v", res, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "developer edited" {
		t.Fatalf("lost replacement %q", b)
	}
}

func TestCleanupRequiresTheRecordedGenerationEvenWhenTheInodeMatches(t *testing.T) {
	for _, generation := range []string{"previous incarnation", ""} {
		t.Run("recorded generation "+generation, func(t *testing.T) {
			f := newFixture(t)
			p := filepath.Join(f.tmp, "same-inode")
			f.run(shell("create", "touch "+p), func() { mustWrite(t, p, "keep") }, "")
			if err := f.store.update(prov, sid, false, func(sess *Session) error {
				if len(sess.Entries) != 1 {
					t.Fatal("creation was not recorded")
				}
				// Keep the real device and inode. Only the generation is different,
				// as it would be after inode reuse or with an older ledger.
				sess.Entries[0].Generation = generation
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			ask, err := f.store.CleanupAsk(prov, sid)
			if err != nil || len(ask) != 0 {
				t.Fatalf("cleanup ask %+v, %v", ask, err)
			}
			st, err := f.store.Status()
			if err != nil || len(st.Sessions) != 1 || len(st.Sessions[0].Tracked) != 1 || (st.Sessions[0].Tracked[0].Exists || st.Sessions[0].Tracked[0].Movable) {
				t.Fatalf("status %+v, %v", st, err)
			}
			res, err := f.store.Collect(prov, sid)
			if err != nil || len(res.Trashed) != 0 || len(res.Left) != 1 {
				t.Fatalf("collect %+v, %v", res, err)
			}
			if b, _ := os.ReadFile(p); string(b) != "keep" {
				t.Fatalf("wrong file moved: %q", b)
			}
		})
	}
}

func TestMktempRequiresAnUnambiguousBirthInsideTheCall(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.tmp, "printed")
	mustMkdir(t, path)
	id, err := lstatIdent(path)
	if err != nil {
		t.Fatal(err)
	}
	if id.Birth.IsZero() {
		t.Skip("filesystem does not expose birth times")
	}
	sess, err := f.store.Session(prov, sid)
	if err != nil {
		t.Fatal(err)
	}
	for _, bounds := range []struct{ start, end time.Time }{
		{id.Birth, id.Birth.Add(time.Second)},                        // same tick as pre-call
		{id.Birth.Add(-time.Second), id.Birth.Add(-time.Nanosecond)}, // later than post-call
	} {
		attribute(sess, f.store.guardFor(sess), path, ViaMktemp, bounds.end, bounds.start)
		if len(sess.Entries) != 0 {
			t.Fatal("birth outside the proven interval was accepted")
		}
	}
}

func TestCollectMovesALinkAsALinkAndNeverItsTarget(t *testing.T) {
	f := newFixture(t)
	target := filepath.Join(f.repo, "precious.txt")
	mustWrite(t, target, "keep")
	link := filepath.Join(f.tmp, "link")
	f.run(shell("t1", "ln -s "+target+" "+link), func() {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}, "")
	es := f.entries()
	if len(es) != 1 || es[0].Kind != "link" {
		t.Fatalf("entries = %+v", es)
	}
	res, err := f.store.Collect(prov, sid)
	if err != nil || len(res.Trashed) != 1 {
		t.Fatalf("res = %+v %v", res, err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Fatalf("link target touched: %q %v", b, err)
	}
	if _, err := f.store.Restore(res.Trashed[0].ID); err != nil {
		t.Fatal(err)
	}
	if dest, err := os.Readlink(link); err != nil || dest != target {
		t.Fatalf("restored link = %q %v", dest, err)
	}
}

func TestRestoreNeverReplacesWhatIsThereNow(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.tmp, "f.txt")
	f.run(shell("t1", "touch "+p), func() { mustWrite(t, p, "old") }, "")
	res, _ := f.store.Collect(prov, sid)
	mustWrite(t, p, "new")
	if _, err := f.store.Restore(res.Trashed[0].ID); err == nil {
		t.Fatal("restore replaced an existing path")
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("existing file changed: %q", b)
	}
	if items, _ := f.store.Items(); len(items) != 1 {
		t.Fatalf("item left the trash: %+v", items)
	}
}

func TestPurgeRemovesOnlyItemsPastRetention(t *testing.T) {
	f := newFixture(t)
	now := time.Now().UTC()
	f.store.Now = func() time.Time { return now }
	a := filepath.Join(f.tmp, "a")
	b := filepath.Join(f.tmp, "b")
	f.run(shell("t1", "touch "+a+" "+b), func() { mustWrite(t, a, "1"); mustWrite(t, b, "22") }, "")
	if _, err := f.store.Collect(prov, sid); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SaveConfig(Config{Cleanup: true, RetentionDays: 2, SessionTmpdir: true}); err != nil {
		t.Fatal(err)
	}
	f.store.Now = func() time.Time { return now.Add(24 * time.Hour) }
	if rec, err := f.store.Purge(); err != nil || rec.Removed != 0 {
		t.Fatalf("early purge = %+v %v", rec, err)
	}
	f.store.Now = func() time.Time { return now.Add(49 * time.Hour) }
	// The scratch folder held only its empty tmp folder, so it was removed,
	// not trashed: two items.
	rec, err := f.store.Purge()
	if err != nil || rec.Removed != 2 || rec.Bytes != 3 {
		t.Fatalf("purge = %+v %v", rec, err)
	}
	if items, _ := f.store.Items(); len(items) != 0 {
		t.Fatalf("items left: %+v", items)
	}
	if lp := f.store.LastPurge(); lp == nil || lp.Removed != rec.Removed {
		t.Fatalf("last purge = %+v", lp)
	}
}

func TestEmptyNeedsAFilterAndRemovesWhatItPicks(t *testing.T) {
	f := newFixture(t)
	a := filepath.Join(f.tmp, "a")
	f.run(shell("t1", "touch "+a), func() { mustWrite(t, a, "1") }, "")
	res, _ := f.store.Collect(prov, sid)
	if out, _ := f.store.Empty(EmptyFilter{}); len(out.Removed) != 0 {
		t.Fatalf("an empty filter removed %v", out.Removed)
	}
	out, err := f.store.Empty(EmptyFilter{IDs: []string{res.Trashed[0].ID}})
	if err != nil || len(out.Removed) != 1 || out.Bytes != 1 {
		t.Fatalf("empty = %+v %v", out, err)
	}
}

func TestCleanupAskListsLivePathsOnceAndNotTheScratch(t *testing.T) {
	f := newFixture(t)
	a := filepath.Join(f.tmp, "left.txt")
	f.run(shell("t1", "touch "+a), func() { mustWrite(t, a, "1") }, "")
	es, err := f.store.CleanupAsk(prov, sid)
	if err != nil || len(es) != 1 || es[0].Path != a {
		t.Fatalf("ask = %+v %v", es, err)
	}
	text := AskText(es, "/scratch/x")
	if !strings.Contains(text, a) || !strings.Contains(text, "openbox storage restore") {
		t.Fatalf("text = %q", text)
	}
	if err := f.store.MarkAsked(prov, sid); err != nil {
		t.Fatal(err)
	}
	if es, _ := f.store.CleanupAsk(prov, sid); len(es) != 0 {
		t.Fatalf("asked twice: %+v", es)
	}
}

func TestGuardZones(t *testing.T) {
	home, _ := os.UserHomeDir()
	home = resolveDir(home)
	temps := TempRoots()
	g := guard{roots: []string{"/work/repo"}, scratch: "/scr/base/abc", scratchBase: "/scr/base", temps: temps,
		userHome: home, openboxHome: filepath.Join(home, ".openbox")}
	cases := []struct {
		p    string
		want zone
	}{
		{"/work/repo/x", zoneProtected},
		{"/work", zoneProtected}, // an ancestor of the repository
		{filepath.Join(home, ".openbox", "storage"), zoneProtected},
		{filepath.Join(home, ".ssh", "id"), zoneProtected},
		{filepath.Join(home, "proj", ".env"), zoneProtected},
		{home, zoneProtected},
		{"/scr/base/abc/notes", zoneScratch},
		{"/scr/base/other/notes", zoneProtected},
		{temps[0], zoneProtected},
		{filepath.Join(temps[0], "x"), zoneTemp},
		{filepath.Join(home, "Desktop", "report.md"), zoneElsewhere},
		{"/etc", zoneProtected},
	}
	for _, c := range cases {
		if got, why := g.zone(c.p); got != c.want {
			t.Errorf("zone(%s) = %v (%s), want %v", c.p, got, why, c.want)
		}
	}
	if movable(zoneElsewhere) || movable(zoneProtected) {
		t.Fatal("only scratch and temporary paths may move")
	}
}

func TestShellPathsSkipsWhatIsNotLiteral(t *testing.T) {
	t.Setenv("TMPDIR", "/var/tmpdir")
	got := shellPaths(`cp a /tmp/x.txt; ls /tmp/*.log; echo > "$TMPDIR/out"; mktemp /tmp/f.XXXXXX; cat ~/y; dd of=/tmp/dd.img`)
	want := []string{"/tmp/x.txt", "/var/tmpdir/out", "/tmp/dd.img"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("shellPaths = %v, want %v", got, want)
	}
}

func TestUnexpectedMovedEntryRemainsRecoverable(t *testing.T) {
	for _, occupied := range []bool{false, true} {
		name := "available original name"
		if occupied {
			name = "occupied original name"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.tmp, "original")
			mustWrite(t, path, "agent")
			expected, err := lstatIdent(path)
			if err != nil {
				t.Fatal(err)
			}
			// Retain the expected object under another name, so even a filesystem
			// with a coarse creation clock will have a distinct inode for data.
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			item := Item{ID: newID(time.Now()), OriginalPath: path, Kind: "file", Via: ViaWrite, TrashedAt: time.Now().Add(-30 * 24 * time.Hour), RestoreOnly: true}
			dir := f.store.itemDir(item.ID)
			mustMkdir(t, dir)
			if err := writeItem(dir, item); err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(dir, itemData)
			mustWrite(t, data, "replacement")
			if occupied {
				mustWrite(t, path, "keep in place")
			}
			src, err := os.Open(f.tmp)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			dst, err := os.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer dst.Close()
			if err := verifyMoved(int(src.Fd()), filepath.Base(path), int(dst.Fd()), itemData, expected); !errors.Is(err, errChanged) {
				t.Fatalf("readback error %v", err)
			}
			if !occupied {
				got, err := os.ReadFile(path)
				if err != nil || string(got) != "replacement" {
					t.Fatalf("rollback: %q %v", got, err)
				}
				return
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != "keep in place" {
				t.Fatalf("overwrote original name: %q %v", got, err)
			}
			items, err := f.store.Items()
			if err != nil || len(items) != 1 || items[0].PurgeAt != nil {
				t.Fatalf("protected item %+v, %v", items, err)
			}
			if rec, err := f.store.Purge(); err != nil || rec.Removed != 0 {
				t.Fatalf("retention %+v, %v", rec, err)
			}
			if res, err := f.store.Empty(EmptyFilter{All: true}); err != nil || len(res.Removed) > 0 {
				t.Fatalf("empty all %+v, %v", res, err)
			}
			if _, err := f.store.Restore(item.ID); err == nil {
				t.Fatal("restore overwrote occupied name")
			}
			if err := os.Rename(path, path+".kept"); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.Restore(item.ID); err != nil {
				t.Fatal(err)
			}
			got, err = os.ReadFile(path)
			if err != nil || string(got) != "replacement" {
				t.Fatalf("recovery %q, %v", got, err)
			}
		})
	}
}
