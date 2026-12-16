package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var errTransferBusy = errors.New("backup destination is busy")

func previewDesktopTransfer(ctx context.Context, home string, opts transferArgs, passphrase string) (transferPreview, error) {
	var result transferPreview
	stage := opts["--stage"]
	if err := datatransfer.CheckPrivateDir(stage); err != nil {
		return result, err
	}
	entries, err := os.ReadDir(stage)
	if err != nil || len(entries) != 0 {
		return result, errors.New("transfer staging directory is not empty")
	}
	archive, err := os.Open(opts["--archive"])
	if err != nil {
		return result, err
	}
	defer archive.Close()
	info, err := archive.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return result, errors.New("invalid backup file")
	}
	data, err := datatransfer.ReadZIP(ctx, archive, info.Size(), passphrase, stage, transferAllowEntry)
	if err != nil {
		return result, err
	}
	defer data.Close()
	if err := decodeTransferJSON(data.Manifest.Metadata, &result.transferMetadata); err != nil {
		return result, err
	}
	if !validTransferMetadata(result.transferMetadata) {
		return result, errors.New("invalid backup metadata")
	}
	if err := validateDesktopTransferStore(ctx, data.Dir, result.transferMetadata); err != nil {
		return result, err
	}
	if err := validateTransferEvidence(data.Dir); err != nil {
		return result, err
	}
	result.Entries = len(data.Manifest.Entries)
	result.Repositories, err = transferRepositories(data.Dir)
	if err != nil {
		return result, err
	}
	repoInventory, err := readTransferRepositories(data.Dir)
	if err != nil {
		return result, err
	}
	for _, repo := range repoInventory {
		if !slices.Contains(result.Repositories, repo.SourcePath) {
			result.Repositories = append(result.Repositories, repo.SourcePath)
		}
	}
	slices.Sort(result.Repositories)
	result.DestinationRetentionDays = devconfig.RetentionDays()
	setup, err := validatePortableTransferSetup(data.Dir)
	if err != nil {
		return result, err
	}
	result.SourceMode, result.SourceOrganization = setup.Mode, setup.Organization
	if err := transferRetentionPreview(ctx, data.Dir, &result); err != nil {
		return result, err
	}
	desktop := opts["--desktop-state"]
	if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
		release, ok := transferMaintenance(home)
		if !ok {
			return result, errTransferBusy
		}
		defer release()
	}
	dest, populated, err := transferDestination(ctx, home, desktop)
	if err != nil {
		return result, err
	}
	result.Populated = populated
	result.Rules, _, err = compareTransferRules(transferRuleFilesIn(home), transferRuleFilesIn(data.Dir), localcore.UserRuleOptions(home))
	if err != nil {
		return result, err
	}
	if err := durablefs.Rename(data.Dir, filepath.Join(stage, "data")); err != nil {
		return result, err
	}
	digest, err := transferDataDigest(filepath.Join(stage, "data"))
	if err != nil {
		return result, err
	}
	record, err := json.Marshal(validatedTransfer{Preview: result, Destination: dest, Expires: time.Now().Add(15 * time.Minute), DesktopState: opts["--desktop-state"], DataDigest: digest})
	if err != nil {
		return result, err
	}
	return result, os.WriteFile(filepath.Join(stage, "preview.json"), record, 0o600)
}

func validTransferMetadata(meta transferMetadata) bool {
	return len(meta.ID) == 32 && validTransferHex(meta.ID) && meta.SourceVersion != "" &&
		!meta.CreatedAt.IsZero() && devconfig.ValidRetentionDays(meta.RetentionDays) &&
		meta.Sessions >= 0 && slices.Contains([]string{"", "light", "dark", "system"}, meta.Appearance)
}

func validateDesktopTransferStore(ctx context.Context, stage string, meta transferMetadata) error {
	if err := readindex.CheckTransferStore(ctx, readindex.Path(stage)); err != nil {
		return err
	}
	db, err := readindex.Open(stage)
	if err != nil {
		return err
	}
	count, err := db.ValidateArchivedSessions(ctx)
	err = errors.Join(err, db.Close())
	if err != nil {
		return err
	}
	authority, err := finops.ReadTransferAuthority(ctx, stage)
	if err != nil || meta.FinOps != (authority != nil) || !reflect.DeepEqual(authority, meta.Authority) {
		return errors.New("backup FinOps authority does not match database")
	}
	if count != meta.Sessions {
		return errors.New("backup session count does not match database")
	}
	return nil
}

func validateTransferEvidence(stage string) error {
	dir := filepath.Join(stage, "preserved-evidence")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	archive := trace.Archive{Dir: dir}
	for _, file := range files {
		if _, err := archive.Read("", strings.TrimSuffix(file.Name(), ".json")); err != nil {
			return err
		}
	}
	return nil
}

func transferDataDigest(dir string) (string, error) {
	h := sha256.New()
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() {
			return errors.New("invalid transfer stage entry")
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		content := sha256.New()
		_, err = io.Copy(content, file)
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
		_, err = fmt.Fprintf(h, "%q:%x\n", rel, content.Sum(nil))
		return err
	})
	return hex.EncodeToString(h.Sum(nil)), err
}

func validTransferHex(value string) bool {
	_, err := hex.DecodeString(value)
	return err == nil
}

func transferDestination(ctx context.Context, home, desktop string) (string, bool, error) {
	h := sha256.New()
	// The preview shows the active retention and whether the destination
	// holds data. A populated destination confirmation covers its current
	// history, including stores and journals written while review is open.
	_, _ = fmt.Fprintf(h, "%q:%d\n", home, devconfig.RetentionDays())
	populated, err := readindex.TransferHasData(ctx, home)
	if err != nil {
		return "", false, err
	}
	names, err := transferJournalNames(home)
	if err != nil {
		return "", false, err
	}
	names = append(names, transferReplacementNames...)
	if desktop != "" {
		names = append(names, "setup-complete.json", "notify-settings.json")
	}
	for _, name := range names {
		if name == "store" {
			continue
		}
		root, ok := transferTarget(home, desktop, name)
		if !ok {
			return "", false, errors.New("unavailable transfer destination")
		}
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !entry.IsDir() {
				if !entry.Type().IsRegular() {
					return errors.New("unsafe transfer destination")
				}
				switch {
				case name == "finops":
					switch entry.Name() {
					case "journal.jsonl", "epoch.json", "checkpoint.json.gz":
						populated = true
					}
				case strings.HasPrefix(name, "journal/"), name == "preserved-evidence":
					populated = true
				default:
					info, err := entry.Info()
					if err != nil {
						return err
					}
					_, _ = fmt.Fprintf(h, "%q:%d:%d\n", path, info.Size(), info.ModTime().UnixNano())
					populated = true
				}
			}
			return nil
		})
		if err != nil {
			return "", false, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), populated, nil
}

func transferRepositories(home string) ([]string, error) {
	db, err := readindex.Open(home)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	dirs := map[string]bool{}
	for _, tool := range provider.Supported() {
		sessions, err := db.CurrentSessions(tool, "")
		if err != nil {
			return nil, err
		}
		for _, session := range sessions {
			entry, ok := sessionstate.DecodeArchivedEntry(session.File, session.Envelope)
			if !ok {
				return nil, errors.New("invalid historical checkout")
			}
			dirs[entry.Scope.Checkout] = true
		}
	}
	result := make([]string, 0, len(dirs))
	for dir := range dirs {
		result = append(result, dir)
	}
	slices.Sort(result)
	return result, nil
}

func validatePortableTransferSetup(home string) (portableTransferSetup, error) {
	setup, err := readPortableTransferSetup(home)
	if err != nil {
		return setup, err
	}
	if _, err := providerSetupRequests(setup.Providers); err != nil {
		return setup, err
	}
	for _, name := range []string{"rules.yaml", "rules.lock.yaml", "inference.json", "notify-settings.json"} {
		b, err := devconfig.ReadRegularNoFollow(filepath.Join(home, name), 1<<20)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return setup, err
		}
		switch name {
		case "rules.yaml":
			_, err = rulefile.Parse(b)
		case "rules.lock.yaml":
			_, err = rulelock.Parse(b)
		case "inference.json":
			var cfg lms.InferenceConfig
			err = decodeTransferJSON(b, &cfg)
		case "notify-settings.json":
			var notify struct {
				Enabled *bool `json:"enabled"`
			}
			err = decodeTransferJSON(b, &notify)
		}
		if err != nil {
			return setup, err
		}
	}
	return setup, nil
}

func transferRetentionPreview(ctx context.Context, home string, preview *transferPreview) error {
	db, err := readindex.Open(home)
	if err != nil {
		return err
	}
	defer db.Close()
	now := time.Now()
	preview.SessionsOutsideSourceRetention, err = db.ArchivedSessionsBefore(ctx, devconfig.RetentionStartDay(now, preview.RetentionDays))
	if err != nil {
		return err
	}
	preview.SessionsOutsideDestinationRetention, err = db.ArchivedSessionsBefore(ctx, devconfig.RetentionStartDay(now, preview.DestinationRetentionDays))
	return err
}
