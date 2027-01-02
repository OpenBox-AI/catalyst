package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

type protectionRecord struct {
	CodexConfigPath string                  `json:"codex_config_path,omitempty"`
	RelayDetached   bool                    `json:"relay_detached,omitempty"`
	AdminPlan       string                  `json:"admin_plan,omitempty"`
	InventorySaved  bool                    `json:"inventory_saved,omitempty"`
	Version         int                     `json:"schema_version"`
	Phase           string                  `json:"phase"`
	Transaction     string                  `json:"transaction,omitempty"`
	Relay           *activation.SystemEntry `json:"relay,omitempty"`
	Services        []protectionService     `json:"services,omitempty"`
	FilesDetached   bool                    `json:"files_detached,omitempty"`
	ResumeOnLaunch  bool                    `json:"resume_on_launch,omitempty"`
	Surfaces        []protectionHookSurface `json:"surfaces,omitempty"`
	// PauseSeal is the pause's confirmed seal (protectionpause.Kind). A record
	// without a seal that verifies (one an earlier build wrote, a hand-written
	// or replayed one) never suspends a hook.
	PauseSeal string `json:"pause_seal,omitempty"`
}

func protectionRoot(home string) string {
	return filepath.Join(home, "protection-lifecycle")
}

func protectionStatePath(home string) string {
	return filepath.Join(protectionRoot(home), "state.json")
}

// An already running agent can retain OpenBox's hook commands after their
// registrations have been detached, and the hooks in the administrator-owned
// files stay registered through a pause. The authorized lifecycle journal and
// the pause's confirmed seal own whether those callbacks can enter the
// recorder; an organization's configuration never lets them stand down.
func protectionSuspendsHooks(home string) bool {
	if !protectionSupported() {
		return false
	}
	s, err := readProtection(home)
	if err != nil || s == nil || !s.InventorySaved {
		return false
	}
	switch s.Phase {
	case "pausing", "resuming":
	case "paused", "uninstalling":
		if !s.FilesDetached {
			return false
		}
	default:
		return false
	}
	dir, err := setuptransaction.Path(protectionRoot(home), s.Transaction)
	if err != nil {
		return false
	}
	journal, err := setuptransaction.Read(dir)
	if err != nil || (journal.Status != "active" && journal.Status != "recovering" &&
		!(s.Phase == "resuming" && journal.Status == "rolled_back")) {
		return false
	}
	if refusal, configured := protectionOrgRefusal(home); refusal != "" || !configured {
		return false
	}
	return s.pauseSealed(home)
}

func readProtection(home string) (*protectionRecord, error) {
	path := protectionStatePath(home)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("OpenBox protection record has unsafe permissions")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s protectionRecord
	if err := json.Unmarshal(raw, &s); err != nil || s.Version != 1 {
		return nil, errors.New("OpenBox protection record is unreadable or unsupported")
	}
	switch s.Phase {
	case "preparing":
		if s.Transaction != "" {
			return nil, errors.New("invalid OpenBox protection operation")
		}
	case "pausing", "paused", "resuming", "uninstalling":
		if _, err := setuptransaction.Path(protectionRoot(home), s.Transaction); err != nil {
			return nil, errors.New("invalid OpenBox protection operation")
		}
	default:
		return nil, errors.New("unknown OpenBox protection state")
	}
	return &s, nil
}

func (s *protectionRecord) save(home string) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(protectionRoot(home), 0700); err != nil {
		return err
	}
	// The enclosing file operation owns a separate journal. Do not record the
	// coordinator's own state in the provider-settings reversal.
	return setuptransaction.WriteStateFile(protectionStatePath(home), raw)
}

func beginProtection(home string) (*protectionRecord, error) {
	s, err := readProtection(home)
	if err != nil {
		return nil, err
	}
	if s == nil {
		s = &protectionRecord{Version: 1, Phase: "preparing"}
		if err := s.save(home); err != nil {
			return nil, err
		}
	}
	if s.Phase != "preparing" {
		return s, nil
	}
	// A process can die after Begin commits and before the pointer is saved.
	// At this point no settings edits are possible, so recover the empty journal.
	root := setuptransaction.Root(protectionRoot(home))
	dirs, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		prior, err := setuptransaction.Read(filepath.Join(root, dir.Name()))
		if err != nil {
			return nil, err
		}
		if prior.Status == "committed" || prior.Status == "rolled_back" {
			continue
		}
		if s.Transaction != "" || prior.Status != "active" || len(prior.Entries) != 0 {
			return nil, errors.New("OpenBox protection operation needs recovery")
		}
		s.Transaction = prior.ID
	}
	if s.Transaction == "" {
		s.Transaction, err = setuptransaction.Begin(protectionRoot(home), os.Getpid(), nil)
		if err != nil {
			return nil, err
		}
	}
	s.Phase = "pausing"
	return s, s.save(home)
}

func (s *protectionRecord) restore(home string) error {
	dir, err := setuptransaction.Path(protectionRoot(home), s.Transaction)
	if err != nil {
		return err
	}
	return restoreSettings(dir, s.Surfaces)
}

// restoreSettings undoes the changes recorded in dir, for Resume and for a
// setup that failed. Settings the user edited since are kept.
func restoreSettings(dir string, surfaces []protectionHookSurface) error {
	return setuptransaction.RestoreWithMerge(dir, func(path string, before, after, current []byte) ([]byte, []setuptransaction.Conflict, bool) {
		if filepath.Ext(path) == ".toml" {
			out, conflict, removable, ok := providers.MergeCodexOtel(before, after, current)
			if !conflict {
				return out, nil, ok
			}
			return out, []setuptransaction.Conflict{{Name: "otel", Removable: removable}}, ok
		}
		for _, surface := range surfaces {
			// The journal can name the real file behind the user's link.
			if real, err := setuptransaction.UserFile(surface.Path); path == surface.Path || (err == nil && path == real) {
				return setuptransaction.MergeSettings(before, after, current, func(group any) bool {
					raw, err := json.Marshal(group)
					return err == nil && !slices.ContainsFunc(providers.HookMarkers(surface.Provider), func(marker string) bool {
						return strings.Contains(string(raw), marker)
					})
				})
			}
		}
		return setuptransaction.MergeSettings(before, after, current, nil)
	})
}

// resumeAdvice says, for each file Resume left alone, what is in the way and
// what to do. It names settings and never shows their values.
func resumeAdvice(err error) string {
	var files []*setuptransaction.RecoveryError
	var collect func(error)
	collect = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				collect(e)
			}
			return
		}
		var file *setuptransaction.RecoveryError
		if !errors.As(err, &file) {
			return
		}
		i := slices.IndexFunc(files, func(f *setuptransaction.RecoveryError) bool { return f.Path == file.Path })
		if i < 0 {
			files = append(files, file)
			return
		}
		// Pause changes one file in several steps, each of which can report it.
		for _, c := range file.Changed {
			if !slices.ContainsFunc(files[i].Changed, func(seen setuptransaction.Conflict) bool { return seen.Name == c.Name }) {
				files[i].Changed = append(files[i].Changed, c)
			}
		}
	}
	collect(err)
	if len(files) == 0 {
		return "Catalyst couldn't put your settings back. Try resuming again."
	}
	slices.SortFunc(files, func(a, b *setuptransaction.RecoveryError) int { return strings.Compare(a.Path, b.Path) })
	var out []string
	for _, f := range files {
		path := setuptransaction.DisplayPath(f.Path)
		switch f.Reason {
		case setuptransaction.Edited:
			out = append(out, editedAdvice(path, f.Changed))
		case setuptransaction.Unreadable:
			out = append(out, "Catalyst can't read "+path+". Fix the file, then resume again.")
		case setuptransaction.Moved:
			out = append(out, path+" no longer leads to the same file. Put the file or link back, then resume again.")
		default:
			out = append(out, "Catalyst can't change "+path+". Check the file's permissions, then resume again.")
		}
	}
	return strings.Join(out, " ")
}

func editedAdvice(path string, changed []setuptransaction.Conflict) string {
	names := make([]string, len(changed))
	removable := true
	for i, c := range changed {
		names[i], removable = c.Name, removable && c.Removable
	}
	slices.Sort(names)
	value, them := "value", "it"
	list := strings.Join(names, ", ")
	if n := len(names); n > 1 {
		value, them = "values", "them"
		list = strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	advice := "Change " + them + " back"
	if removable {
		advice = "Remove " + them + ", or change " + them + " back"
	}
	return list + " in " + path + " changed during Pause, so Catalyst kept your " + value + ". " + advice + ", then resume again."
}

func (a *app) detachProtectionFiles(userHome, openboxHome string, s *protectionRecord) error {
	dir, err := setuptransaction.Path(protectionRoot(openboxHome), s.Transaction)
	if err != nil {
		return err
	}
	_, hadPrevious := os.LookupEnv(setuptransaction.Env)
	if hadPrevious {
		return errors.New("OpenBox setup already owns this process")
	}
	if s.Surfaces == nil {
		// Before the pause records the file: a resume can only merge into one
		// that parses.
		if _, err := providers.RepairCodexOtel(providers.CodexConfigTOMLPath()); err != nil {
			return fmt.Errorf("repair Codex settings: %w", err)
		}
	}
	if err := os.Setenv(setuptransaction.Env, dir); err != nil {
		return err
	}
	defer os.Unsetenv(setuptransaction.Env)

	if s.Surfaces == nil {
		var err error
		s.Surfaces, err = protectionHookSurfaces(userHome, store.Dir(openboxHome))
		if err != nil {
			return err
		}
		s.CodexConfigPath, err = filepath.Abs(providers.CodexConfigTOMLPath())
		if err != nil {
			return err
		}
		if err := s.save(openboxHome); err != nil {
			return err
		}
	}
	if err := disarmHookGuard(store.Dir(openboxHome), ""); err != nil {
		return fmt.Errorf("suspend hook guard: %w", err)
	}
	for _, surface := range s.Surfaces {
		if _, err := providers.RemoveProviderHooks(surface.Provider, surface.Path); err != nil {
			return fmt.Errorf("detach %s hooks: %w", surface.Provider, err)
		}
		if surface.RestoreSettings {
			if _, err := providers.RestoreProviderSettings(surface.Provider, surface.Path, userHome); err != nil {
				return fmt.Errorf("restore %s settings: %w", surface.Provider, err)
			}
		}
		if carriesHookRegistration(surface.Provider, surface.Path) {
			return fmt.Errorf("%s still has OpenBox hook registrations", surface.Provider)
		}
	}
	if _, err := providers.RemoveCodexOtel(s.CodexConfigPath); err != nil {
		return fmt.Errorf("restore Codex telemetry: %w", err)
	}
	lanes, err := activation.RecordedLaneSettings(userHome)
	if err != nil {
		return err
	}
	for _, lane := range []activation.Lane{activation.LaneGateway, activation.LaneTelemetry, activation.LaneTransport} {
		path, installed := lanes[lane]
		if !installed {
			continue
		}
		if path == "" {
			path = claudeSettingsPath(userHome)
		}
		if !filepath.IsAbs(path) {
			return errors.New("a recorded routing path is not absolute")
		}
		if _, err := activation.Deactivate(userHome, path, lane, false); err != nil {
			return fmt.Errorf("restore %s routing: %w", lane, err)
		}
	}
	return nil
}

type protectionHookSurface struct {
	Provider        string `json:"provider"`
	Path            string `json:"path"`
	RestoreSettings bool   `json:"restore_settings,omitempty"`
}

func protectionHookSurfaces(home, safetyDir string) ([]protectionHookSurface, error) {
	var surfaces []protectionHookSurface
	seen := map[string]bool{}
	add := func(p provider.Name, path string, settings bool) {
		if path == "" || seen[path] {
			return
		}
		path, err := filepath.Abs(path)
		if err != nil || seen[path] {
			return
		}
		seen[path] = true
		surfaces = append(surfaces, protectionHookSurface{Provider: string(p), Path: path, RestoreSettings: settings})
	}
	add(provider.ClaudeCode, claudeSettingsPath(home), true)
	add(provider.Codex, providers.CodexHooksPath(), false)
	add(provider.Muse, providers.MuseSettingsPath(), true)
	add(provider.ClaudeCode, filepath.Join(providers.ClaudePluginDir(), "hooks", "hooks.json"), false)
	guard, err := readHookGuard(safetyDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read hook guard: %w", err)
	}
	for _, f := range guard.Files {
		add(provider.Name(f.Tool), f.Path, false)
	}
	for _, project := range append(claudeSessionRoots(), ".") {
		for _, path := range providers.ClaudeProjectHookFiles(project) {
			add(provider.ClaudeCode, path, false)
		}
	}
	return surfaces, nil
}

// verifyPaused checks that the pause holds: the hooks stand down only under
// its confirmed seal, which openboxHome's record must carry. OpenBox's own
// entries in the administrator-owned hook files stay in place.
func (s *protectionRecord) verifyPaused(openboxHome, userHome string) error {
	if !s.pauseSealed(openboxHome) {
		return errors.New("OpenBox could not verify the confirmed pause record")
	}
	return s.verifyPausedInstallation(userHome)
}

func (s *protectionRecord) verifyPausedInstallation(userHome string) error {
	if err := s.verifyPausedServices(userHome); err != nil {
		return err
	}
	for _, surface := range s.Surfaces {
		if carriesHookRegistration(surface.Provider, surface.Path) {
			return errors.New("OpenBox hooks are still installed")
		}
	}
	lanes, err := activation.RecordedLaneSettings(userHome)
	if err != nil || len(lanes) != 0 || providers.HasOwnedCodexOtel(providers.CodexConfigTOMLPath()) {
		return errors.New("OpenBox provider routing is still installed")
	}
	if entry, err := activation.LoadSystemEntry(userHome); err != nil || entry != nil {
		return errors.New("OpenBox could not verify that system proxy routing was removed")
	}
	if addr := protectionRelayAddress(s.Services); runtime.GOOS == "darwin" && addr != "" {
		if err := verifyNoProtectionPAC(systemPACURL(addr)); err != nil {
			return err
		}
	}
	if s.Relay != nil && s.Relay.ManagedRelay {
		if !protectionRelayKnown(s.Services, s.Relay) || !s.RelayDetached {
			return errors.New("OpenBox could not verify managed Relay deactivation")
		}
		if err := verifyNoProtectionPAC(s.Relay.PACURL); err != nil {
			return err
		}
		if _, err := os.Lstat(managedRootPEM()); !errors.Is(err, os.ErrNotExist) {
			return errors.New("OpenBox could not verify that the managed Relay certificate was removed")
		}
		// Missing public bytes cannot prove that the System keychain was cleaned.
		if present, err := activation.CATrustPresent(context.Background(), systemPACRunner, s.Relay.CATrust.SHA1); err != nil || present {
			return errors.New("OpenBox could not verify removal of the managed Relay root from the System keychain")
		}
	} else if s.Relay != nil {
		if s.Relay.CATrust != nil {
			trusted, err := activation.CATrustVerified(context.Background(), systemPACRunner, *s.Relay.CATrust)
			if err != nil || trusted {
				return errors.New("OpenBox could not verify that the relay certificate trust was removed")
			}
		}
	}
	return nil
}

func verifyNoProtectionPAC(ownedURL string) error {
	live, err := liveSystemPACFn(context.Background(), systemPACRunner)
	if err != nil || len(live) == 0 || slices.ContainsFunc(live, func(scope activation.ScopeState) bool {
		return scope.URLPresent && scope.URL == ownedURL
	}) {
		return errors.New("a live system proxy still depends on the relay or could not be checked")
	}
	return nil
}

func protectionStatusPhase(home string) string {
	s, err := readProtection(home)
	if err != nil {
		return "recovery_required"
	}
	if s == nil {
		return ""
	}
	return s.Phase
}

// claudeSessionRoots are the checkouts of every Claude Code session OpenBox
// remembers.
func claudeSessionRoots() []string {
	st, err := sessionstate.StoreFor(string(provider.ClaudeCode))
	if err != nil {
		return nil
	}
	entries, _, err := st.List()
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !slices.Contains(out, e.Scope.Checkout) {
			out = append(out, e.Scope.Checkout)
		}
	}
	return out
}
