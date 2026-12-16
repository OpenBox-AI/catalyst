package setuptransaction

import (
	"errors"
	"os"
	"slices"
)

// WindowsTask records the task's actual scheduler state at the beginning of
// setup. Expected contains definitions that setup may have registered since
// then. Registering each candidate is a write-ahead operation.
type WindowsTask struct {
	Name     string   `json:"name"`
	Exists   bool     `json:"exists"`
	XML      string   `json:"xml,omitempty"`
	Enabled  bool     `json:"enabled"`
	Expected []string `json:"expected,omitempty"`
}

func ExpectWindowsTask(path, definition string) error {
	dir := os.Getenv(Env)
	if dir == "" {
		return nil
	}
	if definition == "" {
		return errors.New("empty expected Windows task definition")
	}
	return Update(dir, func(s *State) error {
		for _, service := range s.Services {
			if service.Path != path || service.Windows == nil {
				continue
			}
			if !slices.Contains(service.Windows.Expected, definition) {
				service.Windows.Expected = append(service.Windows.Expected, definition)
			}
			return nil
		}
		return errors.New("previous Windows task state was not recorded")
	})
}
