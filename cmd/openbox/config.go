package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// `openbox config schema|get|set --json` is how the desktop app reads and
// changes every developer-facing setting without touching a file itself. The
// writers are the ones `init` and `openbox safety` already use, and the
// precedence is devconfig's and the safety resolver's, never re-implemented.

var inferenceCatalog = lms.Catalog

// checkerSame is inference.provider's "check with the coding tool itself".
const checkerSame = "same"

// checkerCatalog is one provider's model list, each option naming it.
func checkerCatalog(ctx context.Context, p string, cfg lms.InferenceConfig) []lms.ModelOption {
	models := inferenceCatalog(ctx, p, cfg)
	for i := range models {
		models[i].Provider = p
	}
	return models
}

// checkerOption is one provider a checker or the default model can run on,
// with its models. An unavailable option says why (Reason), and SignIn says
// whether signing its CLI in would fix it; it lists models only while a saved
// choice names it.
type checkerOption struct {
	Provider  string            `json:"provider"`
	Available bool              `json:"available"`
	Reason    string            `json:"reason,omitempty"`
	SignIn    string            `json:"sign_in,omitempty"`
	Models    []lms.ModelOption `json:"models"`
}

// checkerOptions lists every provider OpenBox can check through, each model
// list fetched concurrently for the available ones and any in saved.
func checkerOptions(ctx context.Context, cfg lms.InferenceConfig, saved ...string) []checkerOption {
	return checkerOptionsFrom(ctx, cfg, modelProviders(), checkerCatalog, saved...)
}

func checkerOptionsFrom(ctx context.Context, cfg lms.InferenceConfig, statuses []lms.ProviderStatus,
	catalog func(context.Context, string, lms.InferenceConfig) []lms.ModelOption, saved ...string) []checkerOption {
	out := []checkerOption{}
	for _, st := range statuses {
		if p := st.Selection.Provider; lms.IsCheckerProvider(p) {
			out = append(out, checkerOption{Provider: p, Available: st.Configured, Reason: st.Reason, SignIn: st.SignIn, Models: []lms.ModelOption{}})
		}
	}
	var wg sync.WaitGroup
	for i := range out {
		if out[i].Available || slices.Contains(saved, out[i].Provider) {
			wg.Go(func() { out[i].Models = catalog(ctx, out[i].Provider, cfg) })
		}
	}
	wg.Wait()
	for i := range out {
		if out[i].Available {
			out[i].Reason = ""
		}
	}
	return out
}

// defaultValues reports the default model; with none saved each key is
// unset, never an invented value.
func defaultValues(cfg lms.InferenceConfig) []configValue {
	d := cfg.Default
	out := []configValue{}
	for _, kv := range [][2]string{{"inference.default.provider", d.Provider}, {"inference.default.model", d.Model}, {"inference.default.effort", d.Effort}} {
		v := configValue{Key: kv[0], Value: kv[1], Source: "user"}
		if d.Provider == "" {
			v.Value, v.Source = nil, "unset"
		}
		out = append(out, v)
	}
	return out
}

// configKey is one setting the app may show.
type configKey struct {
	Key    string   `json:"key"`
	Scope  string   `json:"scope"` // tool | machine
	Type   string   `json:"type"`  // bool | int | enum
	Values []string `json:"values,omitempty"`
	// Min, Max and Unit bound an int key; Unit names what it counts.
	Min      int    `json:"min,omitempty"`
	Max      int    `json:"max,omitempty"`
	Unit     string `json:"unit,omitempty"`
	Applies  string `json:"applies"` // immediate | reinit
	Advanced bool   `json:"advanced"`
	// ReadOnly keys are shown, never set: they change through the flow named.
	ReadOnly  bool   `json:"read_only,omitempty"`
	ChangedBy string `json:"changed_by,omitempty"`
	// env is the variable that overrides the key, if any.
	env string
}

// configKeys is every setting the app shows. Deprecated, inert dev.json keys
// are left out on purpose: a toggle that changes nothing must not appear as a
// control.
func configKeys() []configKey {
	keys := []configKey{
		{Key: "content_capture", Scope: "tool", Type: "bool", Applies: "immediate", env: devconfig.EnvContentCapture},
		{Key: "findings", Scope: "tool", Type: "bool", Applies: "immediate", env: devconfig.EnvFindings},
		{Key: "telemetry", Scope: "tool", Type: "bool", Applies: "immediate", env: devconfig.EnvTelemetry},
		{Key: "local_constraints.enabled", Scope: "tool", Type: "bool", Applies: "immediate", env: "OPENBOX_LOCAL_CONSTRAINTS"},
		{Key: devconfig.KeyAutonomousJudging, Scope: "machine", Type: "bool", Applies: "immediate"},
		{Key: "local_constraints.action", Scope: "tool", Type: "enum", Values: []string{devconfig.LocalActionNotify, devconfig.LocalActionBlock}, Applies: "immediate"},
		{Key: "inference.provider", Scope: "tool", Type: "enum", Values: append([]string{checkerSame}, lms.CheckerProviders()...), Applies: "immediate"},
		{Key: "inference.model", Scope: "tool", Type: "string", Applies: "immediate"},
		{Key: "inference.effort", Scope: "tool", Type: "string", Applies: "immediate"},
		{Key: "inference.default.provider", Scope: "machine", Type: "enum", Values: lms.CheckerProviders(), Applies: "immediate"},
		{Key: "inference.default.model", Scope: "machine", Type: "string", Applies: "immediate"},
		{Key: "inference.default.effort", Scope: "machine", Type: "string", Applies: "immediate"},
		{Key: "safety.preset", Scope: "machine", Type: "enum", Values: slices.Clone(safetyPresets), Applies: "immediate"},
		{Key: "retention_days", Scope: "machine", Type: "int", Min: devconfig.MinRetentionDays, Max: devconfig.MaxRetentionDays, Unit: "days", Applies: "immediate"},
		{Key: "finops_price_updates", Scope: "machine", Type: "bool", Applies: "immediate", Advanced: true, env: devconfig.EnvFinopsPriceUpdates},
		// Team presence: share this machine's live sessions with
		// teammates through OpenBox. Off by default.
		{Key: "team_presence", Scope: "machine", Type: "bool", Applies: "immediate", env: devconfig.EnvTeamPresence},
		{Key: "team_presence_audience", Scope: "machine", Type: "string", Applies: "immediate"},
	}
	if cat, err := builtin.Catalogue(); err == nil {
		ids := make([]string, 0, len(cat.Checks))
		for _, ch := range cat.Checks {
			ids = append(ids, ch.ID)
		}
		sort.Strings(ids)
		for _, id := range ids {
			keys = append(keys, configKey{Key: "safety.checks." + id, Scope: "machine", Type: "enum",
				Values: []string{settings.Off, settings.Monitor, settings.Enforce}, Applies: "immediate"})
		}
	}
	keys = append(keys,
		configKey{Key: "secret_detection", Scope: "tool", Type: "bool", Applies: "immediate", Advanced: true, env: devconfig.EnvSecretDetection},
		configKey{Key: "finops", Scope: "tool", Type: "bool", Applies: "immediate", Advanced: true, env: devconfig.EnvFinops},
		configKey{Key: "realtime_flush", Scope: "tool", Type: "bool", Applies: "immediate", Advanced: true, env: devconfig.EnvRealtime},
		configKey{Key: "multiplayer", Scope: "tool", Type: "bool", Applies: "immediate", env: devconfig.EnvMultiplayer},
		configKey{Key: "org_constraints", Scope: "tool", Type: "bool", Applies: "immediate", Advanced: true, env: devconfig.EnvOrgConstraints},
		configKey{Key: "approval_hold_ms", Scope: "tool", Type: "int", Max: 3_600_000, Unit: "milliseconds", Applies: "immediate", Advanced: true, env: devconfig.EnvApprovalHold},
		configKey{Key: "mode", Scope: "tool", Type: "enum", Values: []string{devconfig.ModeCloud, devconfig.ModeStandalone}, Applies: "reinit", ReadOnly: true, ChangedBy: "init --standalone or auth", env: devconfig.EnvMode},
		configKey{Key: "backend_url", Scope: "tool", Type: "string", Applies: "reinit", ReadOnly: true, ChangedBy: "auth"},
		configKey{Key: "core_url", Scope: "tool", Type: "string", Applies: "reinit", ReadOnly: true, ChangedBy: "auth"},
		// The organization alias the saved login is for, so a connection made in a terminal is named too.
		configKey{Key: "organization", Scope: "tool", Type: "string", Applies: "reinit", ReadOnly: true, ChangedBy: "auth"},
	)
	return keys
}

func findConfigKey(key string) (configKey, bool) {
	for _, k := range configKeys() {
		if k.Key == key {
			return k, true
		}
	}
	return configKey{}, false
}

func (a *app) runConfig(args []string) int {
	usage := func() int {
		fmt.Fprintln(a.stderr, "usage: openbox config schema --json")
		fmt.Fprintln(a.stderr, "       openbox config get --json [--provider <tool>]")
		fmt.Fprintln(a.stderr, "       openbox config set --json   (stdin: {\"provider\":\"<tool>\",\"changes\":{\"<key>\":<value>}})")
		return exitUsage
	}
	if len(args) == 0 {
		return usage()
	}
	fs := a.newFlagSet("openbox config " + args[0])
	fs.Usage = func() { usage() }
	asJSON := fs.Bool("json", false, "print JSON (required: this verb is for programs)")
	tool := fs.String("provider", "", "one tool ("+strings.Join(provider.Supported(), ", ")+")")
	withOptions := fs.Bool("checker-options", false, "also list the providers and models a checker or the default model can use")
	if _, ok := parseFlags(fs, args[1:]); !ok || fs.NArg() > 0 || !*asJSON {
		return usage()
	}
	switch args[0] {
	case "schema":
		doc := map[string]any{"keys": configKeys()}
		if slices.Contains(provider.Supported(), *tool) {
			cfg, err := lms.LoadInference()
			if err != nil {
				return a.errorf("%v", err)
			}
			doc["models"] = checkerCatalog(context.Background(), cfg.Checker(*tool).Provider, cfg)
		}
		return a.printDocument(doc)
	case "get":
		return a.configGet(*tool, *withOptions)
	case "set":
		return a.configSet()
	}
	return usage()
}

func (a *app) printDocument(v any) int {
	if err := a.printDocumentTo(a.stdout, v); err != nil {
		return a.errorf("%v", err)
	}
	return exitOK
}

func (a *app) printDocumentTo(w io.Writer, v any) error { return machine.Document(w, v) }

// configValue is one resolved setting.
type configValue struct {
	Provider string `json:"provider,omitempty"`
	Key      string `json:"key"`
	Value    any    `json:"value"`
	Source   string `json:"source"`
	ReadOnly bool   `json:"read_only"`
	// Reason names the variable or file that makes a value read-only.
	Reason string `json:"reason,omitempty"`
}

// installedTools are the tools with a dev.json on this machine.
func installedTools() []string {
	var tools []string
	for _, t := range provider.Supported() {
		if p, err := devconfig.DevConfigPathFor(t); err == nil && fileExists(p) {
			tools = append(tools, t)
		}
	}
	return tools
}

func (a *app) configGet(tool string, withOptions bool) int {
	tools := installedTools()
	if tool != "" {
		if !slices.Contains(provider.Supported(), tool) {
			return a.errorf("unknown provider %q", tool)
		}
		tools = []string{tool}
	}
	values := []configValue{}
	for _, t := range tools {
		vs, err := a.toolValues(t)
		if err != nil {
			return a.errorf("%v", err)
		}
		values = append(values, vs...)
	}
	sv, err := safetyValues()
	if err != nil {
		return a.errorf("%v", err)
	}
	values = append(values, sv...)
	cfg, err := lms.LoadInference()
	if err != nil {
		return a.errorf("%v", err)
	}
	values = append(values, defaultValues(cfg)...)
	values = append(values, retentionValue(), finopsPriceUpdatesValue())
	values = append(values, teamPresenceValues()...)
	values = append(values, autonomousJudgingValue())
	ctx := context.Background()
	doc := map[string]any{
		"provider": tool,
		// The app sees its own environment and each tool's settings env
		// block, not the variables a developer exports in a shell.
		"env_visibility":        "app_only",
		"values":                values,
		"models":                nil,
		"inference_destination": "",
	}
	if tool != "" {
		checker := cfg.Checker(tool)
		if checker.Provider != "" {
			doc["models"] = checkerCatalog(ctx, checker.Provider, cfg)
			doc["inference_destination"] = lms.Destination(checker.Provider)
		}
		doc["checker_cross_vendor"] = checker.Provider != "" && checker.Provider != tool
		withOptions = true
	}
	if withOptions {
		saved := []string{cfg.Default.Provider}
		if tool != "" {
			saved = append(saved, cfg.Checker(tool).Provider)
		}
		doc["checker_options"] = checkerOptions(ctx, cfg, saved...)
	}
	return a.printDocument(doc)
}

func (a *app) toolValues(tool string) ([]configValue, error) {
	path, err := devconfig.DevConfigPathFor(tool)
	if err != nil {
		return nil, err
	}
	cfg, loadErr := devconfig.Load(path)
	endpoints, endpointErr := devconfig.ReportEndpoints(cfg)
	settingsEnv := map[string]string{}
	if tool == string(provider.ClaudeCode) {
		settingsEnv = activation.CurrentEnv(claudeSettingsPath(a.homeDir()))
	}
	inference, err := lms.LoadInference()
	if err != nil {
		return nil, err
	}
	var out []configValue
	for _, k := range configKeys() {
		if k.Scope != "tool" {
			continue
		}
		v := configValue{Provider: tool, Key: k.Key, ReadOnly: k.ReadOnly}
		switch k.Key {
		case "inference.provider", "inference.model", "inference.effort":
			pair := inference.Checker(tool)
			if pair.Provider == "" {
				// No checker can be chosen for this tool by default.
				v.Value, v.Source = nil, "unset"
				break
			}
			switch k.Key {
			case "inference.provider":
				v.Value = pair.Provider
				if pair.Provider == tool {
					v.Value = checkerSame
				}
			case "inference.model":
				v.Value = pair.Model
			default:
				v.Value = pair.Effort
			}
			v.Source = "default"
			if _, ok := inference.Agents[tool]; ok {
				v.Source = "user"
			}
		case "local_constraints.enabled", "local_constraints.action":
			pol, err := devconfig.ResolveLocalConstraintsPolicyFor(tool)
			if err != nil {
				return nil, err
			}
			v.Source = "default"
			if loadErr == nil && cfg.LocalConstraints != nil {
				v.Source = "user"
			}
			if k.Key == "local_constraints.enabled" {
				v.Value = pol.Enabled
			} else {
				v.Value = pol.Action
			}
		case "approval_hold_ms":
			v.Value, v.Source = cfg.ApprovalHoldMS, "default"
			if cfg.ApprovalHoldMS != 0 {
				v.Source = "user"
			}
		case "mode":
			v.Value, v.Source = firstNonEmptyStr(cfg.Mode, devconfig.ModeCloud), "user"
			// A managed lock wins over dev.json and `init --standalone`, so the
			// mode it fixes is the one reported, with the lock as its source.
			if locked, ok := devconfig.ManagedModeLock(); ok {
				v.Value, v.Source = locked, string(devconfig.SourceManaged)
			}
		case "backend_url", "core_url":
			switch {
			case loadErr != nil:
				v.Source, v.Reason = "invalid", "cannot read the tool configuration"
			case endpointErr != nil:
				v.Source, v.Reason = "invalid", endpointErr.Error()
			case k.Key == "core_url":
				v.Value, v.Source = endpoints.Core, string(endpoints.CoreSource)
				if endpoints.CoreSource == devconfig.SourceEnv {
					v.Reason = devconfig.EnvBaseURL
				}
			default:
				v.Value, v.Source = endpoints.Backend, string(endpoints.BackendSource)
				if endpoints.BackendSource == devconfig.SourceEnv {
					v.Reason = devconfig.EnvBackendURL
				}
			}
		case "organization":
			alias, _, err := devconfig.ResolveOrganizationWithSource()
			switch {
			case err != nil:
				v.Source, v.Reason = "invalid", err.Error()
			case alias == "":
				v.Value, v.Source = nil, "unset"
			case !devconfig.RequireEnrollment && strings.TrimSpace(os.Getenv(devconfig.EnvOrganization)) != "":
				v.Value, v.Source, v.Reason = alias, "env", devconfig.EnvOrganization
			default:
				v.Value, v.Source = alias, "user"
			}
		default:
			b, src, ok := devconfig.ResolveBoolAtWithSource(path, k.Key)
			if !ok {
				return nil, fmt.Errorf("config: no resolver for %s", k.Key)
			}
			v.Value, v.Source = b, string(src)
		}
		if k.env != "" {
			if raw, set := os.LookupEnv(k.env); set && v.Source != string(devconfig.SourceManaged) {
				v.Source, v.Reason = "env", k.env
				if k.Type == "bool" {
					v.Value = devconfig.IsTruthy(raw)
				}
			} else if raw, set := settingsEnv[k.env]; set && v.Source != string(devconfig.SourceManaged) {
				v.Source, v.Reason = "env", k.env+" (Claude Code settings env)"
				if k.Type == "bool" {
					v.Value = devconfig.IsTruthy(raw)
				}
			}
		}
		switch v.Source {
		case "env":
			v.ReadOnly = true
		case string(devconfig.SourceManaged):
			v.ReadOnly, v.Reason = true, devconfig.ManagedConfigPath()
		}
		out = append(out, v)
	}
	return out, nil
}

// safetySourceForConfig maps the safety resolver's sources onto the names
// config get uses everywhere.
func safetySourceForConfig(src string) (source string, readOnly bool, reason string) {
	switch src {
	case settings.SourceFile:
		return "user", false, ""
	case settings.SourceEnv:
		return "env", true, "OPENBOX_SAFETY_*"
	case settings.SourceManaged:
		return "managed", true, devconfig.ManagedConfigPath()
	case settings.SourceServerLock:
		return "managed", true, "your OpenBox organisation"
	case settings.SourceMeasured:
		return "measured", false, "moved by your own answers; openbox safety set pins it"
	case "":
		return "default", false, ""
	}
	return src, false, ""
}

func safetyValues() ([]configValue, error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	s, err := settings.Resolve(store.Dir(home))
	if err != nil {
		return nil, err
	}
	src, ro, reason := safetySourceForConfig(s.PresetSource)
	out := []configValue{
		{Key: "safety.preset", Value: s.Preset, Source: src, ReadOnly: ro, Reason: reason},
	}
	for _, k := range configKeys() {
		id, ok := strings.CutPrefix(k.Key, "safety.checks.")
		if !ok {
			continue
		}
		src, ro, reason := safetySourceForConfig(s.CheckSources[id])
		if k.ReadOnly {
			ro, reason = true, k.ChangedBy
		}
		out = append(out, configValue{Key: k.Key, Value: s.Mode(id), Source: src, ReadOnly: ro, Reason: reason})
	}
	return out, nil
}

// retentionValue reports the machine-wide retention. A damaged file is shown
// as the default the stores fall back to, with source "invalid" and the
// reason, so the app can still offer the save that replaces it.
func retentionValue() configValue {
	days, set, err := devconfig.LoadRetentionDays()
	switch {
	case err != nil:
		return configValue{Key: "retention_days", Value: days, Source: "invalid", Reason: err.Error()}
	case set:
		return configValue{Key: "retention_days", Value: days, Source: "user"}
	}
	return configValue{Key: "retention_days", Value: days, Source: "default"}
}

// finopsPriceUpdatesValue reports whether FinOps downloads the public LLM
// price list, like retentionValue does for its own file.
func finopsPriceUpdatesValue() configValue {
	on, source, err := devconfig.FinopsPriceUpdates()
	if err != nil {
		return configValue{Key: "finops_price_updates", Value: on, Source: "invalid", Reason: err.Error()}
	}
	v := configValue{Key: "finops_price_updates", Value: on, Source: source}
	if source == "env" {
		v.Reason = devconfig.EnvFinopsPriceUpdates
	}
	return v
}

// teamPresenceValues report team presence and its audience, from their
// machine-wide file.
func teamPresenceValues() []configValue {
	on, source, err := devconfig.TeamPresence()
	v := configValue{Key: "team_presence", Value: on, Source: source}
	switch {
	case err != nil:
		v.Source, v.Reason = "invalid", err.Error()
	case source == "env":
		v.Reason = devconfig.EnvTeamPresence
	}
	aud, asrc, err := devconfig.TeamPresenceAudience()
	a := configValue{Key: "team_presence_audience", Value: aud, Source: asrc}
	if err != nil {
		a.Source, a.Reason = "invalid", err.Error()
	}
	return []configValue{v, a}
}

func autonomousJudgingValue() configValue {
	home, err := devconfig.Home()
	if err != nil {
		return configValue{Key: devconfig.KeyAutonomousJudging, Value: false, Source: "invalid", Reason: err.Error()}
	}
	enabled, source, locked, err := settings.ResolveAutonomousJudging(store.Dir(home))
	v := configValue{Key: devconfig.KeyAutonomousJudging, Value: enabled, Source: source, ReadOnly: locked}
	if locked {
		v.Reason = devconfig.ManagedConfigPath()
	}
	if err != nil {
		v.Reason = err.Error()
	}
	return v
}

// configChangeRequest is config set's stdin.
type configChangeRequest struct {
	Provider        string                     `json:"provider"`
	Changes         map[string]json.RawMessage `json:"changes"`
	VerifyInference bool                       `json:"verify_inference,omitempty"`
}

// inferenceChange is the part of one pair a request names.
type inferenceChange struct{ provider, model, effort string }

func (c inferenceChange) changed() bool { return c.provider != "" || c.model != "" || c.effort != "" }

// merge fills what the request left out from the saved pair; a change of
// provider starts from that provider's built-in pair, so a saved pair is
// never one its provider does not list.
func (c inferenceChange) merge(saved lms.Selection) lms.Selection {
	out := saved
	if c.provider != "" && c.provider != saved.Provider {
		out = lms.BuiltinPair(c.provider)
	}
	if c.model != "" {
		out.Model = c.model
	}
	if c.effort != "" {
		out.Effort = c.effort
	}
	out.Reason = ""
	return out
}

func validateInferencePair(pair lms.Selection, cfg lms.InferenceConfig) error {
	if !lms.IsCheckerProvider(pair.Provider) {
		return fmt.Errorf("OpenBox can't run its checks through %s; choose one of %s", pair.Provider, strings.Join(lms.CheckerProviders(), ", "))
	}
	for _, option := range inferenceCatalog(context.Background(), pair.Provider, cfg) {
		if option.Model == pair.Model {
			if slices.Contains(option.Efforts, pair.Effort) {
				return nil
			}
			return fmt.Errorf("%s does not support %s reasoning effort for %s", pair.Provider, pair.Effort, pair.Model)
		}
	}
	return fmt.Errorf("%s does not list the model %s", pair.Provider, pair.Model)
}

// configLockPath is the advisory lock every config writer takes for its
// read-modify-write.
func configLockPath() (string, error) {
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(home, ".config.lock"), nil
}

func (a *app) configSet() int {
	mw := machine.NewWriter(a.stdout)
	fail := func(code, msg string, exit int) int {
		fmt.Fprintf(a.stderr, "error: %s\n", msg)
		_ = mw.Error(code, msg, nil)
		return exit
	}
	if err := agentSessionRefusal(a.getenv); err != nil {
		return fail("governed_session", "`openbox config set`: "+err.Error(), exitError)
	}
	var req configChangeRequest
	raw, err := io.ReadAll(io.LimitReader(a.stdin, maxMachineInput+1))
	if err != nil || len(raw) > maxMachineInput {
		return fail("bad_input", "could not read the change request on stdin", exitUsage)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || len(req.Changes) == 0 {
		return fail("bad_input", "stdin must be one object {\"provider\",\"changes\"} with at least one change", exitUsage)
	}

	var changes []configChange
	needsTool := false
	for name, rawVal := range req.Changes {
		if name == "inference.default_provider" {
			return fail("invalid_change", "inference.default_provider was replaced by inference.default.provider, inference.default.model and inference.default.effort", exitUsage)
		}
		k, ok := findConfigKey(name)
		if !ok {
			return fail("invalid_change", fmt.Sprintf("unknown setting %q", name), exitUsage)
		}
		if k.ReadOnly {
			return fail("invalid_change", fmt.Sprintf("%s is read-only here; it changes through %s", name, k.ChangedBy), exitUsage)
		}
		v, err := parseConfigValue(k, rawVal)
		if err != nil {
			return fail("invalid_change", fmt.Sprintf("%s: %v", name, err), exitUsage)
		}
		needsTool = needsTool || k.Scope == "tool"
		changes = append(changes, configChange{k, v})
	}
	// The preset goes first: setting it clears per-check overrides, so a
	// check changed in the same request must land after it.
	sort.Slice(changes, func(i, j int) bool {
		if pi, pj := changes[i].key.Key == "safety.preset", changes[j].key.Key == "safety.preset"; pi != pj {
			return pi
		}
		return changes[i].key.Key < changes[j].key.Key
	})
	if needsTool && !slices.Contains(provider.Supported(), req.Provider) {
		return fail("invalid_change", fmt.Sprintf("a per-tool setting needs \"provider\" (one of %s)", strings.Join(provider.Supported(), ", ")), exitUsage)
	}
	// Refuse a value the environment or a managed file would override: it
	// would be written and never take effect.
	current := map[string]configValue{}
	if needsTool {
		vs, err := a.toolValues(req.Provider)
		if err != nil {
			return fail("invalid_config", err.Error(), exitError)
		}
		for _, v := range vs {
			current[v.Key] = v
		}
	}
	if sv, err := safetyValues(); err == nil {
		for _, v := range sv {
			current[v.Key] = v
		}
	}
	current[devconfig.KeyAutonomousJudging] = autonomousJudgingValue()
	for _, c := range changes {
		if cur, ok := current[c.key.Key]; ok && cur.ReadOnly {
			return fail("invalid_change", fmt.Sprintf("%s is set by %s and cannot be changed here", c.key.Key, cur.Reason), exitUsage)
		}
	}

	// One confirmation for every change in the request that loosens
	// protection, before anything is written. A value that lowers protection
	// counts only sealed, in settings.json and dev.json alike, so the
	// confirmation is the one that seals them (on Windows the consent window
	// that signs them; a no there is not_confirmed below). A loosening that
	// seals nothing (a value no lower than the default) is confirmed here.
	var safetyWeaker, devWeaker []string
	pre, ce := planConfigWrite(req.Provider, changes)
	if ce != nil {
		return fail(ce.code, ce.message, ce.exit)
	}
	if pre.safetyNext != nil {
		safetyWeaker = safetyWeakening(pre.safetyDir, *pre.safetyNext, pre.safetyKeys)
	}
	for _, c := range changes {
		if cur, ok := current[c.key.Key]; ok && toolChangeWeakens(c.key.Key, cur.Value, c.value) {
			devWeaker = append(devWeaker, fmt.Sprintf("%s: %v to %v", c.key.Key, cur.Value, c.value))
		}
	}
	// confirmLasting and confirmLastingRecords are called directly, not
	// through confirmDeveloperLasting, so a refusal keeps its stable code in
	// this verb's own machine stream.
	if weaker := append(safetyWeaker, devWeaker...); len(weaker) > 0 || len(weakening.NewPlan(pre.autonomousItems).NeedsConfirmation()) > 0 {
		if len(weakening.NewPlan(pre.autonomousItems).NeedsConfirmation()) > 0 {
			weaker = append(weaker, "Allow the configured model to authorize actions flagged by local goal or session rules")
		}
		reason := weakeningReason("lower OpenBox's protection", weaker)
		if len(weakening.NewPlan(pre.items()).NeedsConfirmation()) > 0 {
			e, release := confirmLastingRecords(a.stderr, "openbox config set", reason)
			if e != nil {
				return fail(e.code, e.message, e.exit)
			}
			defer release()
		} else {
			if e := confirmLasting(a.stderr, "openbox config set", reason); e != nil {
				return fail(e.code, e.message, e.exit)
			}
			defer confirmedCommand()()
		}
	}

	var checker, def inferenceChange
	for _, c := range changes {
		v, _ := c.value.(string)
		switch c.key.Key {
		case "inference.provider":
			checker.provider = v
			if v == checkerSame {
				checker.provider = req.Provider
			}
		case "inference.model":
			checker.model = v
		case "inference.effort":
			checker.effort = v
		case "inference.default.provider":
			def.provider = v
		case "inference.default.model":
			def.model = v
		case "inference.default.effort":
			def.effort = v
		}
	}
	if def.changed() && def.provider == "" {
		saved, err := lms.LoadInference()
		if err != nil {
			return fail("invalid_config", err.Error(), exitError)
		}
		if saved.Default.Provider == "" {
			return fail("invalid_change", "No default model is saved yet; set inference.default.provider with it.", exitUsage)
		}
	}
	checkDefault := func(cfg *lms.InferenceConfig, validate bool) (code, msg string) {
		if def.changed() {
			pair := def.merge(cfg.Default)
			if validate {
				if err := validateInferencePair(pair, *cfg); err != nil {
					return "invalid_change", "default model: " + err.Error()
				}
			}
			cfg.Default = pair
		}
		return "", ""
	}
	// planInference merges each changed pair over the saved one.
	planInference := func(cfg *lms.InferenceConfig, validate bool) (code, msg string) {
		if checker.changed() {
			if checker.provider == req.Provider && checker.model == "" && checker.effort == "" {
				// "Same as the tool" alone clears the choice, so the tool
				// follows its own built-in pair again.
				if lms.BuiltinPair(req.Provider).Provider == "" {
					return "invalid_change", fmt.Sprintf("OpenBox can't run its checks through %s; choose one of %s", req.Provider, strings.Join(lms.CheckerProviders(), ", "))
				}
				delete(cfg.Agents, req.Provider)
				return checkDefault(cfg, validate)
			}
			pair := checker.merge(cfg.Checker(req.Provider))
			if validate {
				if err := validateInferencePair(pair, *cfg); err != nil {
					return "invalid_change", err.Error()
				}
			}
			if cfg.Agents == nil {
				cfg.Agents = map[string]lms.Selection{}
			}
			cfg.Agents[req.Provider] = pair
		}
		return checkDefault(cfg, validate)
	}
	// verified holds what verify_inference checked, so the save under the
	// lock writes exactly that or nothing.
	var verified lms.InferenceConfig
	if req.VerifyInference {
		// Desktop sends the entire displayed pair, even when only effort changed.
		// Check it before taking the write lock or applying any part of the save.
		for _, ch := range []inferenceChange{checker, def} {
			if ch.changed() && (ch.model == "" || ch.effort == "") {
				return fail("bad_input", "Availability verification requires both a model and a reasoning effort.", exitUsage)
			}
		}
		cfg, err := lms.LoadInference()
		if err != nil {
			return fail("invalid_config", err.Error(), exitError)
		}
		if code, msg := planInference(&cfg, true); code != "" {
			return fail(code, msg, exitUsage)
		}
		verified = cfg
		var pairs []lms.Selection
		if checker.changed() {
			pairs = append(pairs, cfg.Agents[req.Provider])
		}
		if def.changed() && (len(pairs) == 0 || pairs[0] != cfg.Default) {
			pairs = append(pairs, cfg.Default)
		}
		for _, pair := range pairs {
			if err := lms.CheckSelection(context.Background(), pair); err != nil {
				if lms.IsManagedClaudePolicy(err) {
					return fail("inference_unverified", managedClaudeModelMessage(pair.Model), exitError)
				}
				return fail("inference_unverified", fmt.Sprintf("Couldn’t verify %s with %s reasoning effort (%v).", pair.Model, pair.Effort, err), exitError)
			}
		}
	}

	lockPath, err := configLockPath()
	if err != nil {
		return fail("invalid_config", err.Error(), exitError)
	}
	fl := flock.New(lockPath)
	if err := fl.Lock(); err != nil {
		return fail("locked", fmt.Sprintf("could not lock %s: %v", lockPath, err), exitError)
	}
	defer fl.Unlock()

	cfg, err := lms.LoadInference()
	if err != nil {
		return fail("invalid_config", err.Error(), exitError)
	}
	// Validated again against the file as it is under the lock.
	if code, msg := planInference(&cfg, true); code != "" {
		return fail(code, msg, exitUsage)
	}
	if req.VerifyInference && (checker.changed() && cfg.Agents[req.Provider] != verified.Agents[req.Provider] || def.changed() && cfg.Default != verified.Default) {
		return fail("conflict", "Inference settings changed while the model was being checked. Nothing was saved; review and save again.", exitError)
	}
	// Planned again under the lock, then sealed once: the safety values and
	// the dev.json values that lower protection in one confirmation (one
	// consent window on Windows), where a no writes nothing. Every key the
	// request moves advances its seal generation, so a copy of an earlier
	// file no longer counts.
	cw, ce := planConfigWrite(req.Provider, changes)
	if ce != nil {
		return fail(ce.code, ce.message, ce.exit)
	}
	items := cw.items()
	seals, err := weakening.NewPlan(items).Execute("")
	if err != nil {
		var e *machineInputError
		if errors.As(declinedRecords("openbox config set", err), &e) {
			return fail(e.code, e.message, e.exit)
		}
		return fail("write_failed", err.Error(), exitError)
	}
	if cw.safetyNext != nil {
		if err := settings.SaveSealed(cw.safetyDir, *cw.safetyNext, cw.safetyItems, seals); err != nil {
			return fail("write_failed", err.Error(), exitError)
		}
	}
	if cw.autonomousPath != "" {
		u := cw.autonomousUpdate
		u.Seals = devconfig.SealsUpdate(cw.autonomousPath, cw.autonomousItems, seals)
		if err := devconfig.WriteConfig(cw.autonomousPath, u); err != nil {
			return fail("write_failed", err.Error(), exitError)
		}
	}
	if cw.touched {
		u := cw.update
		u.Seals = devconfig.SealsUpdate(cw.devPath, cw.devItems, seals)
		if err := devconfig.WriteConfig(cw.devPath, u); err != nil {
			return fail("write_failed", err.Error(), exitError)
		}
	}

	for _, c := range changes {
		if c.key.Key == "retention_days" {
			if err := devconfig.SetRetentionDays(c.value.(int)); err != nil {
				return fail("write_failed", err.Error(), exitError)
			}
		}
		if c.key.Key == "finops_price_updates" {
			if err := devconfig.SetFinopsPriceUpdates(c.value.(bool)); err != nil {
				return fail("write_failed", err.Error(), exitError)
			}
		}
		if c.key.Key == "team_presence" {
			if err := devconfig.SetTeamPresence(c.value.(bool)); err != nil {
				return fail("write_failed", err.Error(), exitError)
			}
		}
		if c.key.Key == "team_presence_audience" {
			if err := devconfig.SetTeamPresenceAudience(c.value.(string)); err != nil {
				return fail("write_failed", err.Error(), exitError)
			}
		}
	}
	if checker.changed() || def.changed() {
		if err := lms.SaveInference(cfg); err != nil {
			return fail("write_failed", err.Error(), exitError)
		}
	}
	results := make([]map[string]any, 0, len(changes))
	for _, c := range changes {
		results = append(results, map[string]any{
			"key": c.key.Key, "value": c.value, "applies": c.key.Applies,
			"codex_retrust": req.Provider == string(provider.Codex) && c.key.Applies == "reinit",
		})
	}
	if slices.ContainsFunc(changes, func(c configChange) bool { return c.key.Key == "content_capture" && c.value == false }) &&
		slices.Contains(cloudToolsWithoutCapture(), req.Provider) {
		fmt.Fprintln(a.stderr, "openbox config set: warning: "+captureOffWarning)
	}
	if err := mw.Result(true, map[string]any{"provider": req.Provider, "changes": results}); err != nil {
		return a.errorf("%v", err)
	}
	return exitOK
}

func parseConfigValue(k configKey, raw json.RawMessage) (any, error) {
	switch k.Type {
	case "string":
		if k.Key == "team_presence_audience" {
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return nil, errors.New("want org or group:<id>[,group:<id>...]")
			}
			if _, err := devconfig.ParseTeamPresenceAudience(s); err != nil {
				return nil, err
			}
			return strings.TrimSpace(s), nil
		}
		var s string
		if json.Unmarshal(raw, &s) != nil || s == "" || len(s) > 128 {
			return nil, errors.New("expected a nonempty model or effort")
		}
		return s, nil
	case "bool":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, errors.New("want true or false")
		}
		return b, nil
	case "int":
		var n int
		if err := json.Unmarshal(raw, &n); err != nil || n < k.Min || n > k.Max {
			return nil, fmt.Errorf("want a whole number of %s, %d to %d", k.Unit, k.Min, k.Max)
		}
		return n, nil
	case "enum":
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || !slices.Contains(k.Values, s) {
			return nil, fmt.Errorf("want one of %s", strings.Join(k.Values, ", "))
		}
		return s, nil
	}
	return nil, fmt.Errorf("cannot set a %s value", k.Type)
}

// applyToUpdate sets one per-tool change on u. local_constraints is written
// as a whole object, so a change to one field starts from the loaded one.
func applyToUpdate(u *devconfig.Update, loaded *devconfig.DevConfig, key string, v any) {
	b, _ := v.(bool)
	bp := &b
	switch key {
	case "content_capture":
		u.ContentCapture = bp
	case "findings":
		u.Findings = bp
	case "telemetry":
		u.Telemetry = bp
	case "secret_detection":
		u.SecretDetection = bp
	case "finops":
		u.Finops = bp
	case "realtime_flush":
		u.RealtimeFlush = bp
	case "multiplayer":
		u.Multiplayer = bp
	case "org_constraints":
		u.OrgConstraints = bp
	case "approval_hold_ms":
		n := v.(int)
		u.ApprovalHoldMS = &n
	case "local_constraints.enabled", "local_constraints.action", devconfig.KeyAutonomousJudging:
		if u.LocalConstraints == nil {
			lc := devconfig.LocalConstraintsConfig{}
			if loaded.LocalConstraints != nil {
				lc = *loaded.LocalConstraints
			}
			u.LocalConstraints = &lc
		}
		switch key {
		case "local_constraints.enabled":
			u.LocalConstraints.Enabled = bp
		case "local_constraints.action":
			u.LocalConstraints.Action = v.(string)
		case devconfig.KeyAutonomousJudging:
			u.LocalConstraints.UnifiedJudging = bp
		}
	}
}

// configWrite is what a `config set` request writes: settings.json as the
// safety changes leave it, applied in order as `openbox safety preset|set`
// would (the preset first, which clears per-check modes), and the tool's
// dev.json update, each with the keys its seals move.
type configWrite struct {
	safetyNext  *settings.File
	safetyDir   string
	safetyKeys  []string
	safetyItems []weakening.Item

	touched  bool
	devPath  string
	update   devconfig.Update
	devItems []weakening.Item

	autonomousPath   string
	autonomousUpdate devconfig.Update
	autonomousItems  []weakening.Item
}

func (w configWrite) items() []weakening.Item {
	return slices.Concat(w.safetyItems, w.devItems, w.autonomousItems)
}

// planConfigWrite plans the request's settings.json and dev.json writes.
func planConfigWrite(tool string, changes []configChange) (configWrite, *machineInputError) {
	bad := func(code string, err error) (configWrite, *machineInputError) {
		return configWrite{}, &machineInputError{code: code, message: err.Error(), exit: exitError}
	}
	var w configWrite
	next, dir, keys, err := plannedSafetyFile(changes)
	if err != nil {
		return bad("invalid_config", err)
	}
	if next != nil {
		w.safetyNext, w.safetyDir, w.safetyKeys = next, dir, keys
		if w.safetyItems, err = settings.PlanItems(dir, *next, keys); err != nil {
			return bad("invalid_config", err)
		}
	}
	var loaded devconfig.DevConfig
	var sealKeys []string
	for _, c := range changes {
		if c.key.Key == devconfig.KeyAutonomousJudging {
			if v := autonomousJudgingValue(); v.ReadOnly {
				return bad("invalid_change", fmt.Errorf("%s is managed and cannot be changed here", c.key.Key))
			}
			path, err := devconfig.AutonomousJudgingPath()
			if err != nil {
				return bad("invalid_config", err)
			}
			account, err := devconfig.Load(path)
			if err != nil {
				return bad("invalid_config", err)
			}
			w.autonomousPath = path
			applyToUpdate(&w.autonomousUpdate, &account, c.key.Key, c.value)
			w.autonomousItems = devconfig.SealItems(path, account, w.autonomousUpdate.Apply(account), []string{devconfig.KeyUnifiedJudging})
			continue
		}
		if strings.HasPrefix(c.key.Key, "inference.") || c.key.Key == "retention_days" || c.key.Key == "finops_price_updates" ||
			c.key.Scope == "machine" {
			continue
		}
		if !w.touched {
			w.touched = true
			if w.devPath, err = devconfig.DevConfigWritePathFor(tool); err != nil {
				return bad("invalid_config", err)
			}
			if !fileExists(w.devPath) {
				return bad("not_installed", fmt.Errorf("%s is not set up on this machine; run init first", tool))
			}
			if loaded, err = devconfig.Load(w.devPath); err != nil {
				return bad("invalid_config", fmt.Errorf("%v; fix or remove the file, then retry. Nothing was written", err))
			}
		}
		applyToUpdate(&w.update, &loaded, c.key.Key, c.value)
		if slices.Contains(devconfig.SealedKeys, c.key.Key) {
			sealKeys = append(sealKeys, c.key.Key)
		}
	}
	if w.touched {
		w.devItems = devconfig.SealItems(w.devPath, loaded, w.update.Apply(loaded), sealKeys)
	}
	return w, nil
}

// configChange is one requested change and its parsed value.
type configChange struct {
	key   configKey
	value any
}

// plannedSafetyFile is settings.json as the safety changes would leave it,
// applied in order (the preset first, which clears per-check modes), the safety
// directory and the settings keys the changes set; nil when the request
// changes no safety key.
func plannedSafetyFile(changes []configChange) (*settings.File, string, []string, error) {
	var safety []configChange
	for _, c := range changes {
		if strings.HasPrefix(c.key.Key, "safety.") {
			safety = append(safety, c)
		}
	}
	if len(safety) == 0 {
		return nil, "", nil, nil
	}
	home, err := devconfig.Home()
	if err != nil {
		return nil, "", nil, err
	}
	dir := store.Dir(home)
	f, err := safetyLoadForWrite(dir)
	if err != nil {
		return nil, "", nil, err
	}
	var keys []string
	for _, c := range safety {
		v, _ := c.value.(string)
		if c.key.Key == "safety.preset" {
			f.Preset, f.Checks = v, nil
			keys = append(keys, settings.KeyPreset)
			continue
		}
		if f.Checks == nil {
			f.Checks = map[string]string{}
		}
		id := strings.TrimPrefix(c.key.Key, "safety.checks.")
		f.Checks[id] = v
		keys = append(keys, settings.CheckKey(id))
	}
	return &f, dir, keys, nil
}

// toolChangeWeakens reports a per-tool change that turns a protection off:
// local rule checks off or from blocking to notifying, local secret
// detection off, organization rules off.
func toolChangeWeakens(key string, cur, next any) bool {
	switch key {
	case "local_constraints.enabled", "secret_detection", "org_constraints":
		was, _ := cur.(bool)
		now, _ := next.(bool)
		return was && !now
	case "local_constraints.action":
		return cur == devconfig.LocalActionBlock && next == devconfig.LocalActionNotify
	}
	return false
}

// managedClaudeModelMessage is the refusal of a Claude model as OpenBox's own
// model while Claude Code's administrator-managed settings carry something
// OpenBox's isolated checks cannot switch off: hooks, MCP servers, helpers or
// environment that are not OpenBox's, or OpenBox's hooks at an engine that is
// not this build (they stand down in the checker only when it is).
func managedClaudeModelMessage(model string) string {
	return fmt.Sprintf("OpenBox can’t use %s for its own checks: Claude Code’s administrator-managed settings carry hooks, "+
		"MCP servers or credentials other than OpenBox’s, or OpenBox’s administrator-owned engine is from another build. "+
		"Finish OpenBox’s administrator step, or choose a Codex or Muse model.", model)
}
