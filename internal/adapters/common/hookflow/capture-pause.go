package hookflow

import (
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/capturepause"
)

func CaptureIntervals() capturepause.Intervals {
	home, err := devconfig.Home()
	if err != nil {
		return capturepause.Intervals{}
	}
	return capturepause.Read(home)
}
