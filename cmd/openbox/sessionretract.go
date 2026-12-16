package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
)

// `openbox session retract <record_uid>`: withdraw a shared-context record
// this developer published (or, with a publisher's permission, anyone's).
// Recipients' sessions stop seeing it on their next pack. Like publish, it
// signs in through the device flow and stores no user token.

type retractDeps struct {
	login   func(ctx context.Context) (string, error)
	retract func(ctx context.Context, userToken, recordUID string) error
}

func (a *app) runSessionRetract(args []string) int {
	const name = "openbox session retract"
	if code, refused := a.refuseStandaloneSharing(name); refused {
		return code
	}
	fs := a.newFlagSet(name)
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 || !recordUIDRe.MatchString(fs.Arg(0)) {
		return a.errorf("usage: %s <record_uid>  (the record's UUID, as the dashboard shows it)", name)
	}
	org, err := loginOrganization(name)
	if err != nil {
		return a.errorf("%v", err)
	}
	backendURL := devconfig.ResolveBackendURL()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	return a.retractRecord(ctx, strings.ToLower(fs.Arg(0)), retractDeps{
		login: func(ctx context.Context) (string, error) { return a.userAccessToken(ctx, backendURL, org) },
		retract: func(ctx context.Context, userToken, recordUID string) error {
			return backend.New(backendURL, userToken, cliClientID).RetractLedgerRecord(ctx, recordUID)
		},
	})
}

func (a *app) retractRecord(ctx context.Context, recordUID string, d retractDeps) int {
	p, err := a.newPrompt()
	if err != nil {
		return a.errorf("%v", err)
	}
	ok, err := p.Confirm(prompt.KeyConfirm, fmt.Sprintf("Retract shared-context record %s? Recipients stop seeing it.", recordUID), false)
	if err != nil {
		return a.errorf("%v", err)
	}
	if !ok {
		fmt.Fprintln(a.stdout, "Nothing was sent.")
		return exitOK
	}
	userToken, err := d.login(ctx)
	if err != nil {
		return a.errorf("sign-in did not complete: %v", err)
	}
	defer func() { userToken = "" }()
	err = d.retract(ctx, userToken, recordUID)
	var apiErr *backend.APIError
	switch {
	case err == nil:
	case errors.As(err, &apiErr) && apiErr.StatusCode == 403:
		return a.errorf("you may not retract record %s: only its author or a publisher can", recordUID)
	case errors.As(err, &apiErr) && apiErr.StatusCode == 404:
		return a.errorf("record %s was not found in your organization", recordUID)
	default:
		return a.errorf("retract failed: %v", err)
	}
	fmt.Fprintf(a.stdout, "Retracted %s. Recipients' sessions stop seeing it within a minute.\n", recordUID)
	fmt.Fprintln(a.stdout, "Your sign-in token was used only for this and was not stored.")
	return exitOK
}
