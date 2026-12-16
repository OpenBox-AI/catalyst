package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/blocklist"
)

type storeCompatibility struct {
	Schema   int    `json:"schema"`
	Oldest   int    `json:"oldest"`
	Contract string `json:"read_contract"`
}

// versionInfo is `openbox version --json`. The release workflow runs the
// built binary and refuses to publish unless BuildChannel is "release",
// HelperTeamID is true and BlockList is "release", so a binary linked without
// the release flags cannot ship as a release.
type versionInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit,omitempty"`
	// BuildChannel is "release" for a binary the release pipeline linked,
	// "development" for every other build.
	BuildChannel string `json:"build_channel"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	// HelperTeamID reports whether a well-formed helper signing team id was
	// linked in. The id itself is not printed.
	HelperTeamID bool `json:"helper_team_id"`
	// BlockList is "release" when the release key and signatures were linked
	// in and the block list and catalogue verify under them, "development"
	// for a development build, and "unverified" otherwise.
	BlockList                     string             `json:"block_list"`
	DesktopApproval               bool               `json:"desktop_approval,omitempty"`
	SessionProtectionVersion      int                `json:"session_protection_version"`
	ProviderRuntimeManifestSHA256 string             `json:"provider_runtime_manifest_sha256,omitempty"`
	LocalStore                    storeCompatibility `json:"local_store"`
}

func currentVersionInfo() versionInfo {
	channel := "development"
	if devconfig.ReleaseBuild() {
		channel = devconfig.ReleaseChannel
	}
	schema, oldest, contract := readindex.StoreCompatibility()
	return versionInfo{LocalStore: storeCompatibility{schema, oldest, contract}, Version: version, Commit: devconfig.BuildCommit(), BuildChannel: channel, OS: runtime.GOOS, Arch: runtime.GOARCH,
		HelperTeamID: confirm.TeamIDLinked(), BlockList: blocklist.Channel(), DesktopApproval: desktopapproval.Available(), SessionProtectionVersion: 1,
		ProviderRuntimeManifestSHA256: devconfig.ProviderRuntimeManifestSHA256}
}

func (a *app) runVersion(args []string) int {
	switch {
	case len(args) == 0:
		fmt.Fprintln(a.stdout, "openbox "+version)
		return exitOK
	case len(args) == 1 && args[0] == "--json":
		if err := machine.Document(a.stdout, currentVersionInfo()); err != nil {
			return a.errorf("encode version: %v", err)
		}
		return exitOK
	case len(args) == 2 && args[0] == "--check-replacement-of":
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := checkReplacementOf(ctx, args[1]); err != nil {
			return a.errorf("session protection: replacement refused: %v", err)
		}
		return exitOK
	default:
		return a.errorf("usage: openbox version [--json | --check-replacement-of <installed-cli>]")
	}
}

// checkReplacementOf is invoked on the staged, protection-capable binary.
// Keeping the enforcement floor avoids a race between an empty-state snapshot
// and a new preset created before replacement. This command never migrates,
// deletes, or weakens state. Unknown installed versions require investigation.
func checkReplacementOf(ctx context.Context, path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("cannot inspect the installed CLI")
	}
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("the installed CLI is not a readable regular executable")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("cannot resolve the installed CLI path")
	}
	cmd := exec.CommandContext(ctx, absolute, "version", "--json")
	cmd.WaitDelay = 100 * time.Millisecond
	var out versionProbeOutput
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the installed CLI did not report readable version evidence")
	}
	var doc struct {
		SchemaVersion int             `json:"schema_version"`
		Version       string          `json:"version"`
		Protection    json.RawMessage `json:"session_protection_version"`
	}
	if json.Unmarshal(out.Bytes(), &doc) != nil || doc.SchemaVersion != 1 || strings.TrimSpace(doc.Version) == "" {
		return fmt.Errorf("the installed CLI reported unsupported version evidence")
	}
	if len(doc.Protection) == 0 {
		return nil
	} // A valid legacy version document.
	var protection int
	if bytes.Equal(bytes.TrimSpace(doc.Protection), []byte("null")) || json.Unmarshal(doc.Protection, &protection) != nil || protection < 0 || protection > 1 {
		return fmt.Errorf("the installed CLI has unknown session-protection compatibility")
	}
	return nil
}

// Version metadata is small; an executable that emits a body is not a version
// probe. Bound memory without echoing untrusted stdout into an installer error.
type versionProbeOutput struct{ buffer bytes.Buffer }

func (b *versionProbeOutput) Bytes() []byte { return b.buffer.Bytes() }

func (b *versionProbeOutput) Write(p []byte) (int, error) {
	if b.buffer.Len()+len(p) > 64<<10 {
		return 0, io.ErrShortBuffer
	}
	return b.buffer.Write(p)
}
