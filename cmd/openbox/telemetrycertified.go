package main

import (
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/telemetrytls"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
)

// The receiver's port is fixed, so another account can take it while the
// receiver is down (telemetryproof.go). A tool that checks a certificate first
// sends such a program nothing. Claude Code does, when it is given the
// authority; Codex and Muse Code have no setting for one and keep the first
// listener.

// certifiedListener is the certified listener for a receiver on addr, with
// its files in the OpenBox home. Only the default address has one: its port
// is fixed too, and a second receiver on this computer could not share it.
func certifiedListener(addr string, warn func(string, ...any)) *telemetry.TLSConfig {
	if addr != telemetry.DefaultAddr {
		return nil
	}
	home, err := devconfig.Home()
	if err != nil {
		warn("openbox telemetry: no certified listener: %v", err)
		return nil
	}
	files, _, err := telemetrytls.Ensure(home, time.Now())
	if err != nil {
		warn("openbox telemetry: no certified listener: %v", err)
		return nil
	}
	return &telemetry.TLSConfig{Addr: telemetry.DefaultTLSAddr, CertFile: files.Cert, KeyFile: files.Key}
}

// certifiedReceiver is what Claude Code's settings should name, or nil to
// keep the first listener: when the receiver has no certificate yet, or the
// settings already name other authorities, which this must not replace.
func (a *app) certifiedReceiver(addr, settingsPath string) *activation.CertifiedReceiver {
	if addr != telemetry.DefaultAddr {
		return nil
	}
	home, err := devconfig.Home()
	if err != nil {
		return nil
	}
	files := telemetrytls.FilesIn(home)
	if !files.Usable(time.Now()) {
		return nil
	}
	if named := activation.CurrentEnv(settingsPath)[activation.ExtraAuthoritiesKey]; named != "" && named != files.Authority {
		a.row("telemetry", "Claude Code keeps the plain connection: its settings already name certificate authorities in %s", named)
		return nil
	}
	return &activation.CertifiedReceiver{Addr: telemetry.DefaultTLSAddr, Authority: files.Authority}
}
