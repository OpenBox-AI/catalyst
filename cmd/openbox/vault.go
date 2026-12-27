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
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vault"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// vaultSchemaVersion is the version of every `openbox vault ... --json` document the desktop
// app reads.
const vaultSchemaVersion = 1

const vaultUsage = `openbox vault: short-lived access to accounts, approved by the developer with Touch ID

For agents:
  openbox vault list [--json]                  the accounts you may ask for, and your grants
  openbox vault run ACCOUNT --purpose "why" [--scope S] [--repo R] [--for MIN] [--wait SEC] -- COMMAND...
                                               run COMMAND with access to ACCOUNT; the developer
                                               approves it the first time
  openbox vault reveal ACCOUNT --purpose "why" [...]
                                               print the access as shell exports (approved
                                               separately: what is printed goes into your transcript)
  openbox vault revoke GRANT | --all           end access before its time
  openbox vault templates [--json]             the APIs an API key account can be filled in for

For the developer:
  openbox vault team enroll|accounts|grants|devices|revoke
                                               the organization's Team Vault (team.NAME accounts)

For the OpenBox app (each refused from anywhere else):
  openbox vault status --json                  accounts, grants and the requests waiting
  openbox vault answer ID --approve|--deny [--for MIN] [--json]
  openbox vault account save --json < {"account":{...},"material":{...}}
  openbox vault account remove NAME [--json]

Scopes: GitHub permissions (contents:read,pull_requests:write; default contents:read) with
--repo names; an API key "full" or "read" (GET only); AWS a role name or ARN; a login "use".
One approval covers the same agent process asking again for no more, until the grant expires
(30 minutes unless --for says otherwise).
`

// exitTempFail: still waiting for the developer; run the same command again (EX_TEMPFAIL).
const exitTempFail = 75

func (a *app) runVault(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.stderr, vaultUsage)
		if len(args) == 0 {
			return exitUsage
		}
		return exitOK
	}
	sub, args := args[0], args[1:]
	if sub == "team" {
		return a.runVaultTeam(args)
	}
	if sub == "account" {
		if len(args) == 0 {
			fmt.Fprint(a.stderr, vaultUsage)
			return exitUsage
		}
		sub, args = "account "+args[0], args[1:]
	}
	var command []string
	for i, arg := range args {
		if arg == "--" {
			args, command = args[:i], args[i+1:]
			break
		}
	}
	var pos []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	fs := flag.NewFlagSet("vault "+sub, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	purpose := fs.String("purpose", "", "why you need it: the developer approves what you write here")
	scope := fs.String("scope", "", "what you need (see openbox vault list)")
	var repos multiFlag
	fs.Var(&repos, "repo", "a GitHub repository (repeat, or comma-separated)")
	minutes := fs.Int("for", 0, "minutes you need it (default 30; at most what the account allows)")
	wait := fs.Int("wait", 110, "seconds to wait for the developer's answer")
	all := fs.Bool("all", false, "revoke: all your grants")
	asJSON := fs.Bool("json", false, "machine-readable output")
	approve := fs.Bool("approve", false, "answer: approve (the OpenBox app only)")
	deny := fs.Bool("deny", false, "answer: deny")
	dirFlag := fs.String("dir", "", "the resource lane's directory (default <OpenBox home>/resources)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	pos = append(pos, fs.Args()...)
	arg := func(i int) string {
		if i < len(pos) {
			return pos[i]
		}
		return ""
	}
	dir := *dirFlag
	if dir == "" {
		home, err := devconfig.Home()
		if err != nil {
			return a.vaultFail(err, *asJSON)
		}
		dir = resourcesDir(home)
	}
	if sock := lane.SocketPath(dir); api.SocketPath != sock {
		api.SocketPath = sock
	}
	req := api.Req{Via: "cli"}
	req.Cwd, _ = os.Getwd()
	if req.Cwd != "" {
		req.Repo, _ = sysinfo.GitHead(req.Cwd)
	}

	switch sub {
	case "list", "ls", "grants":
		return a.vaultFail(a.vaultList(*asJSON), *asJSON)
	case "templates":
		return a.vaultFail(vaultTemplates(a.stdout, *asJSON), *asJSON)
	case "status":
		var st vaultlane.StatusResp
		if err := vaultCall("/vault/status", api.Req{Via: "cli"}, &st, false); err != nil {
			return a.vaultFail(err, *asJSON)
		}
		return a.vaultJSONOrText(*asJSON, newVaultStatusDoc(st), func(w io.Writer) {
			printVaultStatus(w, &st)
		})
	case "run", "reveal":
		reveal := sub == "reveal"
		if arg(0) == "" {
			return a.vaultFail(errors.New("name an account (see openbox vault list)"), false)
		}
		if !reveal && len(command) == 0 {
			return a.vaultFail(fmt.Errorf("give the command after --: openbox vault run %s --purpose \"...\" -- gh pr create", arg(0)), false)
		}
		req.Account, req.Scope, req.Repos, req.TTLMinutes, req.Purpose, req.Reveal = arg(0), *scope, repos, *minutes, *purpose, reveal
		g, err := vaultAsk(a.stderr, req, time.Duration(*wait)*time.Second)
		if err != nil {
			var w *stillWaiting
			if errors.As(err, &w) {
				fmt.Fprintln(a.stderr, "openbox vault:", err)
				return exitTempFail
			}
			return a.vaultFail(err, false)
		}
		left := time.Until(g.Grant.Expires).Round(time.Minute)
		fmt.Fprintf(a.stderr, "openbox vault: %s (%s) for %s more, grant %s\n", g.Grant.Account, g.Grant.Scope, left, g.Grant.ID)
		if reveal {
			printExports(a.stdout, g)
			return exitOK
		}
		return a.vaultFail(vaultExec(command, g), false)
	case "revoke":
		req.GrantID, req.All = arg(0), *all
		var r api.CountResp
		if err := vaultCall("/vault/revoke", req, &r, false); err != nil {
			return a.vaultFail(err, *asJSON)
		}
		return a.vaultJSONOrText(*asJSON, map[string]any{"schema_version": vaultSchemaVersion, "revoked": r.N}, func(w io.Writer) {
			fmt.Fprintf(w, "revoked %d grant(s)\n", r.N)
		})
	case "answer":
		if *approve == *deny || arg(0) == "" {
			return a.vaultFail(errors.New("usage: openbox vault answer ID --approve|--deny"), *asJSON)
		}
		r, err := vaultAnswer(a.stderr, arg(0), *approve, *minutes)
		if err != nil {
			return a.vaultFail(err, *asJSON)
		}
		return a.vaultJSONOrText(*asJSON, map[string]any{"schema_version": vaultSchemaVersion, "approval": r.Approval, "grant": r.Result}, func(w io.Writer) {
			fmt.Fprintln(w, r.Approval.State)
		})
	case "account save":
		acct, err := vaultAccountSave(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return a.vaultFail(err, *asJSON)
		}
		return a.vaultJSONOrText(*asJSON, map[string]any{"schema_version": vaultSchemaVersion, "account": acct}, func(w io.Writer) {
			fmt.Fprintf(w, "saved %s\n", acct.Name)
		})
	case "account remove":
		if arg(0) == "" {
			return a.vaultFail(errors.New("usage: openbox vault account remove NAME"), *asJSON)
		}
		if err := vaultAccountRemove(arg(0)); err != nil {
			return a.vaultFail(err, *asJSON)
		}
		return a.vaultJSONOrText(*asJSON, map[string]any{"schema_version": vaultSchemaVersion, "removed": arg(0)}, func(w io.Writer) {
			fmt.Fprintf(w, "removed %s\n", arg(0))
		})
	}
	fmt.Fprint(a.stderr, vaultUsage)
	return exitUsage
}

type vaultStatusDoc struct {
	SchemaVersion int `json:"schema_version"`
	vaultlane.StatusResp
	// UpgradeURL is the billing page for a hosted organization whose plan lacks the Team
	// Vault; absent otherwise, and always for a self-hosted one.
	UpgradeURL string `json:"upgrade_url,omitempty"`
}

// newVaultStatusDoc is the lane's status as `vault status --json` prints it.
func newVaultStatusDoc(st vaultlane.StatusResp) vaultStatusDoc {
	doc := vaultStatusDoc{SchemaVersion: vaultSchemaVersion, StatusResp: st}
	if st.Team == "needs_plan" {
		doc.UpgradeURL = devconfig.PlanUpgradeURL(devconfig.ResolveBackendURL())
	}
	return doc
}

// vaultFail prints err (as {"schema_version":1,"error":...} on stdout with --json) and returns
// the exit code: 3 when the lane is not running, 1 otherwise.
func (a *app) vaultFail(err error, asJSON bool) int {
	if err == nil {
		return exitOK
	}
	code := exitError
	if errors.Is(err, api.ErrDaemonDown) {
		code = exitUnreachable
		err = fmt.Errorf("the resource lane is not running; run `openbox init` to install it")
	}
	if asJSON {
		b, _ := json.Marshal(map[string]any{"schema_version": vaultSchemaVersion, "error": err.Error()})
		fmt.Fprintf(a.stdout, "%s\n", b)
	}
	fmt.Fprintln(a.stderr, "openbox vault:", err)
	return code
}

func (a *app) vaultJSONOrText(asJSON bool, doc any, text func(io.Writer)) int {
	if !asJSON {
		text(a.stdout)
		return exitOK
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return a.vaultFail(err, false)
	}
	fmt.Fprintf(a.stdout, "%s\n", b)
	return exitOK
}

// vaultCall calls the lane. long: the call may wait while the lane makes a credential or
// changes the vault. A secret never goes as a field of req: only sealed to a key the lane
// proved is its own (api.OfferFor).
var vaultCall = func(path string, req api.Req, out any, long bool) error {
	if long {
		return api.CallTimeout(45*time.Second, path, req, out)
	}
	return api.CallTimeout(10*time.Second, path, req, out)
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*m = append(*m, s)
		}
	}
	return nil
}

type stillWaiting struct{ id string }

func (e *stillWaiting) Error() string {
	return "still waiting for the developer to approve request " + e.id + " in the OpenBox app; run the same command again to keep waiting (it stays open 5 minutes)"
}

// vaultPoll is how often a waiting request is looked at; a variable for tests.
var vaultPoll = 2 * time.Second

// vaultAsk asks, and if the developer must approve, waits for the answer, then asks again for
// the grant the approval made.
func vaultAsk(stderr io.Writer, req api.Req, wait time.Duration) (*api.VaultResp, error) {
	var g api.VaultResp
	err := vaultCall("/vault/request", req, &g, false)
	var na *api.NeedsApproval
	if !errors.As(err, &na) {
		return &g, err
	}
	fmt.Fprintln(stderr, "openbox vault:", na.Message)
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		time.Sleep(vaultPoll)
		var r api.ApprovalResp
		if err := vaultCall("/vault/approval", api.Req{Via: "cli", ApprovalID: na.ID}, &r, false); err != nil {
			return nil, err
		}
		switch r.Approval.State {
		case "approved":
			err := vaultCall("/vault/request", req, &g, false)
			return &g, err
		case "failed":
			return nil, fmt.Errorf("approved, but the access could not be made: %s", r.Error)
		case "denied":
			return nil, fmt.Errorf("the developer denied access to %s; ask them in the chat what to do instead", req.Account)
		case "expired":
			return nil, fmt.Errorf("nobody answered in the OpenBox app; ask the developer in the chat to approve it, then try again")
		}
	}
	return nil, &stillWaiting{id: na.ID}
}

// vaultEnv is the environment a command runs with: this one's, less what the grant replaces or
// unsets, plus the grant's, plus OPENBOX_VAULT_VARS naming what was set so the resource lane
// never keeps those values when it records how to restart the command.
func vaultEnv(environ []string, g *api.VaultResp) []string {
	drop := map[string]bool{sysinfo.VaultVarsEnv: true}
	for _, k := range g.Unset {
		drop[k] = true
	}
	for k := range g.Env {
		drop[k] = true
	}
	var env []string
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); !drop[k] {
			env = append(env, kv)
		}
	}
	names := make([]string, 0, len(g.Env))
	for k := range g.Env {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		env = append(env, k+"="+g.Env[k])
	}
	return append(env, sysinfo.VaultVarsEnv+"="+strings.Join(names, ","))
}

// vaultExec replaces this process with the command, its environment carrying the access.
var vaultExec = func(command []string, g *api.VaultResp) error {
	path, err := exec.LookPath(command[0])
	if err != nil {
		return err
	}
	return syscall.Exec(path, command, vaultEnv(os.Environ(), g))
}

func printExports(w io.Writer, g *api.VaultResp) {
	keys := make([]string, 0, len(g.Env))
	for k := range g.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range g.Unset {
		fmt.Fprintf(w, "unset %s\n", k)
	}
	for _, k := range keys {
		fmt.Fprintf(w, "export %s='%s'\n", k, strings.ReplaceAll(g.Env[k], "'", `'\''`))
	}
	if len(keys) > 0 {
		fmt.Fprintf(w, "export %s=\"${%s:+$%s,}%s\"\n", sysinfo.VaultVarsEnv, sysinfo.VaultVarsEnv, sysinfo.VaultVarsEnv, strings.Join(keys, ","))
	}
}

func vaultTemplates(w io.Writer, asJSON bool) error {
	ts, err := vault.Templates()
	if err != nil {
		return err
	}
	if asJSON {
		b, err := json.Marshal(map[string]any{"schema_version": vaultSchemaVersion, "templates": ts})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "%s\n", b)
		return err
	}
	cat := ""
	for _, t := range ts {
		if t.Category != cat {
			cat = t.Category
			fmt.Fprintf(w, "\n%s\n", cat)
		}
		fmt.Fprintf(w, "  %-16s %-26s %s, sets %s and %s\n", t.ID, t.Name, t.APIURL, t.KeyEnv, t.BaseEnv)
	}
	return nil
}

func (a *app) vaultList(asJSON bool) error {
	var r api.VaultListResp
	if err := vaultCall("/vault/list", api.Req{Via: "cli"}, &r, false); err != nil {
		return err
	}
	if asJSON {
		b, err := json.Marshal(map[string]any{"schema_version": vaultSchemaVersion, "accounts": r.Accounts, "grants": r.Grants})
		if err != nil {
			return err
		}
		fmt.Fprintf(a.stdout, "%s\n", b)
		return nil
	}
	w := a.stdout
	if len(r.Accounts) == 0 {
		fmt.Fprintln(w, "The vault has no accounts. The developer adds them in the OpenBox app, under Vault.")
	}
	for _, acct := range r.Accounts {
		fmt.Fprintln(w, describeAccount(acct))
	}
	now := time.Now()
	var live []*model.VaultGrant
	for _, g := range r.Grants {
		if g.Live(now) {
			live = append(live, g)
		}
	}
	if len(live) > 0 {
		fmt.Fprintln(w, "\nLive grants:")
		for _, g := range live {
			fmt.Fprintf(w, "  %s  %s %s, session %s, until %s, used %d time(s)\n", g.ID, g.Account, g.Scope, g.Session,
				g.Expires.Local().Format("15:04"), g.Uses)
		}
	}
	return nil
}

func describeAccount(a *model.VaultAccount) string {
	line := fmt.Sprintf("%-20s %-9s", a.Name, a.Kind)
	switch a.Kind {
	case model.VaultGitHub:
		perms := "any permission the app has"
		if len(a.Permissions) > 0 {
			perms = "up to " + vault.FormatPermissions(a.Permissions)
		}
		repos := "all repos"
		if len(a.Repos) > 0 {
			repos = strings.Join(a.Repos, ", ")
		}
		line += " " + perms + "; " + repos
	case model.VaultAPIKey:
		line += fmt.Sprintf(" %s via the proxy, scopes %s; sets %s and %s", a.APIURL, orDefault(strings.Join(a.Scopes, "/"), "full"),
			orDefault(a.KeyEnv, "OPENBOX_VAULT_API_KEY"), orDefault(a.BaseEnv, "OPENBOX_VAULT_API_BASE"))
	case model.VaultAWS:
		line += " roles " + strings.Join(a.Scopes, ", ")
	case model.VaultPassword:
		line += " " + strings.TrimSpace(a.Username+" "+a.URL)
	}
	if a.Note != "" {
		line += ": " + a.Note
	}
	return line
}

func printVaultStatus(w io.Writer, st *vaultlane.StatusResp) {
	for _, acct := range st.Accounts {
		fmt.Fprintln(w, describeAccount(acct))
	}
	for _, a := range st.Approvals {
		if a.State == "pending" {
			fmt.Fprintf(w, "waiting %s: %s\n", a.ID, a.What)
		}
	}
	now := time.Now()
	for _, g := range st.Grants {
		if g.Live(now) {
			fmt.Fprintf(w, "live %s: %s %s, session %s, until %s\n", g.ID, g.Account, g.Scope, g.Session, g.Expires.Local().Format("15:04"))
		}
	}
	switch {
	case st.Team == "needs_plan":
		fmt.Fprintf(w, "team vault: not on your organization's plan; it is part of Catalyst's team plan. %s\n", devconfig.TeamPlanAdvice(devconfig.ResolveBackendURL()))
	case strings.HasPrefix(st.Team, "unreachable"):
		fmt.Fprintf(w, "team vault: %s\n", st.Team)
	}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// ---- the app's verbs: the secret through the signed helper ----

// vaultSaved is what the helper keeps in one Keychain item: the account as saved, and its
// secret. The account's settings travel with the secret so the lane uses the secret only with
// the settings it was saved with.
type vaultSaved struct {
	Account  *model.VaultAccount `json:"account"`
	Material map[string]string   `json:"material"`
}

// errVaultNotConfirmed: the developer cancelled the Touch ID prompt, or failed it.
var errVaultNotConfirmed = errors.New("not confirmed: nothing was given")

// vaultHelper runs the signed vault helper: op is read, store or delete. A variable so a test
// can stand in for the Keychain.
var vaultHelper = runVaultHelper

func runVaultHelper(op, account, reason string, stdin []byte) ([]byte, error) {
	helper, err := vaultHelperPath()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), oobConfirmTimeout)
	defer cancel()
	if err := verifyVaultHelper(ctx, helper); err != nil {
		if errors.Is(err, confirm.ErrHelperNotPinned) {
			return nil, errors.New("this openbox build does not carry the identity of its vault helper; use the OpenBox app's own openbox")
		}
		return nil, fmt.Errorf("the vault helper %s is not the one this openbox was built with: %w", helper, err)
	}
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, helper, op, "--account", account, "--reason", reason)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &errb
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.Bytes(), nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return nil, errVaultNotConfirmed
	case errors.As(err, &exit) && exit.ExitCode() == 3:
		return nil, fmt.Errorf("no secret is saved for %s in the Keychain; save the account again in the OpenBox app", account)
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%w: no answer within %s", errVaultNotConfirmed, oobConfirmTimeout)
	}
	msg := strings.TrimSpace(errb.String())
	if msg == "" {
		msg = err.Error()
	}
	return nil, fmt.Errorf("the vault helper failed: %s", msg)
}

// verifyVaultHelper proves the helper is the one this build links; a seam for tests.
var verifyVaultHelper = confirm.VerifyVaultHelper

// vaultHelperPath is the helper in the OpenBox app bundle this openbox runs from
// (<bundle>/Contents/Resources/openbox-vault). Only the app answers the vault, and only the
// app's own openbox does, so there is no other place to look.
var vaultHelperPath = func() (string, error) {
	if lmsGOOS != "darwin" {
		return "", errors.New("the vault's Keychain and Touch ID are macOS only")
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	i := strings.Index(exe, ".app/Contents/MacOS/")
	if i < 0 {
		return "", errors.New("the vault is answered only by the OpenBox app's own openbox")
	}
	helper := exe[:i+len(".app/Contents/")] + "Resources/" + confirm.VaultBinary
	if _, err := os.Stat(helper); err != nil {
		return "", fmt.Errorf("the vault helper is missing from the OpenBox app (%s); reinstall the app", helper)
	}
	return helper, nil
}

// errNotTheApp: the verb is the OpenBox app's; refused before any prompt.
var errNotTheApp = errors.New("only the OpenBox app answers the vault and changes its accounts (Vault page); nothing was asked or changed")

// errOldLane: the running lane is from before the app's update and takes a secret unsealed.
var errOldLane = fmt.Errorf("%w: it has run since before OpenBox was updated, so nothing was asked or given; run `openbox init` again to restart the lane, then have the agent ask again", api.ErrVersion)

// vaultAppStatus reads the vault's status for one of the app's verbs, refusing any other caller
// before a prompt is shown.
func vaultAppStatus() (*vaultlane.StatusResp, error) {
	var st vaultlane.StatusResp
	if err := vaultCall("/vault/status", api.Req{Via: "cli"}, &st, false); err != nil {
		return nil, err
	}
	if !st.ViaApp {
		return nil, errNotTheApp
	}
	return &st, nil
}

// vaultAnswer answers a waiting request as the OpenBox app. Approving reads the account and its
// secret through the helper, after a Touch ID prompt that says what is being given; the lane
// then checks that what it holds is what was shown.
func vaultAnswer(stderr io.Writer, id string, approve bool, minutes int) (*api.ApprovalResp, error) {
	st, err := vaultAppStatus()
	if err != nil {
		return nil, err
	}
	var held *model.Approval
	for _, a := range st.Approvals {
		if a.ID == id {
			held = a
		}
	}
	if held == nil || held.Vault == nil {
		return nil, fmt.Errorf("no vault request %s", id)
	}
	if held.State != "pending" {
		return &api.ApprovalResp{Approval: held}, nil
	}
	req := api.Req{Via: "cli", ApprovalID: id, Approve: &approve, TTLMinutes: minutes}
	if approve && isTeamAsk(held.Vault.Account) {
		// A team account's secret stays with the platform: Touch ID alone, then the lane
		// signs the grant request with this machine's approval key.
		shown := *held.Vault
		if minutes > 0 && minutes < shown.Minutes {
			shown.Minutes = minutes
		}
		fmt.Fprintln(stderr, "Confirm in the macOS prompt (Touch ID or your password) to give this access.")
		if _, err := vaultHelper("confirm", held.Vault.Account, vaultReason(&shown), nil); err != nil {
			return nil, err
		}
		req.VaultShown = held.Vault
	} else if approve {
		if !st.Offers {
			return nil, errOldLane
		}
		// The lane's key for this request, and the request as the lane signed it: checked
		// before the prompt, so nothing is read for anything else on the socket.
		target, err := api.OfferFor(10*time.Second, id)
		if err != nil {
			return nil, err
		}
		var signed model.VaultAsk
		// Every field, not just the account: the prompt and the grant follow the signed copy,
		// and the developer chose from the listed one.
		if err := json.Unmarshal(target.Held, &signed); err != nil || !reflect.DeepEqual(signed, *held.Vault) {
			return nil, fmt.Errorf("the resource lane's copy of request %s is not the one listed; nothing was asked", id)
		}
		shown := signed
		if minutes > 0 && minutes < shown.Minutes {
			shown.Minutes = minutes
		}
		fmt.Fprintln(stderr, "Confirm in the macOS prompt (Touch ID or your password) to give this access.")
		raw, err := vaultHelper("read", signed.Account, vaultReason(&shown), nil)
		if err != nil {
			return nil, err
		}
		var saved vaultSaved
		err = json.Unmarshal(raw, &saved)
		clear(raw)
		if err != nil || saved.Account == nil || len(saved.Material) == 0 {
			return nil, fmt.Errorf("the Keychain item of %s is not one the OpenBox vault saved; save the account again", signed.Account)
		}
		plain, err := json.Marshal(api.SealedAnswer{Material: saved.Material, VaultAccounts: []model.VaultAccount{*saved.Account}})
		clear(saved.Material)
		if err != nil {
			return nil, err
		}
		req.Sealed, err = target.Seal(plain)
		clear(plain)
		if err != nil {
			return nil, err
		}
		req.VaultShown = &signed
	}
	var r api.ApprovalResp
	err = vaultCall("/vault/answer", req, &r, true)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// vaultReason is the Touch ID prompt's line: "openbox-vault is trying to <reason>".
func vaultReason(ask *model.VaultAsk) string {
	who := ask.Agent
	switch who {
	case "claude":
		who = "Claude Code"
	case "codex":
		who = "Codex"
	case "you":
		who = "you"
	}
	r := fmt.Sprintf("give %s %s. Why: %s", who, vault.Describe(ask), strings.Join(strings.Fields(ask.Purpose), " "))
	if rs := []rune(r); len(rs) > 280 {
		r = string(rs[:279]) + "…"
	}
	return r
}

// vaultAccountSave saves an account and its secret: the secret goes to the Keychain through the
// helper (after Touch ID), the settings to the lane.
func vaultAccountSave(in io.Reader) (*model.VaultAccount, error) {
	var saved vaultSaved
	dec := json.NewDecoder(in)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&saved); err != nil || saved.Account == nil {
		return nil, fmt.Errorf(`expected {"account":{...},"material":{...}} on stdin`)
	}
	defer clear(saved.Material)
	acct := saved.Account
	if err := vault.CheckAccount(acct); err != nil {
		return nil, err
	}
	if len(saved.Material) == 0 {
		return nil, fmt.Errorf("no secret given for %s", acct.Name)
	}
	st, err := vaultAppStatus()
	if err != nil {
		return nil, err
	}
	blob, err := json.Marshal(saved)
	if err != nil {
		return nil, err
	}
	_, err = vaultHelper("store", acct.Name, fmt.Sprintf("save the vault account %s (%s) in your Keychain", acct.Name, acct.Kind), blob)
	clear(blob)
	if err != nil {
		return nil, err
	}
	next := []model.VaultAccount{*acct}
	for _, a := range st.Accounts {
		if a.Name != acct.Name {
			next = append(next, *a)
		}
	}
	if err := vaultCall("/vault/accounts", api.Req{Via: "cli", VaultAccounts: next}, nil, true); err != nil {
		return nil, fmt.Errorf("the secret was saved in the Keychain, but the resource lane did not take the account: %w", err)
	}
	return acct, nil
}

// vaultAccountRemove removes an account from the lane (its grants end) and its secret from the
// Keychain.
func vaultAccountRemove(name string) error {
	st, err := vaultAppStatus()
	if err != nil {
		return err
	}
	next := []model.VaultAccount{}
	found := false
	for _, a := range st.Accounts {
		if a.Name == name {
			found = true
			continue
		}
		next = append(next, *a)
	}
	if found {
		if err := vaultCall("/vault/accounts", api.Req{Via: "cli", VaultAccounts: next}, nil, true); err != nil {
			return err
		}
	}
	if _, err := vaultHelper("delete", name, "remove the vault account "+name+" from your Keychain", nil); err != nil {
		if strings.Contains(err.Error(), "no secret is saved") && found {
			return nil
		}
		return err
	}
	return nil
}
