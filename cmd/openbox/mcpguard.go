package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/safetyhook"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/mcpguard"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const mcpGuardUsage = "openbox mcp-guard --tool <claude-code|codex|muse> -- <server-command> [server arguments]"

func (a *app) runMCPGuard(args []string) int {
	if constraints.UsageOnly(args) {
		fmt.Fprintln(a.stdout, mcpGuardUsage)
		return exitOK
	}
	if len(args) < 4 || args[0] != "--tool" || args[2] != "--" || args[3] == "" {
		return a.errorf("usage: %s", mcpGuardUsage)
	}
	sourceTool := args[1]
	if !slices.Contains(provider.Supported(), sourceTool) {
		return a.errorf("mcp-guard requires --tool claude-code, codex, or muse")
	}
	release, err := devconfig.BindProvider(sourceTool)
	if err != nil {
		return a.errorf("mcp-guard could not bind the source tool: %v", err)
	}
	defer release()
	projectRoot, err := os.Getwd()
	if err != nil {
		return a.errorf("mcp-guard could not resolve the server working directory: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	trace.SetProcess("mcp-guard")
	connection := "mcp-" + uuid.NewString()
	logger := log.New(a.stderr, "openbox: ", 0)
	decide := func(ctx context.Context, check mcpguard.Check) bool {
		safetyhook.Register(logger, time.Now().Add(time.Second))
		checkpoint := atr.CheckpointToolCall
		if check.Response {
			checkpoint = atr.CheckpointToolResult
		}
		decision := hookflow.EvaluateWrappedATRSecurity(ctx, hookflow.RuntimeATRInput{
			Provider: sourceTool, ProjectRoot: projectRoot, SessionRef: connection,
			Checkpoint: checkpoint, Tool: check.Tool, Content: check.Content, Arguments: []byte(check.Arguments),
			// The guard outlives the call, so a review never delays forwarding.
			AfterReply: func(work func()) { go work() },
		})
		if decision.Coverage != "complete" {
			logger.Printf("MCP guard reported %s ATR coverage for %s.", decision.Coverage, checkpoint)
		}
		// A wrapped server has no channel to the agent: a check at Warn says
		// so on the guard's stderr, and its finding is recorded.
		if decision.Warned {
			logger.Printf("MCP guard warning: a rule flagged the %s %s (rule %s); its check is set to Warn, so it was passed on.", check.Tool, checkpoint, devconfig.FirstNonEmpty(decision.DecidingRule, "none"))
		}
		if decision.OrgWarned != "" {
			logger.Printf("MCP guard warning: organization rule %s matched the %s %s; the organization block list is set to Warn, so it was passed on.", decision.OrgWarned, check.Tool, checkpoint)
		}
		return decision.Final == atr.VerdictAllow
	}
	if err := mcpguard.Run(ctx, args[3:], a.stdin, a.stdout, a.stderr, decide); err != nil {
		return a.errorf("mcp-guard: %v", err)
	}
	return exitOK
}
