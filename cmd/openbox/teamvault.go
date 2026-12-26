//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
	"github.com/openbox-ai/openbox-shift-left/internal/teamvault"
)

// The Team Vault: accounts the organization
// keeps on the platform. This machine enrols its approval key once; the resource lane then
// lists the team accounts beside the developer's own, and asks for and fetches each grant
// signed with that key after the developer approved it with Touch ID.

const teamVaultUsage = `openbox vault team: the organization's Team Vault

  openbox vault team enroll [--label NAME] [--json]
                    sign in again and enrol this machine's approval key, so the
                    resource lane can ask for team accounts (from your own terminal)
  openbox vault team accounts [--json]   the team accounts you may ask for
  openbox vault team grants [--json]     your grants: who approved, when they end
  openbox vault team devices [--json]    your enrolled machines
  openbox vault team revoke GRANT        end a grant early

Agents ask for a team account like any other: openbox vault run team.NAME ...
`

// teamVaultSign signs a Team Vault record with this machine's approval key: the platform
// checks the signature over exactly the payload it is sent.
func teamVaultSign(kind string, payload []byte) (string, error) {
	msg, err := approvalsig.Message(kind, json.RawMessage(payload))
	if err != nil {
		return "", err
	}
	// The signed message must be the payload byte for byte after the prefix, or the
	// platform would check another text than the one signed.
	want := append(fmt.Appendf(nil, "openbox-approval/%d\x00%s\x00", approvalsig.Version, kind), payload...)
	if !bytes.Equal(msg, want) {
		return "", errors.New("the record would not be signed as sent")
	}
	switch kind {
	case teamVaultGrantKind:
		return approvalsig.Seal(teamVaultGrantKind, json.RawMessage(payload))
	case teamVaultFetchKind:
		return approvalsig.Seal(teamVaultFetchKind, json.RawMessage(payload))
	}
	return "", fmt.Errorf("%s is not a Team Vault record", kind)
}

// The Team Vault's record kinds (teamvault.KindGrant, teamvault.KindFetch), as constants of
// this package so the plain-Seal guard can read them.
const (
	teamVaultGrantKind = "team-vault-grant"
	teamVaultFetchKind = "team-vault-fetch"
)

// teamVaultClient is the Team Vault on the configured backend, with the stored login.
func (a *app) teamVaultClient() (*teamvault.Client, error) {
	if standaloneForSharing() {
		return nil, errors.New("the Team Vault is part of the platform; this machine runs standalone")
	}
	backendURL := devconfig.ResolveBackendURL()
	if backendURL == "" {
		return nil, errNoStoredLogin
	}
	tokens := &storedLoginTokens{backendURL: backendURL, refresh: a.newRefresh}
	return &teamvault.Client{Base: backendURL, Token: tokens.Token}, nil
}

// teamVaultSource is the Team Vault for the resource lane, or nil when there is none.
func (a *app) teamVaultSource() vaultlane.TeamSource {
	home, err := devconfig.Home()
	if err != nil {
		return nil
	}
	c, err := a.teamVaultClient()
	if err != nil {
		return nil
	}
	return &teamvault.Source{Client: c, Home: home, Sign: teamVaultSign}
}

func (a *app) runVaultTeam(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.stderr, teamVaultUsage)
		if len(args) == 0 {
			return exitUsage
		}
		return exitOK
	}
	sub, args := args[0], args[1:]
	var pos []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	fs := flag.NewFlagSet("vault team "+sub, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	asJSON := fs.Bool("json", false, "machine-readable output")
	label := fs.String("label", "", "enroll: what to call this machine (default its host name)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	pos = append(pos, fs.Args()...)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if sub == "enroll" {
		if code, stop := a.refuseInAgentSession("openbox vault team enroll"); stop {
			return code
		}
		return a.vaultFail(a.teamVaultEnroll(ctx, *label, *asJSON), *asJSON)
	}
	c, err := a.teamVaultClient()
	if err != nil {
		return a.vaultFail(err, *asJSON)
	}
	doc := map[string]any{"schema_version": vaultSchemaVersion}
	switch sub {
	case "accounts":
		list, err := c.Accounts(ctx)
		if err != nil {
			return a.vaultFail(err, *asJSON)
		}
		doc["accounts"] = list
		return a.vaultJSONOrText(*asJSON, doc, func(w io.Writer) { printTeamAccounts(w, list) })
	case "grants", "grant":
		list, err := c.Grants(ctx)
		if err != nil {
			return a.vaultFail(err, *asJSON)
		}
		doc["grants"] = list
		return a.vaultJSONOrText(*asJSON, doc, func(w io.Writer) { printTeamGrants(w, list) })
	case "devices":
		list, err := c.Devices(ctx)
		if err != nil {
			return a.vaultFail(err, *asJSON)
		}
		doc["devices"] = list
		return a.vaultJSONOrText(*asJSON, doc, func(w io.Writer) { printTeamDevices(w, list) })
	case "revoke":
		if len(pos) != 1 {
			return a.vaultFail(errors.New("usage: openbox vault team revoke GRANT"), *asJSON)
		}
		if err := c.Revoke(ctx, pos[0]); err != nil {
			return a.vaultFail(err, *asJSON)
		}
		doc["revoked"] = pos[0]
		return a.vaultJSONOrText(*asJSON, doc, func(w io.Writer) { fmt.Fprintf(w, "revoked %s\n", pos[0]) })
	}
	fmt.Fprint(a.stderr, teamVaultUsage)
	return exitUsage
}

// teamVaultEnroll signs in again (the platform enrols a key only from a fresh sign-in, so a
// login taken from this machine cannot enrol one of its own), enrols the approval key, and
// keeps the fresh login as the stored one.
func (a *app) teamVaultEnroll(ctx context.Context, label string, asJSON bool) error {
	if standaloneForSharing() {
		return errors.New("the Team Vault is part of the platform; this machine runs standalone")
	}
	backendURL := devconfig.ResolveBackendURL()
	org, _, err := devconfig.ResolveOrganizationWithSource()
	if err != nil {
		return err
	}
	if backendURL == "" || org == "" {
		return errNoStoredLogin
	}
	pub, err := approvalPublicKeyFn()
	if err != nil {
		return fmt.Errorf("this machine's approval key: %w", err)
	}
	home, err := devconfig.Home()
	if err != nil {
		return err
	}
	if label == "" {
		label, _ = os.Hostname()
	}
	if r := []rune(label); len(r) > 80 {
		label = string(r[:80])
	}
	deployment, err := devconfig.CurrentDeployment()
	if err != nil || (devconfig.RequireEnrollment && (deployment.Backend != backendURL || deployment.Organization != org)) {
		return devconfig.ErrEnrollment
	}
	fmt.Fprintln(a.stderr, "Enrolling needs a fresh sign-in.")
	res, err := a.newLogin(ctx, backendURL, org)
	if err != nil {
		return fmt.Errorf("sign-in failed: %w; nothing was enrolled", err)
	}
	c := &teamvault.Client{Base: backendURL}
	d, err := c.Enroll(ctx, res.AccessToken, approvalsig.EncodePublicKey(pub), label)
	if err != nil {
		return err
	}
	e := teamvault.Enrolment{DeviceID: d.ID, PublicKey: d.PublicKey, BackendURL: backendURL, Label: label, EnrolledAt: time.Now().UTC()}
	if err := teamvault.SaveEnrolment(home, e); err != nil {
		return fmt.Errorf("enrolled as %s, but could not record it: %w", d.ID, err)
	}
	if envPath, err := devconfig.OrgEnvFilePath(); err == nil {
		if code := a.saveLogin(envPath, deployment, deployment, res); code != exitOK {
			fmt.Fprintln(a.stderr, "warning: the fresh sign-in was not saved; the earlier login is kept")
		}
	}
	if asJSON {
		return writeJSON(a.stdout, map[string]any{"schema_version": vaultSchemaVersion, "enrolment": e})
	}
	fmt.Fprintf(a.stdout, "enrolled this machine (%s) in the Team Vault as %s\n", label, d.ID)
	fmt.Fprintln(a.stdout, "the resource lane lists team accounts as team.NAME within a minute")
	return nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printTeamAccounts(w io.Writer, list []teamvault.Account) {
	if len(list) == 0 {
		fmt.Fprintln(w, "no team accounts you may ask for")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tAPPROVAL\tLONGEST\tABOUT")
	ambiguous := teamvault.AmbiguousNames(list)
	for _, acc := range list {
		approval := "you"
		if acc.Sensitive {
			approval = "you + an approver"
		}
		alias := teamvault.LaneName(acc.Name)
		if ambiguous[alias] {
			alias = fmt.Sprintf("%s (unavailable: ambiguous %s)", acc.Name, alias)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", alias, acc.Kind, approval,
			time.Duration(acc.MaxTTLSeconds)*time.Second, acc.Description)
	}
	_ = tw.Flush()
}

func printTeamGrants(w io.Writer, list []teamvault.Grant) {
	if len(list) == 0 {
		fmt.Fprintln(w, "no team grants")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "GRANT\tACCOUNT\tSTATUS\tENDS\tPURPOSE")
	for _, g := range list {
		ends := ""
		if g.CredentialExpiresAt != nil {
			ends = g.CredentialExpiresAt.Local().Format("Jan 2 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", g.ID, teamvault.LaneName(g.AccountName), g.Status, ends,
			approvalsig.Quote(g.Purpose, 60))
	}
	_ = tw.Flush()
}

func printTeamDevices(w io.Writer, list []teamvault.Device) {
	if len(list) == 0 {
		fmt.Fprintln(w, "no enrolled machines")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "DEVICE\tLABEL\tENROLLED\tSTATE")
	for _, d := range list {
		state, when := "active", ""
		if d.RevokedAt != nil {
			state = "revoked"
		}
		if d.EnrolledAt != nil {
			when = d.EnrolledAt.Local().Format("Jan 2 2006")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", d.ID, d.Label, when, state)
	}
	_ = tw.Flush()
}

// approvalPublicKeyFn is approvalPublicKey; a seam for tests.
var approvalPublicKeyFn = approvalPublicKey

// isTeamAsk reports whether a request is for a Team Vault account.
func isTeamAsk(account string) bool { return vault.IsTeamName(account) }
