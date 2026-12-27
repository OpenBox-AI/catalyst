package main

import (
	"context"
	"fmt"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/desktopapproval"
)

func (a *app) runDesktopApproval(args []string) int {
	if len(args) != 1 {
		return exitError
	}
	if err := approvalKeyReady(); err != nil {
		fmt.Fprintf(a.stderr, "OpenBox Desktop approval: %v; approvals stay blocked until openbox init sets up the key\n", err)
	}
	home, err := devconfig.Home()
	if err == nil {
		err = desktopapproval.Serve(context.Background(), home, args[0], a.stdin)
	}
	if err != nil {
		fmt.Fprintf(a.stderr, "OpenBox Desktop approval: %v\n", err)
		return exitError
	}
	return exitOK
}
