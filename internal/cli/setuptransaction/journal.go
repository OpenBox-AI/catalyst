// Package setuptransaction records setup writes durably before applying them.
package setuptransaction

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofrs/flock"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

const Env = "OPENBOX_SETUP_TRANSACTION"

var oldScannerLabel = regexp.MustCompile(`^ai\.openbox\.scanner(\.[0-9a-f]{8})?$`)

type File struct {
	Path    string  `json:"path"`
	Source  string  `json:"source,omitempty"`
	Content *string `json:"content,omitempty"`
}
type State struct {
	// Selected is set by Desktop when it defers the combined hooks plan until after local setup.
	Selected       []string       `json:"selected,omitempty"`
	HooksConfirmed bool           `json:"hooks_confirmed,omitempty"`
	JevModel       string         `json:"jev_model,omitempty"`
	Schema         int            `json:"schema_version"`
	ID             string         `json:"transaction"`
	Providers      []string       `json:"providers,omitempty"`
	OwnerIdentity  string         `json:"owner_identity,omitempty"`
	WorkerIdentity string         `json:"worker_identity,omitempty"`
	DeferredSpools []string       `json:"deferred_spools,omitempty"`
	Registrations  []Registration `json:"registrations,omitempty"`
	AdminHooks     []AdminHooks   `json:"admin_hooks,omitempty"`
	OwnerPID       int            `json:"owner_pid"`
	WorkerPID      int            `json:"worker_pid,omitempty"`
	Status         string         `json:"status"`
	Verified       bool           `json:"verified"`
	Entries        []Entry        `json:"entries"`
	Services       []Service      `json:"services,omitempty"`
	Backups        []Backup       `json:"backups,omitempty"`
}
type Entry struct {
	Restored bool `json:"restored,omitempty"`
	// Path is the real file. Link is the path the user knows it by, when a
	// link of theirs leads there: recovery checks that it still does.
	Path       string `json:"path"`
	Link       string `json:"link,omitempty"`
	Before     string `json:"before,omitempty"`
	After      string `json:"after,omitempty"`
	Existed    bool   `json:"existed"`
	Removed    bool   `json:"removed"`
	AfterMode  uint32 `json:"after_mode"`
	Mode       uint32 `json:"mode"`
	Dependency bool   `json:"dependency"`
}
type Registration struct {
	Provider string `json:"provider"`
	Backend  string `json:"backend"`
	AgentID  string `json:"agent_id"`
}

// AdminHooks is one agent's administrator-owned hooks change that an attempt
// handed to an administrator. Rollback cannot undo it, since an administrator
// made it, so recovery reports it instead of calling the machine restored.
type AdminHooks struct {
	Provider string `json:"provider"`
	// Plan is the administrator plan's id.
	Plan string `json:"plan"`
	// Before is the SHA-256 of the agent's managed hooks file when the plan
	// was written, or "" when the file did not exist.
	Before string `json:"before,omitempty"`
	// Applied is set once the plan read back as installed.
	Applied bool `json:"applied,omitempty"`
}
type Backup struct {
	Path          string `json:"path"`
	PriorExcluded bool   `json:"prior_excluded"`
}
type Service struct {
	Path    string       `json:"path"`
	Label   string       `json:"label"`
	Unit    string       `json:"unit"`
	Running bool         `json:"running"`
	Windows *WindowsTask `json:"windows,omitempty"`
	// Earlier Windows test installers recorded only whether the task existed.
	Registered *bool `json:"registered,omitempty"`
}

func Active() bool            { return os.Getenv(Env) != "" }
func Root(home string) string { return filepath.Join(home, "setup-transactions") }
func Path(home, id string) (string, error) {
	if len(id) != 32 {
		return "", errors.New("invalid setup transaction")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return "", errors.New("invalid setup transaction")
	}
	return filepath.Join(Root(home), id), nil
}
func Begin(home string, owner int, files []File) (string, error) {
	if owner <= 1 {
		return "", errors.New("setup needs a live desktop owner")
	}
	root := Root(home)
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	guard := flock.New(filepath.Join(root, "lock"))
	if err := guard.Lock(); err != nil {
		return "", err
	}
	defer guard.Unlock()
	dirs, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		s, e := Read(filepath.Join(root, d.Name()))
		if e != nil {
			return "", fmt.Errorf("unreadable recovery journal: %w", e)
		}
		if s.Status != "committed" && s.Status != "rolled_back" {
			return "", fmt.Errorf("setup recovery is pending for %s", s.ID)
		}
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw)
	dir := filepath.Join(root, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	if err := save(dir, State{Schema: 1, ID: id, OwnerPID: owner, Status: "active", Entries: []Entry{}}); err != nil {
		return "", err
	}
	for _, f := range files {
		var data []byte
		mode := os.FileMode(0600)
		if f.Content != nil {
			data = []byte(*f.Content)
		} else if f.Source != "" {
			data, err = os.ReadFile(f.Source)
			if err == nil {
				var info os.FileInfo
				info, err = os.Stat(f.Source)
				if err == nil {
					mode = info.Mode()
				}
			}
		} else {
			err = errors.New("setup file needs its intended source or content")
		}
		if err != nil {
			_ = Finish(dir, "rolled_back")
			return "", err
		}
		if err = Record(dir, f.Path, data, mode, false); err != nil {
			_ = Finish(dir, "rolled_back")
			return "", err
		}
	}
	return id, nil
}
func Read(dir string) (State, error) {
	return readForOS(dir, runtime.GOOS)
}

func readForOS(dir, goos string) (State, error) {
	var s State
	raw, err := os.ReadFile(filepath.Join(dir, "journal.json"))
	if err == nil {
		err = json.Unmarshal(raw, &s)
		if err == nil {
			// The hooks-only Windows installer captured this placeholder just
			// before refusing to install the scanner. There was no unit to stop.
			if goos == "windows" {
				s.Services = slices.DeleteFunc(s.Services, func(svc Service) bool {
					return svc.Path == "" && !svc.Running && svc.Registered == nil && svc.Windows == nil &&
						svc.Unit == "openbox-scanner.service" && oldScannerLabel.MatchString(svc.Label)
				})
				// Windows executables do not carry a POSIX execute bit. Journals
				// written by the hooks-only build classified the stable CLI as data.
				for i := range s.Entries {
					if strings.EqualFold(filepath.Ext(s.Entries[i].Path), ".exe") {
						s.Entries[i].Dependency = true
					}
				}
			}
			err = validateState(dir, s)
		}
	}
	return s, err
}
func save(dir string, s State) error {
	if err := validateState(dir, s); err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return durable(filepath.Join(dir, "journal.json"), raw, 0600)
}
func durable(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".setup-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer removeTemporary(name)
	if err = f.Chmod(mode.Perm()); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return replaceDurable(name, path)
}
func Update(dir string, fn func(*State) error) error {
	l := flock.New(filepath.Join(dir, "lock"))
	if err := l.Lock(); err != nil {
		return err
	}
	defer l.Unlock()
	s, err := Read(dir)
	if err != nil {
		return err
	}
	if err = fn(&s); err != nil {
		return err
	}
	return save(dir, s)
}
func Record(dir, path string, data []byte, mode os.FileMode, removed bool) error {
	return record(dir, "", path, data, mode, removed)
}

func record(dir, link, path string, data []byte, mode os.FileMode, removed bool) error {
	if !filepath.IsAbs(path) {
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return err
		}
	}
	if err := checkParents(path); err != nil {
		return err
	}
	return Update(dir, func(s *State) error {
		if s.Status != "active" {
			return fmt.Errorf("setup transaction is %s", s.Status)
		}
		info, err := os.Lstat(path)
		existed := err == nil
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if existed && !info.Mode().IsRegular() {
			return fmt.Errorf("setup cannot replace non-regular file %s", path)
		}
		var before []byte
		if existed {
			before, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}
		if (!removed && existed && bytes.Equal(before, data) && samePermissions(info.Mode(), mode)) || (!existed && removed) {
			return nil
		}
		n := len(s.Entries)
		entry := Entry{Path: path, Link: link, Existed: existed, Removed: removed, Mode: uint32(mode.Perm()), AfterMode: uint32(mode.Perm()), Dependency: executableFile(path, mode) || (existed && executableFile(path, info.Mode())) || strings.Contains(path, "LaunchAgents") || strings.Contains(path, "systemd/user")}
		for _, service := range s.Services {
			if (service.Windows != nil || service.Registered != nil) && strings.EqualFold(path, service.Path) {
				entry.Dependency = true
				break
			}
		}
		if existed {
			entry.Mode = uint32(info.Mode().Perm())
			entry.Before = fmt.Sprintf("%06d-before", n)
			if err := durable(filepath.Join(dir, entry.Before), before, 0600); err != nil {
				return err
			}
		}
		if !removed {
			entry.After = fmt.Sprintf("%06d-after", n)
			if err := durable(filepath.Join(dir, entry.After), data, 0600); err != nil {
				return err
			}
		}
		s.Entries = append(s.Entries, entry)
		s.Verified = false
		return nil
	})
}
func BeforeWrite(path string, data []byte, mode os.FileMode) error {
	if dir := os.Getenv(Env); dir != "" {
		return Record(dir, path, data, mode, false)
	}
	return nil
}

// PrepareUserWrite is BeforeWrite for an agent's settings file, which the user
// owns. It answers the real file to replace and the permissions to keep; a
// file that does not exist yet is private to the user.
func PrepareUserWrite(path string, data []byte) (target string, mode os.FileMode, err error) {
	if path, err = filepath.Abs(path); err != nil {
		return "", 0, err
	}
	if target, err = UserFile(path); err != nil {
		return "", 0, err
	}
	mode = 0600
	if info, err := os.Stat(target); err == nil {
		mode = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return "", 0, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return "", 0, err
	}
	dir := os.Getenv(Env)
	if dir == "" {
		return target, mode, nil
	}
	link := ""
	if path != target {
		link = path
	}
	return target, mode, record(dir, link, target, data, mode, false)
}

// UserFile is the real file behind path, a settings file the user owns. A
// dotfiles manager often links the file or its folder, and replacing the link
// would cut the file off from the user's own copy. A path without links comes
// back as it is. A link that leads nowhere is an error naming it, since
// nothing can be written there safely.
//
// Only the agents' settings files go through here. Catalyst's own state and
// administrator-owned files keep refusing links.
func UserFile(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(path); (err != nil || info.Mode()&os.ModeSymlink == 0) && checkParents(path) == nil {
		return path, nil
	}
	return followLinks(path, path)
}

// LinkError is a settings file behind a link that leads nowhere.
type LinkError struct{ Path string }

func (e *LinkError) Error() string {
	return DisplayPath(e.Path) + " is behind a link that leads nowhere. Fix or remove the link, then try again."
}

func followLinks(path, asked string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		return real, nil
	}
	if _, lerr := os.Lstat(path); !os.IsNotExist(err) || !os.IsNotExist(lerr) {
		return "", &LinkError{Path: asked}
	}
	// Not created yet: its folder may still be a link.
	folder, err := followLinks(filepath.Dir(path), asked)
	if err != nil {
		return "", err
	}
	return filepath.Join(folder, filepath.Base(path)), nil
}

// DisplayPath shortens the home folder to ~ for a message.
func DisplayPath(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil && filepath.IsLocal(rel) && rel != "." {
		return "~" + string(filepath.Separator) + rel
	}
	return path
}

func Remove(path string) error {
	if dir := os.Getenv(Env); dir != "" {
		if err := Record(dir, path, nil, 0600, true); err != nil {
			return err
		}
	}
	return os.Remove(path)
}
func CaptureService(svc Service) error {
	dir := os.Getenv(Env)
	if dir == "" {
		return nil
	}
	return Update(dir, func(s *State) error {
		for _, existing := range s.Services {
			if existing.Path == svc.Path {
				return nil
			}
		}
		s.Services = append(s.Services, svc)
		return nil
	})
}

// EnginePath names the installed runtime while a bundled recovery binary drives setup.
func EnginePath() string {
	if !Active() {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	name := "openbox"
	if os.PathSeparator == '\\' {
		name += ".exe"
	}
	return filepath.Join(home, ".local", "bin", name)
}

func CaptureBackup(path string, prior bool) error {
	dir := os.Getenv(Env)
	if dir == "" {
		return nil
	}
	return Update(dir, func(s *State) error {
		for _, b := range s.Backups {
			if b.Path == path {
				return nil
			}
		}
		s.Backups = append(s.Backups, Backup{Path: path, PriorExcluded: prior})
		return nil
	})
}

func DeferSpool(tool string) error {
	dir := os.Getenv(Env)
	if dir == "" {
		return nil
	}
	return Update(dir, func(s *State) error {
		for _, p := range s.DeferredSpools {
			if p == tool {
				return nil
			}
		}
		s.DeferredSpools = append(s.DeferredSpools, tool)
		return nil
	})
}
func RecordRegistration(provider, backend, id string) error {
	dir := os.Getenv(Env)
	if dir == "" {
		return nil
	}
	return Update(dir, func(s *State) error {
		s.Registrations = append(s.Registrations, Registration{Provider: provider, Backend: backend, AgentID: id})
		return nil
	})
}

// RecordAdminHooks notes, before the administrator step runs, each agent whose
// administrator-owned hooks file a plan will change.
func RecordAdminHooks(entries []AdminHooks) error {
	dir := os.Getenv(Env)
	if dir == "" || len(entries) == 0 {
		return nil
	}
	return Update(dir, func(s *State) error {
		s.AdminHooks = append(s.AdminHooks, entries...)
		return nil
	})
}

// MarkAdminHooksApplied records that the plan with this id read back as
// installed.
func MarkAdminHooksApplied(plan string) error {
	dir := os.Getenv(Env)
	if dir == "" {
		return nil
	}
	return Update(dir, func(s *State) error {
		for i := range s.AdminHooks {
			if s.AdminHooks[i].Plan == plan {
				s.AdminHooks[i].Applied = true
			}
		}
		return nil
	})
}

// User-controlled symlink parents cannot redirect recovery into another tree.
func checkParents(path string) error {
	for p := filepath.Dir(path); p != filepath.Dir(p); p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if runtime.GOOS == "darwin" && (p == "/var" || p == "/tmp" || p == "/etc") {
				continue
			}
			return fmt.Errorf("setup refuses symlink parent %s", p)
		}
	}
	return nil
}

func validateState(dir string, s State) error {
	if s.Schema != 1 || s.ID != filepath.Base(dir) || len(s.ID) != 32 {
		return errors.New("unsupported or mismatched setup recovery journal")
	}
	if _, err := hex.DecodeString(s.ID); err != nil {
		return errors.New("invalid recovery transaction identity")
	}
	if s.OwnerPID <= 1 || s.WorkerPID < 0 {
		return errors.New("invalid recovery process identity")
	}
	switch s.Status {
	case "active", "recovering", "committed", "rolled_back":
	default:
		return errors.New("unknown recovery state")
	}
	for _, e := range s.Entries {
		if !filepath.IsAbs(e.Path) || e.Mode > 0777 || e.AfterMode > 0777 {
			return errors.New("invalid recovery file metadata")
		}
		if e.Link != "" && !filepath.IsAbs(e.Link) {
			return errors.New("invalid recovery link")
		}
		if e.Existed && !snapshotName.MatchString(e.Before) {
			return errors.New("invalid recovery preimage")
		}
		if !e.Removed && !snapshotName.MatchString(e.After) {
			return errors.New("invalid recovery postimage")
		}
	}
	for _, svc := range s.Services {
		if !filepath.IsAbs(svc.Path) || !strings.HasPrefix(svc.Label, "ai.openbox.") || !(strings.HasPrefix(svc.Unit, "openbox-") || (svc.Unit == ".service" && strings.HasPrefix(svc.Label, "ai.openbox.lms"))) || (svc.Registered != nil && (svc.Windows != nil || (!*svc.Registered && svc.Running))) {
			return errors.New("invalid recovery service")
		}
	}
	for _, b := range s.Backups {
		if !filepath.IsAbs(b.Path) {
			return errors.New("invalid recovery backup path")
		}
	}
	return nil
}

// WriteStateFile durably replaces an owner-only recovery coordinator file.
func WriteStateFile(path string, contents []byte) error {
	return durable(path, contents, 0600)
}
