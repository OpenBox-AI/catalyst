package main

import (
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// The service's generations document is rewritten whole on every advance, as
// it is read and written under the service's own mutex; an advance of one key
// therefore carries every other key's generation as it was read, and no
// advance lowers any of them. (The mutex that makes the read and the write one
// step is serveGenerations'; this pins that the write never lowers what it
// read.)
func TestAnAdvanceThroughTheServiceNeverLowersAnotherKey(t *testing.T) {
	var held weakening.Doc
	load := func() (weakening.Doc, error) {
		out := weakening.Doc{}
		for scope, g := range held {
			c := weakening.Generations{Epoch: g.Epoch, Gens: map[string]uint64{}}
			for k, n := range g.Gens {
				c.Gens[k] = n
			}
			out[scope] = c
		}
		return out, nil
	}
	save := func(d weakening.Doc) error { held = d; return nil }
	advance := func(scope, key string) {
		t.Helper()
		rep := answerGenerations(approvalRequest{Gen: &generationsRequest{Advance: true, Scope: scope, Keys: []string{key}}}, load, save)
		if rep.Error != "" {
			t.Fatalf("advance: %s", rep.Detail)
		}
	}
	for i := range 20 {
		advance("/h/settings.json", "checks.x")
		advance("earned:/h/safety", "demotion:uploads")
		for scope, key := range map[string]string{"/h/settings.json": "checks.x", "earned:/h/safety": "demotion:uploads"} {
			if got := held[scope].Gens[key]; got != uint64(i+1) {
				t.Fatalf("round %d: %s %s = %d", i, scope, key, got)
			}
		}
	}
}
