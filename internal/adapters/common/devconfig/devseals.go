package devconfig

import (
	"fmt"
	"path/filepath"
	"sort"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// A dev.json value that lowers protection below what the default or an
// unlocked managed value gives counts only sealed, like a safety settings
// value (package weakening): local secret detection off, the organization's
// rules off, local goal and constraint checks off, or those checks notifying
// where the managed default blocks. Only `openbox config set` (the desktop
// app's settings) writes them, sealed after the developer's out-of-band
// confirmation. An unsealed lowering value is ignored, the stricter value
// stands, and doctor names it (UnsealedAt). The other dev.json switches are
// not sealed: content_capture, telemetry, finops and realtime_flush choose
// what is recorded and sent (privacy and delivery, never a check);
// findings and check_reads default off, so turning them off returns to the
// default; approval_hold_ms only shortens the wait before an undecided call
// is denied.

// Keys of the dev.json values that can lower protection, as seals name them.
const (
	KeySecretDetection         = "secret_detection"
	KeyOrgConstraints          = "org_constraints"
	KeyLocalConstraintsEnabled = "local_constraints.enabled"
	KeyLocalConstraintsAction  = "local_constraints.action"
	KeyAutonomousJudging       = "local_constraints.autonomous_judging"
	KeyUnifiedJudging          = "local_constraints.unified_judging"
)

// SealedKeys are the dev.json keys whose lowering value counts only sealed.
var SealedKeys = []string{KeySecretDetection, KeyOrgConstraints, KeyLocalConstraintsEnabled, KeyLocalConstraintsAction, KeyAutonomousJudging, KeyUnifiedJudging}

func init() {
	weakening.SetFallback(weakening.FileStore{Path: func() (string, error) {
		home, err := Home()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, weakening.FileName), nil
	}})
}

// sealScope is the dev.json file's absolute path, the scope its seals bind.
func sealScope(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// sealedValues is every sealable key c sets, with its value as a seal signs
// it.
func sealedValues(c DevConfig) map[string]string {
	out := map[string]string{}
	if c.SecretDetection != nil {
		out[KeySecretDetection] = boolString(*c.SecretDetection)
	}
	if c.OrgConstraints != nil {
		out[KeyOrgConstraints] = boolString(*c.OrgConstraints)
	}
	if lc := c.LocalConstraints; lc != nil {
		if lc.Enabled != nil {
			out[KeyLocalConstraintsEnabled] = boolString(*lc.Enabled)
		}
		if lc.Action != "" {
			out[KeyLocalConstraintsAction] = lc.Action
		}
		if lc.UnifiedJudging != nil {
			out[KeyUnifiedJudging] = boolString(*lc.UnifiedJudging)
		}
		if lc.AutonomousJudging != nil {
			out[KeyAutonomousJudging] = boolString(*lc.AutonomousJudging)
		}
	}
	return out
}

// lowers reports whether value of key is below base, the value the layers
// under the user's file give.
func lowers(key, value, base string) bool {
	rv, okV := weakening.Rank(key, value)
	rb, okB := weakening.Rank(key, base)
	return okV && okB && rv < rb
}

// userValueCounts reports whether the user's dev.json at path may set key to
// value over base: a value that does not lower protection always may, a
// lowering one only with a good seal at the key's current generation.
func userValueCounts(path string, c DevConfig, key, value, base string) bool {
	if !lowers(key, value, base) {
		return true
	}
	var v weakening.View
	return v.Check(sealScope(path), key, value, c.Seals[key]) == nil
}

// sealedBool is a boolean field's sealable key, or "" for one that is not
// sealed.
func sealedBool(fieldName string) string {
	switch fieldName {
	case KeySecretDetection, KeyOrgConstraints:
		return fieldName
	}
	return ""
}

// userBoolCounts is userValueCounts for a boolean field over base.
func userBoolCounts(path string, c DevConfig, fieldName string, v, base bool) bool {
	key := sealedBool(fieldName)
	return key == "" || userValueCounts(path, c, key, boolString(v), boolString(base))
}

// sealedBase is the value of each sealable key below the user's file: the
// unlocked managed value, else the default. A locked or broken managed value
// is not here: the user's file does not count under it.
func sealedBase() map[string]string {
	base := map[string]string{
		KeySecretDetection:         "true",
		KeyOrgConstraints:          "true",
		KeyLocalConstraintsEnabled: "true",
		KeyLocalConstraintsAction:  LocalActionNotify,
		KeyAutonomousJudging:       "false",
		KeyUnifiedJudging:          "false",
	}
	m := cachedManaged()
	if !m.readable {
		return base
	}
	for k, v := range sealedValues(m.cfg.DevConfig) {
		field := k
		if k == KeyLocalConstraintsEnabled || k == KeyLocalConstraintsAction || k == KeyAutonomousJudging || k == KeyUnifiedJudging {
			field = "local_constraints"
		}
		if k != KeyUnifiedJudging && m.keys[field] {
			base[k] = v
		}
	}
	return base
}

// UnsealedAt lists, one line each, the values of the dev.json at path that
// lower protection and were ignored for want of a good seal.
func UnsealedAt(path string) ([]string, error) {
	cfg, err := Load(path)
	if err != nil {
		return nil, err
	}
	return unsealedIn(path, cfg), nil
}

func unsealedIn(path string, cfg DevConfig) []string {
	if cachedManaged().broken {
		return nil // every sealable key is locked at its strictest
	}
	base := sealedBase()
	vals := sealedValues(cfg)
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		if lockedByManaged(k) || userValueCounts(path, cfg, k, vals[k], base[k]) {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s=%s ignored: it lowers protection and was not set with your confirmation (or a later change withdrew it), so %s stays in force; change it in the OpenBox app's settings (openbox config set)",
			path, k, vals[k], base[k]))
	}
	return out
}

// lockedByManaged reports a sealable key a readable managed file locks.
func lockedByManaged(key string) bool {
	m := cachedManaged()
	if !m.readable {
		return false
	}
	if key == KeyLocalConstraintsEnabled || key == KeyLocalConstraintsAction || key == KeyAutonomousJudging || key == KeyUnifiedJudging {
		return m.locked["local_constraints"] && m.cfg.LocalConstraints != nil
	}
	return m.locked[key] && m.keys[key]
}

// SealItems is how writing next over cur, the dev.json at path, in which
// the caller sets keys, moves its sealable keys: one item per sealable key
// the caller sets or whose value changes, with whether the new value lowers
// protection. A lowering value the caller sets is sealed by the write (after
// the developer's confirmation) even when the file already held it unsealed;
// one the caller does not set keeps its seal as it is. For
// weakening.NewPlan.
func SealItems(path string, cur, next DevConfig, keys []string) []weakening.Item {
	base := sealedBase()
	old, vals := sealedValues(cur), sealedValues(next)
	set := map[string]bool{}
	for _, k := range keys {
		set[k] = true
	}
	scope := sealScope(path)
	var items []weakening.Item
	for _, k := range SealedKeys {
		if old[k] == vals[k] && !set[k] {
			continue
		}
		lowering := vals[k] != "" && lowers(k, vals[k], base[k])
		if lowering && !set[k] {
			continue // lowered by hand beside the caller's change
		}
		items = append(items, weakening.Item{
			Scope: scope, Key: k,
			Old: old[k], OldSeal: cur.Seals[k],
			New: vals[k], NewSeal: cur.Seals[k],
			Lowers: lowering,
		})
	}
	return items
}

// SealsUpdate is the seal changes a plan of items made for the dev.json at
// path, for Update.Seals: the new seal of a lowering value, "" to drop the
// seal of any other key the plan moved.
func SealsUpdate(path string, items []weakening.Item, seals weakening.Seals) map[string]string {
	scope := sealScope(path)
	out := map[string]string{}
	for _, it := range items {
		if it.Scope == scope {
			out[it.Key] = seals[scope][it.Key]
		}
	}
	return out
}

// Apply is c with u merged in, as WriteConfig would write it.
func (u Update) Apply(c DevConfig) DevConfig {
	mergeUpdate(&c, u)
	return c
}
