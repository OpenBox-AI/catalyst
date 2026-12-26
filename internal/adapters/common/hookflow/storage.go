package hookflow

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

// Storage cleanup in the hooks (internal/storage): SessionStart gives the
// agent a scratch folder, PreToolUse and PostToolUse record what a call
// created outside the repository, Stop asks the agent once to remove it, and
// SessionEnd starts a detached child bound to the observed generation.
// Every step fails open: an error is logged and the hook carries on
// as if cleanup were not installed. None of it writes the hook's stdout
// except through the SessionStart context and the Stop hold the adapter
// already writes.

// storageLockWait bounds a hook's wait for a session's ledger.
const storageLockWait = 300 * time.Millisecond

// storageSelfOverride replaces the binary the SessionEnd child runs (tests).
var storageSelfOverride string

// storageStart starts the SessionEnd child; a variable for tests.
var storageStart = (*exec.Cmd).Start

func storageStore() *storage.Store {
	if !storage.Supported {
		return nil
	}
	home, err := devconfig.Home()
	if err != nil {
		return nil
	}
	s := storage.Open(home)
	s.LockWait = storageLockWait
	return s
}

// storageGuard turns a panic in cleanup into a log line: cleanup never
// decides a hook's answer.
func storageGuard(logger *log.Logger, what string) {
	if r := recover(); r != nil {
		logger.Printf("storage cleanup: %s: recovered: %v", what, r)
	}
}

// StorageSessionStart opens the session's scratch folder and returns what
// the agent is told about it ("" when cleanup is off or anything failed).
// envFile is the harness's file of shell exports for the session (Claude
// Code's CLAUDE_ENV_FILE), or "" where there is none: TMPDIR is pointed at
// the scratch folder through it.
func StorageSessionStart(logger *log.Logger, provider, session, projectDir, cwd, envFile string) (text string) {
	defer storageGuard(logger, "session start")
	s := storageStore()
	if s == nil || session == "" {
		return ""
	}
	scratch, tmpdir, err := s.Begin(provider, session, projectDir, cwd)
	if err != nil {
		logger.Printf("storage cleanup: scratch folder: %v", err)
		return ""
	}
	if tmpdir != "" && !exportTmpdir(logger, envFile, tmpdir) {
		tmpdir = ""
	}
	return storage.StartText(scratch, tmpdir)
}

// exportTmpdir appends TMPDIR to the harness's session env file. A file
// that is not absolute, or a folder holding a quote, is not written.
func exportTmpdir(logger *log.Logger, envFile, tmpdir string) bool {
	if envFile == "" || !filepath.IsAbs(envFile) || strings.ContainsAny(tmpdir, "'\n") {
		return false
	}
	f, err := os.OpenFile(envFile, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		logger.Printf("storage cleanup: session TMPDIR: %v", err)
		return false
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, "export TMPDIR='%s'\n", tmpdir); err != nil {
		logger.Printf("storage cleanup: session TMPDIR: %v", err)
		return false
	}
	return true
}

// StorageTool is one tool call as cleanup reads it.
type StorageTool struct {
	Provider, Session string
	Tool, ToolUseID   string
	Input, Response   json.RawMessage
	Cwd, ProjectDir   string
	Failed            bool // PostToolUseFailure, or a call refused
}

func (t StorageTool) call() storage.Call {
	return storage.Call{ToolUseID: t.ToolUseID, Tool: t.Tool, Input: t.Input, Response: t.Response, Cwd: t.Cwd, ProjectDir: t.ProjectDir}
}

// StoragePreTool records, before the call runs, the paths it may create
// that do not exist yet. It writes nothing to stdout and never refuses.
func StoragePreTool(logger *log.Logger, t StorageTool) {
	defer storageGuard(logger, "pre tool")
	s := storageStore()
	if s == nil || t.Session == "" {
		return
	}
	if err := s.Pre(t.Provider, t.Session, t.call()); err != nil {
		logger.Printf("storage cleanup: pre tool: %v", err)
	}
}

// StoragePostTool settles the call: what it created becomes the session's.
func StoragePostTool(logger *log.Logger, t StorageTool) {
	defer storageGuard(logger, "post tool")
	s := storageStore()
	if s == nil || t.Session == "" {
		return
	}
	var err error
	if t.Failed {
		err = s.Drop(t.Provider, t.Session, t.ToolUseID)
	} else {
		err = s.Post(t.Provider, t.Session, t.call())
	}
	if err != nil {
		logger.Printf("storage cleanup: post tool: %v", err)
	}
}

// CleanupAsk is the Stop's request that the agent remove what the session
// created. Sent is called once the request reached the agent.
type CleanupAsk struct {
	Text string
	Sent func()
}

// StorageCleanupAsk is the session's cleanup request for its Stop, or nil
// when there is nothing to ask or it was asked already.
func StorageCleanupAsk(logger *log.Logger, provider, session string) (ask *CleanupAsk) {
	defer storageGuard(logger, "cleanup ask")
	s := storageStore()
	if s == nil || session == "" {
		return nil
	}
	entries, err := s.CleanupAsk(provider, session)
	if err != nil {
		logger.Printf("storage cleanup: ask: %v", err)
		return nil
	}
	if len(entries) == 0 {
		return nil
	}
	scratch := ""
	if sess, err := s.Session(provider, session); err == nil && sess != nil {
		scratch = sess.ScratchDir
	}
	return &CleanupAsk{Text: storage.AskText(entries, scratch), Sent: func() {
		if err := s.MarkAsked(provider, session); err != nil {
			logger.Printf("storage cleanup: mark asked: %v", err)
		}
	}}
}

// JoinAsks makes one end-of-turn request of several, skipping those with
// nothing to ask.
func JoinAsks(asks ...*CleanupAsk) *CleanupAsk {
	var some []*CleanupAsk
	for _, a := range asks {
		if a != nil {
			some = append(some, a)
		}
	}
	if len(some) < 2 {
		if len(some) == 1 {
			return some[0]
		}
		return nil
	}
	var texts []string
	for _, a := range some {
		texts = append(texts, a.Text)
	}
	return &CleanupAsk{Text: strings.Join(texts, "\n\n"), Sent: func() {
		for _, a := range some {
			a.Sent()
		}
	}}
}

// QueueRunawayReminder is the reminder of an unfixed runaway in Personal mode,
// which never holds a Stop.
func QueueRunawayReminder(logger *log.Logger, provider, nativeSession string, ask *CleanupAsk) {
	if ask != nil {
		queueWarnings(logger, provider, nativeSession, ask.Text)
		ask.Sent()
	}
}

// QueueStorageAdvisory is the cleanup request in Personal mode, which never
// holds a Stop: it is queued like the end-of-run review's advisory, for the
// harness's next model-facing hook.
func QueueStorageAdvisory(logger *log.Logger, provider, session, nativeSession string) {
	queueCleanupAdvisory(logger, provider, nativeSession, StorageCleanupAsk(logger, provider, session))
}

func queueCleanupAdvisory(logger *log.Logger, provider, nativeSession string, ask *CleanupAsk) {
	if ask == nil {
		return
	}
	note, _ := DeliverNotices(true, "", "", []AgentNotice{findingNotice("storage", "storage-cleanup", "files this session created",
		ask.Text, "Remove only the listed paths that were scratch for this task; keep anything the developer asked for.")})
	queueWarnings(logger, provider, nativeSession, note)
	ask.Sent()
}

// StorageSessionEnd binds the child to the generation observed at dispatch.
// The child must recheck it under lock in case the session resumed. The
// generation alone cannot prove which run emitted a delayed native event.
func StorageSessionEnd(logger *log.Logger, provider, session string) {
	defer storageGuard(logger, "session end")
	s := storageStore()
	if s == nil || session == "" {
		return
	}
	sess, err := s.Session(provider, session)
	if err != nil {
		logger.Printf("storage cleanup: read session: %v", err)
		return
	}
	if sess == nil || sess.Generation == 0 {
		return
	}
	self, ok := selfBinary(logger, storageSelfOverride, "storage cleanup")
	if !ok {
		return
	}
	cmd := exec.Command(self, "storage", "collect", "--provider", provider, "--session", session,
		"--generation", strconv.FormatUint(sess.Generation, 10))
	cmd.Env = os.Environ()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.SysProcAttr = detachAttr()
	if err := storageStart(cmd); err != nil {
		logger.Printf("storage cleanup: start the collect child: %v", err)
		return
	}
	if cmd.Process != nil {
		go func() { _ = cmd.Wait() }()
	}
}
