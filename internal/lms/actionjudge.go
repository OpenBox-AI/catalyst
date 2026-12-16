package lms

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const (
	codingAgentJudge = "coding-agent"
	jevStyleJudge    = "jev-style"
	jevStyleModel    = "Jev-Style-0.8B-v3-Q4_K_M"
)

// ActionJudgeSelection is the comparable configuration snapshot bound to one
// decision. Session extraction and other non-judging operations keep their own selectors.
type ActionJudgeSelection struct {
	Adapter string
	Checker Selection

	endpoint    string
	executable  string
	profileHome string
	managedPath string
}

type actionJudgeConfig struct {
	Adapter  string `json:"adapter"`
	Endpoint string `json:"endpoint"`
}

// ActionJudge is the synchronous per-action judgment boundary. Implementations
// return verdicts normalized against AdjudicationInput. Scores are optional and
// aligned by item index, including when delivery fails after a partial answer.
type ActionJudge interface {
	JudgeAction(context.Context, Session, AdjudicationInput) (ActionJudgment, error)
}

type ActionJudgment struct {
	AdjudicationResult
	Scores []ActionJudgeScore
	// Failures holds, by item index, why the judge could not score an item,
	// and nil for an item it scored. A failed item's verdict is the judge's
	// fallback, never a decision. Empty means every answered item was scored.
	Failures []error
	// Exchanges counts the scorer questions asked for this request. A judge
	// that asks one question per item never covers two items in one question.
	Exchanges int
}

// ActionJudgeScore holds validated, content-free scorer observations.
type ActionJudgeScore struct {
	Answer        string
	Probabilities map[string]float64
	RoundTripMS   float64
}

// ResolveActionJudge selects the on-device evaluator. A legacy coding-agent
// adapter setting cannot redirect first-pass evidence to a vendor.
func ResolveActionJudge(_ string) ActionJudgeSelection {
	s := ActionJudgeSelection{Adapter: jevStyleJudge}
	var choice actionJudgeConfig
	if home, managed, isolated := actionJudgeFixture(); isolated {
		fixture, err := LoadInference()
		if err != nil || (len(fixture.ActionJudge) != 0 && json.Unmarshal(fixture.ActionJudge, &choice) != nil) {
			s.Checker.Reason = "invalid action judge settings"
			return s
		}
		if choice.Adapter != "" && choice.Adapter != jevStyleJudge && choice.Adapter != codingAgentJudge {
			s.Checker.Reason = "unknown action judge adapter"
			return s
		}
		s.profileHome, s.managedPath = home, managed
	}
	return selectJevStyleJudge(s, choice)
}

func actionJudgeFixture() (home, managed string, ok bool) {
	if !devconfig.DevBuild() || devconfig.RunningAdminEngine() {
		return "", "", false
	}
	managed = os.Getenv(devconfig.EnvManagedConfig)
	if !filepath.IsAbs(managed) || managed != devconfig.ManagedConfigPath() || !filepath.IsAbs(os.Getenv(devconfig.EnvHome)) {
		return "", "", false
	}
	identity, err := devconfig.ResolveHomeIdentity()
	if err != nil || identity.IsReal || len(identity.Real) == 0 {
		return "", "", false
	}
	return identity.Canonical, devconfig.CanonicalPath(managed), true
}

func selectJevStyleJudge(s ActionJudgeSelection, choice actionJudgeConfig) ActionJudgeSelection {
	s.Checker = Selection{Provider: jevStyleJudge, Model: jevStyleModel}
	if choice.Endpoint != "" && s.profileHome != "" {
		if !validJevStyleEndpoint(choice.Endpoint) {
			s.Checker.Reason = "invalid Jev scorer endpoint"
			return s
		}
		s.endpoint = choice.Endpoint
		return s
	}
	engine := devconfig.AdminEnginePath()
	executable := filepath.Join(filepath.Dir(engine), JevBundleDir, jevExecutableName())
	weight, err := InstalledJevWeight(filepath.Dir(executable))
	if engine == "" || err != nil || devconfig.CheckAdminOwned(executable) != nil ||
		devconfig.CheckAdminOwned(filepath.Join(filepath.Dir(executable), weight.Name)) != nil {
		s.Checker.Reason = "Jev-Style runtime is not installed in the protected engine"
		return s
	}
	s.executable = executable
	if weight.Name == JevLargeFile {
		s.Checker.Model = jevLargeModel
	}
	return s
}

// NewActionJudge returns nil for a selection that cannot run. Runtime failure
// is reported by the selected judge without falling back to another model.
func NewActionJudge(selection ActionJudgeSelection, logger *log.Logger) ActionJudge {
	if selection.Checker.Reason != "" || selection.Checker.Provider == "" {
		return nil
	}
	switch selection.Adapter {
	case codingAgentJudge:
		return codingAgentActionJudge{client: &Client{Logger: logger, Selection: selection.Checker}}
	case jevStyleJudge:
		return newJevStyleJudge(selection)
	}
	return nil
}

type codingAgentActionJudge struct{ client *Client }

func (j codingAgentActionJudge) JudgeAction(ctx context.Context, sess Session, input AdjudicationInput) (out ActionJudgment, err error) {
	answer, err := j.client.Do(ctx, sess, OpJudge, JudgePayload{Family: FamilyAdjudication, Adjudication: &input})
	if err != nil {
		return out, err
	}
	if answer.Decode(&out.AdjudicationResult) != nil {
		return out, invalidOutput("invalid coding agent adjudication")
	}
	return out, nil
}
