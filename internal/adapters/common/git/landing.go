package git

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// BaseConfigKey is the multi-valued git config key naming the branches a
// checkout's work lands on, each exactly as `git rev-parse` reads it
// ("origin/main", "feat/desktop-app"). Worktrees of one repository share it.
const BaseConfigKey = "openbox.finopsBase"

// exitedWith reports whether err is git exiting with code.
func exitedWith(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

// BaseRefs returns the base branches configured under BaseConfigKey that
// resolve to a commit, and the names that do not. With nothing configured it
// falls back to origin's default branch; with neither, bases is empty and
// landing cannot be judged. It writes nothing.
func (g Git) BaseRefs(ctx context.Context) (bases, missing []string, err error) {
	out, _, err := g.readHistory(ctx, "config", "--get-all", BaseConfigKey)
	switch {
	case err == nil:
		for _, name := range strings.Split(string(out), "\n") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			ok, err := g.resolves(ctx, name)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				bases = append(bases, name)
			} else {
				missing = append(missing, name)
			}
		}
		return dedupe(bases), dedupe(missing), nil
	case !exitedWith(err, 1): // 1 is "key not set"
		return nil, nil, err
	}
	out, _, err = g.readHistory(ctx, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		if exitedWith(err, 1) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	name := strings.TrimSpace(string(out))
	if name == "" {
		return nil, nil, nil
	}
	// origin/HEAD can outlive the branch it names.
	ok, err := g.resolves(ctx, name)
	switch {
	case err != nil:
		return nil, nil, err
	case !ok:
		return nil, []string{name}, nil
	}
	return []string{name}, nil, nil
}

// resolves reports whether name reads as a commit. A name starting with '-'
// could be read as an option and never resolves.
func (g Git) resolves(ctx context.Context, name string) (bool, error) {
	if strings.HasPrefix(name, "-") {
		return false, nil
	}
	if _, _, err := g.readHistory(ctx, "rev-parse", "--verify", "--quiet", name+"^{commit}"); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		return false, nil
	}
	return true, nil
}

// Landed reports, for each sha, whether any base contains it or an
// equivalent patch (a rebased merge). A squashed merge is not recognised.
// Only full shas are accepted. It never fetches and writes nothing.
func (g Git) Landed(ctx context.Context, bases, shas []string) (map[string]bool, error) {
	for _, sha := range shas {
		if !fullSHA.MatchString(sha) {
			return nil, fmt.Errorf("not a full commit sha: %q", sha)
		}
	}
	for _, base := range bases {
		if strings.HasPrefix(base, "-") {
			return nil, fmt.Errorf("not a base branch: %q", base)
		}
	}
	landed := make(map[string]bool, len(shas))
	for _, sha := range shas {
		for _, base := range bases {
			ok, err := g.contains(ctx, base, sha)
			if err != nil {
				return nil, err
			}
			if ok {
				landed[sha] = true
				break
			}
		}
		if !landed[sha] {
			landed[sha] = false
		}
	}
	return landed, nil
}

// contains reports whether base holds sha itself or a commit with the same
// patch.
func (g Git) contains(ctx context.Context, base, sha string) (bool, error) {
	_, _, err := g.readHistory(ctx, "merge-base", "--is-ancestor", sha, base)
	switch {
	case err == nil:
		return true, nil
	case !exitedWith(err, 1):
		return false, err
	}
	if _, _, err := g.readHistory(ctx, "rev-parse", "--verify", "--quiet", sha+"^"); err != nil {
		if exitedWith(err, 1) {
			return false, nil // a root commit: no parent to bound the patch
		}
		return false, err
	}
	out, _, err := g.readHistory(ctx, "cherry", base, sha, sha+"^")
	if err != nil {
		return false, err
	}
	return strings.HasPrefix(strings.TrimSpace(string(out)), "- "), nil
}
