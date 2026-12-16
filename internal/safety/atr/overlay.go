package atr

import (
	"embed"
	"fmt"
	"sort"
	"strings"
)

// The local overlay is a few OpenBox-authored rules in the ATR format,
// loaded beside the pinned runtime corpus. Each backs up one true positive
// that only a vendored rule without a blocking response action covered. The
// vendored rule text and the corpus pin stay unchanged.
//
//go:embed overlay/*.yaml
var overlayFS embed.FS

const (
	// OverlayIDPrefix marks an overlay rule's id. Upstream ATR ids are
	// dated by year; the 9000 block is never issued, and the id still has
	// the ATR-NNNN-NNNNN shape that findings and checker evidence require.
	OverlayIDPrefix = "ATR-9000-"
	// OverlaySource is the source marker every overlay rule carries.
	OverlaySource = "openbox-local-overlay"
)

// LoadOverlay parses the local overlay rules and checks their markers: the
// id prefix, the source marker, and a blocking response action.
func LoadOverlay() (*Corpus, error) {
	c, err := loadCorpus(overlayFS, "overlay", RuntimeTag, nil)
	if err != nil {
		return nil, err
	}
	for _, r := range c.Rules {
		switch {
		case !strings.HasPrefix(r.ID, OverlayIDPrefix):
			return nil, fmt.Errorf("atr: overlay rule %s lacks the %s prefix", r.ID, OverlayIDPrefix)
		case r.Source != OverlaySource:
			return nil, fmt.Errorf("atr: overlay rule %s lacks source %q", r.ID, OverlaySource)
		case !r.BlockEligible():
			return nil, fmt.Errorf("atr: overlay rule %s has no blocking response action", r.ID)
		}
	}
	return c, nil
}

// LoadRuntimeWithOverlay loads the runtime corpus that the native hook and
// the MCP wrapper enforce: the pinned PanGuard runtime corpus plus the local
// overlay. The corpus tag stays the pinned one.
func LoadRuntimeWithOverlay() (*Corpus, error) {
	c, err := LoadRuntime()
	if err != nil {
		return nil, err
	}
	overlay, err := LoadOverlay()
	if err != nil {
		return nil, err
	}
	for _, r := range overlay.Rules {
		if _, dup := c.byID[r.ID]; dup {
			return nil, fmt.Errorf("atr: overlay rule %s collides with the %s corpus", r.ID, c.Tag)
		}
		c.byID[r.ID] = r
		c.Rules = append(c.Rules, r)
	}
	sort.Slice(c.Rules, func(i, j int) bool { return c.Rules[i].ID < c.Rules[j].ID })
	return c, nil
}
