package main

import (
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

func (a *app) approveDeployment(item weakening.Item, prepare func() error) (string, error) {
	plan := weakening.NewPlan([]weakening.Item{item})
	if len(plan.NeedsConfirmation()) != 0 {
		e, release := confirmLastingRecords(a.stderr, "OpenBox enrollment", weakening.Summary(item.Key, item.New))
		if e != nil {
			return "", devconfig.ErrEnrollment
		}
		defer release()
	}
	seals, err := plan.ExecuteAfterConfirmation("", prepare)
	if err != nil {
		return "", err
	}
	sig := seals[item.Scope][item.Key]
	if sig == "" {
		return "", devconfig.ErrEnrollment
	}
	return sig, nil
}
