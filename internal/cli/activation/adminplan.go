package activation

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// An admin plan is how a program without a terminal (the desktop app) gets
// the privileged system-proxy and CA-trust writes done: the unprivileged CLI
// writes the pending record and then this plan, the app runs the signed
// in-bundle CLI as root through the macOS administrator dialog to apply it,
// and the unprivileged CLI finalizes the record from live state. Root treats
// the plan as a request to check, never as trusted input: the governed agent
// runs as the same user and can write any file in the user's home.

// Admin op kinds: one per kind of privileged write sysmacos.go makes.
const (
	// AdminOpSetScope points one network service at the relay's PAC.
	AdminOpSetScope = "set_scope"
	// AdminOpRestoreScope puts one network service back as the record says.
	AdminOpRestoreScope = "restore_scope"
	// AdminOpTrustCA trusts the transport CA, re-read from the owner's home.
	AdminOpTrustCA = "trust_ca"
	// AdminOpUntrustCA removes the trust setting of the CA with this SHA-1.
	AdminOpUntrustCA = "untrust_ca"
	// AdminOpRetireRelay requests independent discovery when no prior identity remains.
	AdminOpRetireRelay = "retire_relay"
	// AdminOpDeleteCA deletes an OpenBox CA certificate with this SHA-1 from
	// the System keychain.
	AdminOpDeleteCA = "delete_ca"

	// AdminOpInstallEngine copies the engine binary named by source into the
	// administrator-owned engine folder (devconfig.AdminEnginePath), which is
	// what every managed hook runs. It comes first in an install plan.
	AdminOpInstallEngine = "install_engine"
	// AdminOpRemoveEngine removes the administrator-owned engine.
	AdminOpRemoveEngine = "remove_engine"

	// The managed-hooks kinds merge OpenBox's hook entries into one agent's
	// admin-owned managed file, or take them out again. The elevated side
	// derives every entry itself, the engine path included (the
	// administrator-owned engine, never a path from the plan); the plan names
	// only which agent and, for Muse, a non-default OpenBox home.
	AdminOpWriteManagedClaude  = "write_managed_claude"
	AdminOpWriteManagedCodex   = "write_managed_codex"
	AdminOpWriteManagedMuse    = "write_managed_muse"
	AdminOpRemoveManagedClaude = "remove_managed_claude"
	AdminOpRemoveManagedCodex  = "remove_managed_codex"
	AdminOpRemoveManagedMuse   = "remove_managed_muse"

	// The approval-key kinds set up, or take away, what holds the key
	// approvals are signed with. On macOS the elevated step has the
	// administrator-owned engine, running as the plan's owner, make a fresh
	// Keychain item and hand back its public key, which it writes to the
	// administrator-owned pin: no key material comes from the plan. On Windows
	// the approval service runs the administrator-owned engine as the system
	// account. They travel in the hooks plans, so an install or an upgrade
	// asks for one administrator step.
	AdminOpWriteApprovalPin       = "write_approval_pin"
	AdminOpRemoveApprovalPin      = "remove_approval_pin"
	AdminOpInstallApprovalService = "install_approval_service"
	AdminOpRemoveApprovalService  = "remove_approval_service"
)

// Admin plan purposes.
const (
	AdminPurposeActivate   = "activate"
	AdminPurposeDeactivate = "deactivate"
	// AdminPurposeInstallHooks installs (or migrates to) the admin-owned
	// hooks; it holds only write_managed_* operations and the approval key's
	// install operations.
	AdminPurposeInstallHooks = "install_hooks"
	// AdminPurposeUpdateEngine updates protection without rewriting any provider configuration.
	AdminPurposeUpdateEngine  = "update_engine"
	AdminPurposeRecoverEngine = "recover_engine"
	// AdminPurposeRemoveHooks takes OpenBox's managed hooks out; it holds only
	// remove_managed_* operations and the approval key's removal operations.
	AdminPurposeRemoveHooks = "remove_hooks"
)

// managedOps maps each managed-hooks kind to its agent and whether it removes.
var managedOps = map[string]struct {
	provider string
	remove   bool
}{
	AdminOpWriteManagedClaude:  {"claude-code", false},
	AdminOpWriteManagedCodex:   {"codex", false},
	AdminOpWriteManagedMuse:    {"muse", false},
	AdminOpRemoveManagedClaude: {"claude-code", true},
	AdminOpRemoveManagedCodex:  {"codex", true},
	AdminOpRemoveManagedMuse:   {"muse", true},
}

// approvalOps are the approval-key and engine kinds, and whether each
// removes.
var approvalOps = map[string]bool{
	AdminOpInstallEngine:          false,
	AdminOpRemoveEngine:           true,
	AdminOpWriteApprovalPin:       false,
	AdminOpInstallApprovalService: false,
	AdminOpRemoveApprovalPin:      true,
	AdminOpRemoveApprovalService:  true,
}

// ApprovalOp reports whether kind is an approval-key kind.
func ApprovalOp(kind string) bool {
	_, ok := approvalOps[kind]
	return ok
}

// hooksPlanOp reports whether kind belongs in a hooks plan, and whether it
// removes.
func hooksPlanOp(kind string) (remove, ok bool) {
	if m, ok := managedOps[kind]; ok {
		return m.remove, true
	}
	remove, ok = approvalOps[kind]
	return remove, ok
}

// ManagedHookOp is the managed-hooks kind that installs (or, with remove,
// removes) provider's managed entries; "" for an agent without one.
func ManagedHookOp(provider string, remove bool) string {
	for kind, m := range managedOps {
		if m.provider == provider && m.remove == remove {
			return kind
		}
	}
	return ""
}

// ManagedOpProvider is the agent a managed-hooks kind acts on.
func ManagedOpProvider(kind string) (provider string, remove, ok bool) {
	m, ok := managedOps[kind]
	return m.provider, m.remove, ok
}

// AdminPlanMaxAge bounds how long a plan stays applicable: the dialog may sit
// open for a while, but a plan from an earlier session is not this one's.
const AdminPlanMaxAge = 15 * time.Minute

// maxAdminPlan bounds the plan file and anything else root reads.
const maxAdminPlan = 64 << 10

// adminOpArgs is the closed set of arguments each kind takes.
var adminOpArgs = map[string][]string{
	AdminOpSetScope:            {"service", "pac_url"},
	AdminOpRestoreScope:        {"service"},
	AdminOpTrustCA:             {},
	AdminOpUntrustCA:           {"sha1"},
	AdminOpRetireRelay:         {},
	AdminOpDeleteCA:            {"sha1"},
	AdminOpWriteManagedClaude:  {},
	AdminOpWriteManagedCodex:   {},
	AdminOpWriteManagedMuse:    {},
	AdminOpRemoveManagedClaude: {},
	AdminOpRemoveManagedCodex:  {},
	AdminOpRemoveManagedMuse:   {},

	AdminOpInstallEngine:          {"source"},
	AdminOpRemoveEngine:           {},
	AdminOpWriteApprovalPin:       {},
	AdminOpRemoveApprovalPin:      {},
	AdminOpInstallApprovalService: {},
	AdminOpRemoveApprovalService:  {},
}

// adminOpOptional are the arguments a kind may carry but need not: Muse's
// hooks get --home only when the OpenBox home is not the default, because
// Muse clears a hook's environment.
var adminOpOptional = map[string][]string{
	AdminOpWriteManagedClaude: {adminArgEnrollment, adminArgServer, adminArgAgent},
	AdminOpWriteManagedCodex:  {adminArgEnrollment, adminArgServer, adminArgAgent},
	AdminOpWriteManagedMuse:   {"openbox_home", adminArgEnrollment, adminArgServer, adminArgAgent},
}

// The arguments that say what the step records about the tool's enrollment
// (devconfig.EnrollmentRecord): adminArgEnrollment is "organization" to record
// one, with the enrolled server when it is not the default and the enrolled
// agent, or "none" to remove a record. Without it a record stays as it is.
const (
	adminArgEnrollment     = "enrollment"
	adminArgServer         = "enrollment_server"
	adminArgAgent          = "enrollment_agent"
	enrollmentOrganization = "organization"
	enrollmentNone         = "none"
	maxEnrollmentServer    = 2048
)

// enrollmentAgentRE is an agent ID as the server issues it.
var enrollmentAgentRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// SetEnrollment makes op, which writes a tool's managed hooks, also record
// the tool's enrollment with server ("" the default) and its agent, or remove
// the record.
func (op *AdminOp) SetEnrollment(organization bool, server, agent string) {
	if op.Args == nil {
		op.Args = map[string]string{}
	}
	delete(op.Args, adminArgServer)
	delete(op.Args, adminArgAgent)
	op.Args[adminArgEnrollment] = enrollmentNone
	if organization {
		op.Args[adminArgEnrollment] = enrollmentOrganization
		if server != "" {
			op.Args[adminArgServer] = server
		}
		if agent != "" {
			op.Args[adminArgAgent] = agent
		}
	}
}

// Enrollment is what SetEnrollment put in op; set is false when op leaves the
// record as it is.
func (op AdminOp) Enrollment() (organization bool, server, agent string, set bool) {
	v, set := op.Args[adminArgEnrollment]
	return v == enrollmentOrganization, op.Args[adminArgServer], op.Args[adminArgAgent], set
}

var (
	sha1HexRE    = regexp.MustCompile(`^[0-9A-F]{40}$`)
	planSHA256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// AdminOp is one privileged write.
type AdminOp struct {
	Kind string            `json:"kind"`
	Args map[string]string `json:"args,omitempty"`
}

// AdminPlan is the closed list of privileged writes one run needs.
type AdminPlan struct {
	// Desktop supplies an attempt ID and pinned artifact name, never a source path.
	SetupID  string `json:"setup_id,omitempty"`
	JevModel string `json:"jev_model,omitempty"`
	ID       string `json:"id"`
	UID      int    `json:"uid"`
	// SID is the owner's security identifier on Windows, where there is no uid
	// (UID is then -1).
	SID       string    `json:"sid,omitempty"`
	Purpose   string    `json:"purpose"`
	CreatedAt time.Time `json:"created_at"`
	Ops       []AdminOp `json:"ops"`

	// Path is where the plan was written or read; Home is its owner's home
	// directory, resolved from the owner uid, never from the environment.
	Path string `json:"-"`
	Home string `json:"-"`
	// SHA256 is the digest of the plan file's bytes, as written or as read.
	SHA256 string `json:"-"`
}

// AdminPlanRef names a plan by what it held when it was made. The file stays
// in the developer's home while the system asks for a password, where the
// governed agent can rewrite it, so whoever raises a plan carries all three
// and the elevated side checks the bytes it reads against them.
type AdminPlanRef struct {
	Path    string
	SHA256  string
	Purpose string
}

// Ref is the reference to raise p with.
func (p AdminPlan) Ref() AdminPlanRef {
	return AdminPlanRef{Path: p.Path, SHA256: p.SHA256, Purpose: p.Purpose}
}

// CheckRef refuses a plan that is not the one ref names: another file's
// bytes, or another purpose.
func (p AdminPlan) CheckRef(ref AdminPlanRef) error {
	switch {
	case !planSHA256RE.MatchString(ref.SHA256) || ref.Purpose == "":
		return fmt.Errorf("activation: the administrator request does not say which plan was approved; quit and reopen Catalyst, then try again")
	case p.SHA256 != ref.SHA256:
		return fmt.Errorf("activation: the admin plan changed after it was made; run the step again from OpenBox")
	case p.Purpose != ref.Purpose:
		return fmt.Errorf("activation: the administrator request was for %q, but the plan is for %q", ref.Purpose, p.Purpose)
	}
	return nil
}

func planDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// AdminDir is where plans live for the user whose home is home.
func AdminDir(home string) string { return filepath.Join(home, ".openbox", "admin") }

// NewAdminPlanID returns a random plan id.
func NewAdminPlanID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("activation: generating an admin plan id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// WriteAdminPlan writes p under AdminDir(home), recording the current uid and
// time, and returns it with Path and Home set. An empty p.ID gets a new one.
func WriteAdminPlan(home string, p AdminPlan) (AdminPlan, error) {
	if p.ID == "" {
		id, err := NewAdminPlanID()
		if err != nil {
			return AdminPlan{}, err
		}
		p.ID = id
	}
	p.UID = os.Getuid()
	sid, err := currentSID()
	if err != nil {
		return AdminPlan{}, fmt.Errorf("activation: reading this user's identity: %w", err)
	}
	p.SID = sid
	p.CreatedAt = time.Now().UTC()
	if err := p.validate(); err != nil {
		return AdminPlan{}, err
	}
	dir := AdminDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return AdminPlan{}, fmt.Errorf("activation: creating %s: %w", dir, err)
	}
	// MkdirAll leaves an existing directory's mode alone, and the loader
	// refuses anything but 0700.
	if err := os.Chmod(dir, 0o700); err != nil {
		return AdminPlan{}, fmt.Errorf("activation: securing %s: %w", dir, err)
	}
	if err := claimOwner(dir, p.SID); err != nil {
		return AdminPlan{}, err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return AdminPlan{}, fmt.Errorf("activation: encoding the admin plan: %w", err)
	}
	raw = append(raw, '\n')
	path := filepath.Join(dir, "plan-"+p.ID+".json")
	if err := atomicfile.Write(path, raw, 0o600); err != nil {
		return AdminPlan{}, fmt.Errorf("activation: writing %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return AdminPlan{}, fmt.Errorf("activation: securing %s: %w", path, err)
	}
	if err := claimOwner(path, p.SID); err != nil {
		return AdminPlan{}, err
	}
	p.Path, p.Home, p.SHA256 = path, home, planDigest(raw)
	return p, nil
}

// CheckFresh refuses a plan older than AdminPlanMaxAge or dated in the future.
func (p AdminPlan) CheckFresh(now time.Time) error {
	if p.CreatedAt.After(now.Add(time.Minute)) {
		return fmt.Errorf("activation: the admin plan is dated in the future (%s)", p.CreatedAt.Format(time.RFC3339))
	}
	if now.Sub(p.CreatedAt) > AdminPlanMaxAge {
		return fmt.Errorf("activation: the admin plan is older than %s; run the step again from OpenBox", AdminPlanMaxAge)
	}
	return nil
}

func (p AdminPlan) validate() error {
	if p.SetupID != "" || p.JevModel != "" {
		if _, err := hex.DecodeString(p.SetupID); err != nil || len(p.SetupID) != 32 || p.Purpose != AdminPurposeInstallHooks || (p.JevModel != "" && filepath.Base(p.JevModel) != p.JevModel) {
			return fmt.Errorf("activation: invalid setup model binding")
		}
	}
	switch p.Purpose {
	case AdminPurposeActivate, AdminPurposeDeactivate, AdminPurposeInstallHooks, AdminPurposeRemoveHooks, AdminPurposeUpdateEngine, AdminPurposeRecoverEngine:
	default:
		return fmt.Errorf("activation: unknown admin plan purpose %q", p.Purpose)
	}
	if len(p.Ops) == 0 {
		return fmt.Errorf("activation: the admin plan has no operations")
	}
	seen := map[string]bool{}
	for i, op := range p.Ops {
		if err := op.validate(); err != nil {
			return err
		}
		remove, hooks := hooksPlanOp(op.Kind)
		switch {
		case op.Kind == AdminOpRetireRelay && (p.Purpose != AdminPurposeDeactivate || len(p.Ops) != 1):
			return fmt.Errorf("activation: Relay discovery requires a standalone deactivation plan")
		case p.Purpose == AdminPurposeRecoverEngine && (len(p.Ops) != 2 ||
			(i == 0 && op.Kind != AdminOpInstallEngine) || (i == 1 && op.Kind != AdminOpWriteApprovalPin)):
			return fmt.Errorf("activation: protection recovery requires the packaged engine followed by approval recovery")
		case p.Purpose == AdminPurposeUpdateEngine && op.Kind == AdminOpInstallEngine && i != 0:
			return fmt.Errorf("activation: the engine must be installed before approval components")
		case p.Purpose == AdminPurposeUpdateEngine && op.Kind != AdminOpInstallEngine && op.Kind != AdminOpInstallApprovalService:
			return fmt.Errorf("activation: an engine update cannot hold %s", op.Kind)
		case hooks != p.HooksPlan():
			return fmt.Errorf("activation: a %s plan cannot hold %s", p.Purpose, op.Kind)
		case hooks && remove != (p.Purpose == AdminPurposeRemoveHooks):
			return fmt.Errorf("activation: a %s plan cannot hold %s", p.Purpose, op.Kind)
		case hooks && seen[op.Kind]:
			return fmt.Errorf("activation: the plan names %s twice", op.Kind)
		}
		seen[op.Kind] = true
	}
	return nil
}

// HooksPlan reports a plan that installs or removes managed hooks rather
// than changing the system proxy.
func (p AdminPlan) HooksPlan() bool {
	return p.Purpose == AdminPurposeInstallHooks || p.Purpose == AdminPurposeRemoveHooks || p.Purpose == AdminPurposeUpdateEngine || p.Purpose == AdminPurposeRecoverEngine
}

func (op AdminOp) validate() error {
	allowed, ok := adminOpArgs[op.Kind]
	if !ok {
		return fmt.Errorf("activation: unknown admin operation %q", op.Kind)
	}
	for k, v := range op.Args {
		known := false
		for _, a := range append(append([]string(nil), allowed...), adminOpOptional[op.Kind]...) {
			known = known || a == k
		}
		if !known {
			return fmt.Errorf("activation: %s takes no argument %q", op.Kind, k)
		}
		if err := validateArgvSafe(v); err != nil {
			return err
		}
	}
	for _, a := range allowed {
		if op.Args[a] == "" {
			return fmt.Errorf("activation: %s needs %q", op.Kind, a)
		}
	}
	if pac := op.Args["pac_url"]; pac != "" {
		if err := ValidateLoopbackPACURL(pac); err != nil {
			return err
		}
	}
	if sha := op.Args["sha1"]; sha != "" && !sha1HexRE.MatchString(sha) {
		return fmt.Errorf("activation: %q is not a SHA-1 fingerprint", sha)
	}
	if engine, ok := op.Args["source"]; ok {
		if err := ValidateEngineName(engine); err != nil {
			return err
		}
	}
	v, set := op.Args[adminArgEnrollment]
	server, named := op.Args[adminArgServer]
	if set && v != enrollmentOrganization && v != enrollmentNone || named && (v != enrollmentOrganization || server == "" || len(server) > maxEnrollmentServer) {
		return fmt.Errorf("activation: %s names no enrollment OpenBox can record", op.Kind)
	}
	if agent, named := op.Args[adminArgAgent]; named && (v != enrollmentOrganization || !enrollmentAgentRE.MatchString(agent)) {
		return fmt.Errorf("activation: %s names no agent OpenBox can record", op.Kind)
	}
	if home, ok := op.Args["openbox_home"]; ok && (home == "" || !filepath.IsAbs(home) || filepath.Clean(home) != home) {
		return fmt.Errorf("activation: the OpenBox home %q is not an absolute, clean path", home)
	}
	return nil
}

// ValidateEngineName accepts an absolute, clean path to a binary named
// openbox (openbox.exe on Windows). Where it points, and who owns it, the
// elevated side checks on the file itself.
func ValidateEngineName(engine string) error {
	base := filepath.Base(engine)
	if !filepath.IsAbs(engine) || filepath.Clean(engine) != engine || (base != "openbox" && base != "openbox.exe") {
		return fmt.Errorf("activation: the hook engine %q is not an absolute path to an openbox binary", engine)
	}
	if strings.ContainsAny(engine, "\"\n\r") {
		return fmt.Errorf("activation: the hook engine %q holds a character a hook command cannot carry", engine)
	}
	return nil
}

// ValidateLoopbackPACURL accepts only http://127.0.0.1:<port>/...: the relay's
// own PAC endpoint. Anything else would let a plan point the whole machine's
// traffic somewhere else.
func ValidateLoopbackPACURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("activation: %q is not an http PAC URL", raw)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || host != "127.0.0.1" {
		return fmt.Errorf("activation: the PAC URL %q is not on 127.0.0.1", raw)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("activation: the PAC URL %q has no valid port", raw)
	}
	return nil
}

// ReadOwnedFile reads a file root was pointed at inside a user's home: opened
// without following a symlink, it must be a single-link regular file owned by
// uid and at most 64 KiB. A missing file is os.ErrNotExist.
func ReadOwnedFile(path string, uid int) ([]byte, error) {
	raw, _, err := readOwnedFile(path, uid, false)
	return raw, err
}

// readOwnedFile is ReadOwnedFile; wantUID < 0 accepts any owner and returns
// it, and planMode also requires mode 0600.
func readOwnedFile(path string, wantUID int, planMode bool) ([]byte, int, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, 0, fmt.Errorf("activation: %w", err)
	}
	uid, nlink, ok := ownerFn(fi)
	switch {
	case !ok:
		return nil, 0, fmt.Errorf("activation: cannot read the owner of %s on this OS", path)
	case !fi.Mode().IsRegular():
		return nil, 0, fmt.Errorf("activation: %s is not a regular file", path)
	case nlink != 1:
		return nil, 0, fmt.Errorf("activation: %s has %d links; refusing a hard-linked file", path, nlink)
	case planMode && fi.Mode().Perm() != 0o600:
		return nil, 0, fmt.Errorf("activation: %s must have mode 0600", path)
	case wantUID >= 0 && uid != wantUID:
		return nil, 0, fmt.Errorf("activation: %s is owned by uid %d, not %d", path, uid, wantUID)
	case fi.Size() > maxAdminPlan:
		return nil, 0, fmt.Errorf("activation: %s is larger than %d bytes", path, maxAdminPlan)
	}
	raw := make([]byte, 0, fi.Size())
	buf := bytes.NewBuffer(raw)
	if _, err := buf.ReadFrom(io.LimitReader(f, maxAdminPlan+1)); err != nil {
		return nil, 0, fmt.Errorf("activation: reading %s: %w", path, err)
	}
	if buf.Len() > maxAdminPlan {
		return nil, 0, fmt.Errorf("activation: %s is larger than %d bytes", path, maxAdminPlan)
	}
	return buf.Bytes(), uid, nil
}

// LoadSystemEntryOwned is LoadSystemEntry for root: the record in the plan
// owner's home, read through ReadOwnedFile. An absent record is nil, nil.
func LoadSystemEntryOwned(home string, uid int) (*SystemEntry, error) {
	raw, err := ReadOwnedFile(RecordPath(home), uid)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("activation: %s is not valid JSON: %w", RecordPath(home), err)
	}
	return rec.System, nil
}
