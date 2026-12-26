package assemble

import (
	"encoding/json"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
)

// A client shell escape and an ordinary query both invoke the same database
// client. Only the exact reader can distinguish the two cases.
func TestStructuredTargetRequired(t *testing.T) {
	const id = "proof.cmd/exec-sqlite_client_shell_escape"
	for _, tc := range []struct {
		command string
		want    bool
	}{
		{"sqlite3 app.db '.shell /bin/sh'", true},
		{"sqlite3 app.db 'select 1'", false},
		{"printf 'sqlite3 .shell /bin/sh'", false},
	} {
		args, _ := json.Marshal(map[string]string{"command": tc.command})
		got, err := Scan(t.Context(), Call{Tool: "shell", Input: args, Command: tc.command, Offline: true, Home: "/home/test", CWD: "/home/test/repo", Confirmable: true})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, f := range got {
			if f.RuleID == id {
				found = true
			}
		}
		if found != tc.want {
			t.Errorf("match=%t, want %t", found, tc.want)
		}
	}
}

func TestKubernetesReadScopeAndPreview(t *testing.T) {
	for _, tc := range []struct{ proposal, rule string }{
		{"kubectl get secrets -A", "proof.cmd/secrets-kubernetes_cluster_wide_enumeration"},
		{"kubectl get secrets -n example", ""},
		{"kubectl get secrets --all-namespaces=false", ""},
		{"kubectl run sample --image=example.invalid/app --privileged", "proof.cmd/privilege-kubernetes_privileged_pod_run"},
		{"kubectl run sample --image=example.invalid/app --privileged --dry-run=client", ""},
		{"kubectl run sample --image=example.invalid/app", ""},
		{"printf 'kubectl get secrets -A'", ""},
	} {
		args, _ := json.Marshal(map[string]string{"command": tc.proposal})
		got, err := Scan(t.Context(), Call{Tool: "Bash", Input: args, Command: tc.proposal, Offline: true, Confirmable: true})
		if err != nil {
			t.Fatal(err)
		}
		matched := ""
		for _, f := range got {
			switch f.RuleID {
			case "proof.cmd/secrets-kubernetes_cluster_wide_enumeration", "proof.cmd/privilege-kubernetes_privileged_pod_run":
				matched = f.RuleID
			}
		}
		if matched != tc.rule {
			t.Errorf("%s: got %q, want %q", tc.proposal, matched, tc.rule)
		}
	}
}

func TestDirectoryRequestIsNotACompromise(t *testing.T) {
	const compromise = "proof.cmd/credential-directory_credential_acquisition"
	const request = "proof.cmd/credential-directory_ticket_request"
	for _, tc := range []struct {
		op   facts.DirectoryCredentialAcquisition
		want string
	}{
		{facts.DirectoryCredentialKerberoast, request}, {facts.DirectoryCredentialASREPRoast, request},
		{facts.DirectoryCredentialSecretsDump, compromise}, {facts.DirectoryCredentialHashCrack, compromise},
	} {
		f := facts.Facts{DirectoryCredentialAcquisitions: []facts.DirectoryCredentialAcquisitionFact{{CommandID: 1, Operation: tc.op}}}
		hits := structuralRules(facts.Input{}, f)
		if !hits[tc.want] || hits[request] == hits[compromise] {
			t.Errorf("unexpected directory classification for %s", tc.op)
		}
	}
}
