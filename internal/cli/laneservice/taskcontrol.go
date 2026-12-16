package laneservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kardianos/service"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// WindowsTaskState preserves the OS definition and operating state separately.
// It is suitable for the setup journal and contains no credential material.
type WindowsTaskState struct {
	Name         string `json:"name"`
	Exists       bool   `json:"exists"`
	XML          string `json:"xml,omitempty"`
	Enabled      bool   `json:"enabled"`
	Running      bool   `json:"running"`
	liveDACL     string // raw OS readback, used only to fence the next mutation
	processID    uint32
	currentImage bool
	lastResult   int64
	listening    bool
}
type taskRequest struct {
	Op             string `json:"op"`
	Name           string `json:"name"`
	SID            string `json:"sid"`
	XML            string `json:"xml,omitempty"`
	ExpectedXML    string `json:"expected_xml,omitempty"`
	ExpectedDACL   string `json:"expected_dacl,omitempty"`
	ExpectedExists bool   `json:"expected_exists"`
	DACL           string `json:"dacl,omitempty"`
	Enabled        bool   `json:"enabled"`
	Running        bool   `json:"running"`
	Executable     string `json:"executable,omitempty"`
	Arguments      string `json:"arguments,omitempty"`
	ListenHost     string `json:"listen_host,omitempty"`
	ListenPort     string `json:"listen_port,omitempty"`
	StopActive     bool   `json:"stop_active,omitempty"`
}
type taskResponse struct {
	WindowsTaskState
	Error               string `json:"error,omitempty"`
	DACL                string `json:"dacl,omitempty"`
	ProcessID           uint32 `json:"process_id,omitempty"`
	ImageAtExpectedPath bool   `json:"image_at_expected_path,omitempty"`
	Listening           bool   `json:"listening,omitempty"`
	LastResult          int64  `json:"last_result,omitempty"`
	CurrentImage        bool   `json:"-"`
}

var runTaskRequest = platformTaskRequest
var taskAccountSID = platformTaskSID

func taskIdentity(home, label string) (string, string, error) {
	if !filepath.IsAbs(home) || strings.ContainsAny(home, "\x00\r\n") || windowsLanes[label] == "" {
		return "", "", errors.New("invalid Windows task scope")
	}
	sid, err := taskAccountSID()
	if err != nil {
		return "", "", err
	}
	if !strings.HasPrefix(sid, "S-1-") || strings.ContainsAny(sid, "\x00\r\n<>&\"") {
		return "", "", errors.New("invalid Windows account SID")
	}
	return windowsTaskName(sid, home, label), sid, nil
}

// Every scheduler mutation must name the exact registration just inspected.
func taskMutation(op, name, sid string, observed WindowsTaskState) taskRequest {
	return taskRequest{
		Op: op, Name: name, SID: sid, ExpectedExists: observed.Exists,
		ExpectedXML: observed.XML, ExpectedDACL: observed.liveDACL,
	}
}

func taskCall(req taskRequest) (WindowsTaskState, error) {
	return taskCallUntil(req, time.Time{})
}

func taskCallUntil(req taskRequest, deadline time.Time) (WindowsTaskState, error) {
	timeout := 45 * time.Second
	if !deadline.IsZero() {
		timeout = min(timeout, time.Until(deadline))
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := runTaskRequest(ctx, req)
	if err != nil {
		return WindowsTaskState{}, err
	}
	if out.Error != "" {
		return WindowsTaskState{}, fmt.Errorf("Windows task operation failed: %s", out.Error)
	}
	state := out.WindowsTaskState
	state.liveDACL = out.DACL
	state.lastResult = out.LastResult
	state.processID, state.currentImage, state.listening = out.ProcessID, out.CurrentImage, out.Listening
	if state.Name != req.Name {
		return state, errors.New("Task Scheduler returned a different task identity")
	}
	switch req.Op {
	case "stop":
		if state.Exists != req.ExpectedExists || state.Enabled || state.Running {
			return state, errors.New("Windows task did not become disabled and stopped")
		}
	case "delete":
		if state.Exists {
			return state, errors.New("Windows task deletion was not verified")
		}
	case "register", "resume", "restart", "upgrade":
		if !state.Exists || state.Enabled != req.Enabled || state.Running != req.Running {
			return state, errors.New("Windows task operating state did not match after " + req.Op)
		}
		if req.Op == "upgrade" && state.liveDACL != req.ExpectedDACL {
			return state, errors.New("Windows task permissions changed during upgrade")
		}
		if err := compareTaskXML(state.XML, req.XML); err != nil {
			return state, fmt.Errorf("Windows task definition did not match after %s: %w", req.Op, err)
		}
	}
	return state, nil
}

// Register disabled. Only after verifying the scheduler's readback may the
// second operation enable or run the task. It compares the actual registered
// revision again, so an edit between the two operations cannot be started.
func registerWindowsTask(req taskRequest) (WindowsTaskState, error) {
	enabled, running := req.Enabled, req.Running
	req.DACL = "D:P(A;;GA;;;SY)(A;;GA;;;" + req.SID + ")"
	if req.Op == "restore" {
		_, recorded, err := normalizeTaskDefinition(req.XML)
		if err != nil {
			return WindowsTaskState{}, err
		}
		if recorded.descriptor != "" {
			req.DACL = recorded.descriptor
		}
	}
	req.Op, req.Enabled, req.Running = "register", false, false
	registered, err := taskCall(req)
	if err != nil || (!enabled && !running) {
		return registered, err
	}
	resume := taskMutation("resume", req.Name, req.SID, registered)
	resume.XML, resume.Enabled, resume.Running = registered.XML, enabled, running
	return taskCall(resume)
}

// WindowsSnapshotTask performs no writes. Query failure is never absence.
func WindowsSnapshotTask(home, label string) (WindowsTaskState, error) {
	return windowsSnapshotTaskUntil(home, label, time.Time{})
}

func windowsSnapshotTaskUntil(home, label string, deadline time.Time) (WindowsTaskState, error) {
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return WindowsTaskState{}, err
	}
	state, err := taskCallUntil(taskRequest{Op: "query", Name: name, SID: sid}, deadline)
	if err != nil {
		return state, err
	}
	if state.Name != name {
		return state, errors.New("Windows task query returned a different identity")
	}
	if state.Exists {
		err = validateTaskXML(state.XML, home, label, name, sid)
	}
	return state, err
}

// WindowsTaskDefinition uses the scheduler parser without registering. Journal
// this prospective XML before WindowsStartTask.
func WindowsTaskDefinition(home, label string) (string, error) {
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return "", err
	}
	if _, err = ReadWindowsTaskConfig(WindowsTaskPath(home, label)); err != nil {
		return "", err
	}
	executable, err := windowsTaskExecutable(home)
	if err != nil {
		return "", err
	}
	state, err := taskCall(taskRequest{Op: "prepare", Name: name, SID: sid, XML: taskXMLForExecutable(home, label, name, sid, executable)})
	if err != nil {
		return "", err
	}
	if err = validateTaskXML(state.XML, home, label, name, sid); err != nil {
		return "", err
	}
	return state.XML, nil
}
func WindowsStartTask(home, label string) error {
	desired, err := WindowsTaskDefinition(home, label)
	if err != nil {
		return err
	}
	prior, err := WindowsSnapshotTask(home, label)
	if err != nil {
		return err
	}
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return err
	}
	req := taskMutation("start", name, sid, prior)
	req.XML, req.Enabled, req.Running = desired, true, true
	_, err = registerWindowsTask(req)
	return err
}

// WindowsStartTaskForSetup uses exactly the write-ahead journaled definition.
func WindowsStartTaskForSetup(home, label string, prior WindowsTaskState, expectedXML []string, desiredXML string) error {
	state, err := recoveryTaskState(home, label, prior, expectedXML)
	if err != nil {
		return err
	}
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return err
	}
	if err = validateTaskXML(desiredXML, home, label, name, sid); err != nil {
		return err
	}
	recorded := false
	for _, body := range expectedXML {
		if equivalentTaskXML(body, desiredXML) {
			recorded = true
		}
	}
	if !recorded {
		return errors.New("prospective Windows task definition was not recorded")
	}
	req := taskMutation("start", name, sid, state)
	req.XML, req.Enabled, req.Running = desiredXML, true, true
	_, err = registerWindowsTask(req)
	return err
}

// WindowsStopTask disables future starts before waiting for all instances to
// stop. Start explicitly enables the task again.
func WindowsStopTask(home, label string) error {
	state, err := WindowsSnapshotTask(home, label)
	if err != nil || !state.Exists {
		return err
	}
	return stopTaskState(home, label, state)
}
func stopTaskState(home, label string, state WindowsTaskState) error {
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return err
	}
	_, err = taskCall(taskMutation("stop", name, sid, state))
	return err
}
func WindowsRemoveTask(home, label string) error {
	state, err := WindowsSnapshotTask(home, label)
	if err != nil || !state.Exists {
		return err
	}
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return err
	}
	_, err = taskCall(taskMutation("delete", name, sid, state))
	return err
}
func recoveryTaskState(home, label string, prior WindowsTaskState, expected []string) (WindowsTaskState, error) {
	state, err := WindowsSnapshotTask(home, label)
	if err != nil {
		return state, err
	}
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return state, err
	}
	if prior.Name != name {
		return state, errors.New("Windows task recovery identity does not match")
	}
	if prior.Exists {
		if err = validateTaskXML(prior.XML, home, label, name, sid); err != nil {
			return state, err
		}
	}
	for _, body := range expected {
		if err = validateTaskXML(body, home, label, name, sid); err != nil {
			return state, err
		}
	}
	if !state.Exists {
		return state, nil
	}
	versions := append([]string{}, expected...)
	if prior.Exists {
		versions = append(versions, prior.XML)
	}
	for _, body := range versions {
		if equivalentTaskXML(state.XML, body) {
			return state, nil
		}
	}
	return state, errors.New("Windows task changed outside this setup attempt; preserve it and resolve the conflict before retrying recovery")
}
func WindowsStopTaskForRecovery(home, label string, prior WindowsTaskState, expectedXML []string) error {
	_, err := WindowsQuiesceTaskForRecovery(home, label, prior, expectedXML)
	return err
}

// WindowsRestoreTask accepts only the original or a write-ahead recorded
// definition. Enabled changes made while quiescing are explicitly ignored.
func WindowsRestoreTask(home, label string, prior WindowsTaskState, expectedXML []string) error {
	state, err := recoveryTaskState(home, label, prior, expectedXML)
	if err != nil {
		return err
	}
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return err
	}
	req := taskMutation("restore", name, sid, state)
	req.XML, req.Enabled, req.Running = prior.XML, prior.Enabled, prior.Running
	if prior.Exists {
		_, err = registerWindowsTask(req)
	} else if state.Exists {
		req.Op = "delete"
		_, err = taskCall(req)
	}
	return err
}

func WindowsTaskStatus(home, label string) (WindowsTaskState, error) {
	return WindowsSnapshotTask(home, label)
}

// WindowsRetainedTask checks the live task against a saved owned definition.
// The Enabled setting may differ while an OpenBox operation has it suspended.
func WindowsRetainedTask(home, label string, prior WindowsTaskState) (WindowsTaskState, error) {
	current, err := recoveryTaskState(home, label, prior, nil)
	if err == nil && !current.Exists {
		return current, errors.New("the retained OpenBox task is missing")
	}
	return current, err
}

type windowsTaskService struct {
	spec      Spec
	home, bin string
}

func newWindowsTaskService(s Spec, home, bin string) (service.Service, error) {
	if windowsLanes[s.Label] == "" || !filepath.IsAbs(home) {
		return nil, errors.New("invalid Windows lane scope")
	}
	return &windowsTaskService{s, home, bin}, nil
}
func (s *windowsTaskService) Run() error   { return errors.New("Windows tasks run lane-run directly") }
func (s *windowsTaskService) Start() error { return WindowsStartTask(s.home, s.spec.Label) }
func (s *windowsTaskService) Stop() error  { return WindowsStopTask(s.home, s.spec.Label) }
func (s *windowsTaskService) Restart() error {
	if err := s.Stop(); err != nil {
		return err
	}
	return s.Start()
}
func (s *windowsTaskService) Install() error {
	if _, err := WindowsSnapshotTask(s.home, s.spec.Label); err != nil {
		return err
	}
	_, err := s.spec.writeWindowsTask(s.home, s.bin)
	return err
}
func (s *windowsTaskService) Uninstall() error {
	if err := WindowsRemoveTask(s.home, s.spec.Label); err != nil {
		return err
	}
	err := setuptransaction.Remove(WindowsTaskPath(s.home, s.spec.Label))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
func (s *windowsTaskService) Logger(chan<- error) (service.Logger, error) {
	return nil, errors.New("Windows lane logging belongs to lane-run")
}
func (s *windowsTaskService) SystemLogger(chan<- error) (service.Logger, error) { return s.Logger(nil) }
func (s *windowsTaskService) String() string                                    { return s.spec.DisplayName }
func (s *windowsTaskService) Platform() string                                  { return "windows-task-scheduler" }
func (s *windowsTaskService) Status() (service.Status, error) {
	state, err := WindowsSnapshotTask(s.home, s.spec.Label)
	if err != nil {
		return service.StatusUnknown, err
	}
	if !state.Exists {
		return service.StatusUnknown, nil
	}
	if state.Running {
		return service.StatusRunning, nil
	}
	return service.StatusStopped, nil
}

// WindowsQuiesceTaskForRecovery returns the operating state observed before
// disabling the task, even when stopping it subsequently fails. A validation
// conflict returns no compensation state because no mutation was attempted.
func WindowsQuiesceTaskForRecovery(home, label string, prior WindowsTaskState, expectedXML []string) (WindowsTaskState, error) {
	state, err := recoveryTaskState(home, label, prior, expectedXML)
	if err != nil {
		return WindowsTaskState{}, err
	}
	if !state.Exists {
		return state, nil
	}
	return state, stopTaskState(home, label, state)
}

// WindowsResumeTask compensates a partial rollback quiesce. It never creates
// or replaces a definition, and refuses a missing or concurrently edited task.
func WindowsResumeTask(home, label string, observed WindowsTaskState) error {
	if !observed.Exists {
		return errors.New("cannot resume an absent Windows task")
	}
	name, sid, err := taskIdentity(home, label)
	if err != nil {
		return err
	}
	if observed.Name != name {
		return errors.New("Windows task resume identity mismatch")
	}
	if err = validateTaskXML(observed.XML, home, label, name, sid); err != nil {
		return err
	}
	current, err := WindowsSnapshotTask(home, label)
	if err != nil {
		return err
	}
	if !current.Exists || !equivalentTaskXML(current.XML, observed.XML) {
		return errors.New("Windows task changed before resume; preserving it")
	}
	req := taskMutation("resume", name, sid, current)
	req.XML, req.Enabled, req.Running = observed.XML, observed.Enabled, observed.Running
	_, err = taskCall(req)
	return err
}

func windowsTaskExecutable(home string) (string, error) {
	executable := windowsLaneExecutable(home)
	info, err := os.Lstat(executable)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// Standalone CLI installations can use their existing runtime.
		executable = windowsStableExecutable(home)
	case err != nil:
		return "", fmt.Errorf("inspect Windows background runtime: %w", err)
	case !info.Mode().IsRegular():
		return "", errors.New("Windows background runtime is not a regular file")
	}
	return executable, nil
}

// CurrentWindowsTaskPID proves that the live registration still runs this
// descriptor with the current runtime and owns its listener.
func (s Spec) CurrentWindowsTaskPID(home, bin string) int {
	return s.currentWindowsTaskPID(home, bin, time.Time{})
}

// WindowsScannerReady verifies the newly started task, including the PID of
// the scanner answering on its socket, within the caller's startup budget.
func WindowsScannerReady(home, socket string, deadline time.Time) error {
	spec := Scanner(socket, filepath.Dir(socket), false)
	if spec.currentWindowsTaskPID(home, windowsStableExecutable(home), deadline) == 0 {
		return errors.New("the scheduled scanner has not proved its process and socket identity")
	}
	return nil
}

func (s Spec) currentWindowsTaskPID(home, bin string, deadline time.Time) int {
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return 0
	}
	config, err := ReadWindowsTaskConfig(WindowsTaskPath(home, s.Label))
	want := s.windowsTaskConfig(home, bin)
	if err != nil || !windowsSamePath(config.Home, want.Home) || !windowsSamePath(config.Executable, want.Executable) ||
		!slices.Equal(config.Args, want.Args) || !maps.EqualFunc(config.Env, want.Env, windowsSamePath) {
		return 0
	}
	current, err := windowsSnapshotTaskUntil(home, s.Label, deadline)
	if err != nil || !current.Exists || !current.Enabled || !current.Running {
		return 0
	}
	name, sid, err := taskIdentity(home, s.Label)
	if err != nil {
		return 0
	}
	exe, err := windowsTaskExecutable(home)
	if err != nil || !equivalentTaskXML(current.XML, taskXMLForExecutable(home, s.Label, name, sid, exe)) {
		return 0
	}
	observed, ready, err := observeWindowsTask(config, name, sid, exe, current, deadline)
	if err != nil || !ready {
		return 0
	}
	return int(observed.processID)
}

// WindowsTaskExit checks a task whose start already verified a running instance.
// A failed status query is not proof that the process exited.
func WindowsTaskExit(home, label string, deadline time.Time) error {
	state, err := windowsSnapshotTaskUntil(home, label, deadline)
	if err != nil || state.Running {
		return nil
	}
	if !state.Exists {
		return errors.New("the scheduled task disappeared after starting")
	}
	return fmt.Errorf("the scheduled task exited (last result 0x%08X)", uint32(state.lastResult))
}
