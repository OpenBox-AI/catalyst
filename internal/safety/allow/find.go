package allow

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
)

// displayIDRe is an S-n as a developer types it: any case, leading zeros.
var displayIDRe = regexp.MustCompile(`(?i)^S-(\d{1,3})$`)

// Find returns the block the session's pending file holds under id (S-n,
// read in any case), without changing the file. A missing or unreadable
// pending file, an id it does not hold, or an id more than one signed entry
// holds, finds nothing.
func (s Store) Find(sessionRef, id string) (Attempt, bool) {
	if s.check(sessionRef) != nil {
		return Attempt{}, false
	}
	m := displayIDRe.FindStringSubmatch(strings.TrimSpace(id))
	if m == nil {
		return Attempt{}, false
	}
	p, err := s.loadPending(sessionRef)
	if err != nil {
		return Attempt{}, false
	}
	i, shared := p.byID("S-"+m[1], sessionRef)
	if i < 0 || shared {
		return Attempt{}, false
	}
	e := p.Entries[i]
	return Attempt{RuleID: e.RuleID, Attempt: e.Attempt, Fingerprint: e.Fingerprint, KeyID: e.KeyID,
		Tool: e.Tool, ProjectRoot: e.ProjectRoot, Summary: e.Summary}, true
}

// Sessions lists the session refs that have a pending file, sorted: the
// sessions whose S-n ids are still live.
func (s Store) Sessions() ([]string, error) {
	if s.Dir == "" {
		return nil, errors.New("allow: no safety directory")
	}
	entries, err := os.ReadDir(s.pendingDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("allow: %w", err)
	}
	var out []string
	for _, e := range entries {
		ref, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || s.check(ref) != nil {
			continue
		}
		out = append(out, ref)
	}
	sort.Strings(out)
	return out, nil
}
