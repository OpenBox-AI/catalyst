package atr

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"sync"

	atrcorpus "github.com/openbox-ai/openbox-shift-left/third_party/atr"
)

// CatalogueRule is one row of the embedded rules.json.
type CatalogueRule struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Category        string     `json:"category"`
	Subcategory     string     `json:"subcategory"`
	Severity        string     `json:"severity"`
	Maturity        string     `json:"maturity"`
	Status          string     `json:"status"`
	Effective       bool       `json:"effective"`
	SourceType      string     `json:"source_type"`
	Method          string     `json:"method"`
	ConditionFields []string   `json:"condition_fields"`
	ConditionMode   string     `json:"condition_mode"`
	ScanTarget      string     `json:"scan_target"`
	References      References `json:"references"`
	Lane            string     `json:"lane"`
	EngineGap       bool       `json:"engine_gap"`
	SyncEligible    bool       `json:"sync_eligible"`
	PatternHash     string     `json:"pattern_hash"`
	File            string     `json:"file"`
}

// Catalogue is the embedded rules.json: what the hook, the CLI and later
// phases read about a rule without parsing the corpus.
type Catalogue struct {
	Version string // the corpus tag
	Commit  string
	Rules   map[string]CatalogueRule
	Order   []string // rule ids, sorted
}

var (
	catalogueOnce sync.Once
	catalogueVal  *Catalogue
	catalogueErr  error
)

// LoadCatalogue reads the embedded catalogue once per process. It parses
// JSON only, never the YAML corpus.
func LoadCatalogue() (*Catalogue, error) {
	catalogueOnce.Do(func() {
		catalogueVal, catalogueErr = parseCatalogue(atrcorpus.FS)
	})
	return catalogueVal, catalogueErr
}

func parseCatalogue(fsys fs.FS) (*Catalogue, error) {
	raw, err := fs.ReadFile(fsys, "rules.json")
	if err != nil {
		return nil, fmt.Errorf("atr: read catalogue: %w", err)
	}
	var doc struct {
		Commit string          `json:"commit"`
		Tag    string          `json:"tag"`
		Rules  []CatalogueRule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("atr: parse catalogue: %w", err)
	}
	if doc.Tag != atrcorpus.Tag {
		return nil, fmt.Errorf("atr: catalogue is for %s, the corpus is %s", doc.Tag, atrcorpus.Tag)
	}
	c := &Catalogue{Version: doc.Tag, Commit: doc.Commit, Rules: make(map[string]CatalogueRule, len(doc.Rules))}
	for _, r := range doc.Rules {
		if _, dup := c.Rules[r.ID]; dup {
			return nil, fmt.Errorf("atr: catalogue lists %s twice", r.ID)
		}
		c.Rules[r.ID] = r
		c.Order = append(c.Order, r.ID)
	}
	return c, nil
}

// CorpusVersion is the corpus_version findings carry: atr-<tag>.
func CorpusVersion() string { return "atr-" + atrcorpus.Tag }

// CorpusVersion reports the version of the corpus compiled into this engine.
func (e *Engine) CorpusVersion() string {
	if e.Tag() == "" {
		return CorpusVersion()
	}
	return "atr-" + e.Tag()
}

// CatalogueRule describes a rule from the engine's actual corpus and
// compiler. Independent oracle tuning metadata belongs to LoadCatalogue.
func (e *Engine) CatalogueRule(id string) (CatalogueRule, bool) {
	r, ok := e.byID[id]
	if !ok {
		return CatalogueRule{ID: id}, false
	}
	fields := make([]string, 0, len(r.Conditions))
	for field := range fieldsReadBy(r.Rule) {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	return CatalogueRule{
		ID: r.ID, Title: r.Title, Category: r.Category, Subcategory: r.Subcategory,
		Severity: r.Severity, Maturity: r.Maturity, Status: r.Status, Effective: r.Effective(),
		SourceType: r.SourceType, Method: r.Method, ConditionFields: fields, ConditionMode: r.ConditionMode,
		ScanTarget: r.ScanTarget, References: r.References, Lane: r.lane, EngineGap: r.gap, File: r.File,
	}, true
}
