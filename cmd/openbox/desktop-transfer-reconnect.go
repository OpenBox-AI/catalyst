package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

type portableTransferProviderSetup struct {
	Provider         string                            `json:"provider"`
	ContentCapture   *bool                             `json:"contentCapture,omitempty"`
	FinOps           *bool                             `json:"finops,omitempty"`
	LocalConstraints *portableTransferLocalConstraints `json:"localConstraints,omitempty"`
}

type portableTransferLocalConstraints struct {
	Enabled *bool  `json:"enabled,omitempty"`
	Action  string `json:"action,omitempty"`
}

func (lc *portableTransferLocalConstraints) valid() bool {
	return lc == nil || lc.Action == "" || lc.Action == devconfig.LocalActionBlock || lc.Action == devconfig.LocalActionNotify
}

type transferRecovery struct {
	HistoryAvailable        bool                  `json:"historyAvailable"`
	SetupChoices            []configChangeRequest `json:"setupChoices,omitempty"`
	SetupChoicesUnavailable bool                  `json:"setupChoicesUnavailable,omitempty"`
}

func transferRecoveryReport(home string) (transferRecovery, error) {
	available, err := transferHasHistory(home)
	if err != nil || !available {
		return transferRecovery{}, err
	}
	choices, err := restoredSetupChoices(home)
	return transferRecovery{HistoryAvailable: true, SetupChoices: choices, SetupChoicesUnavailable: err != nil}, nil
}

// loadTransferDevSetup reads the saved values from the canonical user file.
// The effective resolver can also return managed, environment and default
// values. Those do not represent an explicit preference to transfer.
func loadTransferDevSetup(path string) (devconfig.DevConfig, error) {
	var cfg devconfig.DevConfig
	data, err := devconfig.ReadRegularNoFollow(path, 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, errors.New("invalid source setup")
	}
	return cfg, nil
}

func captureSetupChoices(home string) ([]portableTransferProviderSetup, error) {
	var choices []portableTransferProviderSetup
	for _, tool := range provider.Supported() {
		dir := filepath.Join(home, tool)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return nil, errors.New("invalid source provider directory")
		}
		cfg, err := loadTransferDevSetup(filepath.Join(dir, "dev.json"))
		if err != nil {
			return nil, err
		}
		var local *portableTransferLocalConstraints
		if lc := cfg.LocalConstraints; lc != nil && (lc.Enabled != nil || lc.Action != "") {
			local = &portableTransferLocalConstraints{Enabled: lc.Enabled, Action: lc.Action}
		}
		if cfg.ContentCapture != nil || cfg.Finops != nil || local != nil {
			choices = append(choices, portableTransferProviderSetup{
				Provider: tool, ContentCapture: cfg.ContentCapture, FinOps: cfg.Finops, LocalConstraints: local,
			})
		}
	}
	return choices, nil
}

func providerSetupRequests(choices []portableTransferProviderSetup) ([]configChangeRequest, error) {
	supported := provider.Supported()
	seen := make(map[string]bool, len(supported))
	result := make([]configChangeRequest, 0, len(supported))
	for _, choice := range choices {
		if !slices.Contains(supported, choice.Provider) || seen[choice.Provider] {
			return nil, errors.New("invalid or duplicate source provider")
		}
		if !choice.LocalConstraints.valid() {
			return nil, errors.New("unsupported source local rule action")
		}
		seen[choice.Provider] = true
		request := configChangeRequest{Provider: choice.Provider, Changes: make(map[string]json.RawMessage)}
		setBool := func(key string, value *bool) {
			if value != nil {
				request.Changes[key] = strconv.AppendBool(nil, *value)
			}
		}
		setBool("content_capture", choice.ContentCapture)
		setBool("finops", choice.FinOps)
		if lc := choice.LocalConstraints; lc != nil {
			setBool("local_constraints.enabled", lc.Enabled)
			if lc.Action != "" {
				request.Changes["local_constraints.action"] = strconv.AppendQuote(nil, lc.Action)
			}
		}
		if len(request.Changes) != 0 {
			result = append(result, request)
		}
	}
	return result, nil
}

func readPortableTransferSetup(home string) (portableTransferSetup, error) {
	var setup portableTransferSetup
	data, err := devconfig.ReadRegularNoFollow(filepath.Join(home, "transfer-setup.json"), 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return setup, nil
	}
	if err != nil {
		return setup, err
	}
	if err := decodeTransferJSON(data, &setup); err != nil {
		return setup, err
	}
	if !slices.Contains([]string{"", devconfig.ModeStandalone, devconfig.ModeCloud}, setup.Mode) {
		return setup, errors.New("unsupported source mode")
	}
	if !setup.LocalConstraints.valid() {
		return setup, errors.New("unsupported source local rule action")
	}
	return setup, nil
}

// restoredSetupChoices returns proposed values for user review. Callers apply
// accepted requests through the normal config setter and consent flow.
func restoredSetupChoices(home string) ([]configChangeRequest, error) {
	restored, err := transferHasHistory(home)
	if err != nil || !restored {
		return nil, err
	}
	setup, err := readPortableTransferSetup(home)
	if err != nil {
		return nil, err
	}
	return providerSetupRequests(setup.Providers)
}
