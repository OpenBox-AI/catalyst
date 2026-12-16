package safety

import (
	"encoding/json"
	"testing"
)

func bash(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"command": cmd})
	return b
}

func TestIsIrreversible(t *testing.T) {
	yes := []string{
		"git push origin main",
		"git push --force origin main",
		"git push -u origin feat && echo done",
		"cd /tmp && git push",
		"npm publish",
		"pnpm publish --access public",
		"cargo publish",
		"twine upload dist/*",
		"docker push ghcr.io/acme/app:1",
		"gh pr create --title x",
		"gh pr merge 12",
		"gh release create v1",
		"gh api -X POST /repos/a/b/issues",
		"gh api repos/a/b/issues -f title=x",
		"mail -s hi me@example.com < body.txt",
		"curl -X POST https://example.invalid/hook -d @body.json",
		"curl --data-binary @f https://example.invalid/u",
		"curl -T file https://example.invalid/put",
		"curl -X DELETE https://example.invalid/r/1",
		"scp build.tar user@host:/srv/",
		"rsync -a out/ host:/srv/site/",
		"ssh host 'rm -rf /srv/x'",
		"launchctl unload ~/Library/LaunchAgents/x.plist",
		"launchctl bootout gui/501 x",
		"systemctl restart nginx",
		"defaults write com.apple.dock autohide -bool true",
		"networksetup -setdnsservers Wi-Fi 1.1.1.1",
		"sudo rm -rf /var/cache/x",
		"kubectl apply -f deploy.yaml",
		"kubectl delete pod web-1",
		"terraform apply",
		"aws s3 rm s3://bucket/key",
		"crontab -r",
		"bash -c 'git push origin HEAD'",
	}
	for _, cmd := range yes {
		if reason, ok := Irreversibility("Bash", bash(cmd), "/work", "/home/u"); !ok {
			t.Errorf("%q should be irreversible", cmd)
		} else if reason == "" {
			t.Errorf("%q: no reason", cmd)
		}
	}
	no := []string{
		"git status",
		"git reset --hard",
		"git checkout -- .",
		"git clean -fd",
		"git push --dry-run origin main",
		"git fetch origin",
		"rm -rf build",
		"ls -la",
		"curl https://example.invalid/a",
		"curl -X GET https://example.invalid/a",
		"curl -s -o out.json https://example.invalid/a",
		"scp host:/srv/file.txt ./",
		"rsync -a ./a ./b",
		"kubectl get pods",
		"terraform plan",
		"aws s3 ls",
		"launchctl list",
		"systemctl status nginx",
		"crontab -l",
		"gh pr view 12",
		"gh api repos/a/b",
		"defaults read com.apple.dock",
		"networksetup -getinfo Wi-Fi",
		"npm test",
		"npm install",
		"docker build .",
		"echo \"git push\"",
		"pmset -g",
	}
	for _, cmd := range no {
		if reason, ok := Irreversibility("Bash", bash(cmd), "/work", "/home/u"); ok {
			t.Errorf("%q should not be irreversible (%s)", cmd, reason)
		}
	}
}

func TestOtherToolsAreNotShownIrreversible(t *testing.T) {
	in, _ := json.Marshal(map[string]string{"file_path": "/work/a.txt", "content": "git push"})
	for _, tool := range []string{"Write", "Edit", "Read", "mcp__github__create_issue", "WebFetch"} {
		if IsIrreversible(tool, in, "/work", "/home/u") {
			t.Errorf("%s was reported irreversible from its input alone", tool)
		}
	}
	if IsIrreversible("Bash", json.RawMessage(`{"command": 12}`), "/work", "/home/u") {
		t.Error("an unreadable command was reported irreversible")
	}
	if IsIrreversible("Bash", bash("$X push origin main"), "/work", "/home/u") {
		t.Error("a non-literal command name was reported irreversible")
	}
}
