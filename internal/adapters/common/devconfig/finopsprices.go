package devconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// EnvFinopsPriceUpdates overrides the daily FinOps price-list download when
// set: 1/true/yes/on turns it on, and any other value turns it off.
const EnvFinopsPriceUpdates = "OPENBOX_FINOPS_PRICE_UPDATES"

const finopsPricesFileName = "finops-prices.json"

type finopsPricesFile struct {
	Updates bool `json:"updates"`
}

// FinopsPriceUpdates is the machine-wide choice to download the public LLM
// price list for local FinOps estimates, and where it came from: "env",
// "user" or "default" (on). A damaged file reads as the default, with its error.
func FinopsPriceUpdates() (on bool, source string, err error) {
	if v, ok := os.LookupEnv(EnvFinopsPriceUpdates); ok && v != "" {
		return IsTruthy(v), "env", nil
	}
	home, err := Home()
	if err != nil {
		return true, "default", err
	}
	raw, err := ReadRegular(filepath.Join(home, finopsPricesFileName), 4<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return true, "default", nil
	}
	if err != nil {
		return true, "default", err
	}
	var f finopsPricesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return true, "default", fmt.Errorf("%s: %w", finopsPricesFileName, err)
	}
	return f.Updates, "user", nil
}

// SetFinopsPriceUpdates writes the machine-wide choice.
func SetFinopsPriceUpdates(on bool) error {
	home, err := ensureHome()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(finopsPricesFile{Updates: on})
	if err != nil {
		return err
	}
	path := filepath.Join(home, finopsPricesFileName)
	if err := atomicfile.Write(path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}
