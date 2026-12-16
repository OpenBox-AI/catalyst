package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	safetystore "github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

type transferJournalSource struct {
	dir  string
	owns func(string) bool
}

func transferJournalSources(src readindex.Sources) map[string]transferJournalSource {
	traces := func(name string) bool {
		return strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".jsonl.gz")
	}
	result := map[string]transferJournalSource{
		"trace": {src.TraceDir, traces},
		"findings": {src.FindingsDir, func(name string) bool {
			return strings.HasSuffix(name, ".jsonl") && safetystore.ValidSessionRef(strings.TrimSuffix(name, ".jsonl"))
		}},
		"alignment": {src.AlignmentDir, func(name string) bool { return strings.HasSuffix(name, ".jsonl") }},
	}
	if src.TraceDir != "" {
		result["trace-lms"] = transferJournalSource{filepath.Join(src.TraceDir, "lms"), func(name string) bool {
			return strings.HasPrefix(name, "trace-") && strings.HasSuffix(name, ".jsonl")
		}}
	}
	for key, base := range map[string]string{"enforcements": src.EnforcementPath, "advisories": src.AdvisoryPath} {
		if base != "" {
			result[key] = transferJournalSource{filepath.Dir(base), func(name string) bool {
				return hookflow.IsSegmentName(base, name)
			}}
		}
	}
	for provider, dir := range src.SessionDirs {
		result["sessions-"+provider] = transferJournalSource{dir, func(name string) bool {
			key, ok := strings.CutSuffix(name, ".json")
			return ok && len(key) == 64 && validTransferHex(key)
		}}
	}
	return result
}

func transferJournalTarget(home, name string) (string, bool) {
	const prefix = "journal/"
	if !strings.HasPrefix(name, prefix) {
		return "", false
	}
	key, file, ok := strings.Cut(strings.TrimPrefix(name, prefix), "/")
	if !ok || file == "" || filepath.Base(file) != file || file == "." || file == ".." {
		return "", false
	}
	source, ok := transferJournalSources(indexSources(home))[key]
	if !ok || source.dir == "" || !source.owns(file) {
		return "", false
	}
	return filepath.Join(source.dir, file), true
}

func transferJournalNames(home string) ([]string, error) {
	var names []string
	for key, src := range transferJournalSources(indexSources(home)) {
		if src.dir == "" {
			continue
		}
		entries, err := os.ReadDir(src.dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, item := range entries {
			if !item.IsDir() && src.owns(item.Name()) {
				names = append(names, "journal/"+key+"/"+item.Name())
			}
		}
	}
	slices.Sort(names)
	return names, nil
}
