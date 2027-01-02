// Package finops maintains the local usage ledger. Collection and suggestions
// are always on; the caller supplies the retention windows.
package finops

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const Version = 1 // Public JSON document version.
const StorageVersion = 2
const BudgetBytes int64 = 512 << 20
const MaxRecordBytes = 64 << 10

// Retention windows used when Open is given no WithRetention option. Callers
// pass the product setting; these mirror its defaults.
const (
	DefaultRetentionDays          = 7
	DefaultAggregateRetentionDays = 400
)

var (
	ErrSession      = errors.New("finops: session unavailable")
	ErrNumericRange = errors.New("finops: numeric range exceeds exact JSON integer")
	ErrDisabled     = errors.New("finops: collection disabled")
	ErrConflict     = errors.New("finops: revision conflict")
	ErrEpoch        = errors.New("finops: stale collection epoch")
	ErrInvalid      = errors.New("finops: invalid input")
	ErrUnavailable  = errors.New("finops: store unavailable")
	ErrBusy         = errors.New("ledger busy")
	ErrMigration    = errors.New("finops: storage upgrade required")
	ErrSchema       = errors.New("finops: unsupported schema")
	ErrCapacity     = errors.New("finops: storage capacity exhausted")
	// ErrAlwaysOn refuses a request to switch collection or suggestions off.
	ErrAlwaysOn = fmt.Errorf("%w: local FinOps collection and suggestions are always on and cannot be switched off", ErrInvalid)
	// ErrRetentionManaged refuses a per-store retention change.
	ErrRetentionManaged = fmt.Errorf("%w: retention is machine-wide; set retention_days with `openbox config set`", ErrInvalid)
	// ErrDeferred is the hook path declining work that needs the store: the
	// FinOps worker, maintenance or a CLI read does it instead.
	ErrDeferred = fmt.Errorf("%w: deferred until the store is reconciled off the hook path", ErrUnavailable)
)

func Ptr(n int64) *int64 { return &n }

type Tokens struct {
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cache_read"`
	CacheWrite *int64 `json:"cache_write"`
	Reasoning  *int64 `json:"reasoning"`
	Total      *int64 `json:"total"`
}

// Money uses integer billionths of a currency unit.
type Money struct {
	Currency    string `json:"currency"`
	Nanos       int64  `json:"nanos"`
	Source      string `json:"source"`
	RateVersion string `json:"rate_version,omitempty"`
	// CacheReadNanos is the part of an estimate spent reading cached context
	// back, recorded with the total because the rates behind it are replaced
	// with newer lists. Absent on estimates recorded before it was kept.
	CacheReadNanos *int64 `json:"cache_read_nanos,omitempty"`
}
type SourceGeneration struct {
	SourceID   string `json:"source_id"`
	Generation string `json:"generation"`
	HeadHash   string `json:"head_hash,omitempty"`
	Offset     int64  `json:"offset"`
	Baseline   Tokens `json:"baseline"`
	Continuous bool   `json:"continuous"`
}
type SourceState struct {
	Key      string          `json:"key"`
	Epoch    uint64          `json:"epoch"`
	Revision uint64          `json:"revision"`
	Cursor   json.RawMessage `json:"cursor"`
}
type SourceUpdate struct {
	Epoch            uint64          `json:"epoch"`
	Key              string          `json:"key"`
	ExpectedRevision uint64          `json:"expected_revision"`
	Cursor           json.RawMessage `json:"cursor"`
	Observations     []Observation   `json:"observations"`
}
type Observation struct {
	SessionRef  string    `json:"session_ref,omitempty"`
	ID          string    `json:"id"`
	Epoch       uint64    `json:"epoch"`
	Provider    string    `json:"provider"`
	Tool        string    `json:"tool,omitempty"`
	Project     string    `json:"project"`
	Checkout    string    `json:"checkout,omitempty"`
	SessionID   string    `json:"session_id"`
	RunID       string    `json:"run_id,omitempty"`
	ParentID    string    `json:"parent_id,omitempty"`
	Lane        string    `json:"lane"`
	SourceID    string    `json:"source_id"`
	NativeID    string    `json:"native_id,omitempty"`
	CanonicalID string    `json:"canonical_id,omitempty"`
	WindowID    string    `json:"window_id,omitempty"`
	TurnID      string    `json:"turn_id,omitempty"`
	Granularity string    `json:"granularity"`
	Model       string    `json:"model"`
	Purpose     string    `json:"purpose"`
	SourceTime  time.Time `json:"source_time"`
	ObservedAt  time.Time `json:"observed_at"`
	Raw         Tokens    `json:"raw"`
	Tokens      Tokens    `json:"tokens"`
	// CacheWrite1h is how many of the cache-write tokens used the 1-hour
	// cache, the rest the 5-minute one; nil when the source did not say. It is
	// kept outside Raw so the observation's identity does not depend on it.
	CacheWrite1h        *int64            `json:"cache_write_1h,omitempty"`
	CacheSemantics      string            `json:"cache_semantics,omitempty"`
	Reported            *Money            `json:"reported,omitempty"`
	Estimate            *Money            `json:"estimate,omitempty"`
	Evidence            string            `json:"evidence"`
	Overlap             string            `json:"overlap,omitempty"`
	Issues              []string          `json:"issues,omitempty"`
	Generation          *SourceGeneration `json:"generation,omitempty"`
	Supersedes          string            `json:"supersedes,omitempty"`
	MeasurementState    string            `json:"measurement_state,omitempty"`
	MeasurementRevision uint64            `json:"measurement_revision,omitempty"`
}

// Settings is the persisted store configuration. Enabled and Suggestions are
// always reported true, and RetentionDays reports the window the caller passed
// to Open; the persisted values of those three are parsed but never honoured.
type Settings struct {
	Enabled       bool      `json:"enabled"`
	Suggestions   bool      `json:"suggestions"`
	RetentionDays int       `json:"retention_days"`
	BudgetBytes   int64     `json:"budget_bytes"`
	Timezone      string    `json:"timezone"`
	EnabledAt     time.Time `json:"enabled_at,omitempty"`
}
type SettingsRequest struct {
	RestoreStorage   bool    `json:"restore_storage,omitempty"`
	UpgradeStorage   bool    `json:"upgrade_storage,omitempty"`
	OperationID      string  `json:"operation_id"`
	Epoch            uint64  `json:"epoch"`
	ExpectedRevision uint64  `json:"expected_revision"`
	Enabled          *bool   `json:"enabled,omitempty"`
	Suggestions      *bool   `json:"suggestions,omitempty"`
	RetentionDays    *int    `json:"retention_days,omitempty"`
	Timezone         *string `json:"timezone,omitempty"`
	Clear            bool    `json:"clear,omitempty"`
}
type Status struct {
	PendingCollections int        `json:"pending_collections"`
	Sequence           uint64     `json:"sequence"`
	Version            int        `json:"version"`
	Epoch              uint64     `json:"epoch"`
	Revision           uint64     `json:"revision"`
	Settings           Settings   `json:"settings"`
	Bytes              int64      `json:"bytes"`
	CapacityWarning    bool       `json:"capacity_warning"`
	MaintenanceDue     bool       `json:"maintenance_due"`
	EarliestAvailable  *time.Time `json:"earliest_available,omitempty"`
	Partial            bool       `json:"partial"`
	Health             string     `json:"health"`
	Observations       int        `json:"observations"`
	PendingJobs        int        `json:"pending_jobs"`
}
type SessionMembership struct {
	Provider   string    `json:"provider"`
	Provenance string    `json:"provenance"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type WorkItem struct {
	Memberships map[string]SessionMembership `json:"memberships,omitempty"`
	ID          string                       `json:"id"`
	Project     string                       `json:"project"`
	Title       string                       `json:"title"`
	Type        string                       `json:"type"`
	Status      string                       `json:"status"`
	Provenance  string                       `json:"provenance"`
	Revision    uint64                       `json:"revision"`
	CreatedAt   time.Time                    `json:"created_at"`
	UpdatedAt   time.Time                    `json:"updated_at"`
	Partial     bool                         `json:"partial"`
	AliasOf     string                       `json:"alias_of,omitempty"`
	// TitleSource says what named automatic work: "model", "prompt" (the
	// first worded line of a prompt) or "date" (project and date). A prompt
	// or date title is provisional until the default model describes the
	// work. Empty for work a developer named and for work named before
	// sources were recorded.
	TitleSource string `json:"title_source,omitempty"`
	// TitleAt is the time a date title names: the work's first coding usage
	// when it was dated, else its creation. A date title is redone only when
	// earlier usage turns up, never because usage was folded or expired.
	TitleAt *time.Time `json:"title_at,omitempty"`
	// StatusAt is when a developer last set the status, even to the same
	// value. Nil for work created before it was recorded; read it through
	// StatusSince.
	StatusAt *time.Time `json:"status_at,omitempty"`
}

// StatusSince is when the status was last set. Before StatusAt was recorded,
// open work kept the status it was created with, so that is CreatedAt; any
// other status came from a developer update, which also moved UpdatedAt, so
// that time is the closest record of it.
func (w WorkItem) StatusSince() time.Time {
	switch {
	case w.StatusAt != nil:
		return *w.StatusAt
	case w.Status == "in_progress":
		return w.CreatedAt
	}
	return w.UpdatedAt
}

type Allocation struct {
	ObservationID string `json:"observation_id"`
	WorkItemID    string `json:"work_item_id"`
	Activity      string `json:"activity"`
	Provenance    string `json:"provenance"`
}
type Mutation struct {
	SessionRef       string   `json:"session_ref,omitempty"`
	Provider         string   `json:"provider,omitempty"`
	OperationID      string   `json:"operation_id"`
	Epoch            uint64   `json:"epoch"`
	ExpectedRevision uint64   `json:"expected_revision"`
	Action           string   `json:"action"`
	WorkItemID       string   `json:"work_item_id,omitempty"`
	TargetID         string   `json:"target_id,omitempty"`
	Project          string   `json:"project,omitempty"`
	Title            *string  `json:"title,omitempty"`
	Type             *string  `json:"type,omitempty"`
	Status           *string  `json:"status,omitempty"`
	Activity         *string  `json:"activity,omitempty"`
	ObservationIDs   []string `json:"observation_ids,omitempty"`
	UndoOperationID  string   `json:"undo_operation_id,omitempty"`
}
type MutationResult struct {
	Epoch      uint64 `json:"epoch"`
	Revision   uint64 `json:"revision"`
	WorkItemID string `json:"work_item_id,omitempty"`
	Duplicate  bool   `json:"duplicate"`
}
type Query struct {
	SessionRef       string     `json:"session_ref,omitempty"`
	Model            string     `json:"model,omitempty"`
	SessionID        string     `json:"session_id,omitempty"`
	SnapshotSequence *uint64    `json:"snapshot_sequence,omitempty"`
	Start            *time.Time `json:"start,omitempty"`
	End              *time.Time `json:"end,omitempty"`
	Project          string     `json:"project,omitempty"`
	Provider         string     `json:"provider,omitempty"`
	WorkType         string     `json:"work_type,omitempty"`
	Activity         string     `json:"activity,omitempty"`
	Purpose          string     `json:"purpose,omitempty"`
	WorkItemID       string     `json:"work_item_id,omitempty"`
	GroupBy          string     `json:"group_by,omitempty"`
	// Text keeps the work items whose title contains it, ignoring case. It
	// narrows the item list only: totals and receipts ignore it.
	Text string `json:"text,omitempty"`
	// Sort orders work items: "" by latest change, "cost" by estimated cost.
	Sort     string `json:"sort,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}
type Totals struct {
	Units             int    `json:"units"`
	Tokens            Tokens `json:"tokens"`
	UnknownUnits      int    `json:"unknown_units"`
	PricedUnits       int    `json:"priced_units"`
	UnpricedUnits     int    `json:"unpriced_units"`
	EstimatedUSDNanos int64  `json:"estimated_usd_nanos"`
	// EstimatedCacheReadUSDNanos is the re-reading part of the estimate, over
	// the priced units whose part is known; SplitRecordedUSDNanos is those
	// units' whole estimate, the base of a re-reading share.
	// SplitUnrecordedUnits counts priced units whose part is not known: their
	// cost stays in EstimatedUSDNanos and out of the share.
	EstimatedCacheReadUSDNanos int64            `json:"estimated_cache_read_usd_nanos"`
	SplitRecordedUSDNanos      int64            `json:"split_recorded_usd_nanos"`
	SplitUnrecordedUnits       int              `json:"split_unrecorded_units"`
	Reported                   map[string]int64 `json:"reported"`
}
type Group struct {
	Key    string `json:"key"`
	Totals Totals `json:"totals"`
}
type Coverage struct {
	AnalysisInterrupted  int            `json:"analysis_interrupted"`
	AnalysisRetryPending int            `json:"analysis_retry_pending"`
	AnalysisCompleted    int            `json:"analysis_completed"`
	AnalysisAbstained    int            `json:"analysis_abstained"`
	IncompleteAttempts   int            `json:"incomplete_attempts"`
	FailedAttempts       int            `json:"failed_attempts"`
	SourceGaps           int            `json:"source_gaps"`
	Unreported           int            `json:"unreported"`
	Unlinked             int            `json:"unlinked"`
	AnalysisPending      int            `json:"analysis_pending"`
	AnalysisFailed       int            `json:"analysis_failed"`
	Reasons              map[string]int `json:"reasons"`
}

type Summary struct {
	Projects          map[string]string `json:"projects"`
	Coverage          Coverage          `json:"coverage"`
	Inclusive         Totals            `json:"inclusive"`
	Sequence          uint64            `json:"sequence"`
	Version           int               `json:"version"`
	Epoch             uint64            `json:"epoch"`
	Revision          uint64            `json:"revision"`
	Coding            Totals            `json:"coding"`
	Analysis          Totals            `json:"analysis"`
	Unassigned        Totals            `json:"unassigned"`
	Uncertain         Totals            `json:"uncertain"`
	SessionAggregates Totals            `json:"session_aggregates"`
	Groups            []Group           `json:"groups"`
	Partial           bool              `json:"partial"`
	EarliestAvailable *time.Time        `json:"earliest_available,omitempty"`
}
type ItemSummary struct {
	WholeItemTotals Totals     `json:"whole_item_totals"`
	Sessions        int        `json:"sessions"`
	Providers       []string   `json:"providers"`
	LastActivity    *time.Time `json:"last_activity,omitempty"`
	WorkItem
	Totals   Totals `json:"totals"`
	Analysis Totals `json:"analysis"`
	// Effort and Baseline describe the whole task, whatever the filter.
	Effort   *Effort   `json:"effort,omitempty"`
	Baseline *Baseline `json:"baseline,omitempty"`
}

// Effort splits a task's counted coding cost by activity. Unknown, mixed and
// aggregated usage form the "unlabelled" group. Shares are basis points of
// estimated cost: rework of the labelled cost, absent when none is labelled;
// unlabelled of the whole, absent when nothing is priced. Partial means some
// counted usage is unpriced and so outside every group's cost.
type Effort struct {
	ByActivity         []Group `json:"by_activity"`
	LabelledUSDNanos   int64   `json:"labelled_usd_nanos"`
	UnlabelledUSDNanos int64   `json:"unlabelled_usd_nanos"`
	ReworkShareBP      *int64  `json:"rework_share_bp,omitempty"`
	UnlabelledShareBP  *int64  `json:"unlabelled_share_bp,omitempty"`
	Partial            bool    `json:"partial"`
}

// Baseline is the median whole-task cost of the other tasks of the same type
// in the same project that have a priced cost. It needs MinBaselineTasks.
type Baseline struct {
	WorkType       string `json:"work_type"`
	MedianUSDNanos int64  `json:"median_usd_nanos"`
	Tasks          int    `json:"tasks"`
}

const MinBaselineTasks = 5

type Items struct {
	Project  string        `json:"project,omitempty"`
	Sequence uint64        `json:"sequence"`
	Version  int           `json:"version"`
	Epoch    uint64        `json:"epoch"`
	Revision uint64        `json:"revision"`
	Items    []ItemSummary `json:"items"`
	Total    int           `json:"total"`
}
type ReceiptUnit struct {
	Observation
	Allocation *Allocation `json:"allocation,omitempty"`
	Accounting string      `json:"accounting"`
}
type Receipt struct {
	Corrections      []CorrectionSummary `json:"corrections"`
	CorrectionsTotal int                 `json:"corrections_total"`
	Sequence         uint64              `json:"sequence"`
	Version          int                 `json:"version"`
	Epoch            uint64              `json:"epoch"`
	Revision         uint64              `json:"revision"`
	Item             *WorkItem           `json:"item,omitempty"`
	Summary          Summary             `json:"summary"`
	Units            []ReceiptUnit       `json:"units"`
	Total            int                 `json:"total"`
	Suggestions      []SuggestionResult  `json:"suggestions"`
}

// Job contains only caller-redacted, capture-permitted context.
type Job struct {
	LastError          string     `json:"last_error,omitempty"`
	CurrentTitle       string     `json:"current_title,omitempty"`
	CurrentItemID      string     `json:"current_item_id,omitempty"`
	EvidencePolicy     string     `json:"evidence_policy"`
	Provider           string     `json:"provider"`
	SessionRef         string     `json:"session_ref,omitempty"`
	TurnID             string     `json:"turn_id,omitempty"`
	AttemptIDs         []string   `json:"attempt_ids,omitempty"`
	ID                 string     `json:"id"`
	Epoch              uint64     `json:"epoch"`
	SessionID          string     `json:"session_id"`
	Project            string     `json:"project"`
	InputRevision      uint64     `json:"input_revision"`
	CorrectionRevision uint64     `json:"correction_revision"`
	Context            string     `json:"context"`
	Candidates         []WorkItem `json:"candidates"`
	ObservationIDs     []string   `json:"observation_ids"`
	CreatedAt          time.Time  `json:"created_at"`
	NotBefore          time.Time  `json:"not_before"`
	ClaimedAt          *time.Time `json:"claimed_at,omitempty"`
	Attempts           int        `json:"attempts"`
	State              string     `json:"state"`
}
type SuggestionResult struct {
	WorkItemID         string   `json:"work_item_id,omitempty"`
	JobID              string   `json:"job_id"`
	Epoch              uint64   `json:"epoch"`
	InputRevision      uint64   `json:"input_revision"`
	CorrectionRevision uint64   `json:"correction_revision"`
	Title              string   `json:"title"`
	Type               string   `json:"type"`
	Activity           string   `json:"activity"`
	ContinuationID     string   `json:"continuation_id,omitempty"`
	Confidence         string   `json:"confidence"`
	Model              string   `json:"model"`
	OperationVersion   string   `json:"operation_version"`
	EvidenceRefs       []string `json:"evidence_refs"`
	Status             string   `json:"status"`
}
type JobResult struct {
	JobID string `json:"job_id"`
	Epoch uint64 `json:"epoch"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

// PriceListReport is the document `openbox finops rates` prints: the
// downloaded price list in use, the last check for a newer one, and whether
// this run stored a list and how many unpriced observations it priced.
type PriceListReport struct {
	Version       string     `json:"version"`
	Source        string     `json:"source"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	Rows          int        `json:"rows"`
	Stored        bool       `json:"stored"`
	Priced        int        `json:"priced"`
	Updates       bool       `json:"updates"`
	UpdatesSource string     `json:"updates_source"`
	CheckedAt     *time.Time `json:"checked_at,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
}
type Rate struct {
	Version                 string     `json:"version"`
	Provider                string     `json:"provider"`
	Model                   string     `json:"model"`
	EffectiveAt             time.Time  `json:"effective_at"`
	Until                   *time.Time `json:"until,omitempty"`
	Source                  string     `json:"source"`
	Currency                string     `json:"currency"`
	InputNanosPerToken      int64      `json:"input_nanos_per_token"`
	OutputNanosPerToken     int64      `json:"output_nanos_per_token"`
	CacheReadNanosPerToken  *int64     `json:"cache_read_nanos_per_token"`
	CacheWriteNanosPerToken *int64     `json:"cache_write_nanos_per_token"`
	// CacheWrite5mNanosPerToken and CacheWrite1hNanosPerToken price a cache
	// write by how long the cache keeps it, for usage that reports the split
	// (CacheWrite1h). CacheWriteNanosPerToken stays the flat price for any
	// duration, so an older binary never reads a 5-minute price as flat.
	CacheWrite5mNanosPerToken *int64 `json:"cache_write_5m_nanos_per_token,omitempty"`
	CacheWrite1hNanosPerToken *int64 `json:"cache_write_1h_nanos_per_token,omitempty"`
	// PublishedAt is when a downloaded price list was fetched; zero for the
	// packaged file, so any downloaded list covering a time takes precedence.
	PublishedAt time.Time `json:"published_at,omitzero"`
	// MaxPromptTokens bounds a size-tiered price: a larger prompt takes the
	// model's row for that size (see largerPromptRate), never the cheaper one.
	MaxPromptTokens *int64 `json:"max_prompt_tokens,omitempty"`
}

type CollectionRequest struct {
	Kind             string       `json:"kind"`
	Context          string       `json:"context,omitempty"`
	SessionRef       string       `json:"session_ref,omitempty"`
	EvidencePolicy   string       `json:"evidence_policy,omitempty"`
	Observation      *Observation `json:"observation,omitempty"`
	ProviderDisabled bool         `json:"provider_disabled"`
	ID               string       `json:"id"`
	Epoch            uint64       `json:"epoch"`
	Provider         string       `json:"provider"`
	SessionID        string       `json:"session_id"`
	RunID            string       `json:"run_id,omitempty"`
	AgentID          string       `json:"agent_id,omitempty"`
	TurnID           string       `json:"turn_id,omitempty"`
	Checkout         string       `json:"checkout"`
	Path             string       `json:"path"`
	FileIdentity     string       `json:"file_identity"`
	Size             int64        `json:"size"`
	StartTurn        bool         `json:"start_turn"`
	NewSession       bool         `json:"new_session"`
	SourceMissing    bool         `json:"source_missing,omitempty"`
	// ChildSweep marks a child transcript a session's own collection found
	// that no child hook announced: read from its start, not anchored.
	ChildSweep bool      `json:"child_sweep,omitempty"`
	ObservedAt time.Time `json:"observed_at"`
	Sequence   uint64    `json:"sequence"`
}

type CorrectionSummary struct {
	OperationID string    `json:"operation_id"`
	Action      string    `json:"action"`
	At          time.Time `json:"at"`
	Undoable    bool      `json:"undoable"`
}
