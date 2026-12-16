package hookflow

import (
	"context"
	"log"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Cloud-mode delivery of the safety gate's findings and posture. Standalone
// never calls these: its findings stay in the local journal.

// safetyEventPrefix keeps each provider's SafetyFinding event ids apart.
var safetyEventPrefix = map[string]string{"claude-code": "cc-safety-", "codex": "cx-safety-", "muse": "mus-safety-"}

// SafetyDelivery returns the drain coordinates for this hook, or nil in
// standalone or when the session cannot be keyed.
func SafetyDelivery(provider, sessionRef, did, runID string, generation int) *store.Delivery {
	if devconfig.Standalone() || !store.ValidSessionRef(sessionRef) {
		return nil
	}
	base, _ := devconfig.ResolveCoordinates()
	return &store.Delivery{Origin: store.OriginFor(provider, base, did), RunID: runID, Generation: generation}
}

// DrainSafetyFindings moves the session's undelivered findings (the hook's,
// the scanner's and the proxy's) into the
// durable spool as SafetyFinding events. The journal cursor advances only
// once an event is spooled, so a retry keeps its timestamp, id and run.
func DrainSafetyFindings(engine *Engine, logger *log.Logger, nudge func(), provider, sessionRef, did string, d *store.Delivery) {
	if d == nil || engine == nil {
		return
	}
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	prefix := safetyEventPrefix[provider]
	n, _, err := store.DrainHook(store.Dir(home), sessionRef, d.Origin, func(r store.Record) error {
		id, _ := r.Safety["finding_id"].(string) // required by Record.Validate
		tool, _ := r.Safety["tool"].(string)
		if tool == "" {
			tool = provider
		}
		kind := client.ToolShell
		switch check.KindOf(tool) {
		case check.KindFile, check.KindFileWrite:
			kind = client.ToolFile
		case check.KindMCP:
			kind = client.ToolMCP
		}
		// A scanner or proxy finding carries no run of its own: it belongs
		// to the run of the hook that drains it.
		runID, gen := r.RunID, r.RunGeneration
		if runID == "" {
			runID, gen = d.RunID, d.Generation
		}
		return engine.Record(client.DevEvent{SchemaVersion: client.SchemaVersion, EventID: prefix + id,
			EventType: client.EventSafetyFinding, SessionID: sessionRef, DeveloperDID: did,
			RunID: runID, RunGeneration: gen, Timestamp: r.TS.UTC().Format(time.RFC3339Nano),
			Tool: client.Tool{Name: tool, Kind: kind}, Metadata: map[string]any{"openbox_safety": r.Safety}})
	})
	if err != nil {
		logger.Printf("safety: finding delivery: %v", err)
	}
	if n > 0 && nudge != nil {
		nudge()
	}
}

// postureChecks are the checks core's closed set (api/dev-event.schema.json)
// names. The organization block list's mode goes out as the ATR families'
// (atr_modes); the other checks stay on the device.
var postureChecks = map[string]bool{"secret_in_prompt": true, "secret_in_tool_call": true, "secret_in_tool_result": true, "personal_data": true}

// SafetyPosture is the session-start openbox_safety_posture: the resolved
// preset, where on/off came from, the settings file state, every evaluated
// check's mode and every ATR family's, the block list the device enforces,
// the scanner and transport states, and the age of the signed bundle.
// Keys stay inside core's closed set;
// nil when the settings cannot be resolved.
func SafetyPosture(logger *log.Logger) map[string]any {
	home, err := devconfig.Home()
	if err != nil {
		return nil
	}
	dir := store.Dir(home)
	s, err := settings.Resolve(dir)
	if err != nil {
		logger.Printf("safety: posture: %v", err)
		return nil
	}
	cat, err := builtin.Catalogue()
	if err != nil {
		return nil
	}
	checks := map[string]any{}
	for id, mode := range s.Checks {
		if !postureChecks[id] {
			continue
		}
		if !s.Enabled {
			mode = settings.Off
		}
		checks[id] = mode
	}
	posture := map[string]any{"preset": s.Preset, "checks": checks, "corpus_version": "builtin-" + strconv.Itoa(cat.Version)}
	if v := postureSource[s.EnabledSource]; v != "" {
		posture["enabled_source"] = v
	}
	if v := postureFileState[s.FileState]; v != "" {
		posture["settings"] = v
	}

	// ATR families: the block list's mode (its signed rules enforce, the
	// rest of each family is watched by the scanner).
	family := settings.Off
	if s.Enabled {
		family = s.Mode(builtin.CheckOrgBlockList)
	}
	atrModes := map[string]any{}
	for _, c := range scanner.Categories {
		atrModes[c] = family
	}
	posture["atr_modes"] = atrModes
	// block_list_version names the team list only while the device enforces
	// it: the family enforces and at least one of its rules compiled into the
	// gate. An absent value means it does not.
	if family == settings.Enforce {
		if version, enforced := enforcedTeamBlockList(logger); enforced > 0 {
			posture["block_list_version"] = strconv.FormatInt(version, 10)
		}
	}

	posture["scanner"] = "not_installed"
	if st, state := scannerState(dir); state != "" {
		posture["scanner"] = state
		if state == "reachable" {
			if st.CorpusVersion != "" {
				posture["scanner_corpus_version"] = truncateRunes(st.CorpusVersion, 32)
			}
			if st.DroppedTotal >= 0 {
				posture["scanner_dropped_total"] = st.DroppedTotal
			}
		}
	}
	transport := transportPresent()
	posture["transport"] = map[bool]string{true: "present", false: "absent"}[transport]
	posture["coverage"] = map[string]any{
		"ai_requests": map[bool]string{true: "covered", false: "partial"}[transport],
	}
	if inv, err := inventory.Load(dir); err != nil {
		logger.Printf("safety: posture: inventory: %v", err)
	} else {
		c := inv.Count()
		posture["inventory"] = map[string]any{"servers": c.Servers, "tools": c.Tools, "skills": c.Skills}
	}

	b := bundlePosture()
	posture["signing_pin"] = map[bool]string{true: "present", false: "absent"}[b.Pinned]
	switch b.State {
	case "fresh", "stale":
		posture["bundle"] = b.State
		posture["bundle_age_seconds"] = int64(b.Age / time.Second)
	default:
		posture["bundle"] = "missing"
	}
	return posture
}

// scannerStatusWait bounds the posture's scanner status call.
const scannerStatusWait = 200 * time.Millisecond

// scannerState is the resident scanner's status and its posture state:
// "not_installed" when its socket does not exist, "unreachable" when it
// does not answer, "reachable" otherwise.
var scannerState = func(dir string) (scanner.Status, string) {
	sock := store.SocketPath(dir)
	if _, err := os.Stat(sock); err != nil {
		return scanner.Status{}, "not_installed"
	}
	ctx, cancel := context.WithTimeout(context.Background(), scannerStatusWait)
	defer cancel()
	c := &scanner.Client{Socket: sock, AckWait: scannerStatusWait}
	st, err := c.Status(ctx)
	if err != nil {
		return scanner.Status{}, "unreachable"
	}
	return st, "reachable"
}

// transportPresent reports whether the transport lane is activated on this
// machine: the system PAC points at the relay (a committed record), or an
// install from before the PAC-only rule still routes a tool by its env block.
var transportPresent = func() bool {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	if entry, err := activation.LoadSystemEntry(userHome); err == nil && entry != nil && !entry.Pending {
		return true
	}
	return slices.Contains(activation.ActiveLanes(userHome), activation.LaneTransport)
}

// postureSource folds the resolver's sources onto the dev-event schema's
// closed enabled_source set: who decided, the administrator, the developer
// or nobody.
var postureSource = map[string]string{
	settings.SourceManaged: "managed", settings.SourceManagedDefault: "managed", settings.SourceServerLock: "managed",
	settings.SourceFile: "file", settings.SourceEnv: "file",
	settings.SourceDefault: "default",
}

// postureFileState folds the settings file state onto the schema's closed
// set: an unreadable file is present.
var postureFileState = map[string]string{
	settings.FilePresent: "present", settings.FileUnreadable: "present", settings.FileMissing: "missing",
}

// SafetyEnabled reports whether the safety check is on for this device; an
// unresolvable home counts as on, so unchecked content is treated as private.
func SafetyEnabled() bool {
	home, err := devconfig.Home()
	if err != nil {
		return true
	}
	on, _ := settings.Enabled(store.Dir(home))
	return on
}
