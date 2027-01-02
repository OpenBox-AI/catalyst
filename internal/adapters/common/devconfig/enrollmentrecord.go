package devconfig

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// An enrollment kept only in the developer's own ~/.openbox can be moved
// aside or rewritten by anything that runs as the developer, a script the
// agent wrote included, and a hook that finds none would check nothing for the
// organization. So the administrator step that installs an enrolled tool's
// hooks also records the enrollment beside the engine, where only an
// administrator can write: one file for each account and tool. A hook of the
// administrator-owned engine that finds a record
//
//   - stays in cloud mode, whatever the tool's dev.json says,
//   - denies when the account's own enrollment is gone, and
//   - denies when dev.json names another server, or another agent, than
//     the record.
//
// Only the administrator step that switches the tool to Personal mode, or
// uninstalls it, removes the record. An IT policy that locks mode or base_url
// decides before it. A tool with no administrator-owned hooks and no
// administrator-owned engine (Muse on Linux) has no record: its hooks run a
// copy the developer owns.

// EnrollmentRecord is what an administrator recorded about one account's
// enrollment of one tool. It holds no secret.
type EnrollmentRecord struct {
	// BaseURL is the tool's dev.json base_url as it was enrolled; "" is the
	// default server.
	BaseURL string `json:"base_url"`
	// AgentID is the agent the tool was enrolled as. A record from before
	// this field has none, and then any agent on that server passes.
	AgentID string `json:"agent_id,omitempty"`
}

// maxEnrollmentRecord bounds a record file.
const maxEnrollmentRecord = 16 << 10

// EnrollmentRecordPath is the record of tool's enrollment for account (a uid,
// on Windows a SID), or "" where there is no administrator-owned engine.
func EnrollmentRecordPath(account, tool string) string {
	engine := AdminEnginePath()
	if engine == "" || account == "" || filepath.Base(account) != account || filepath.Base(tool) != tool {
		return ""
	}
	dir := filepath.Dir(engine)
	if runtime.GOOS != "windows" {
		dir = filepath.Dir(dir) // beside bin
	}
	return filepath.Join(dir, "enrollment", account, tool+".json")
}

// Encode is the record's file content.
func (r EnrollmentRecord) Encode() ([]byte, error) {
	raw, err := json.Marshal(r)
	return append(raw, '\n'), err
}

// RecordedEnrollment is the administrator's record of tool's enrollment for
// this account, and whether there is one. A record that exists and cannot be
// read, or that is not an administrator's, is reported with the error: it
// counts as an enrollment.
func RecordedEnrollment(tool string) (rec EnrollmentRecord, recorded bool, err error) {
	account, err := AccountID()
	if err != nil {
		return rec, false, err
	}
	path := EnrollmentRecordPath(account, tool)
	if path == "" {
		return rec, false, nil
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rec, false, nil
	}
	if err != nil {
		return rec, true, err
	}
	if err := CheckAdminOwned(path); err != nil {
		return rec, true, err
	}
	if fi.Size() > maxEnrollmentRecord {
		return rec, true, errors.New(path + " is too large for an enrollment record")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return rec, true, err
	}
	return rec, true, json.Unmarshal(raw, &rec)
}

// EnrollmentToRecord is the record tool's enrollment in this account's own
// home needs, and whether it needs one: only a registered cloud install does.
// An install in a home the environment names is not recorded, because the
// hooks would look for it in the account's own.
func EnrollmentToRecord(tool string) (EnrollmentRecord, bool) {
	account, err := AccountHome()
	if err != nil {
		return EnrollmentRecord{}, false
	}
	home, err := Home()
	if err != nil || CanonicalPath(home) != CanonicalPath(filepath.Join(account, ".openbox")) {
		return EnrollmentRecord{}, false
	}
	cfg, err := Load(filepath.Join(home, tool, "dev.json"))
	if err != nil || !registeredCloud(cfg.Mode, cfg.AgentID) {
		return EnrollmentRecord{}, false
	}
	return EnrollmentRecord{BaseURL: cfg.BaseURL, AgentID: strings.TrimSpace(cfg.AgentID)}, true
}

// EnrollmentRecordCurrent reports whether the administrator's record of tool
// says what this account's install needs it to.
func EnrollmentRecordCurrent(tool string) bool {
	want, needed := EnrollmentToRecord(tool)
	have, recorded, err := RecordedEnrollment(tool)
	return err == nil && needed == recorded && want == have
}

// managedHook is set in a process that runs a managed hook with the
// administrator-owned engine: only there does the record decide. A command
// the developer types reads the install as it is, which is what lets it
// change the mode and then ask the administrator to change the record.
var managedHook bool

// recordedCloud reports a hook of a tool an administrator recorded as
// enrolled.
func recordedCloud(tool string) bool {
	if !managedHook || tool == "" {
		return false
	}
	_, recorded, _ := RecordedEnrollment(tool)
	return recorded
}

// anyRecordedEnrollment reports a record for any tool of this account.
func anyRecordedEnrollment() bool {
	for _, tool := range ManagedProviders() {
		if recordedCloud(tool) {
			return true
		}
	}
	return false
}

// EnrollmentChanged is why the bound tool's enrollment is not the one an
// administrator recorded, or "": its dev.json names another server or another
// agent, or the record cannot be read.
func EnrollmentChanged() string {
	tool := BoundProvider()
	if !recordedCloud(tool) {
		return ""
	}
	rec, _, err := RecordedEnrollment(tool)
	if err != nil {
		return "the administrator's record of this enrollment cannot be read (" + err.Error() + ")"
	}
	cfg := cachedUser().cfg
	// Another organization's enrollment on the same server has another agent.
	if rec.AgentID != "" && strings.TrimSpace(cfg.AgentID) != rec.AgentID {
		return "its agent is not the one an administrator recorded for it"
	}
	if m := cachedManaged(); m.broken || m.locked["base_url"] {
		return "" // IT's policy names the server
	}
	if strings.TrimSpace(cfg.BaseURL) != strings.TrimSpace(rec.BaseURL) {
		return "its server is not the one an administrator recorded for it"
	}
	return ""
}
