package systemscan

import "time"

type Limits struct {
	Roots               int           `json:"roots"`
	Artifacts           int           `json:"artifacts"`
	DirectoryEntries    int           `json:"directory_entries"`
	TextBytes           int64         `json:"text_bytes"`
	StructuredBytes     int64         `json:"structured_bytes"`
	ToolDefinitionBytes int64         `json:"tool_definition_bytes"`
	TotalBytes          int64         `json:"total_bytes"`
	FindingDetails      int           `json:"finding_details"`
	SkipDetails         int           `json:"skip_details"`
	ReportBytes         int           `json:"report_bytes"`
	Elapsed             time.Duration `json:"elapsed_ns"`
	Regexp2             time.Duration `json:"regexp2_ns"`
}

const (
	MaxReportBytes   = 16 << 20
	maxCodeBytes     = 128
	maxToolNameBytes = 256
	maxDetailBytes   = 512
	maxLabelBytes    = 1024
)

func DefaultLimits() Limits {
	return Limits{
		Roots: 100, Artifacts: 2000, DirectoryEntries: 5000,
		TextBytes: 4 << 20, StructuredBytes: 16 << 20, ToolDefinitionBytes: 64 << 10,
		TotalBytes: 64 << 20, FindingDetails: 1000, SkipDetails: 1000, ReportBytes: MaxReportBytes,
		Elapsed: 30 * time.Second, Regexp2: 2 * time.Second,
	}
}

// DeepScanLimits allows more time for an explicitly requested structural
// scan within the same filesystem and report budgets as an ordinary scan.
func DeepScanLimits() Limits {
	l := DefaultLimits()
	l.Elapsed = 3 * time.Minute
	return l
}

func (l Limits) valid() bool {
	d := DefaultLimits()
	return l.Roots > 0 && l.Roots <= d.Roots &&
		l.Artifacts > 0 && l.Artifacts <= d.Artifacts &&
		l.DirectoryEntries > 0 && l.DirectoryEntries <= d.DirectoryEntries &&
		l.TextBytes > 0 && l.TextBytes <= d.TextBytes &&
		l.StructuredBytes > 0 && l.StructuredBytes <= d.StructuredBytes &&
		l.ToolDefinitionBytes > 0 && l.ToolDefinitionBytes <= d.ToolDefinitionBytes &&
		l.TotalBytes > 0 && l.TotalBytes <= d.TotalBytes &&
		l.FindingDetails > 0 && l.FindingDetails <= d.FindingDetails &&
		l.SkipDetails > 0 && l.SkipDetails <= d.SkipDetails &&
		l.ReportBytes > 0 && l.ReportBytes <= d.ReportBytes &&
		l.Elapsed > 0 && l.Elapsed <= DeepScanLimits().Elapsed && l.Regexp2 > 0 && l.Regexp2 <= d.Regexp2
}
