package devconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// Team presence (Catalyst team Multiplayer) is a machine-wide
// choice, because the resource lane that shares sessions serves the whole
// machine: whether to share this machine's live sessions with teammates,
// and with whom. Off by default; nothing is shared until the developer
// turns it on.

// EnvTeamPresence overrides the choice when set: 1/true/yes/on shares,
// any other value does not.
const EnvTeamPresence = "OPENBOX_TEAM_PRESENCE"

// TeamPresenceOrg is the audience of the whole organization.
const TeamPresenceOrg = "org"

const teamPresenceFileName = "team-presence.json"

type teamPresenceFile struct {
	Enabled  bool   `json:"enabled"`
	Audience string `json:"audience,omitempty"`
}

var groupID = regexp.MustCompile(`^[0-9a-fA-F-]{36}$`)

// ParseTeamPresenceAudience reads an audience: "org", or
// "group:<id>[,group:<id>...]", and returns the group IDs (none for org).
func ParseTeamPresenceAudience(s string) ([]string, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == TeamPresenceOrg {
		return nil, nil
	}
	var groups []string
	for _, g := range strings.Split(s, ",") {
		id, ok := strings.CutPrefix(strings.TrimSpace(g), "group:")
		if !ok || !groupID.MatchString(id) {
			return nil, fmt.Errorf("team presence audience is org or group:<id>[,group:<id>...], not %q", s)
		}
		groups = append(groups, strings.ToLower(id))
	}
	return groups, nil
}

func readTeamPresence() (teamPresenceFile, bool, error) {
	home, err := Home()
	if err != nil {
		return teamPresenceFile{}, false, err
	}
	raw, err := ReadRegular(filepath.Join(home, teamPresenceFileName), 4<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return teamPresenceFile{}, false, nil
	}
	if err != nil {
		return teamPresenceFile{}, false, err
	}
	var f teamPresenceFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return teamPresenceFile{}, false, fmt.Errorf("%s: %w", teamPresenceFileName, err)
	}
	return f, true, nil
}

func writeTeamPresence(f teamPresenceFile) error {
	home, err := ensureHome()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	path := filepath.Join(home, teamPresenceFileName)
	if err := atomicfile.Write(path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// TeamPresence is whether this machine shares its live sessions, and where
// that came from: "env", "user" or "default" (off). A damaged file reads as
// off, with its error.
func TeamPresence() (on bool, source string, err error) {
	if v, ok := os.LookupEnv(EnvTeamPresence); ok && v != "" {
		return IsTruthy(v), "env", nil
	}
	f, ok, err := readTeamPresence()
	if err != nil || !ok {
		return false, "default", err
	}
	return f.Enabled, "user", nil
}

// TeamPresenceAudience is who sees the shared sessions, and where that came
// from: "user" or "default" (org).
func TeamPresenceAudience() (audience, source string, err error) {
	f, ok, err := readTeamPresence()
	if err != nil || !ok || f.Audience == "" {
		return TeamPresenceOrg, "default", err
	}
	return f.Audience, "user", nil
}

// SetTeamPresence writes the machine-wide choice, keeping the audience.
func SetTeamPresence(on bool) error {
	f, _, _ := readTeamPresence()
	f.Enabled = on
	return writeTeamPresence(f)
}

// SetTeamPresenceAudience writes the audience, keeping the choice.
func SetTeamPresenceAudience(audience string) error {
	if _, err := ParseTeamPresenceAudience(audience); err != nil {
		return err
	}
	f, _, _ := readTeamPresence()
	f.Audience = strings.TrimSpace(audience)
	return writeTeamPresence(f)
}

// ResolveTeamPresence is TeamPresence's value, off on any error.
func ResolveTeamPresence() bool {
	on, _, err := TeamPresence()
	return on && err == nil
}

// ResolveTeamPresenceGroups is the audience's group IDs; none means the
// whole organization. An unreadable audience shares with nobody: it turns
// sharing off rather than widening it to the organization.
func ResolveTeamPresenceGroups() (groups []string, ok bool) {
	a, _, err := TeamPresenceAudience()
	if err != nil {
		return nil, false
	}
	g, err := ParseTeamPresenceAudience(a)
	return g, err == nil
}
