package devconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
)

// EnvManagedConfig overrides the managed-config path in a development build
// run as the developer's own binary (tests, a source checkout). A release
// build ignores it, and so does the administrator-owned engine every managed
// hook runs, whatever its build: the managed file is the org's mandate, and a
// variable in the developer's environment must not be able to point it at a
// file the developer wrote. A file it names is read as it is; the managed
// location itself counts only administrator-owned (CheckAdminOwned).
const EnvManagedConfig = "OPENBOX_MANAGED_CONFIG"

// ManagedConfig is the org-controlled layer: the same fields as DevConfig plus
// an explicit list of which ones are mandates.
type ManagedConfig struct {
	DevConfig
	// Locked names the fields the org requires.
	Locked []string `json:"locked,omitempty"`
	// AllowEnvironmentOverride lets the environment choose a managed hook's
	// home, identity and state folders on an account with an install, for a CI
	// job that brings its own identity (PinManagedEnvironment). It is not a
	// DevConfig field, so a developer's own dev.json cannot carry it.
	AllowEnvironmentOverride bool `json:"allow_environment_override,omitempty"`
}

// ManagedConfigPath is where the org-controlled config lives.
func ManagedConfigPath() string {
	if p, ok := managedOverride(); ok {
		return p
	}
	return managedConfigPath(runtime.GOOS, hereFolders)
}

// managedConfigPath is the managed location on goos. On Windows it is under
// the ProgramData known folder, never %ProgramData%, which the governed
// agent's environment can set.
func managedConfigPath(goos string, w windowsFolders) string {
	if goos == "windows" {
		pd := w.programData()
		if managedRoot != "" {
			pd = filepath.Join(managedRoot, "ProgramData")
		}
		return joinWindows(pd, "OpenBox", "dev.json")
	}
	if managedRoot != "" {
		return filepath.Join(managedRoot, "etc", "openbox", "dev.json")
	}
	return "/etc/openbox/dev.json"
}

// executable is this process's binary; a seam for tests.
var executable = os.Executable

// managedOverride is the OPENBOX_MANAGED_CONFIG path when it is honoured: a
// development build that is not the administrator-owned engine.
func managedOverride() (string, bool) {
	p := os.Getenv(EnvManagedConfig)
	if p == "" || ReleaseBuild() || RunningAdminEngine() {
		return "", false
	}
	return p, true
}

// RunningAdminEngine reports whether this process is the administrator-owned
// engine (AdminEnginePath), the binary every managed hook runs.
func RunningAdminEngine() bool {
	engine := AdminEnginePath()
	if engine == "" {
		return false
	}
	self, err := executable()
	if err != nil {
		return true // unknown: honour nothing the engine would refuse
	}
	same := func(a, b string) bool {
		if ra, err := filepath.EvalSymlinks(a); err == nil {
			a = ra
		}
		if rb, err := filepath.EvalSymlinks(b); err == nil {
			b = rb
		}
		a, b = filepath.Clean(a), filepath.Clean(b)
		if runtime.GOOS == "windows" {
			return strings.EqualFold(a, b)
		}
		return a == b
	}
	return same(self, engine)
}

// maxManagedConfig bounds the managed file.
const maxManagedConfig = 1 << 20

// ReadManagedFile reads the managed config at path. The managed location
// counts only administrator-owned: a file there that the developer could
// have written is refused (ErrManagedNotAdmin), and the caller treats it as
// absent. The development override (managedOverride) is read as it is.
func ReadManagedFile(path string) ([]byte, error) {
	if p, ok := managedOverride(); !ok || p != path {
		if _, err := os.Lstat(path); err != nil {
			return nil, err
		}
		if err := CheckAdminOwned(path); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrManagedNotAdmin, err)
		}
	}
	return ReadRegular(path, maxManagedConfig)
}

// ErrManagedNotAdmin is a managed config file that is not
// administrator-owned: it is ignored.
var ErrManagedNotAdmin = errors.New("the managed config is not administrator-owned, so it is ignored")

type managedState struct {
	cfg     ManagedConfig
	present bool
	// refused is why a file at the managed location was ignored: it is not
	// administrator-owned.
	refused string
	// broken is a managed file that exists but cannot be read or parsed. It
	// fails closed: every key with a strictest value is locked at it (see
	// ManagedConfigBroken), because an org that wrote a file meant to manage
	// this machine.
	broken      bool
	readable    bool
	locked      map[string]bool
	keys        map[string]bool
	unknownKeys []string
}

func loadManagedUncached() managedState {
	path := ManagedConfigPath()
	raw, err := ReadManagedFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return managedState{}
		}
		if errors.Is(err, ErrManagedNotAdmin) {
			return managedState{refused: err.Error()}
		}
		return managedState{present: true, broken: true} // exists, unreadable
	}
	st := managedState{present: true}
	if err := json.Unmarshal(raw, &st.cfg); err != nil {
		st.cfg = ManagedConfig{}
		st.broken = true
		return st // present, not readable: not even JSON
	}
	if validManagedSafety(st.cfg.Safety) != nil {
		st.cfg = ManagedConfig{}
		st.broken = true
		return st // the org's safety mandate does not read: fail closed
	}
	st.unknownKeys = unknownManagedKeys(raw)
	st.readable = true
	st.keys = configKeysOf(raw)
	st.locked = make(map[string]bool, len(st.cfg.Locked))
	for _, f := range st.cfg.Locked {
		st.locked[strings.TrimSpace(f)] = true
	}
	return st
}

// Accepted values in the managed `safety` object. The settings resolver
// owns their meaning; they are repeated here only to tell a readable mandate
// from one that would be dropped.
var (
	managedSafetyPresets = map[string]bool{"relaxed": true, "recommended": true, "lockdown": true}
	managedSafetyModes   = map[string]bool{"off": true, "monitor": true, "enforce": true}
)

// validManagedSafety checks the managed `safety` object's shape: an object
// whose members have their documented types, a known preset and known check
// modes. A member that does not read would otherwise drop the whole object,
// and with it every org safety mandate, without a word.
func validManagedSafety(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var doc struct {
		Enabled            *bool             `json:"enabled"`
		Preset             string            `json:"preset"`
		Checks             map[string]string `json:"checks"`
		ProxySecretEnforce *bool             `json:"proxy_secret_enforce"`
		Locked             []string          `json:"locked"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if doc.Preset != "" && !managedSafetyPresets[doc.Preset] {
		return fmt.Errorf("safety.preset %q is not one of relaxed, recommended, lockdown", doc.Preset)
	}
	for id, mode := range doc.Checks {
		if !managedSafetyModes[mode] {
			return fmt.Errorf("safety.checks.%s %q is not one of off, monitor, enforce", id, mode)
		}
	}
	return nil
}

// ManagedConfigBroken reports a managed file that exists but cannot be read
// or parsed (including a `safety` object that does not read), and its path. Every resolver of a lockable setting treats it as
// a lock at that setting's strictest value, and doctor names the file: an
// org's mandate that cannot be read must never read as "no mandate".
func ManagedConfigBroken() (path string, broken bool) {
	st := cachedManaged()
	return ManagedConfigPath(), st.broken
}

// Source names where a resolved value came from, for `openbox doctor` and for
// the posture the control plane sees.
type Source string

const (
	SourceDefault Source = "default"
	SourceUser    Source = "user"
	SourceEnv     Source = "env"
	// SourceManaged means an org mandate produced this value: it overrode both
	// the user config and the environment.
	SourceManaged Source = "managed"
	// SourceManagedDefault means the managed file supplied the value but did not
	// lock it, so the developer could still override it (and did not).
	SourceManagedDefault Source = "managed_default"
)

// strictestBool is the value a broken managed file locks a boolean setting
// at: the one that keeps a governance check on. A setting absent here has no
// stricter direction (a capture or delivery preference) and keeps resolving
// normally.
var strictestBool = map[string]bool{
	"org_constraints":  true,
	"secret_detection": true,
}

// brokenManagedLock is the lock a broken managed file imposes on fieldName.
func brokenManagedLock(managed managedState, fieldName string) (value, locked bool) {
	if !managed.broken {
		return false, false
	}
	v, ok := strictestBool[fieldName]
	return v, ok
}

// A process environment cannot substitute for confirmation of a weaker
// protection setting. Ignore such overrides so the effective source survives.
func boolOverride(name string) (bool, bool) {
	raw, set := os.LookupEnv(name)
	on := IsTruthy(raw)
	if !on && (name == EnvSecretDetection || name == EnvOrgConstraints) {
		return false, false
	}
	return on, set
}

func resolveBoolWithSource(fieldName string, field func(DevConfig) *bool, def bool, envKey string) (bool, Source) {
	value, source := def, SourceDefault

	managed := cachedManaged()
	if v, locked := brokenManagedLock(managed, fieldName); locked {
		return v, SourceManaged
	}
	if managed.readable && managed.keys[fieldName] {
		if v := field(managed.cfg.DevConfig); v != nil {
			if managed.locked[fieldName] {
				return *v, SourceManaged
			}
			value, source = *v, SourceManagedDefault
		}
	}
	if user := cachedUser(); user.err == nil && user.keys[fieldName] {
		if v := field(user.cfg); v != nil && userBoolCounts(DefaultConfigPath(), user.cfg, fieldName, *v, value) {
			value, source = *v, SourceUser
		}
	}
	if v, ok := boolOverride(envKey); ok {
		value, source = v, SourceEnv
	}
	return value, source
}

// SafetyPresetLayers reports dev.json `safety_preset` as each layer states
// it: the user's file, the managed file, and whether the managed value is
// locked. An unset layer is "". The safety settings resolver ranks them; this
// is a compatibility input beside its own `safety` settings.
func SafetyPresetLayers() (user, managed string, managedLocked bool) {
	const field = "safety_preset"
	if u := cachedUser(); u.err == nil && u.keys[field] {
		user = u.cfg.SafetyPreset
	}
	if m := cachedManaged(); m.readable && m.keys[field] {
		managed, managedLocked = m.cfg.SafetyPreset, m.locked[field]
	}
	return user, managed, managedLocked
}

// resolveBoolAt is resolveBoolWithSource generalized to a caller-supplied
// dev.json path instead of the ambient cachedUser() (which always reads
// DefaultConfigPath(), i.e. whichever tool BoundProvider() names). It applies
// the identical precedence -- default, then a readable managed layer (a
// locked key wins outright), then the file at path, then the env override --
// just scoped to the file the caller actually asked about. Lane daemons call
// it for every event they send, so the file at path is read through a cache
// keyed on its stamp, like the managed file: a change is seen on the very next
// call.
func resolveBoolAt(fieldName string, field func(DevConfig) *bool, def bool, envKey string, path string) bool {
	value := def

	managed := cachedManaged()
	if v, locked := brokenManagedLock(managed, fieldName); locked {
		return v
	}
	if managed.readable && managed.keys[fieldName] {
		if v := field(managed.cfg.DevConfig); v != nil {
			if managed.locked[fieldName] {
				return *v
			}
			value = *v
		}
	}

	if user := cachedUserAt(path); user.err == nil {
		if user.keys[fieldName] {
			if v := field(user.cfg); v != nil && userBoolCounts(path, user.cfg, fieldName, *v, value) {
				value = *v
			}
		}
	}

	if v, ok := boolOverride(envKey); ok {
		value = v
	}
	return value
}

func configKeysUncached(path string) map[string]bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return configKeysOf(raw)
}

// configKeysOf is the setting keys a config's JSON names.
func configKeysOf(raw []byte) map[string]bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	keys := make(map[string]bool, len(obj))
	for k := range obj {
		if strings.HasPrefix(k, "//") {
			continue // documentation, not a setting
		}
		keys[k] = true
	}
	return keys
}

// ManagedStatus summarizes the managed layer for `openbox doctor`.
type ManagedStatus struct {
	Path     string
	Present  bool
	Readable bool
	// Broken is a file that exists but cannot be read or parsed; it locks
	// every key that has a strictest value at that value.
	Broken bool
	Locked []string
	// UnknownKeys names top-level keys in the managed file that match no setting.
	// They are ignored rather than invalidating the file, so they must
	// be reported or an org would not know its file has a typo.
	UnknownKeys []string
	// UnknownLocked names entries in `locked` that match no known setting.
	UnknownLocked []string
	// Refused says why a file at the managed location was ignored: it is
	// not administrator-owned.
	Refused string
}

// Managed returns the managed layer's status.
func Managed() ManagedStatus {
	st := cachedManaged()
	return ManagedStatus{
		Path:          ManagedConfigPath(),
		Present:       st.present,
		Readable:      st.readable,
		Broken:        st.broken,
		Locked:        st.cfg.Locked,
		UnknownLocked: unknownLocked(st.cfg.Locked),
		UnknownKeys:   st.unknownKeys,
		Refused:       st.refused,
	}
}

func unknownManagedKeys(raw []byte) []string {
	var all map[string]json.RawMessage
	if json.Unmarshal(raw, &all) != nil {
		return nil
	}
	known := lockableFields()
	var out []string
	for k := range all {
		if strings.HasPrefix(k, "//") || k == "locked" || k == "allow_environment_override" || known[k] {
			continue
		}
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// lockableFields derived from the DevConfig json tags so it cannot drift from
// the schema. Built once: the tags are a compile-time property of the type,
// and every reader below treats the map as read-only.
var lockableFields = sync.OnceValue(func() map[string]bool {
	out := map[string]bool{}
	t := reflect.TypeOf(DevConfig{})
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		if name, _, _ := strings.Cut(tag, ","); name != "" && name != "-" && name != "seals" {
			out[name] = true
		}
	}
	return out
})

// deprecatedFields are parsed so they can warn, never honoured. A lock on one
// is reported alongside a misspelled lock because the consequence is the same
// and doctor already words it correctly: these lock NOTHING. Without this an
// org locks `tier2`, is told the lock is active, and nothing anywhere says the
// key is inert.
var deprecatedFields = map[string]bool{
	"tier2":                   true,
	"tier2_timeout_ms":        true,
	"require_verified_bundle": true,
	// fail_closed: delivery is always fail-closed now, so a lock on this key
	// mandates nothing an org's session would not already get.
	"fail_closed": true,
	// enforce: every gated tool call is evaluated unconditionally now, so a
	// lock on this key mandates nothing an org's session would not already get.
	"enforce": true,
	// install_git_hook: commit stamping is always on, so a lock on this key
	// can neither turn it on nor keep it off.
	"install_git_hook": true,
}

func unknownLocked(locked []string) []string {
	known := lockableFields()
	var out []string
	for _, f := range locked {
		if f = strings.TrimSpace(f); f != "" && (!known[f] || deprecatedFields[f]) {
			out = append(out, f)
		}
	}
	return out
}

// configBoolField finds a boolean setting a caller can resolve by key with
// ResolveBoolAtWithSource: the posture flags plus the one setting outside
// the posture table and multiplayer, which is local-only and not posture.
func configBoolField(key string) (postureField, bool) {
	for _, f := range postureFields() {
		if f.name == key {
			return f, true
		}
	}
	switch key {
	case "org_constraints":
		return postureField{name: key, field: func(c DevConfig) *bool { return c.OrgConstraints }, def: true, env: EnvOrgConstraints}, true
	case "multiplayer":
		return postureField{name: key, field: func(c DevConfig) *bool { return c.Multiplayer }, def: true, env: EnvMultiplayer}, true
	}
	return postureField{}, false
}

// ResolveBoolAtWithSource is resolveBoolAt for one named setting plus where
// its value came from, for a reader that is not the hook: the desktop app's
// settings screen, through `openbox config get`. The precedence is
// resolveBoolAt's, unchanged. ok is false for a key it does not know.
func ResolveBoolAtWithSource(path, key string) (value bool, source Source, ok bool) {
	f, ok := configBoolField(key)
	if !ok {
		return false, "", false
	}
	value, source = f.def, SourceDefault
	managed := cachedManaged()
	if v, locked := brokenManagedLock(managed, key); locked {
		return v, SourceManaged, true
	}
	if managed.readable && managed.keys[key] {
		if v := f.field(managed.cfg.DevConfig); v != nil {
			if managed.locked[key] {
				return *v, SourceManaged, true
			}
			value, source = *v, SourceManagedDefault
		}
	}
	if cfg, err := Load(path); err == nil {
		if keys := configKeysUncached(path); keys[key] {
			if v := f.field(cfg); v != nil && userBoolCounts(path, cfg, key, *v, value) {
				value, source = *v, SourceUser
			}
		}
	}
	if v, set := boolOverride(f.env); set {
		value, source = v, SourceEnv
	}
	return value, source, true
}
