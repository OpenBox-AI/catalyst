package lms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// CheckSelection tries the draft settings with the same isolated CLI used by
// inference. A draft must not update the saved provider's readiness or history.
func CheckSelection(ctx context.Context, s Selection) error {
	ctx, cancel := context.WithTimeout(ctx, DefaultDeadline)
	defer cancel()
	check := &Operation{Name: "availability", Instructions: "Answer the availability check briefly.", Input: "Reply with OK."}
	_, err := schedule(ctx, Session{}, check, func(ctx context.Context, started func(int) error) (Result, error) {
		reply, err := executeCLI(ctx, s, check, started)
		if err == nil && len(bytes.TrimSpace(reply.Answer)) == 0 {
			return nil, invalidOutput("the provider returned an empty reply")
		}
		return nil, err
	})
	var failure *Error
	if errors.As(err, &failure) {
		switch failure.Code {
		case CodeTimeout:
			return errors.New("the availability check timed out")
		case CodeQueuePressure, CodeBusy:
			return errors.New("the inference queue is busy")
		case CodeRefusal:
			return errors.New("the provider declined the check")
		}
		if failure.Message != "" {
			return errors.New(failure.Message)
		}
	}
	return err
}

type availabilityRecord struct {
	Selection Selection `json:"selection,omitzero"`
	Account   string    `json:"account_generation,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Code      string    `json:"code"`
	At        time.Time `json:"at"`
}

// UnavailableCode is the reason err says the model cannot serve any request
// now (no helper, a rejected or incompatible helper, the model not ready), or
// "" when err is nil or a fault of this one request (a deadline, a refusal).
func UnavailableCode(err error) string {
	if err == nil {
		return ""
	}
	if u, ok := AsUnavailable(err); ok {
		if u.Code == UnavailableDeadline {
			return ""
		}
		return u.Code
	}
	var le *Error
	if errors.As(err, &le) && (le.Code == CodeModelNotReady || le.Code == CodeRateLimited) {
		return le.Code
	}
	return ""
}

func RecordProviderAvailability(s Selection, err error) {
	if !IsCheckerProvider(s.Provider) {
		return
	}
	path, e := homeFile("inference-" + s.Provider + "-availability.json")
	if e != nil {
		return
	}
	if err == nil {
		_ = os.Remove(path)
		return
	}
	code := UnavailableCode(err)
	if code == "" {
		return
	}
	r := availabilityRecord{Code: code, At: time.Now().UTC(), Selection: s}
	if devconfig.HasBundledProviderRuntimes() {
		r.Account = bundledAccountGeneration(s.Provider)
	}
	var le *Error
	if errors.As(err, &le) {
		r.Reason = le.Message
	}
	b, _ := json.Marshal(r)
	_ = writeFile0600(path, b)
}
func KnownUnavailable(provider string) string {
	if !IsCheckerProvider(provider) {
		return ""
	}
	if devconfig.HasBundledProviderRuntimes() {
		if _, err := devconfig.BundledProviderRuntimeMetadata(binaryNames[provider]); err != nil {
			return CodeModelNotReady
		}
	} else if _, err := binary(provider); err != nil {
		return CodeModelNotReady
	}
	return recentAvailability(provider).Code
}
func recentAvailability(provider string) availabilityRecord {
	path, err := homeFile("inference-" + provider + "-availability.json")
	if err != nil {
		return availabilityRecord{}
	}
	raw, err := devconfig.ReadRegular(path, 4096)
	if err != nil {
		return availabilityRecord{}
	}
	var rec availabilityRecord
	if json.Unmarshal(raw, &rec) != nil || time.Since(rec.At) > 5*time.Minute ||
		devconfig.HasBundledProviderRuntimes() && rec.Account != bundledAccountGeneration(provider) {
		return availabilityRecord{}
	}
	return rec
}

type servedRecord struct {
	Selection Selection
	Model     string
}

func recordServed(s Selection, model string) {
	if len(model) > 256 || model == "" || !IsCheckerProvider(s.Provider) {
		return
	}
	path, err := homeFile("inference-" + s.Provider + "-last.json")
	if err != nil {
		return
	}
	data, _ := json.Marshal(servedRecord{s, model})
	_ = writeFile0600(path, data)
}
func lastServed(s Selection) string {
	path, err := homeFile("inference-" + s.Provider + "-last.json")
	if err != nil {
		return ""
	}
	data, err := devconfig.ReadRegular(path, 4096)
	var r servedRecord
	if err != nil || json.Unmarshal(data, &r) != nil || r.Selection != s {
		return ""
	}
	return r.Model
}
