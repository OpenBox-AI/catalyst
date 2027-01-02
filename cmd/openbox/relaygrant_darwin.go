package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/relaykey"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

const relayBridgeName = "libopenbox-relay.dylib"
const maxRelayGrant = 64 << 10

var errRelayUnavailable = errors.New("Relay is unavailable because the protected signing key or signed engine could not be verified. Hooks and telemetry remain independent")

func relayDirectory() string {
	return filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), "relay")
}
func relayBridge() string    { return filepath.Join(relayDirectory(), relayBridgeName) }
func relayGrantPath() string { return filepath.Join(relayDirectory(), "authority.json") }

// Only the privileged launcher reads the durable reference. Never include this
// type in an activation record, an event, a log or a command-line argument.
type relayGrant struct {
	UID         int
	Providers   []string
	Rules       map[string][]transport.HostRule
	Certificate []byte
	Wrapped     []byte
	Engine      [32]byte
}

func relayFileHash(path string) ([32]byte, error) {
	f, fi, err := openEngineFile(path)
	if err != nil {
		return [32]byte{}, err
	}
	defer f.Close()
	if err = checkAdminCopy(f, fi); err != nil {
		return [32]byte{}, err
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return [32]byte{}, err
	}
	return [32]byte(h.Sum(nil)), nil
}

func verifyRelayLibrary(path string) error {
	if !confirm.TeamIDLinked() {
		return errRelayUnavailable
	}
	if _, err := relayFileHash(path); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req := fmt.Sprintf("identifier %q and anchor apple generic and certificate leaf[subject.OU] = %q", "ai.openbox.relaykey", confirm.TeamID)
	return confirm.VerifyRequirement(ctx, engineCodesign, path, req)
}

func verifyRelayBinaries() error {
	if !confirm.TeamIDLinked() {
		return errRelayUnavailable
	}
	if err := checkAdminEngine(); err != nil {
		return err
	}
	if err := verifyEngineSignature(devconfig.AdminEnginePath()); err != nil {
		return err
	}
	if err := checkAdminEngineDir(relayDirectory()); err != nil {
		return err
	}
	return verifyRelayLibrary(relayBridge())
}

func decodeRelayGrant(r io.Reader) (relayGrant, error) {
	var g relayGrant
	raw, err := io.ReadAll(io.LimitReader(r, maxRelayGrant+1))
	defer clear(raw)
	if err != nil || len(raw) > maxRelayGrant || json.Unmarshal(raw, &g) != nil || g.UID <= 0 || len(g.Wrapped) == 0 || len(g.Wrapped) > 4096 || len(g.Certificate) == 0 || len(g.Providers) == 0 || len(g.Providers) != len(g.Rules) || g.Engine == [32]byte{} {
		return relayGrant{}, errRelayUnavailable
	}
	for i, p := range g.Providers {
		if len(transport.RowsFor(p)) == 0 || len(g.Rules[p]) == 0 || slices.Contains(g.Providers[:i], p) {
			return relayGrant{}, errRelayUnavailable
		}
	}
	return g, nil
}

func readRelayGrant() (relayGrant, error) {
	if os.Geteuid() != 0 {
		return relayGrant{}, errRelayUnavailable
	}
	if err := checkAdminEngineDir(relayDirectory()); err != nil {
		return relayGrant{}, err
	}
	f, info, err := openEngineFile(relayGrantPath())
	if err != nil {
		return relayGrant{}, err
	}
	defer f.Close()
	if info.Mode().Perm() != 0600 || checkAdminCopy(f, info) != nil {
		return relayGrant{}, errRelayUnavailable
	}
	g, err := decodeRelayGrant(f)
	if err != nil {
		return relayGrant{}, err
	}
	hash, err := relayFileHash(devconfig.AdminEnginePath())
	if err != nil || hash != g.Engine {
		return relayGrant{}, errRelayUnavailable
	}
	return g, nil
}

func runRelayProcess(role string) int {
	if role == "relay-supervisor" {
		if runRelaySupervisor() != nil {
			return exitError
		}
		return exitOK
	}
	parent := os.Getppid()
	info, err := unix.SysctlKinfoProc("kern.proc.pid", parent)
	if err != nil || parent <= 1 || info.Eproc.Ucred.Uid != 0 || os.Getppid() != parent || os.Geteuid() <= 0 || verifyRelayBinaries() != nil {
		return exitError
	}
	if role == "relay-check-trust" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if checkUserRelayTrust(ctx) != nil {
			return exitError
		}
		return exitOK
	}
	if role == "relay-create" {
		var providers []string
		if json.NewDecoder(io.LimitReader(os.Stdin, 4096)).Decode(&providers) != nil {
			return exitError
		}
		key, ref, err := relaykey.Generate(relayBridge())
		if err != nil {
			return exitError
		}
		defer clear(ref)
		cert, err := transport.NewProtectedRoot(key, providers)
		if err != nil || json.NewEncoder(os.Stdout).Encode(relayGrant{Certificate: cert, Wrapped: ref}) != nil {
			return exitError
		}
		return exitOK
	}
	if role != "relay-worker" || info.Eproc.Ppid != 1 {
		return exitError
	}
	g, err := decodeRelayGrant(os.Stdin)
	os.Stdin.Close()
	if err != nil || g.UID != os.Geteuid() {
		return exitError
	}
	digest, err := relayFileHash(devconfig.AdminEnginePath())
	if err != nil || digest != g.Engine {
		return exitError
	}
	key, err := relaykey.Open(relayBridge(), g.Wrapped)
	clear(g.Wrapped)
	if err != nil {
		return exitError
	}
	ca, err := transport.NewProtectedCA(g.Certificate, key, g.Rules, g.Providers)
	if err != nil {
		return exitError
	}
	a := defaultApp()
	a.transportCA = func(string) (*transport.CA, error) { return ca, nil }
	spec := a.transportSpec(a.homeDir(), transport.DefaultAddr, false, g.Providers)
	args := spec.Argv(devconfig.AdminEnginePath())
	if len(args) < 2 || args[1] != "transport" {
		return exitError
	}
	return a.runTransport(args[2:])
}

// Generate in the worker's security context. Only the verified child supplies
// the certificate and key reference. Policy and engine pin come from root.
func provisionRelayGrant(uid int, providers []string) (relayGrant, error) {
	var g relayGrant
	if os.Geteuid() != 0 || uid <= 0 || len(providers) == 0 {
		return g, errRelayUnavailable
	}
	if err := verifyRelayBinaries(); err != nil {
		return g, err
	}
	hash, err := relayFileHash(devconfig.AdminEnginePath())
	if err != nil {
		return g, err
	}
	cmd, err := relayWorkerCommand(uid)
	if err != nil {
		return g, err
	}
	cmd.Args[1] = "relay-create"
	names, err := json.Marshal(providers)
	if err != nil {
		return g, err
	}
	cmd.Stdin = bytes.NewReader(names)
	var out bytes.Buffer
	cmd.Stdout = &out
	defer func() { clear(out.Bytes()) }()
	if err = cmd.Run(); err != nil || out.Len() > maxRelayGrant || json.Unmarshal(out.Bytes(), &g) != nil {
		return relayGrant{}, errRelayUnavailable
	}
	g.UID = uid
	g.Engine = hash
	g.Providers = slices.Clone(providers)
	g.Rules = transport.ApprovedRules(providers)
	raw, err := json.Marshal(g)
	if err != nil {
		return relayGrant{}, err
	}
	defer clear(raw)
	if _, err = decodeRelayGrant(bytes.NewReader(raw)); err != nil {
		return relayGrant{}, err
	}
	// Bypass generic setup snapshots. No reference belongs in a rollback bundle.
	if err = writeRelayFile(relayGrantPath(), raw, 0600); err != nil {
		return relayGrant{}, err
	}
	return g, nil
}
