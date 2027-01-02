package hookflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// errStandaloneNoServer is every server credential request in standalone
// mode: there is no OpenBox server to authenticate to, so no caller may build
// a client. Every caller already treats a credential error as "no client".
var errStandaloneNoServer = errors.New("standalone mode has no OpenBox server")

// Identity is the developer-agent identity an adapter emits under. Only the
// DID is needed to build events; the key material lives in the client, never
// here (INV-1).
type Identity struct {
	DeveloperDID string // did:aip:<uuid>
}

// Credentials is the resolved runtime identity for the hook binary, shared by
// every adapter: the store is per tool, the shape is not.
type Credentials struct {
	BaseURL string
	APIKey  string
	// DID is the in-memory attribution label, derived from AgentID; never
	// itself a store value.
	DID                   string
	AgentID               string
	WorkloadPrivateKey    string
	TokenCachePath        string
	ContentCaptureEnabled bool
}

// Identity is the non-secret projection used by an adapter's Mapper.
func (c Credentials) Identity() Identity { return Identity{DeveloperDID: c.DID} }

// NewClient builds the v3 workload-authenticated transport from the resolved
// credentials.
func (c Credentials) NewClient(logger client.Logger) (*client.Client, error) {
	cfg := client.Config{
		BaseURL:            c.BaseURL,
		APIKey:             c.APIKey,
		WorkloadPrivateKey: c.WorkloadPrivateKey,
		TokenCachePath:     c.TokenCachePath,
		// A hook-side client lives for one short process (a hook call, or one
		// flush pass bounded by FlushBudget) that resolved the setting at its
		// own start. Lane daemons live far longer and pass a live resolver
		// instead (cmd/openbox/laneidentity.go).
		ContentCapture: client.FixedContentCapture(c.ContentCaptureEnabled),
		Logger:         logger,
		// Every hook client -- the flusher's, the gate's own escalation --
		// gets exactly one attempt at the wire too: a retry here would race
		// DrainSession's own single-attempt accounting. The git action's
		// client is unrelated and keeps the library default.
		MaxRetries: &zeroRetries,
	}
	if tool := devconfig.BoundProvider(); tool != "" {
		BindQueue(&cfg, tool, c.DID)
	}
	return client.New(cfg)
}

// zeroRetries makes MaxRetries: 0 addressable; client.Config.MaxRetries is a
// *int precisely so an explicit zero is expressible (unset is the library
// default, defaultMaxRetries).
var zeroRetries = 0

// ResolveCredentials assembles Credentials through the shared resolver:
// secrets from the environment then this tool's ~/.openbox/<tool>/.env,
// coordinates from the environment then dev.json. It returns an error (never a
// panic) when identity is incomplete; the caller logs it fail-open.
func ResolveCredentials() (Credentials, error) {
	if devconfig.Standalone() {
		return Credentials{}, errStandaloneNoServer
	}
	dc, err := devconfig.ResolveCredentials()
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{
		BaseURL:               dc.BaseURL,
		APIKey:                dc.APIKey,
		DID:                   dc.DID,
		AgentID:               dc.AgentID,
		WorkloadPrivateKey:    dc.WorkloadPrivateKey,
		TokenCachePath:        dc.TokenCachePath,
		ContentCaptureEnabled: dc.ContentCaptureEnabled,
	}, nil
}

// ResolveIdentity resolves only the developer DID (env, then config file); no
// secret-store access (INV-1: zero secret I/O on the hot path). In standalone
// mode the DID is the local identity's, read (never created) from the
// standalone identity file.
func ResolveIdentity() (Identity, error) {
	if devconfig.Standalone() {
		home, err := devconfig.Home()
		if err != nil {
			return Identity{}, err
		}
		id, err := identity.Load(home)
		return Identity{DeveloperDID: id.DeveloperDID}, err
	}
	did, err := devconfig.ResolveDID()
	if err != nil {
		return Identity{}, err
	}
	return Identity{DeveloperDID: did}, nil
}

// IdentityUnavailableText is the deny a gated call gets on an install whose
// identity cannot be resolved. A security hook that cannot say who it speaks
// for must not let the call through silently.
const IdentityUnavailableText = "OpenBox cannot identify this install; run `openbox doctor`."

// UnidentifiedText is the deny text for an install that cannot be
// identified: IdentityUnavailableText, naming the managed config when a
// broken one is what forced cloud mode on this machine.
func UnidentifiedText() string {
	if path, broken := devconfig.ManagedConfigBroken(); broken {
		return "OpenBox cannot identify this install: your organization's managed config " + path +
			" cannot be read, so cloud mode is enforced and this install has no cloud identity; run `openbox doctor`."
	}
	if _, err := devconfig.AccountHome(); err != nil && !installPresent() {
		return "OpenBox cannot look up this account's home directory, so it cannot tell whether your organization enrolled it; " +
			"ask your administrator to check account lookup on this computer, or run `openbox doctor`."
	}
	if tool := devconfig.BoundProvider(); tool != "" && !installPresent() {
		return "Your organization requires OpenBox, but " + tool + " is not enrolled on this account; run `openbox init --provider " +
			tool + "` in your own terminal."
	}
	if why := devconfig.EnrollmentChanged(); why != "" {
		return "OpenBox stopped this: " + devconfig.BoundProvider() + " is enrolled with your organization, but " + why +
			"; run `openbox init --provider " + devconfig.BoundProvider() + "` in your own terminal."
	}
	return IdentityUnavailableText
}

// GateUninstalled answers a gated call from a hook that finds no OpenBox
// install for its tool. The safety check needs no identity, so it still
// runs, with local settings and nothing delivered; the missing install itself
// denies nothing.
func GateUninstalled(logger *log.Logger, stdout io.Writer, in SafetyInput) {
	in.Delivery = nil
	if in.Tool != "" || in.Prompt != "" {
		SafetyGate(context.Background(), logger, stdout, in)
	}
}

// ErrNotInstalled marks a hook run on a machine with no OpenBox install for
// the bound tool: no dev.json and no agent id in the environment. The hook
// runs only the safety check there (GateUninstalled); anything else that fails to resolve an
// identity is an install that is broken, and fails closed. A managed
// hook does not report it where an organization governs the account
// (devconfig.OrganizationGoverns): it should have an identity there.
var ErrNotInstalled = errors.New("no OpenBox install for this tool")

// ResolveHookIdentity is the identity a hook runs under.
//
// In standalone mode the local identity is minted on demand when it is
// missing, and a file that does not hold a valid identity is moved aside to
// identity.json.bak (or .bak.<unix time> when a backup already exists) and
// replaced: the local identity only keys local state, so a fresh one costs
// nothing but continuity, while a missing one would switch every check off.
//
// In cloud mode it is ResolveIdentity. An error wrapping ErrNotInstalled
// means there is nothing installed; any other error means the install exists
// but cannot be identified, and the caller must deny gated calls with
// IdentityUnavailableText.
func ResolveHookIdentity() (Identity, error) {
	if devconfig.Standalone() {
		home, err := devconfig.Home()
		if err != nil {
			return Identity{}, err
		}
		id, err := ensureLocalIdentity(home)
		return Identity{DeveloperDID: id.DeveloperDID}, err
	}
	if why := devconfig.EnrollmentChanged(); why != "" {
		return Identity{}, errors.New(why)
	}
	id, err := ResolveIdentity()
	if err == nil {
		return id, nil
	}
	if !installPresent() && !(devconfig.RunningAdminEngine() && devconfig.OrganizationGoverns()) {
		return Identity{}, fmt.Errorf("%w: %v", ErrNotInstalled, err)
	}
	return Identity{}, err
}

// DenyUnidentified answers a gated call on an install whose identity cannot
// be resolved. When the call carries a tool or prompt, the safety check runs
// first, with local settings and a local findings sink (there is no identity
// to deliver under), so its own, more specific refusal wins. Otherwise, or
// when it allows, the call is denied with IdentityUnavailableText.
func DenyUnidentified(logger *log.Logger, stdout io.Writer, in SafetyInput) {
	in.Delivery = nil
	if in.Tool != "" || in.Prompt != "" {
		if SafetyGate(context.Background(), logger, stdout, in).Denied {
			return
		}
	}
	application := ApplyResult{Refused: true, WriteState: "aborted"}
	defer func() { in.Activity.AppliedGovernance("deny", "identity", application) }()
	line, applied := withDefaultNotice(in.Contract, Notice{Kind: NoticeBlock, Cause: "this install could not be identified",
		Detail: "Run `openbox doctor` to repair it."}).Render(DecisionDeny, UnidentifiedText(), nil)
	if len(line) == 0 {
		application.WriteState = "empty"
		return
	}
	n, err := stdout.Write(append(line, '\n'))
	application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
	if err != nil {
		logger.Printf("write identity deny: %v", err)
		return
	}
	application.Decision, application.Emitted = applied, true
}

// installPresent reports whether the bound tool has an install: its dev.json
// exists (readable or not) or the environment names an agent.
func installPresent() bool {
	if strings.TrimSpace(os.Getenv(devconfig.EnvAgentID)) != "" {
		return true
	}
	_, err := os.Stat(devconfig.DefaultConfigPath())
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

// ensureLocalIdentity loads the standalone identity, minting it when missing
// and replacing it when corrupt, under a lock so concurrent hooks agree.
func ensureLocalIdentity(home string) (identity.Identity, error) {
	if id, err := identity.Load(home); err == nil {
		return id, nil
	}
	p := identity.Path(home)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return identity.Identity{}, fmt.Errorf("local identity: create %s: %w", filepath.Dir(p), err)
	}
	lock := flock.New(p+".lock", flock.SetPermissions(0o600))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	locked, err := lock.TryLockContext(ctx, 10*time.Millisecond)
	if err != nil || !locked {
		return identity.Identity{}, fmt.Errorf("local identity: lock %s: %v", p, err)
	}
	defer lock.Unlock()
	id, err := identity.Ensure(home)
	if err == nil {
		return id, nil
	}
	if _, statErr := os.Stat(p); statErr != nil {
		return identity.Identity{}, err // not a corrupt file: a real failure
	}
	bak := p + ".bak"
	if _, statErr := os.Lstat(bak); statErr == nil {
		bak = fmt.Sprintf("%s.bak.%d", p, time.Now().Unix())
	}
	if renErr := os.Rename(p, bak); renErr != nil {
		return identity.Identity{}, fmt.Errorf("%v; and it could not be moved aside: %w", err, renErr)
	}
	return identity.Ensure(home)
}

// NewEvaluator is the one bounded /evaluate round trip every adapter's gated
// events make: ceiling is the provider's declared hook-kill limit, and the
// transport is built from the resolved Credentials on each evaluation.
func NewEvaluator(ceiling provider.HookCeiling) Evaluator {
	return Evaluator{
		Ceiling: ceiling,
		NewClient: func(logger *log.Logger) (Governor, error) {
			creds, err := ResolveCredentials()
			if err != nil {
				return nil, err
			}
			return creds.NewClient(logger)
		},
	}
}

// HasDeveloperDID reports whether the identity carries a did:aip DID, the only
// shape an event may be emitted under.
func (id Identity) HasDeveloperDID() bool { return strings.HasPrefix(id.DeveloperDID, "did:aip:") }

// BindQueue pins a sending client to its enrollment. Capture only needs the
// non-secret fingerprint. Delivery also verifies the actual credentials.
func BindQueue(cfg *client.Config, tool, did string) {
	binding, _ := devconfig.DeliveryBindingFor(tool)
	cfg.QueueBinding = binding
	base, api, key := cfg.BaseURL, cfg.APIKey, cfg.WorkloadPrivateKey
	cfg.QueueCurrent = func(eventDID string) bool {
		if did == "" || eventDID != did {
			return false
		}
		mode, err := devconfig.ResolveModeFor(tool)
		if err != nil || mode != devconfig.ModeCloud {
			return false
		}
		current, err := devconfig.DeliveryBindingFor(tool)
		if err != nil || current != binding {
			return false
		}
		now, err := devconfig.ResolveCredentialsFor(tool)
		return err == nil && now.DID == did && now.BaseURL == base && now.APIKey == api && now.WorkloadPrivateKey == key
	}
}
