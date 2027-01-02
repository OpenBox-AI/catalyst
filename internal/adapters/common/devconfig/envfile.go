package devconfig

import (
	"errors"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/joho/godotenv"
)

const (
	plaintextNote = `# PLAINTEXT. 0600 on macOS/Linux; on Windows 0600 is a no-op and other local
# accounts can read this file. Anything running as you can read the
# signing key below and sign governance events as this agent.
`
	sealedNote = `# ENCRYPTED. Only OpenBox's signed programs can reach the key, which is in the
# macOS Keychain. The values are useless on another Mac or after an uninstall.
`
)

const envFileHeader = `# OpenBox credentials, written by ` + "`openbox init --provider <tool>`" + `.
# One store per governed tool, at ~/.openbox/<tool>/.env. The org-level
# ~/.openbox/.env holds your OpenBox login instead (an offline refresh token
# that can only enrol developer agents as you), and that one is written by
# ` + "`openbox auth`" + `.
#
%s#
# This is the ONLY copy. OpenBox shows the API key and signing key once, at
# registration, and does not store them. If you lose this file, re-run
# ` + "`openbox init --provider <tool>`" + `; it registers a new agent, or offers to
# adopt an existing one if you still have its key and seed.
#
# DO NOT COMMIT THIS FILE. Sourcing it is never required; the tools read it
# directly. A real environment variable wins over a value here -- except for
# the login, which is read from this file only.
`

// ParseEnvFile reads a dotenv file into a map. Several behaviours differ from the
// hand-rolled parser this replaced, all measured against it over an 18-case
// corpus, and all of them losses rather than neutral changes. They are
// recorded here because each one is a way a credential can go wrong silently:
//   - A duplicate key is last-wins, not an error.
//   - `$VAR` and `${VAR}` are expanded in unquoted and double-quoted values,
//     and `\n`-style escapes are expanded in double-quoted ones.
//   - A `#` after a value starts a comment, so `KEY=abc # note` yields `abc`.
//
// Encrypted values come back decrypted (sealedenv.go).
func ParseEnvFile(path string) (map[string]string, error) {
	kv, err := readEnvFile(path)
	if err != nil {
		return nil, err
	}
	if err := openValues(path, kv); err != nil {
		return nil, err
	}
	return kv, nil
}

// readEnvFile is ParseEnvFile without decryption.
func readEnvFile(path string) (map[string]string, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	kv, err := godotenv.Read(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return kv, nil
}

// WriteEnvFile merges kv over whatever is already at path, deletes any key
// named in remove, and writes the result atomically, 0600, under a 0700
// parent. remove is applied after the merge, so a re-init can replace a
// legacy credential (a seed, an old-name alias) outright rather than leaving
// it beside the new one; WriteConfig's setString cannot express that either,
// which is why both write paths need an explicit clear.
//
// A file that already holds encrypted values gets the new ones encrypted too.
// Values this process cannot decrypt are kept as they are.
func WriteEnvFile(path string, kv map[string]string, remove ...string) error {
	existing, err := readEnvFile(path)
	if err != nil {
		// Surface it so the user fixes or moves it deliberately.
		return fmt.Errorf("refusing to overwrite %s: %w", path, err)
	}
	merged := make(map[string]string, len(existing)+len(kv))
	for k, v := range existing {
		merged[k] = v
	}
	for k, v := range kv {
		merged[k] = v
	}
	for _, k := range remove {
		delete(merged, k)
	}
	if anySealed(existing) {
		if err := sealValues(merged); err != nil && !errors.Is(err, ErrCredentialKeyGone) {
			return fmt.Errorf("encrypt the credentials for %s: %w", path, err)
		}
	}
	return replaceEnvFile(path, merged, func() error { return nil })
}

// replaceEnvFile writes merged to path atomically. ready runs just before the
// new file takes the old one's place and can still stop it.
func replaceEnvFile(path string, merged map[string]string, ready func() error) error {
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	note := plaintextNote
	if anySealed(merged) {
		note = sealedNote
	}
	fmt.Fprintf(&b, envFileHeader, note)
	for _, k := range keys {
		if strings.ContainsAny(merged[k], "'\n\r") {
			return fmt.Errorf("cannot write %s to %s: its value contains a quote or newline, which this "+
				"format cannot represent without corrupting it. Remove or rewrite that value by hand", k, path)
		}
		fmt.Fprintf(&b, "%s='%s'\n", k, merged[k])
	}

	if err := setuptransaction.BeforeWrite(path, []byte(b.String()), 0600); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".env-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod temp credential file: %w", err)
	}
	if _, err := tmp.WriteString(b.String()); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp credential file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp credential file: %w", err)
	}
	if err := ready(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("commit %s: %w", path, err)
	}
	return nil
}
