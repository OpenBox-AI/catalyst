// Package cloudlink links a coding agent on a cloud machine to the
// developer's own Catalyst: the cloud machine reads rules, asks questions and
// sends history, and never approves anything. The store and the server run on
// the developer's computer; the client runs on the cloud machine
// (docs/architecture.md).
package cloudlink

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"
)

const (
	// DefaultAddr is where the server listens. It is loopback only: a tunnel,
	// if the developer wants one, is their own.
	DefaultAddr = "127.0.0.1:8791"
	// AgentID is the agent every cloud session is stored under, so no cloud
	// thread shares a scope with a local session.
	AgentID = "cloud-thread"
	// Provider is the one coding agent the link serves today.
	Provider = "claude-code"

	// EnvURL and EnvKey configure the cloud machine. The key may be left out
	// when the cloud environment adds it to requests outside the machine.
	EnvURL = "OPENBOX_CLOUD_LINK_URL"
	EnvKey = "OPENBOX_CLOUD_LINK_KEY"

	// AskLife is how long a question stays open, and how long an Allow once
	// waits for its retry.
	AskLife = time.Hour
	// MaxWait bounds how long the server holds one ask request open.
	MaxWait = 25 * time.Second

	maxBody       = 3 << 20
	maxRuleFile   = 4 << 20
	maxResponse   = 20 << 20
	maxOpenAsks   = 50
	maxAsks       = 500
	askRetention  = 30 * 24 * time.Hour
	maxSummary    = 600
	maxAction     = 6000
	maxThreads    = 2000
	maxCursors    = 2000
	maxRefs       = 256
	maxHistoryRow = 1 << 20
)

// Ask statuses.
const (
	StatusWaiting = "waiting"
	StatusOnce    = "once"
	StatusNo      = "no"
	StatusExpired = "expired"
)

// Rules is the saved rule files, as they are on the developer's computer. A file that does not exist is empty.
type Rules struct {
	Version  string `json:"version"`
	User     string `json:"user,omitempty"`
	UserLock string `json:"user_lock,omitempty"`
	// Connected has the tag of every repository the developer connected, made
	// with Salt. So the connector knows without asking that another one has no
	// rules of its own, and an agent that reads the answer is not told the names.
	// The salt is sent because a cloud machine may not hold the key.
	Salt      string   `json:"salt"`
	Connected []string `json:"connected,omitempty"`
	// NoText says the developer has content capture off: history goes without
	// commands, output and file content.
	NoText bool `json:"no_text,omitempty"`
	// Repos has the rules of the connected repositories that were asked for. One
	// that is left out could not be read.
	Repos map[string]RepoRules `json:"repos,omitempty"`
}

// Known reports that r is an answer, and one that Has can read.
func (r Rules) Known() bool { return r.Version != "" && r.Salt != "" }

// Has reports whether repo is one the developer connected.
func (r Rules) Has(repo string) bool {
	return repo != "" && slices.Contains(r.Connected, repoTag(r.Salt, repo))
}

func repoTag(salt, repo string) string {
	m := hmac.New(sha256.New, []byte(salt))
	m.Write([]byte(repo))
	return hex.EncodeToString(m.Sum(nil))
}

// RepoRules is one repository's rule file and its lock.
type RepoRules struct {
	Rules string `json:"rules,omitempty"`
	Lock  string `json:"lock,omitempty"`
}

// AskRequest asks the developer about one held action. Session and Question
// identify it: sending it again never asks twice, it returns the answer.
type AskRequest struct {
	Session  string `json:"session"`
	Repo     string `json:"repo,omitempty"`
	Question string `json:"question"`
	// Refs name the findings behind the question in the thread's history.
	Refs    []string `json:"refs,omitempty"`
	Tool    string   `json:"tool,omitempty"`
	Summary string   `json:"summary"`
	// Action is what an Allow once would let run, redacted. A question without
	// it is refused: the developer would approve something they cannot see.
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
	// WaitMS holds the request open for an answer, up to MaxWait.
	WaitMS int64 `json:"wait_ms,omitempty"`
}

// AskReply is where the question stands.
type AskReply struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// HistoryRequest is whole lines of one trace file, from Offset.
type HistoryRequest struct {
	Machine string `json:"machine"`
	Repo    string `json:"repo,omitempty"`
	File    string `json:"file"`
	Offset  int64  `json:"offset"`
	Data    string `json:"data"`
}

// HistoryReply is the offset the server wants next.
type HistoryReply struct {
	Next int64 `json:"next"`
}
