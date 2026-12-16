// Package protectionpause is the record of a confirmed Pause OpenBox: the
// lasting grant under which OpenBox's hooks return without checking, those in
// the administrator-owned files included, which Pause never edits.
//
// A hook stands down only on a pause record sealed with the developer's
// out-of-band confirmation (approvalsig.SealConfirmed), bound to the OpenBox
// home, the pause's protection transaction, and the current live generation of
// the home's pause key in the settings seal generation store. Retire moves
// that generation on, so the seal of a pause that ended never verifies again,
// even when a copy of its protection-lifecycle folder is written back. A
// record that is missing, unsigned, edited, from another home or an earlier
// pause, or one whose signer or generations cannot be reached, never suspends
// a hook.
package protectionpause

import (
	"errors"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// Kind is the record kind of a pause's seal.
const Kind = "protection.pause"

// Key is the pause's key in its home's generation scope. Like a demotion's,
// its generation is odd while a confirmed pause is live and even once that
// pause was retired.
const Key = "pause"

// Summary is the pause as the developer reads it.
const Summary = "Pause OpenBox monitoring and protection on this computer"

// Effects is every effect of a pause. The Windows consent window that signs
// the record shows it as the record's own text (its heading is only the
// program's words), so the one window names everything Pause changes, not
// only the record.
const Effects = "OpenBox's hooks stop checking, its background services stop, and its " +
	"provider and system proxy routing is removed until you resume OpenBox"

func init() {
	approvalsig.DeclareLasting(Kind)
	approvalsig.RegisterKind(Kind, nil, describe)
}

// fields is what a pause's seal signs.
type fields struct {
	// Home is the OpenBox home, with every link followed.
	Home string `json:"home"`
	// Transaction is the pause's protection transaction.
	Transaction string `json:"transaction"`
	// Epoch, Gen and Nonce are the pause key's generation the seal was made
	// for, and the nonce it was made with where the store keeps one.
	Epoch string `json:"epoch"`
	Gen   uint64 `json:"gen"`
	Nonce string `json:"nonce,omitempty"`
}

// describe is how a pause's seal reads in the consent window that signs it.
func describe(body []byte) (string, error) {
	var f fields
	if err := approvalsig.DecodeBody(body, &f); err != nil {
		return "", err
	}
	return Summary + ": " + Effects + "\n  OpenBox home: " + approvalsig.Quote(f.Home, 0), nil
}

// CanonicalHome is home with every link followed, so the hook and the command
// that sealed the pause name one folder however each reached it.
func CanonicalHome(home string) (string, error) {
	return filepath.EvalSymlinks(filepath.Clean(home))
}

// Scope is the generation scope of the pause of the OpenBox home canonical.
func Scope(canonical string) string { return "protection:" + canonical }

func live(g weakening.Generations) bool { return g.Gens[Key]%2 == 1 }

// Sealed reports whether sig is the confirmed seal of the live pause of home:
// signed over this home, transaction and the pause key's current generation.
func Sealed(home, transaction, sig string) bool {
	if sig == "" {
		return false
	}
	canonical, err := CanonicalHome(home)
	if err != nil {
		return false
	}
	g, err := weakening.ReadScope(Scope(canonical))
	if err != nil || g.Epoch == "" || !live(g) {
		return false
	}
	// Unobserved: a paused hook stands down without writing anything, so the
	// check that lets it leaves no trace record either.
	return approvalsig.ValidUnobserved(Kind, fields{
		Home: canonical, Transaction: transaction, Epoch: g.Epoch,
		Gen: g.Gens[Key], Nonce: g.Nonces[Key],
	}, sig)
}

// Seal signs the pause of transaction in home with the developer's
// confirmation, bound to the next live generation of the home's pause key and
// the nonce it is made with, and moves the generation to it only after the
// confirmation was given. The seal is returned only when the store reached
// the generation and nonce signed for. A live generation left by an earlier
// pause that was never resumed is retired first.
func Seal(home, transaction string) (string, error) {
	canonical, err := CanonicalHome(home)
	if err != nil {
		return "", err
	}
	scope := Scope(canonical)
	g, err := weakening.ReadScope(scope)
	if err != nil {
		return "", err
	}
	if g.Epoch == "" {
		if g, err = weakening.AdvanceScope(scope, nil); err != nil {
			return "", err
		}
	}
	if live(g) {
		if g, err = weakening.AdvanceScope(scope, []string{Key}); err != nil {
			return "", err
		}
	}
	next := g.Gens[Key] + 1
	nonce := weakening.FreshNonce()
	sig, err := approvalsig.SealConfirmed(Kind, fields{
		Home: canonical, Transaction: transaction, Epoch: g.Epoch, Gen: next, Nonce: nonce,
	}, Summary)
	if err != nil {
		return "", err
	}
	after, err := weakening.AdvanceScopeSteps(scope, []weakening.Step{{Key: Key, Nonce: nonce}})
	if err != nil {
		return "", err
	}
	if after.Epoch != g.Epoch || after.Gens[Key] != next || after.Nonces[Key] != nonce {
		return "", errors.New("another OpenBox pause was recorded at the same time; run Pause again")
	}
	return sig, nil
}

// Retire moves home's pause generation past a live pause, so its seal never
// verifies again. A home with no live pause is left as it is.
func Retire(home string) error {
	canonical, err := CanonicalHome(home)
	if err != nil {
		return err
	}
	scope := Scope(canonical)
	g, err := weakening.ReadScope(scope)
	if err != nil || !live(g) {
		return err
	}
	_, err = weakening.AdvanceScope(scope, []string{Key})
	return err
}
