package provider

import (
	"io"
	"log"
	"time"
)

// HookCeiling is the wall-clock limit a provider imposes on one hook run. On
// the gating hook that is a silently ungoverned execution, which no org
// setting can prevent; so the engine must always write its verdict before
// Gating elapses.
type HookCeiling struct {
	// Gating is the ceiling on the hook that can deny a tool call (PreToolUse):
	// the only hook that runs the enforce gate, and so the only one that can hold
	// for an approval decision.
	Gating time.Duration
	// Other is the ceiling on every non-gating hook event.
	Other time.Duration
}

// HookEngine is the runtime half of the SPI: what a provider's adapter does
// when its tool fires a hook.
type HookEngine interface {
	// RunHook handles one native hook event, reading the tool's payload from
	// stdin and writing any response to stdout.
	RunHook(event string, stdin io.Reader, stdout io.Writer, logger *log.Logger)

	// Capabilities declares what this adapter supports, so a session's coverage
	// tier can be derived and displayed rather than assumed.
	Capabilities() []Capability

	// HookCeilings declares the wall-clock limits this provider kills a hook at,
	// so the engine derives its own budget rather than trusting each adapter to
	// do the arithmetic.
	HookCeilings() HookCeiling
}

// Rewaker is the optional background-wake half of the runtime SPI: a provider
// whose host can wake a live session from a process that outlives the hook.
// RunHook returns nothing; only a fault changes its caller's exit code
// (FaultExiter), so the rewake watcher is the one way to tell the session
// something after the hook has answered.
type Rewaker interface {
	// RunRewake watches for a decision that lands after the hook already
	// returned, writes the content-free message to wake, and reports the exit
	// code the host reads; non-zero only when there is genuinely something to
	// tell the session.
	RunRewake(stdin io.Reader, wake io.Writer, logger *log.Logger) int
}

// FaultExiter is the optional half of the runtime SPI for a host that fails
// OPEN when a hook crashes or answers invalidly: it treats exit 0 with no
// usable answer as allow. A crashed gated hook must therefore exit with the
// code that host reads as a block (Claude Code and Codex: 2), or that starts
// its deny-only successor (Muse), rather than 0. An engine reports a fault to
// its caller by panicking. FaultExitCode reports that code for one event, or 0
// where a crash gates nothing.
type FaultExiter interface {
	FaultExitCode(event string) int
}

// FailClosedRunner is the optional half of the runtime SPI for a host that runs
// a deny-only successor when a gate handler fails. RunFailClosed is that
// successor's body: it reads no config, identity or network, writes nothing
// under the OpenBox home, and reports the exit code the host reads as a denial
// (0 where the event gates nothing). It answers on stderr only.
type FailClosedRunner interface {
	RunFailClosed(event string, stderr io.Writer) int
}

// Capability is one entry in a provider's declared capability profile. OpenBox
// core is written against the normalized event contract and never assumes a
// capability; an adapter declares what it supports so a per-session coverage
// tier can be derived and displayed, with no false sense of coverage.
type Capability struct {
	Key       string // stable capability id
	Supported bool
	How       string // one-line note on the mechanism / caveat
}

// MaintenanceRefuser renders a provider-native denial when a guarded local
// write is unavailable. It reads no state and does not record a policy verdict.
type MaintenanceRefuser interface {
	RefuseMaintenance(event string, reason string, stdout io.Writer) int
}
