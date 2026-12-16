package atr

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"sync/atomic"

	atrcorpus "github.com/openbox-ai/openbox-shift-left/third_party/atr"
)

// ErrNotSyncEligible is returned for a rule the lane table does not mark
// sync_eligible (a regexp2-lane, unprefilterable or engine-gap rule). Such a
// rule never runs on the hook path (C-02, C-06).
var ErrNotSyncEligible = errors.New("atr: rule is not sync_eligible")

// MaxSyncRules caps the block list the hook evaluates synchronously.
const MaxSyncRules = 20

// syncParses counts rule files NewSync parsed (the test reads it).
var syncParses atomic.Int64

// Sync is the synchronous block-list engine: up to 20 RE2-lane rules read one
// file each from the embedded corpus, compiled on first use, evaluated over
// SyncWindow with the literal prefilter. It never parses the corpus.
type Sync struct {
	ids   []string
	rules []*Rule
	once  sync.Once
	eng   *Engine
}

// NewSync reads the listed rules. A rule the lane table does not mark
// sync_eligible fails with ErrNotSyncEligible.
func NewSync(ids []string) (*Sync, error) {
	if len(ids) > MaxSyncRules {
		return nil, fmt.Errorf("atr: %d block-list rules, the cap is %d", len(ids), MaxSyncRules)
	}
	table, err := loadLaneTable()
	if err != nil {
		return nil, err
	}
	s := &Sync{ids: append([]string(nil), ids...)}
	for _, id := range ids {
		if e, ok := table.Rules[id]; !ok || !e.SyncEligible {
			return nil, fmt.Errorf("%w: %s", ErrNotSyncEligible, id)
		}
		file, err := ruleFile(id)
		if err != nil {
			return nil, err
		}
		raw, err := fs.ReadFile(atrcorpus.FS, file)
		if err != nil {
			return nil, fmt.Errorf("atr: read %s: %w", file, err)
		}
		r, err := parseRule(raw, file)
		if err != nil {
			return nil, err
		}
		syncParses.Add(1)
		if r.ID != id {
			return nil, fmt.Errorf("atr: %s holds rule %s", file, r.ID)
		}
		s.rules = append(s.rules, r)
	}
	return s, nil
}

// compile builds the engine on first use.
func (s *Sync) compile() *Engine {
	s.once.Do(func() {
		e := &Engine{byID: map[string]*compiledRule{}, tag: atrcorpus.Tag}
		for _, r := range s.rules {
			cr := compileRuleWith(r, OptIgnoreCase, true)
			e.rules = append(e.rules, cr)
			e.byID[r.ID] = cr
		}
		s.eng = e
	})
	return s.eng
}

// Evaluate runs the block-list rules on the event's sync window: the content
// and every field are cut to head 64 KiB + tail 16 KiB, and a match on a cut
// input carries Truncated.
func (s *Sync) Evaluate(ev Event) []Match {
	eng := s.compile()
	truncated := false
	content, t := SyncWindow(ev.Content)
	truncated = truncated || t
	fields := make(map[string]string, len(ev.Fields))
	for k, v := range ev.Fields {
		w, t := SyncWindow(v)
		truncated = truncated || t
		fields[k] = w
	}
	ev.Content, ev.Fields = content, fields
	ms := eng.Evaluate(context.Background(), ev)
	for i := range ms {
		ms[i].Truncated = ms[i].Truncated || truncated
	}
	return ms
}

var (
	fileIndexOnce sync.Once
	fileIndex     map[string]string
	fileIndexErr  error
)

// ruleFile finds a rule's file: one listing of the category directories per
// process, then a map lookup (a file is named <id>-<slug>.yaml).
func ruleFile(id string) (string, error) {
	fileIndexOnce.Do(func() {
		fileIndex = map[string]string{}
		dirs, err := fs.ReadDir(atrcorpus.FS, "rules")
		if err != nil {
			fileIndexErr = fmt.Errorf("atr: list rules: %w", err)
			return
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			files, err := fs.ReadDir(atrcorpus.FS, "rules/"+d.Name())
			if err != nil {
				fileIndexErr = fmt.Errorf("atr: list rules/%s: %w", d.Name(), err)
				return
			}
			for _, f := range files {
				name := f.Name()
				if len(name) > len("ATR-0000-00000-") && name[14] == '-' {
					fileIndex[name[:14]] = "rules/" + d.Name() + "/" + name
				}
			}
		}
	})
	if fileIndexErr != nil {
		return "", fileIndexErr
	}
	f, ok := fileIndex[id]
	if !ok {
		return "", fmt.Errorf("atr: no rule file for %s", id)
	}
	return f, nil
}

// Compile forces compilation now (for a cache warm-up).
func (s *Sync) Compile() { s.compile() }

// IDs returns the listed rule ids.
func (s *Sync) IDs() []string { return append([]string(nil), s.ids...) }
