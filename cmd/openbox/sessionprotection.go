package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

const protectionUsage = "usage: openbox session protection set|remove --json (one JSON object on stdin) | compatibility --json"

type protectionInput struct {
	SessionRef       string   `json:"session_ref"`
	ExpectedRevision *int     `json:"expected_revision"`
	Paths            []string `json:"paths,omitempty"`
	Lifetime         string   `json:"lifetime,omitempty"`
	ID               string   `json:"id,omitempty"`
}

func readProtectionInput(r io.Reader) (protectionInput, error) {
	var v protectionInput
	if r == nil {
		return v, errors.New("session protection requires JSON on stdin")
	}
	const limit = 32 << 10
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(b) > limit || !utf8.Valid(b) {
		return v, errors.New("protection stdin must be at most 32 KiB of UTF-8 JSON")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&v); err != nil {
		return v, errors.New("invalid protection request JSON")
	}
	if d.Decode(new(any)) != io.EOF {
		return v, errors.New("protection stdin must contain exactly one JSON object")
	}
	if !sessionRefPattern.MatchString(v.SessionRef) || v.ExpectedRevision == nil || *v.ExpectedRevision < 0 {
		return v, errors.New("session_ref and nonnegative expected_revision are required")
	}
	return v, nil
}
func (a *app) runSessionProtection(args []string) int {
	if !(a.machine && len(args) == 1) && (len(args) != 2 || args[1] != "--json") {
		return a.errorf("%s", protectionUsage)
	}
	verb := args[0]
	if verb == "compatibility" {
		return a.protectionCompatibility()
	}
	if verb != "set" && verb != "remove" {
		return a.errorf("%s", protectionUsage)
	}
	in, err := readProtectionInput(a.stdin)
	if err != nil {
		return a.errorf("%v", err)
	}
	if verb == "set" && (in.ID != "" || in.Lifetime != constraints.ProtectionUntilSessionEnd || len(in.Paths) == 0) || verb == "remove" && (in.ID == "" || len(in.Paths) > 0 || in.Lifetime != "") {
		return a.errorf("invalid %s protection request", verb)
	}
	r, err := resolveWritableSession("", in.SessionRef)
	if err != nil {
		return a.errorf("%v", err)
	}
	if verb == "remove" {
		if constraints.ProtectionViewOf(r.state).Revision != *in.ExpectedRevision {
			return a.errorf("%v", constraints.ErrProtectionRevision)
		}
		active := false
		for _, p := range constraints.ProtectionViewOf(r.state).Presets {
			if p.ID == in.ID && p.Status == "active" {
				active = true
			}
		}
		if !active {
			return a.errorf("active session protection preset not found")
		}
		if ok, code := a.confirmDeveloperLasting("openbox session protection remove", "remove session file protection "+in.ID); !ok {
			return code
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var state constraints.State
	if verb == "set" {
		state, err = constraints.SetProtection(ctx, r.scope(), *in.ExpectedRevision, in.Paths, in.Lifetime)
	} else {
		state, err = constraints.RemoveProtection(ctx, r.scope(), *in.ExpectedRevision, in.ID)
	}
	if err != nil {
		return a.errorf("%v", err)
	}
	a.setResult("session", viewOf(sessionRef{tool: r.tool, state: state, mtime: state.UpdatedAt}))
	return exitOK
}

// Compatibility is a read-only preflight for product-controlled downgrades.
// Never recover, quarantine, or silently skip unreadable enforcement state.
func (a *app) protectionCompatibility() int {
	active := 0
	unreadable := false
	for _, tool := range provider.Supported() {
		st, err := sessionstate.StoreFor(tool)
		if err != nil {
			unreadable = true
			continue
		}
		files, err := os.ReadDir(st.Dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			unreadable = true
			continue
		}
		for _, f := range files {
			if strings.Contains(f.Name(), ".json.corrupt-") {
				unreadable = true
				continue
			}
			if !sessionstate.IsStateFile(f.Name()) {
				continue
			}
			if !f.Type().IsRegular() {
				unreadable = true
				continue
			}
			file, err := os.Open(filepath.Join(st.Dir, f.Name()))
			if err != nil {
				unreadable = true
				continue
			}
			b, readErr := io.ReadAll(io.LimitReader(file, sessionstate.MaxFileBytes+1))
			closeErr := file.Close()
			if readErr != nil || closeErr != nil {
				unreadable = true
				continue
			}
			entry, ok := sessionstate.DecodeEntry(f.Name(), b)
			if !ok {
				unreadable = true
				continue
			}
			s, ok := constraints.StateFromEntry(entry)
			if !ok || s.Recovery != nil {
				unreadable = true
				continue
			}
			active += constraints.ActiveProtectionCount(s)
		}
	}
	reason := "no_active_protection"
	if active > 0 {
		reason = "active_protection"
	}
	if unreadable {
		reason = "unreadable_state"
	}
	v := struct {
		CanDowngrade  bool   `json:"can_downgrade"`
		ActivePresets int    `json:"active_presets"`
		Reason        string `json:"reason"`
	}{!unreadable && active == 0, active, reason}
	if err := machine.Document(a.stdout, v); err != nil {
		return a.errorf("%v", err)
	}
	return exitOK
}
