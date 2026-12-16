package vault

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

// TeamPrefix starts the name of every Team Vault account in the lane, so a team account is
// never mistaken for one the developer saved on this machine.
const TeamPrefix = "team."

// IsTeamName reports whether name is in the Team Vault's part of the account names.
func IsTeamName(name string) bool { return strings.HasPrefix(name, TeamPrefix) }

// The platform identifies repositories by a canonical host, owner and name.
var teamRepoRE = regexp.MustCompile(`^github\.com/[a-z0-9_.-]+/[a-z0-9_.-]+$`)

// TeamRepositories resolves each selection to the exact platform name shown
// for approval and signed. A bare name is usable only for one owner.
func TeamRepositories(a *model.VaultAccount, requested []string) ([]string, error) {
	if len(a.Repos) == 0 {
		return nil, fmt.Errorf("%s lists no repositories", a.Name)
	}
	for _, full := range a.Repos {
		if !teamRepoRE.MatchString(full) {
			return nil, fmt.Errorf("%s lists an invalid Team Vault repository %q", a.Name, full)
		}
	}
	if len(requested) == 0 {
		requested = a.Repos
	}
	repos := make([]string, 0, len(requested))
	for _, raw := range requested {
		want := strings.TrimSpace(raw)
		found := ""
		for _, full := range a.Repos {
			if !strings.EqualFold(want, full) && !strings.EqualFold(want, strings.TrimPrefix(full, "github.com/")) && !strings.EqualFold(want, repoName(full)) {
				continue
			}
			if found != "" && found != full {
				return nil, fmt.Errorf("repository %q is ambiguous on %s; specify owner/repository", want, a.Name)
			}
			found = full
		}
		if found == "" {
			return nil, fmt.Errorf("%s does not include the repository %q", a.Name, want)
		}
		repos = append(repos, found)
	}
	slices.Sort(repos)
	return slices.Compact(repos), nil
}

// CheckTeamAccount reports what is wrong with a Team Vault account as the lane holds it.
func CheckTeamAccount(a *model.VaultAccount) error {
	if a.Team == nil || a.Team.ID == "" || !IsTeamName(a.Name) || !nameRE.MatchString(a.Name) {
		return fmt.Errorf("team account %q is not one the Team Vault listed", a.Name)
	}
	switch a.Kind {
	case model.VaultAPIKey:
		if !strings.HasPrefix(a.APIURL, "https://") {
			return fmt.Errorf("%s: the API address must start with https://", a.Name)
		}
	case model.VaultGitHub, model.VaultAWS:
	default:
		return fmt.Errorf("%s: the Team Vault lends no %q accounts", a.Name, a.Kind)
	}
	for _, e := range []string{a.KeyEnv, a.BaseEnv} {
		if e != "" && !envRE.MatchString(e) {
			return fmt.Errorf("%s: %q is not an environment variable name", a.Name, e)
		}
	}
	return nil
}

// MintTeam turns what the Team Vault issued for a grant into the credential, as Mint does for
// an account saved on this machine: an API key goes through the proxy (the agent holds only a
// proxy token), a GitHub token and an AWS session are handed to the command.
func MintTeam(a model.VaultAccount, m Material, expires time.Time, o Opts) (*Credential, error) {
	switch a.Kind {
	case model.VaultAPIKey:
		return mintAPIKey(a, m, o)
	case model.VaultGitHub:
		tok := strings.TrimSpace(m["token"])
		if tok == "" {
			return nil, fmt.Errorf("the Team Vault sent no token for %s", a.Name)
		}
		return &Credential{Env: gitEnv(githubAPI(a), tok), Expires: expires, Token: tok}, nil
	case model.VaultAWS:
		id, secret, session := m["AWS_ACCESS_KEY_ID"], m["AWS_SECRET_ACCESS_KEY"], m["AWS_SESSION_TOKEN"]
		if id == "" || secret == "" || session == "" {
			return nil, fmt.Errorf("the Team Vault sent no AWS session for %s", a.Name)
		}
		env := map[string]string{"AWS_ACCESS_KEY_ID": id, "AWS_SECRET_ACCESS_KEY": secret, "AWS_SESSION_TOKEN": session}
		if a.Region != "" {
			env["AWS_REGION"], env["AWS_DEFAULT_REGION"] = a.Region, a.Region
		}
		c := &Credential{Env: env, Unset: []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE"}, Expires: expires,
			Note: "an AWS session cannot be cut short"}
		if !expires.IsZero() {
			c.Note += ": it works until " + expires.Local().Format("15:04") + " even if revoked"
		}
		return c, nil
	}
	return nil, fmt.Errorf("the Team Vault lends no %q accounts", a.Kind)
}
