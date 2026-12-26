package decision

import (
	"context"
	"time"
)

// Answer is the only model information used to reproduce a live decision.
// Missing answers are distinct from a negative model verdict.
type Answer string

const (
	JevAllow        Answer = "allow"
	JevDeny         Answer = "deny"
	JevUnavailable  Answer = "unavailable"
	JevTimeout      Answer = "timeout"
	JevCanceled     Answer = "canceled"
	JevInconclusive Answer = "inconclusive"
	JevWindow              = 8 * time.Second
)

func (a Answer) valid() bool {
	switch a {
	case JevAllow, JevDeny, JevUnavailable, JevTimeout, JevCanceled, JevInconclusive:
		return true
	}
	return false
}

func (a Answer) Gap() bool { return a != "" && a != JevAllow && a != JevDeny }

// ResolveJev asks once for the whole action, only if an uncertain finding
// wins. Rescoring all findings applies the answer with each producing check's
// own lock and mode. A clearance cannot clear an independent warning.
func ResolveJev(ctx context.Context, in Input, window time.Duration, judge func(context.Context) Answer) (Verdict, Answer) {
	v := Evaluate(in)
	if in.Lane != "catalyst" || v.Action != AskJev {
		return v, in.Jev
	}
	if window <= 0 || window > JevWindow {
		window = JevWindow
	}
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	if ctx.Err() == nil && judge != nil {
		in.Jev = judge(ctx)
	}
	switch ctx.Err() {
	case context.DeadlineExceeded:
		in.Jev = JevTimeout
	case context.Canceled:
		in.Jev = JevCanceled
	default:
		if !in.Jev.valid() {
			in.Jev = JevUnavailable
		}
	}
	return Evaluate(in), in.Jev
}

func askAction(in Input, f Finding, r *Row) Action {
	mode := in.Modes[f.Check]
	// The legacy opt-in checker resolves ATR findings on the other lanes.
	if in.Lane != "" && in.Lane != "catalyst" {
		return AskJev
	}
	switch in.Jev {
	case "":
		return AskJev
	case JevAllow:
		return Allow
	case JevDeny:
	default:
		if !mode.Locked && in.Preset != "lockdown" {
			if in.Jev == JevInconclusive && r.Inconclusive != "" {
				return r.Inconclusive
			}
			return RecordOnly
		}
	}
	if mode.Mode == "monitor" {
		return Warn
	}
	return Hold
}
