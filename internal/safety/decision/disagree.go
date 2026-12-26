package decision

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// The audit journal is local and separate from the safety delivery spool.
// The worker never sends its input, score, or model output to this writer.
const (
	AuditFile     = "security-audits.jsonl"
	AuditWindow   = maxAge
	MaxAuditItems = 100
)

type Audit struct {
	At           time.Time `json:"at"`
	DecisionID   string    `json:"decision_id"`
	RowID        string    `json:"row_id"`
	RuleID       string    `json:"rule_id,omitempty"`
	Action       Action    `json:"action"`
	OccurrenceID string    `json:"occurrence_id,omitempty"`
	Jev          string    `json:"jev,omitempty"`
	Miss         string    `json:"miss,omitempty"`
}

var (
	auditID      = regexp.MustCompile(`^[A-Z2-7]{26}$`)
	occurrenceID = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// AuditFor selects only deterministic decisions. A quiet action on an
// uncertain or disabled check does not count as a confident clearance.
func AuditFor(in Input, v Verdict, id, occurrence string) (Audit, bool) {
	if in.Jev != "" || v.RowID == "invalid" {
		return Audit{}, false
	}
	a := Audit{At: time.Now().UTC(), DecisionID: id, RowID: v.RowID, Action: v.Action, OccurrenceID: occurrence}
	for _, f := range in.Findings {
		switch f.Source {
		case "privacy", "checker", "advisory", "evaluation_failed":
			return Audit{}, false
		}
		if f.Certainty == "maybe" || f.Class == "uncertain" || f.Class == "syntax" || f.Class == "uncertain-effect" {
			return Audit{}, false
		}
	}
	if v.Index >= 0 && v.Index < len(in.Findings) {
		f := in.Findings[v.Index]
		if in.Modes[f.Check].Mode == "off" {
			return Audit{}, false
		}
		a.RuleID = f.RuleID
	} else if v.RowID != "clean" || len(in.Findings) != 0 {
		return Audit{}, false
	}
	return a, a.ValidTarget()
}

func (a Audit) ValidTarget() bool {
	switch a.Action {
	case Allow, RecordOnly, Warn, Hold, Deny:
	default:
		return false
	}
	return !a.At.IsZero() && auditID.MatchString(a.DecisionID) && label.MatchString(a.RowID) &&
		(a.RuleID == "" || ValidRuleID(a.RuleID)) && (a.OccurrenceID == "" || occurrenceID.MatchString(a.OccurrenceID))
}

func (a Audit) Valid() bool {
	if !a.ValidTarget() {
		return false
	}
	switch a.Miss {
	case "":
		return a.Jev == "safe" || a.Jev == "risk"
	case "no_worker", "no_spare_stream", "busy", "no_slot", "preempted", "inconclusive", "oversize", "unavailable":
		return a.Jev == ""
	}
	return false
}

func (a Audit) Disagrees() bool {
	quiet := a.Action == Allow || a.Action == RecordOnly
	return a.Jev != "" && quiet != (a.Jev == "safe")
}

// WriteAudit never waits behind another hook or worker. A missed observation
// cannot influence a check, the earned-mode tally, or a Core delivery.
func WriteAudit(dir string, a Audit) error {
	if dir == "" || !a.Valid() {
		return errors.New("invalid security audit")
	}
	line, err := json.Marshal(a)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	lock := flock.New(filepath.Join(dir, AuditFile+".lock"), flock.SetPermissions(0600))
	if ok, err := lock.TryLock(); err != nil || !ok {
		return errors.New("audit journal unavailable")
	}
	defer lock.Unlock()
	if err := prune(root, AuditFile, time.Now().Add(-AuditWindow), len(line)+1); err != nil {
		return err
	}
	f, err := root.OpenFile(AuditFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return errors.Join(err, f.Close())
}

// Reject unknown fields at both the worker and journal boundaries.
func decodeAudit(line []byte) (Audit, bool) {
	var a Audit
	if len(line) > 1024 {
		return a, false
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.DisallowUnknownFields()
	valid := d.Decode(&a) == nil && d.Decode(new(any)) == io.EOF
	return a, valid
}

func ParseAuditTarget(line []byte) (Audit, bool) {
	a, ok := decodeAudit(line)
	return a, ok && a.ValidTarget() && a.Jev == "" && a.Miss == ""
}

func ParseAudit(line []byte) (Audit, bool) {
	a, ok := decodeAudit(line)
	return a, ok && a.Valid()
}

func ReadAudits(dir string) ([]Audit, error) {
	path := filepath.Join(dir, AuditFile)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxJournal {
		return nil, errors.New("invalid audit journal")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	now := time.Now()
	var entries []Audit
	err = eachLine(io.LimitReader(f, maxJournal), func(line []byte) bool {
		if a, ok := ParseAudit(line); ok && !a.At.Before(now.Add(-AuditWindow)) && !a.At.After(now) {
			entries = append(entries, a)
		}
		return true
	})
	return entries, err
}

type Agreement struct {
	RowID         string   `json:"row_id"`
	Agreed        int      `json:"agreed"`
	Disagreed     int      `json:"disagreed"`
	Missed        int      `json:"missed"`
	AgreementRate *float64 `json:"agreement_rate"`
}

type AuditSummary struct {
	Items       []Audit        `json:"items"`
	TotalItems  int            `json:"total_items"`
	Rows        []Agreement    `json:"rows"`
	MissReasons map[string]int `json:"miss_reasons"`
}

// SummarizeAudits keeps all completed comparisons in the denominator, even
// when only the most recent disagreements fit the review page.
func SummarizeAudits(records []Audit) AuditSummary {
	out := AuditSummary{Items: []Audit{}, Rows: []Agreement{}, MissReasons: map[string]int{}}
	byRow := map[string]*Agreement{}
	seen := map[[2]string]bool{}
	for _, a := range records {
		key := [2]string{a.DecisionID, a.RowID}
		if !a.Valid() || seen[key] {
			continue
		}
		seen[key] = true
		row := byRow[a.RowID]
		if row == nil {
			row = &Agreement{RowID: a.RowID}
			byRow[a.RowID] = row
		}
		switch {
		case a.Miss != "":
			row.Missed++
			out.MissReasons[a.Miss]++
		case a.Disagrees():
			row.Disagreed++
			out.Items = append(out.Items, a)
		default:
			row.Agreed++
		}
	}
	for _, r := range byRow {
		if n := r.Agreed + r.Disagreed; n > 0 {
			rate := float64(r.Agreed) / float64(n)
			r.AgreementRate = &rate
		}
		out.Rows = append(out.Rows, *r)
	}
	slices.SortFunc(out.Rows, func(a, b Agreement) int { return strings.Compare(a.RowID, b.RowID) })
	slices.SortFunc(out.Items, func(a, b Audit) int {
		if c := b.At.Compare(a.At); c != 0 {
			return c
		}
		return strings.Compare(a.DecisionID, b.DecisionID)
	})
	out.TotalItems = len(out.Items)
	out.Items = out.Items[:min(MaxAuditItems, len(out.Items))]
	return out
}

func ReadAuditSummary(dir string) (AuditSummary, error) {
	records, err := ReadAudits(dir)
	return SummarizeAudits(records), err
}
