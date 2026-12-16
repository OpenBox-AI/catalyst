package hookflow

import (
	"context"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
)

const desktopRetryHint = "OpenBox blocked the original edit. The developer clicked Allow once. Retry the exact same tool and input now in this turn."

type desktopTurn struct {
	id string
}

func WithDesktopTurn(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, desktopTurn{}, desktopTurn{id})
}

// RecordDesktopTurn records correlation only. A provider event cannot mint an approval.
func RecordDesktopTurn(logger *log.Logger, scope constraints.Scope, id string) {
	if !localConstraintsOn() || !desktopapproval.Available() || scope.SessionID == "" || len(id) > 512 {
		return
	}
	if id == "" {
		state, err := constraints.Load(scope)
		if err != nil || state.DesktopTurn == "" {
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.DesktopTurn == id && (id == "" || s.DesktopTurnNonce != "") {
			return nil
		}
		s.DesktopTurn, s.DesktopTurnNonce = id, ""
		if id != "" {
			s.DesktopTurnNonce = constraints.NewUID()
		}
		return nil
	}); err != nil {
		logger.Printf("local alignment: record Desktop turn: %v", err)
	}
}

type desktopEdit struct {
	action                 desktopapproval.Action
	attempt, tool, summary string
	client                 desktopapproval.Client
	segment                int
}

func desktopGateEdit(ctx context.Context, scope constraints.Scope, s constraints.State, cwd, tool, kind string, a constraints.Attempt, changes []constraints.FileChange) desktopEdit {
	turn, ok := ctx.Value(desktopTurn{}).(desktopTurn)
	if !ok || !desktopapproval.Available() || turn.id == "" || turn.id != s.DesktopTurn || s.DesktopTurnNonce == "" ||
		a.ID == a.Fingerprint || !filepath.IsAbs(cwd) {
		return desktopEdit{}
	}
	switch tool {
	case "Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch", "write_file", "edit_file":
	default:
		return desktopEdit{}
	}
	var lines []string
	for _, change := range changes {
		if change.CanonicalPath == "" || strings.ContainsAny(change.CanonicalPath, "\r\n") || strings.ContainsAny(change.OldCanonicalPath, "\r\n") {
			return desktopEdit{}
		}
		line := change.Op + " " + strconv.Quote(change.CanonicalPath)
		if change.OldCanonicalPath != "" {
			line = change.Op + " " + strconv.Quote(change.OldCanonicalPath) + " → " + strconv.Quote(change.CanonicalPath)
		}
		lines = append(lines, line)
	}
	summary := strings.Join(lines, "\n")
	home, err := devconfig.Home()
	if err != nil || len(summary) == 0 || len(summary) > 4096 {
		return desktopEdit{}
	}
	return desktopEdit{
		action: desktopapproval.Action{Provider: scope.Provider, Agent: scope.AgentID, Checkout: scope.Checkout,
			Session: scope.SessionID, Turn: s.DesktopTurnNonce, Directory: constraints.Canonical(cwd), Revision: s.EffectiveGoal().Revision,
			Fingerprint: a.Fingerprint, Changes: constraints.ActionKey(tool, changes), Kind: kind},
		attempt: a.ID, tool: tool, summary: summary, client: desktopapproval.Client{Home: home}, segment: s.Drift.Segment,
	}
}

func (e desktopEdit) matchesState(s constraints.State) bool {
	return e.action.Revision == s.EffectiveGoal().Revision && e.segment == s.Drift.Segment &&
		e.action.Turn != "" && e.action.Turn == s.DesktopTurnNonce
}

type desktopClaim struct {
	edit    desktopEdit
	id      string
	scope   constraints.Scope
	receipt constraints.DriftReceipt
	attempt constraints.Attempt
}

func (e desktopEdit) reserve(ctx context.Context) *desktopClaim {
	if e.attempt == "" {
		return nil
	}
	id := constraints.NewUID()
	if !e.client.Reserve(ctx, e.action, e.attempt, id) {
		return nil
	}
	return &desktopClaim{edit: e, id: id}
}

func (c *desktopClaim) current(ctx context.Context) bool {
	return c == nil || c.edit.client.Check(ctx, c.edit.action, c.edit.attempt, c.id)
}

func (c *desktopClaim) matchesState(s constraints.State) bool {
	return c == nil || c.edit.matchesState(s)
}

// settle leaves ambiguous outcomes reserved until the original approval
// expires. Only a proven refusal restores the broker's unspent approval.
func (c *desktopClaim) settle(logger *log.Logger, phase constraints.AttemptPhase) {
	if c == nil {
		return
	}
	ctx := context.Background()
	switch phase {
	case constraints.AttemptRefused:
		if !c.edit.client.Release(ctx, c.edit.action, c.edit.attempt, c.id) {
			logger.Printf("local alignment: Desktop approval reservation could not be released")
		}
	case constraints.AttemptAuthorized:
		if !c.edit.client.Commit(ctx, c.edit.action, c.edit.attempt, c.id) {
			logger.Printf("local alignment: Desktop approval reservation could not be committed")
			return
		}
		if c.receipt.QuestionID == "" {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		if _, err := constraints.UpdateCtx(ctx, c.scope, func(s *constraints.State) error {
			if constraints.RecordAuthorizedDriftOnce(s, c.receipt, time.Now()) {
				stageAlignmentPassage(s, c.attempt, c.receipt)
			}
			return nil
		}); err != nil {
			logger.Printf("local alignment: record Desktop approval receipt: %v", err)
		}
	}
}

func (e desktopEdit) hold(ctx context.Context) bool {
	return e.client.Hold(ctx, e.action, e.attempt, e.tool, e.summary)
}
