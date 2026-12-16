// Package testrun supervises a closed set of test commands. It records process
// evidence, not session authority or full program correctness. Callers must bind
// trusted provider context and apply content capture/redaction before persistence.
package testrun

import "time"

const (
	MaxInputs               = 256
	MaxInputFileBytes       = 4 << 20
	MaxInputBytes           = 32 << 20
	MaxOutputBytes          = 64 << 10
	MaxReportBytes          = 4 << 20
	MaxCases                = 1024
	MaxEnvironmentFiles     = 16384
	MaxEnvironmentBytes     = 512 << 20
	MaxEnvironmentFileBytes = 256 << 20
)

type Options struct {
	Dir            string
	Args           []string
	Timeout        time.Duration
	Inputs         []string
	Capture        bool
	GoBinary       string
	NodeBinary     string
	VitestEntry    string
	CaptureProfile string
	GoRoot         string
	VitestConfig   string
}

type Executable struct {
	Role    string `json:"role"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
}

type Process struct {
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Signal   string `json:"signal,omitempty"`
}

type Tests struct {
	State          string     `json:"state"`
	Total          int        `json:"total"`
	Passed         int        `json:"passed"`
	Failed         int        `json:"failed"`
	Skipped        int        `json:"skipped"`
	Cases          []TestCase `json:"cases,omitempty"`
	CasesTruncated bool       `json:"cases_truncated"`
}

type TestCase struct {
	Suite string `json:"suite"`
	Name  string `json:"name"`
	State string `json:"state"`
}

type FileDigest struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type Workspace struct {
	Mode               string       `json:"mode"`
	Assurance          string       `json:"assurance"`
	Before             []FileDigest `json:"before"`
	After              []FileDigest `json:"after"`
	Changed            bool         `json:"changed"`
	Reasons            []string     `json:"reasons"`
	Profile            string       `json:"profile,omitempty"`
	Environment        []FileDigest `json:"environment,omitempty"`
	EnvironmentChanged bool         `json:"environment_changed"`
}

// Output is bounded but raw, in-memory evidence. Do not persist or archive this
// value without applying the attributed provider's capture and redaction policy.
type Output struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated"`
}

type Result struct {
	SchemaVersion      int          `json:"schema_version"`
	ID                 string       `json:"id"`
	Runner             string       `json:"runner"`
	Argv               []string     `json:"argv"`
	Cwd                string       `json:"cwd"`
	StartedAt          time.Time    `json:"started_at"`
	EndedAt            time.Time    `json:"ended_at"`
	EnvironmentProfile string       `json:"environment_profile"`
	Process            Process      `json:"process"`
	Tests              Tests        `json:"tests"`
	Executables        []Executable `json:"executables"`
	Workspace          Workspace    `json:"workspace"`
	Output             Output       `json:"output"`
	Limitations        []string     `json:"limitations"`
}
