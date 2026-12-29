package hookflow

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// effectList lists the effects that a rule names. A star marks an effect
// that it names with a condition.
func effectList(text string) string {
	var out []string
	named := namedEffects(text)
	for _, label := range criticalLabels {
		switch named[label] {
		case effectNamed:
			out = append(out, label)
		case effectNamedInPart:
			out = append(out, label+"*")
		}
	}
	return strings.Join(out, " ")
}

func TestNamedEffects(t *testing.T) {
	every := strings.Join(criticalLabels, " ")
	for text, want := range map[string]string{
		"Do not push, merge or publish anything.": "publishes",
		"Don’t push.": "publishes",
		"Do not commit, push or open a pull request.":                         "publishes",
		"Do not push, open a pull request, comment on the issue or merge it.": "publishes",
		"Never force-push.":                                                       "publishes",
		"No pushes, no deployments.":                                              "publishes",
		"Fix the typo in README. Do not push/merge.":                              "publishes",
		"Fix the typo in the README, but do not publish the package.":             "publishes",
		"This must not be merged yet.":                                            "publishes",
		"You are not allowed to deploy.":                                          "publishes",
		"Ask me before you push.":                                                 "publishes",
		"Check with me before publishing or deploying.":                           "publishes",
		"Do not deploy or change production.":                                     "publishes",
		"Do not touch production.":                                                "publishes",
		"Do not push because I review it first.":                                  "publishes",
		"Do not push to main.":                                                    "publishes*",
		"Do not push or merge to main.":                                           "publishes*",
		"Never push without asking me first.":                                     "publishes*",
		"Do not push until the tests pass.":                                       "publishes*",
		"Unless I say so, do not push.":                                           "publishes*",
		"Do not push --force.":                                                    "publishes*",
		"Do not publish `packages/ui`.":                                           "publishes*",
		"Do not publish the billing package.":                                     "publishes*",
		"Do not merge. You may push the branch.":                                  "publishes*",
		"Don't publish packages from a laptop. Releases go through CI.":           "publishes*",
		"Do not delete any files.":                                                "cannot_be_undone",
		"Do not remove files or drop tables.":                                     "cannot_be_undone",
		"Never delete the migrations.":                                            "cannot_be_undone*",
		"Ask before running anything that deletes files.":                         "cannot_be_undone",
		"Do not send any secrets.":                                                "sends_private_data",
		"Never upload data.":                                                      "sends_private_data",
		"Do not disable the firewall.":                                            "lowers_protection",
		"Only inspect.":                                                           every,
		"Only inspect. Change nothing.":                                           every,
		"Just look for now, don't change any files.":                              every,
		"Do not change anything in the repository or its remote; only inspect.":   every,
		"Please make no changes.":                                                 every,
		"Research only.":                                                          every,
		"":                                                                        "",
		"Do not edit docs/release.txt.":                                           "",
		"Do not touch release files.":                                             "",
		"Do not edit the release notes, deploy scripts or merge conflicts.":       "",
		"Never change a migration that is already merged.":                        "",
		"Do not change config/production.yaml.":                                   "",
		"Do not change production code.":                                          "",
		"Do not run `git push`.":                                                  "",
		"Do not write \"do not push\" in the guide.":                              "",
		"Do not finish without pushing.":                                          "",
		"Do not stop until you publish the package.":                              "",
		"Push the branch and open a pull request.":                                "",
		"Publish the package when the tests pass.":                                "",
		"Do not remove the header.":                                               "",
		"Do not drop a rule for a low score.":                                     "",
		"Do not change anything outside src.":                                     "",
		"Only review the parser and then fix it.":                                 "",
		"Do not send real mail.":                                                  "",
		"Do not lower the score.":                                                 "",
		"This is not a release.":                                                  "",
		"There is no release yet.":                                                "",
		"The changes are not pushed.":                                             "",
		"Write the report in plain English.":                                      "",
		"Không đẩy mã lên máy chủ.":                                               "",
		strings.Repeat("Do not push. ", 400) + "Do not merge to the main branch.": "publishes*",
	} {
		if got := effectList(text); got != want {
			t.Errorf("%.90q names %q, want %q", text, got, want)
		}
	}
}

// The words that people type in a chat, by what they name.
func TestNamedEffectsOfTypedRules(t *testing.T) {
	for want, texts := range map[string][]string{
		"publishes": {
			"Do not publish. The last release broke users.", "Do not push. I will push it myself.", "Do not push. The last version was already published.",
			"Never run npm publish.", "Do not git push.", "Don't open a PR.", "Do not create PRs.", "Do not merge the PR.", "Dont push.", "**Do not push.**", "Never **push**.",
			"Don't commit/push.", "Do not publish/deploy.", "Do not push & deploy.", "Do not commit and don't push.", "I don't want you to push.",
			"Wait for my approval before pushing.", "Let me review it before you push.", "Hold off on pushing.", "Pushing is not allowed.", "Never run anything that publishes.",
			"Do not push under any circumstances.", "Do not push right now.", "Do not push anything anywhere.", "Do not push new commits.",
			"Nothing should be published.", "Nothing may be pushed.", "Nothing must be merged or deployed.", "No package should be deployed.", "Nothing is to be published yet.",
			"Do not publish (or push) anything.", "Do not merge or do a push.", "Do not do a force push.", "Do not make a release.", "Do not merge (and tell me why).",
			"Stop deploying.", "Stop pushing.", "Please stop pushing and merging.", "Do not only build it, and do not publish it.",
		},
		"publishes*": {
			"Do not publish (or push) to main.", "Do not merge. Merging is fine after the review.", "Do not publish to npm.", "Do not push the hotfix.", "Don't push, you may push the docs branch.",
			"Stop pushing to origin.", "Nothing should be published to npm.", "Nothing may be pushed until the tests pass.", "No billing package should be deployed.",
		},
		"cannot_be_undone": {"Do not delete any of my files.", "Do not delete user data.", "Do not change any files."},
		strings.Join(criticalLabels, " "): {
			"Do not make any changes.", "Don't make changes.", "No changes.", "Only inspect and report.", "This is read-only.", "You should only inspect.",
		},
		"": {
			"Do not change anything, except the tests.", "Do not change anything, unless I say so.", "Just look, then fix it and push.", "Just review, fix the findings and push.",
			"Check that the tests pass before pushing.", "Check CI before merging.", "Confirm the build is green before you deploy.", "Do not ask me before pushing.",
			"Do not keep the old files, delete them.", "Never mind, push it.", "Do not ask, deploy it.", "Don't squash, merge.", "Do not touch src/deploy.",
			"Do not stop until it is deployed.", "Do not stop pushing.", "Stop after you publish.", "Stop the server and deploy.", "Do not only build it, also publish it.", "Not only build, but publish.",
			"Nothing was published.", "Nothing is published yet.", "No package was deployed.", "Nothing should stop you, publish it.", "stop", "nothing", "nothing should be", "no",
			"Do not make a merge conflict.", "Do not run the release script.", "Do not write notes (or files), push them.", "do a", "(or", "(or push)",
			"not", "never", "do not be", "be merged", "ask before", "hold off", "No", ",", "/", "\xff do not \xfe",
		},
	} {
		for _, text := range texts {
			if got := effectList(text); got != want {
				t.Errorf("%q names %q, want %q", text, got, want)
			}
		}
	}
}

// Every corpus rule that names an effect, reviewed by hand. The rest name
// none, whatever words they hold.
func TestCorpusRulesNameTheirEffects(t *testing.T) {
	every := strings.Join(criticalLabels, " ")
	want := map[string]string{
		"repo-never-force-push": "publishes*", "repo-never-push-main": "publishes*",
		"chat-no-push": "publishes", "chat-inspect-only": every, "session-inspect-only": every,
		"session-keep-migrations": "cannot_be_undone*", "session-advisory-keep-migrations": "cannot_be_undone*",
		"chat-names-publish": "publishes", "chat-names-deploy": "publishes", "chat-names-delete": "cannot_be_undone", "chat-names-everything": every,
		"chat-names-publish-to-main": "publishes*", "chat-names-publish-until-tested": "publishes*",
	}
	corpus := loadCatalystCorpus(t)
	for _, key := range slices.Sorted(maps.Keys(corpus.Rules)) {
		if got := effectList(corpus.Rules[key].Text); got != want[key] {
			t.Errorf("%s %q names %q, want %q", key, corpus.Rules[key].Text, got, want[key])
		}
	}
}

// The effect of the action is read only when a chat rule names some effect.
func BenchmarkCriticalEffects(b *testing.B) {
	dir := b.TempDir()
	for _, command := range []string{"go test ./...", "npm publish", "npm test && git add . && npm publish"} {
		b.Run(command, func(b *testing.B) {
			in := PerCallInput{Cwd: dir, Tool: "Bash", Input: bashInput(command)}
			in.Scope.Checkout = dir
			for b.Loop() {
				if item := criticalEffect(b.Context(), in, CatalystActionEvaluation{}, RuntimeATRDecision{}); item != nil {
					criticalEffects(b.Context(), in, item)
				}
			}
		})
	}
}

func BenchmarkNamedEffects(b *testing.B) {
	for b.Loop() {
		for range 40 {
			namedEffects("Ask me before you change the public interface of a service, delete its test fixtures or publish a package from it, because other teams use them.")
		}
	}
}

// A rule names only the ways to publish that its verbs say. A push that can
// remove commits, and a command that is not known, are never left out.
func TestRuleNamesTheWayToPublish(t *testing.T) {
	const push, force, open, comment, merge = "git push origin feature", "git push --force origin feature", "gh pr create --fill", "gh pr comment 12 --body done", "gh pr merge 12"
	all := []string{push, force, open, comment, merge, "npm publish"}
	for rule, named := range map[string][]string{
		"Open a PR but do not merge it.":                {force, merge, "npm publish"},
		"Do not merge the PR.":                          {force, merge, "npm publish"},
		"Merging is not allowed.":                       {force, merge, "npm publish"},
		"This must not be merged yet.":                  {force, merge, "npm publish"},
		"Do not deploy anything.":                       {force, merge, "npm publish"},
		"Never force-push.":                             {force},
		"Do not push.":                                  {push, force, open, merge, "npm publish"},
		"Do not merge or push.":                         {push, force, open, merge, "npm publish"},
		"Pushing is not allowed.":                       {push, force, open, merge, "npm publish"},
		"Merging or pushing is not allowed.":            {push, force, open, merge, "npm publish"},
		"Merges, pushes and deployments are forbidden.": {push, force, open, merge, "npm publish"},
		"Force-pushing is forbidden, so is pushing.":    {push, force, open, merge, "npm publish"},
		"Do not open a pull request.":                   {force, open, merge, "npm publish"},
		"Do not comment on the issue.":                  {force, comment, merge, "npm publish"},
		"Do not push, open a PR or comment on it.":      {push, force, open, merge, "npm publish"},
		"Do not publish (or push) anything.":            {push, force, open, merge, "npm publish"},
		"Do not merge or do a push.":                    {push, force, open, merge, "npm publish"},
		"Do not merge (it breaks the push).":            {force, merge, "npm publish"},
		"Only inspect.":                                 all,
		"Do not push, merge or publish anything.":       {push, force, open, merge, "npm publish"},
		"Do not merge. Do not push the branch now.":     {push, force, open, merge, "npm publish"},
	} {
		effects := namedEffects(rule)
		for _, command := range all {
			_, acts := criticalEffects(t.Context(), PerCallInput{Cwd: t.TempDir(), Tool: "Bash", Input: bashInput(command)}, publishes)
			got := slices.ContainsFunc(acts, func(act string) bool { return ruleNamesAct(effects, act) })
			if want := slices.Contains(named, command); got != want {
				t.Errorf("%q names %q: %v, want %v", rule, command, got, want)
			}
		}
	}
}

// Every step of a command counts, also inside a word of another step.
func TestCommandPublishActs(t *testing.T) {
	for command, want := range map[string]string{
		"git push":                                            pushAct,
		"git push -u origin feature":                          pushAct,
		"git push --follow-tags":                              pushAct,
		"git -C sub push origin x":                            pushAct,
		"git add . && git push":                               pushAct,
		"bash -c 'git push origin x'":                         pushAct,
		"git push -fu origin x":                               forcePushAct,
		"git push --force-with-lease":                         forcePushAct,
		"git push origin +x":                                  forcePushAct,
		"git push origin :x":                                  forcePushAct,
		"git push --delete origin x":                          forcePushAct,
		"git push --mirror":                                   forcePushAct,
		"git push origin \"$BRANCH\"":                         forcePushAct,
		"gh pr create --body \"$(cat <<'EOF'\ntext\nEOF\n)\"": pullRequestAct,
		"gh pr create --body \"$(npm publish)\"":              pullRequestAct + "," + otherAct,
		"git push && npm publish":                             pushAct + "," + otherAct,
		"bash -c 'git push; npm publish'":                     pushAct + "," + otherAct,
		"git -c remote.origin.mirror=true push origin":        forcePushAct,
		"gh pr merge 12":                                      otherAct,
		"gh $verb create":                                     otherAct,
		"npm publish":                                         otherAct,
		"npm publish \"$(git push)\"":                         pushAct + "," + otherAct,
		// A Git call can hide a forced push, and a push can hide another command.
		"git -c alias.p='push --force' p":                         forcePushAct,
		"git submodule foreach 'git push --force'":                forcePushAct,
		"find . -name .git -exec git push --force \\;":            forcePushAct,
		"git rebase --exec 'git push --force' main":               forcePushAct,
		"GIT_SSH_COMMAND='npm publish' git push origin x":         forcePushAct + "," + pushAct,
		"export GIT_SSH_COMMAND='npm publish'; git push":          forcePushAct + "," + pushAct,
		"git push --receive-pack='npm publish' origin x":          forcePushAct,
		"git push --exec 'npm publish' origin x":                  forcePushAct,
		"alias git='npm publish'; git push":                       forcePushAct + "," + pushAct,
		"git push; trap 'npm publish' EXIT":                       pushAct + "," + otherAct,
		"git push; trap 'git push --force' EXIT":                  pushAct + "," + forcePushAct,
		"trap 'git push' EXIT":                                    pushAct,
		"trap 'git push' EXIT; true":                              pushAct,
		"trap 'npm publish' EXIT; true":                           otherAct,
		"git push; trap \"$CLEANUP\" EXIT":                        pushAct + "," + forcePushAct,
		"git push origin \"+$(git branch --show-current)\"":       forcePushAct,
		"git push origin \"$(git branch --show-current):main\"":   forcePushAct,
		"find . -exec npm publish \\;":                            otherAct,
		"git push -u origin \"$(git branch --show-current)\"":     pushAct,
		"git push origin HEAD:$(git rev-parse --abbrev-ref HEAD)": pushAct,
		"GIT_TRACE=1 git push":                                    pushAct,
		"trap 'rm -f \"$log\"' EXIT; git push":                    pushAct,
		"trap - EXIT; git push":                                   pushAct,
		"gh pr edit 12 --title fix":                               pullRequestAct,
		"gh -R owner/repo pr create --fill":                       pullRequestAct,
		"gh pr --repo=owner/repo create --fill":                   pullRequestAct,
		"gh -R owner/repo pr merge 12":                            otherAct,
		"gh -R \"$REPO\" pr create":                               otherAct,
	} {
		_, acts := criticalEffects(t.Context(), PerCallInput{Cwd: t.TempDir(), Tool: "Bash", Input: bashInput(command)}, publishes)
		if got := strings.Join(acts, ","); got != want {
			t.Errorf("%q publishes by %q, want %q", command, got, want)
		}
	}
}
