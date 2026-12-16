package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/backend"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// `openbox session publish` and `openbox session propose`: the developer's
// explicit hand-off of reviewed text to the organization. Nothing is ever
// published from local inference alone: the exact text (redacted), its
// lineage and its audience are shown first, and only a confirmed `y` sends
// it. Publishing needs a publisher's permission on the Backend; anyone with
// the Developer role can propose instead. Both sign in through the same
// device flow as `openbox auth --login` and store no user token.

var publishTicketRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}$`)

type publishTarget struct {
	ticket, repo, branch string
	audience             string   // org | groups
	groups               []string // audience group ids
	text                 string
	// supersedes is the record_uid this record replaces (publish only).
	supersedes string
}

// recordUIDRe is a shared-context record id: the backend's UUID.
var recordUIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// refuseStandaloneSharing is the refusal every shared-context verb gives on a
// standalone install: sharing needs an OpenBox server, and a standalone
// install never contacts one, even with a login saved from earlier. It
// refuses when the bound mode is standalone, or when some tool on this
// machine is standalone and none is a registered cloud install.
func (a *app) refuseStandaloneSharing(verb string) (int, bool) {
	if !standaloneForSharing() {
		return 0, false
	}
	return a.errorf("%s shares context through OpenBox, and this machine runs in standalone mode, which never contacts an OpenBox server. "+
		"Connect a tool first (`openbox auth`, `openbox init --provider <tool>`, `openbox auth --login`)", verb), true
}

func standaloneForSharing() bool {
	if devconfig.Standalone() {
		return true
	}
	standalone, cloud := false, false
	for _, tool := range provider.Supported() {
		mode, err := devconfig.ResolveModeFor(tool)
		if err != nil {
			continue
		}
		if mode == devconfig.ModeStandalone {
			standalone = true
			continue
		}
		if p, err := devconfig.DevConfigPathFor(tool); err == nil {
			if cfg, err := devconfig.Load(p); err == nil && cfg.AgentID != "" {
				cloud = true
			}
		}
	}
	return standalone && !cloud
}

type publishDeps struct {
	login func(ctx context.Context) (string, error)
	post  func(ctx context.Context, userToken, path string, body any) error
}

func (a *app) runSessionPublish(args []string, propose bool) int {
	name := "openbox session publish"
	if propose {
		name = "openbox session propose"
	}
	if code, refused := a.refuseStandaloneSharing(name); refused {
		return code
	}
	fs := a.newFlagSet(name)
	ticket := fs.String("ticket", "", "ticket key of the lineage (default: the one the branch names)")
	supersedes := fs.String("supersedes", "", "publish only: the record_uid of the record this one replaces")
	audience := fs.String("audience", "", "publish only: org, or group:<id>[,group:<id>...]")
	text := fs.String("text", "", "the text to share")
	file := fs.String("file", "", "read the text from this file instead")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if *supersedes != "" {
		if propose {
			return a.errorf("--supersedes applies to `openbox session publish` only")
		}
		if !recordUIDRe.MatchString(*supersedes) {
			return a.errorf("--supersedes takes a record_uid (a UUID); got %q", *supersedes)
		}
	}
	body := *text
	if *file != "" {
		raw, err := os.ReadFile(*file)
		if err != nil {
			return a.errorf("%v", err)
		}
		body = string(raw)
	}
	body = strings.TrimSpace(hookflow.RedactText(decision.NewRedactor(), body))
	if body == "" || len([]rune(body)) > 4000 {
		return a.errorf("%s needs --text or --file with 1..4000 characters", name)
	}
	cwd, _ := os.Getwd()
	checkout, err := sessionstate.CanonicalCheckout(cwd)
	if err != nil {
		return a.errorf("run this inside the repository the context is about: %v", err)
	}
	t := publishTarget{repo: orgconstraints.CanonicalRepo(obgit.Git{Dir: checkout}.CanonicalRemote()),
		branch: obgit.Git{Dir: checkout}.Branch(), text: body}
	if t.repo == "" {
		return a.errorf("this checkout has no canonical origin remote; shared context is scoped to one repository")
	}
	t.ticket = *ticket
	if t.ticket == "" {
		t.ticket = regexp.MustCompile(`[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}`).FindString(t.branch)
	}
	if !publishTicketRe.MatchString(t.ticket) {
		return a.errorf("shared context is scoped to one ticket: pass --ticket PROJ-123")
	}
	if *supersedes != "" {
		t.supersedes = strings.ToLower(*supersedes)
	}
	if !propose {
		switch {
		case *audience == "org":
			t.audience = "org"
		case strings.HasPrefix(*audience, "group:"):
			t.audience = "groups"
			for _, g := range strings.Split(*audience, ",") {
				t.groups = append(t.groups, strings.TrimPrefix(strings.TrimSpace(g), "group:"))
			}
		default:
			return a.errorf("--audience is org or group:<id>[,group:<id>...]")
		}
	}

	org, err := loginOrganization(name)
	if err != nil {
		return a.errorf("%v", err)
	}
	backendURL := devconfig.ResolveBackendURL()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	return a.publishContext(ctx, t, propose, publishDeps{
		login: func(ctx context.Context) (string, error) {
			return a.userAccessToken(ctx, backendURL, org)
		},
		post: func(ctx context.Context, userToken, path string, body any) error {
			return backend.New(backendURL, userToken, cliClientID).Post(ctx, path, body)
		},
	})
}

func (a *app) publishContext(ctx context.Context, t publishTarget, propose bool, d publishDeps) int {
	verb, dest := "Publish", fmt.Sprintf("to %s", describeAudience(t))
	if propose {
		verb, dest = "Propose", "to your organization's rule owners for review (nothing is published)"
	}
	fmt.Fprintf(a.stdout, "%s this text for %s in %s %s:\n\n", verb, t.ticket, t.repo, dest)
	if t.supersedes != "" && !propose {
		fmt.Fprintf(a.stdout, "It replaces record %s, which recipients stop seeing.\n\n", t.supersedes)
	}
	for _, line := range strings.Split(t.text, "\n") {
		fmt.Fprintf(a.stdout, "  | %s\n", line)
	}
	fmt.Fprintln(a.stdout)
	p, err := a.newPrompt()
	if err != nil {
		return a.errorf("%v", err)
	}
	ok, err := p.Confirm(prompt.KeyConfirm, verb+" it?", false)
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
	reqID := newUUID()
	if propose {
		err = d.post(ctx, userToken, "/constraints/proposals", map[string]any{
			"request_id": reqID, "text": t.ticket + " (" + t.repo + "): " + t.text})
	} else {
		body := map[string]any{"request_id": reqID, "ticket_key": t.ticket, "repo": t.repo,
			"audience_type": t.audience, "text": t.text}
		if t.branch != "" {
			body["branch"] = t.branch
		}
		if len(t.groups) > 0 {
			body["audience_group_ids"] = t.groups
		}
		if t.supersedes != "" {
			body["supersedes_record_uid"] = t.supersedes
		}
		err = d.post(ctx, userToken, "/constraints/ledger", body)
	}
	var apiErr *backend.APIError
	switch {
	case err == nil:
	case errors.As(err, &apiErr) && apiErr.StatusCode == 403 && propose:
		// A proposal needs no publisher permission; name what OpenBox said
		// instead of guessing (a backend that bounds the CLI sign-in to agent
		// enrolment refuses it with its own message).
		return a.errorf("OpenBox refused the proposal: %s", refusalReason(apiErr))
	case errors.As(err, &apiErr) && apiErr.StatusCode == 403:
		return a.errorf("your account may not %s shared context (a publisher permission is needed; `openbox session propose` sends it for review): %s", strings.ToLower(verb), refusalReason(apiErr))
	default:
		return a.errorf("%s failed: %v", strings.ToLower(verb), err)
	}
	if propose {
		fmt.Fprintln(a.stdout, "Proposed. Your sign-in token was used only for this and was not stored.")
	} else {
		fmt.Fprintln(a.stdout, "Published. Recipients' sessions on this ticket and repo see it within a minute.")
		fmt.Fprintln(a.stdout, "Your sign-in token was used only for this and was not stored.")
	}
	return exitOK
}

// refusalReason is the message of a refused request: the backend's JSON
// `message` when it sent one, else the trimmed body, at most 200 characters.
func refusalReason(e *backend.APIError) string {
	var body struct {
		Message any `json:"message"`
	}
	reason := strings.TrimSpace(e.Body)
	if json.Unmarshal([]byte(e.Body), &body) == nil {
		switch m := body.Message.(type) {
		case string:
			reason = m
		case []any:
			parts := make([]string, 0, len(m))
			for _, p := range m {
				parts = append(parts, fmt.Sprint(p))
			}
			reason = strings.Join(parts, "; ")
		}
	}
	if reason == "" {
		return "HTTP 403"
	}
	if r := []rune(reason); len(r) > 200 {
		reason = string(r[:200]) + "…"
	}
	return reason
}

func describeAudience(t publishTarget) string {
	if t.audience == "org" {
		return "everyone in your organization"
	}
	return "members of group(s) " + strings.Join(t.groups, ", ")
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = (b[6]&0x0f)|0x40, (b[8]&0x3f)|0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
