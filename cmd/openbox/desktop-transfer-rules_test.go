package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

const (
	transferRulesPassphrase = "a reproducible rules restore test"
	transferRuleKeep        = "  - id: keep\n    text: Review changed code before committing\n"
	transferRuleExtra       = "  - id: extra\n    text: Never push to main\n"
	transferRuleAdded       = "  - id: added\n    text: Run the tests before pushing\n"
)

func transferRuleYAML(rules ...string) string {
	return "version: 2\nrules:\n" + strings.Join(rules, "")
}

// writeTransferRuleSide writes a rule file and, when entries are given, its
// lockfile into dir.
func writeTransferRuleSide(t *testing.T, dir, rules string, entries ...rulelock.Entry) transferRuleFiles {
	t.Helper()
	files := transferRuleFilesIn(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files.Rules, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		raw, err := rulelock.Marshal(rulelock.File{Version: rulelock.Version, Entries: entries})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(files.Lock, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func transferLockEntry(id, revision string) rulelock.Entry {
	return rulelock.Entry{ID: id, Key: "key-" + id, Model: "fixture", PromptVersion: "1", Method: rulelock.MethodExact,
		Check: map[string]any{"engine": "cel", "input_version": 1, "expr": "false"}, CheckRevisionUID: revision}
}

// The comparison names added, removed and changed rules by id and title,
// and judges loosening as `rules set` does: a removal, a weaker action and a
// replaced compiled check loosen; an added rule does not. A changed rule
// that blocks (keep, an exact check) comes back in probation, which loosens
// the enforced rule it replaces.
func TestTransferRulesCompareNamesChangesAndLoosening(t *testing.T) {
	base := t.TempDir()
	current := writeTransferRuleSide(t, filepath.Join(base, "current"), transferRuleYAML(
		transferRuleKeep,
		"  - id: weaken\n    text: Don't change example-backend\n    on_violation: block\n",
		"  - id: gone\n    text: Never push to main\n",
	), transferLockEntry("keep", "rev-1"))
	next := writeTransferRuleSide(t, filepath.Join(base, "next"), transferRuleYAML(
		transferRuleKeep,
		"  - id: weaken\n    text: Don't change example-backend\n    on_violation: acknowledge\n",
		"  - id: fresh\n    text: "+strings.Repeat("Keep every public endpoint documented ", 4)+"\n",
	), transferLockEntry("keep", "rev-2"))

	got, loosens, err := compareTransferRules(current, next, rulefile.Options{Owner: localcore.DefaultUserOwner})
	if err != nil {
		t.Fatal(err)
	}
	ids := func(changes []transferRuleChange) (out []string) {
		for _, c := range changes {
			out = append(out, c.ID)
		}
		return out
	}
	if !slices.Equal(ids(got.Added), []string{"fresh"}) || !slices.Equal(ids(got.Removed), []string{"gone"}) ||
		!slices.Equal(ids(got.Changed), []string{"keep", "weaken"}) || !got.Loosening {
		t.Fatalf("changes = %+v", got)
	}
	if got.Removed[0].Title != "Never push to main" {
		t.Fatalf("removed title = %q", got.Removed[0].Title)
	}
	if title := got.Added[0].Title; len([]rune(title)) != transferRuleTitleLimit || !strings.HasSuffix(title, "…") {
		t.Fatalf("long title = %q", title)
	}
	want := []string{"replace the check of rule keep", "rule keep status probation", "rule weaken on violation acknowledge", "remove rule gone"}
	if !slices.Equal(loosens, want) {
		t.Fatalf("loosening = %q, want %q", loosens, want)
	}

	// Only adding a rule, with the same checks, changes nothing that loosens.
	same := writeTransferRuleSide(t, filepath.Join(base, "same"), transferRuleYAML(transferRuleKeep, transferRuleAdded), transferLockEntry("keep", "rev-1"))
	onlyKeep := writeTransferRuleSide(t, filepath.Join(base, "only-keep"), transferRuleYAML(transferRuleKeep), transferLockEntry("keep", "rev-1"))
	got, loosens, err = compareTransferRules(onlyKeep, same, rulefile.Options{Owner: localcore.DefaultUserOwner})
	if err != nil || got.Loosening || len(loosens) != 0 || !slices.Equal(ids(got.Added), []string{"added"}) || len(got.Changed) != 0 {
		t.Fatalf("addition only: %+v %q %v", got, loosens, err)
	}
}

// The preview's rules field, pinned for the desktop's fixtures.
func TestDesktopTransferPreviewRulesGolden(t *testing.T) {
	base := t.TempDir()
	current := writeTransferRuleSide(t, filepath.Join(base, "current"), transferRuleYAML(
		transferRuleKeep,
		"  - id: no-force-push\n    text: Never force-push a shared branch\n    on_violation: block\n",
		"  - id: secrets\n    text: Never commit files that hold secrets\n",
	))
	next := writeTransferRuleSide(t, filepath.Join(base, "next"), transferRuleYAML(
		transferRuleKeep,
		"  - id: no-force-push\n    text: Never force-push a shared branch\n    on_violation: acknowledge\n",
		"  - id: tests-first\n    text: Run the tests before pushing\n",
	))
	rules, _, err := compareTransferRules(current, next, rulefile.Options{Owner: localcore.DefaultUserOwner})
	if err != nil {
		t.Fatal(err)
	}
	preview := transferPreview{
		transferMetadata: transferMetadata{
			ID: strings.Repeat("ab", 16), CreatedAt: time.Date(2026, 11, 25, 9, 30, 0, 0, time.UTC),
			SourceVersion: "0.9.0", RetentionDays: 60, Sessions: 12,
		},
		Populated: true, DestinationRetentionDays: 90, Entries: 42,
		Repositories: []string{"/Users/dev/code/example-fe"}, SourceMode: "standalone",
		SessionsOutsideSourceRetention: 0, SessionsOutsideDestinationRetention: 2,
		Rules: rules,
	}
	raw, err := json.MarshalIndent(preview, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	todayGolden(t, "desktop-transfer/preview-rules.json.golden", string(raw)+"\n")
}

// transferRulesArchive saves a backup of a fresh home whose personal rules
// are rules, compiled by entries, and returns the archive.
func transferRulesArchive(t *testing.T, rules string, entries ...rulelock.Entry) string {
	t.Helper()
	isolateHome(t)
	t.Setenv("OPENBOX_TRACE_DIR", filepath.Join(t.TempDir(), "source-trace"))
	seedDemoSession(t, "transfer-rules-session")
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	db, ready, _, err := readindex.OpenForRead(home, indexSources(home), timelineNow(), readindex.ForceIngest)
	if err != nil || !ready {
		t.Fatalf("commit session catalog: ready=%v: %v", ready, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	writeTransferRuleSide(t, home, rules, entries...)
	archive := filepath.Join(t.TempDir(), "rules.zip")
	if err := writeDesktopTransfer(t.Context(), home, archive, transferRulesPassphrase, "", "", nil); err != nil {
		t.Fatal(err)
	}
	return archive
}

// transferRulesDestination is a populated home holding rules, compiled by
// entries, where the restore lands, and a reviewed stage for archive.
func transferRulesDestination(t *testing.T, archive, rules string, entries ...rulelock.Entry) (string, string, string) {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "destination")
	t.Setenv(devconfig.EnvHome, dest)
	t.Setenv("OPENBOX_TRACE_DIR", filepath.Join(t.TempDir(), "destination-trace"))
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTransferRuleSide(t, dest, rules, entries...)
	stage := privateDesktopTransferTestStage(t)
	code, status := transferTestCLI(t, map[string]any{"passphrase": transferRulesPassphrase}, "preview", "--archive", archive, "--stage", stage)
	if code != exitOK {
		t.Fatalf("preview: %d %s", code, status)
	}
	return dest, stage, status
}

// transferTree is every regular file under dir with its content's digest.
func transferTree(t *testing.T, dir string) map[string][32]byte {
	t.Helper()
	tree := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		tree[rel] = sha256.Sum256(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func sameTransferTree(a, b map[string][32]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Restoring older rules removes one: the preview names it, a declined or
// unavailable confirmation refuses the restore and leaves every file in the
// home (rules.yaml and the store included) as it was, and a confirmed one
// applies. Both the macOS prompt and the Windows consent window are asked.
func TestDesktopTransferRestoringOlderRulesNeedsConfirmation(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			older := transferRuleYAML(transferRuleKeep)
			archive := transferRulesArchive(t, older)
			dest, stage, preview := transferRulesDestination(t, archive, transferRuleYAML(transferRuleKeep, transferRuleExtra))
			if !strings.Contains(preview, `"rules":{"added":[],"removed":[{"id":"extra","title":"Never push to main"}],"changed":[],"loosening":true}`) {
				t.Fatalf("preview does not name the removed rule: %s", preview)
			}
			prevOS := lmsGOOS
			lmsGOOS = goos
			t.Cleanup(func() { lmsGOOS = prevOS })
			before := transferTree(t, dest)
			for name, answer := range map[string]error{
				"declined":    errNotConfirmed,
				"unavailable": errors.New("the OpenBox approval service is not running"),
			} {
				asked := fakeConfirm(t, answer)
				code, status := transferTestCLI(t, map[string]any{"keepRetention": true}, "apply", "--stage", stage)
				if code == exitOK || !strings.Contains(status, `"error":"rules_loosening_unconfirmed"`) || !strings.Contains(status, "nothing was changed") {
					t.Fatalf("%s apply: %d %s", name, code, status)
				}
				if len(*asked) != 1 || !strings.HasPrefix((*asked)[0], "loosen your OpenBox rules by restoring a backup (remove rule extra") {
					t.Fatalf("%s asked %q", name, *asked)
				}
				if !sameTransferTree(before, transferTree(t, dest)) {
					t.Fatalf("%s confirmation changed the destination", name)
				}
			}
			if _, err := os.Stat(filepath.Join(stage, "preview.json")); err != nil {
				t.Fatalf("a refused confirmation consumed the reviewed backup: %v", err)
			}

			asked := fakeConfirm(t, nil)
			if code, status := transferTestCLI(t, map[string]any{"keepRetention": true}, "apply", "--stage", stage); code != exitOK {
				t.Fatalf("confirmed apply: %d %s", code, status)
			}
			if len(*asked) != 1 {
				t.Fatalf("confirmed apply asked %q", *asked)
			}
			if raw, err := os.ReadFile(filepath.Join(dest, localcore.UserRuleFile)); err != nil || string(raw) != older {
				t.Fatalf("confirmed restore did not install the backup's rules: %q %v", raw, err)
			}
		})
	}
}

// A restore that only adds rules asks nothing.
func TestDesktopTransferAddingRulesAsksNothing(t *testing.T) {
	newer := transferRuleYAML(transferRuleKeep, transferRuleAdded)
	archive := transferRulesArchive(t, newer)
	dest, stage, preview := transferRulesDestination(t, archive, transferRuleYAML(transferRuleKeep))
	if !strings.Contains(preview, `"rules":{"added":[{"id":"added","title":"Run the tests before pushing"}],"removed":[],"changed":[],"loosening":false}`) {
		t.Fatalf("preview: %s", preview)
	}
	asked := fakeConfirm(t, errors.New("must not ask"))
	if code, status := transferTestCLI(t, map[string]any{"keepRetention": true}, "apply", "--stage", stage); code != exitOK {
		t.Fatalf("apply: %d %s", code, status)
	}
	if len(*asked) != 0 {
		t.Fatalf("adding rules asked %q", *asked)
	}
	if raw, err := os.ReadFile(filepath.Join(dest, localcore.UserRuleFile)); err != nil || string(raw) != newer {
		t.Fatalf("restore did not install the backup's rules: %q %v", raw, err)
	}
}

// Inside the transaction, the installed rules may loosen only what was
// confirmed: staged rules changed after the confirmation roll it back.
func TestDesktopTransferInstalledRulesMatchTheConfirmation(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	previous := filepath.Join(home, transferTransactionDir, "previous")
	if err := os.MkdirAll(previous, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transferSavedPath(previous, localcore.UserRuleFile), []byte(transferRuleYAML(transferRuleKeep, transferRuleExtra)), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTransferRuleSide(t, home, transferRuleYAML(transferRuleKeep))
	if err := checkInstalledTransferRules(home, nil); !errors.Is(err, errTransferRulesUnconfirmed) {
		t.Fatalf("unconfirmed removal installed: %v", err)
	}
	if err := checkInstalledTransferRules(home, []string{"remove rule extra"}); err != nil {
		t.Fatalf("confirmed removal refused: %v", err)
	}
	writeTransferRuleSide(t, home, transferRuleYAML(transferRuleKeep, transferRuleExtra, transferRuleAdded))
	if err := checkInstalledTransferRules(home, nil); err != nil {
		t.Fatalf("an addition needs no confirmation: %v", err)
	}
	// Installed files that enforce a rule the restore brings back in
	// probation roll it back: here an added rule that blocks, written active.
	writeTransferRuleSide(t, home, transferRuleYAML(transferRuleKeep, transferRuleExtra, transferRuleBlocks), transferLockEntry("blocks", "rev-1"))
	if err := checkInstalledTransferRules(home, nil); !errors.Is(err, errTransferRulesArmed) {
		t.Fatalf("an armed restored rule installed: %v", err)
	}
	writeTransferRuleSide(t, home, transferRuleYAML(transferRuleKeep, transferRuleExtra, transferRuleBlocks+"    status: probation\n"), transferLockEntry("blocks", "rev-1"))
	if err := checkInstalledTransferRules(home, nil); err != nil {
		t.Fatalf("a restored rule in probation refused: %v", err)
	}
}

// transferRuleBlocks is a rule whose compiled check is exact, so it blocks.
const transferRuleBlocks = "  - id: blocks\n    text: Never force-push a shared branch\n"

// A restore never arms a rule: a rule the backup enforces and brings back
// (added, or changed in any way) comes back in probation when its action in
// force blocks or waits for approval, and so does any rule this machine
// holds in probation. A rule that warns or asks, a rule kept exactly as it
// is, and a rule the backup does not enforce keep their status.
func TestTransferRestoredRulesComeBackInProbation(t *testing.T) {
	exact := func(id string) rulelock.Entry { return transferLockEntry(id, "rev-"+id) }
	judged := func(id string) rulelock.Entry {
		e := exact(id)
		e.Method = rulelock.MethodJudged
		return e
	}
	nextLock := rulelock.File{Entries: []rulelock.Entry{exact("added-block"), exact("added-approve"), exact("added-warn"), judged("added-asks"),
		exact("kept"), exact("changed"), exact("was-probation"), exact("was-probation-warns"), exact("advisory")}}
	currentLock := rulelock.File{Entries: []rulelock.Entry{exact("kept"), exact("changed"), exact("was-probation"), exact("was-probation-warns")}}
	existing := []rulefile.V2Rule{
		{ID: "kept", Text: "Kept as it is"},
		{ID: "changed", Text: "Never push to main"},
		{ID: "was-probation", Text: "Held in probation here", Status: statusProbation},
		{ID: "was-probation-warns", Text: "Blocks here", Status: statusProbation},
	}
	incoming := func() []rulefile.V2Rule {
		return []rulefile.V2Rule{
			{ID: "added-block", Text: "Exact, blocks by default"},
			{ID: "added-approve", Text: "Exact, waits for approval", OnViolation: "approve"},
			{ID: "added-warn", Text: "Exact, warns", OnViolation: "warn"},
			{ID: "added-asks", Text: "Judged, asks"},
			{ID: "added-uncompiled", Text: "No check yet"},
			{ID: "kept", Text: "Kept as it is"},
			{ID: "changed", Text: "Never push to main or release"},
			{ID: "was-probation", Text: "Held in probation here"},
			{ID: "was-probation-warns", Text: "Blocks here", OnViolation: "warn"},
			{ID: "advisory", Text: "Advisory in the backup", Status: "advisory"},
		}
	}
	statuses := func(rules []rulefile.V2Rule) map[string]string {
		out := map[string]string{}
		for _, r := range rules {
			out[r.ID] = fileStatus(r.Status)
		}
		return out
	}
	want := map[string]string{
		"added-block": statusProbation, "added-approve": statusProbation, "added-warn": "active", "added-asks": "active",
		"added-uncompiled": "active", "kept": "active", "changed": statusProbation, "was-probation": statusProbation,
		"was-probation-warns": statusProbation, "advisory": "advisory",
	}
	rules := incoming()
	if !restoredTransferRules(rules, nextLock, existing, currentLock) {
		t.Fatal("no status changed")
	}
	if got := statuses(rules); !maps.Equal(got, want) {
		t.Fatalf("statuses = %v, want %v", got, want)
	}
	// Installed as restored, the rules are what a restore would install.
	if restoredTransferRules(rules, nextLock, existing, currentLock) {
		t.Fatal("restoring the restored rules changed a status")
	}
	// A kept rule whose check the backup replaces is restored.
	replaced := incoming()
	other := nextLock
	other.Entries = slices.Clone(nextLock.Entries)
	other.Entries[slices.IndexFunc(other.Entries, func(e rulelock.Entry) bool { return e.ID == "kept" })].CheckRevisionUID = "rev-new"
	restoredTransferRules(replaced, other, existing, currentLock)
	if got := statuses(replaced)["kept"]; got != statusProbation {
		t.Fatalf("kept with a replaced check = %s", got)
	}
	// With current rules that cannot be read, every rule is restored.
	unread := incoming()
	restoredTransferRules(unread, nextLock, nil, rulelock.File{})
	if got := statuses(unread); got["kept"] != statusProbation || got["added-warn"] != "active" || got["advisory"] != "advisory" {
		t.Fatalf("over unreadable rules = %v", got)
	}
}

// Restored through the app, a rule this machine holds in probation stays in
// probation although the backup enforces it, and a new rule that blocks
// comes back in probation; neither is a change that loosens, so nothing is
// asked, and the preview names only the additions.
func TestDesktopTransferRestoreNeverArmsARule(t *testing.T) {
	const (
		warns     = "  - id: tests-first\n    text: Run the tests before pushing\n    on_violation: warn\n"
		armedHere = "  - id: no-backend\n    text: Don't change example-backend\n"
	)
	archive := transferRulesArchive(t, transferRuleYAML(armedHere, transferRuleBlocks, warns),
		transferLockEntry("no-backend", "rev-1"), transferLockEntry("blocks", "rev-1"), transferLockEntry("tests-first", "rev-1"))
	dest, stage, preview := transferRulesDestination(t, archive, transferRuleYAML(armedHere+"    status: probation\n"), transferLockEntry("no-backend", "rev-1"))
	if !strings.Contains(preview, `"rules":{"added":[{"id":"blocks","title":"Never force-push a shared branch"},{"id":"tests-first","title":"Run the tests before pushing"}],"removed":[],"changed":[],"loosening":false}`) {
		t.Fatalf("preview: %s", preview)
	}
	asked := fakeConfirm(t, errors.New("must not ask"))
	if code, status := transferTestCLI(t, map[string]any{"keepRetention": true}, "apply", "--stage", stage); code != exitOK {
		t.Fatalf("apply: %d %s", code, status)
	}
	if len(*asked) != 0 {
		t.Fatalf("the restore asked %q", *asked)
	}
	installed, _, _, err := readTransferRules(transferRuleFilesIn(dest), localcore.UserRuleOptions(dest))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range installed {
		got[r.ID] = fileStatus(r.Status)
	}
	if want := map[string]string{"no-backend": statusProbation, "blocks": statusProbation, "tests-first": "active"}; !maps.Equal(got, want) {
		t.Fatalf("installed statuses = %v, want %v", got, want)
	}
}
