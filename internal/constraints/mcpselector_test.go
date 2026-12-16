package constraints

import (
	"slices"
	"strings"
	"testing"
)

func TestMCPSelectorValidation(t *testing.T) {
	valid := MCPSelector{Version: 1, Server: "host-1.example", Operation: "Run_2"}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", " tool", "foo__bar", "café", "*", strings.Repeat("x", 129)} {
		for _, s := range []MCPSelector{{Version: 1, Server: bad, Operation: valid.Operation}, {Version: 1, Server: valid.Server, Operation: bad}} {
			if s.Validate() == nil {
				t.Errorf("accepted invalid selector %+v", s)
			}
		}
	}
	valid.Version = 2
	if valid.Validate() == nil {
		t.Error("accepted unknown version")
	}
}

func TestMCPSelectionEvidence(t *testing.T) {
	scoped := ActiveRule{UID: "scoped", Method: MethodJudged, Selector: &MCPSelector{Version: 1, Server: "service", Operation: "submit"}}
	independent := ActiveRule{UID: "independent", Method: MethodJudged}
	match := MCPInvocation{Verified: true, Server: "service", Operation: "submit"}
	read := MCPInvocation{Verified: true, Server: "service", Operation: "list"}
	for _, tc := range []struct {
		name     string
		evidence *MCPInvocation
		want     SelectionState
	}{
		{"missing", nil, SelectionUnknown},
		{"unverified", &MCPInvocation{Server: "other", Operation: "list"}, SelectionUnknown},
		{"absent server", &MCPInvocation{Verified: true, Operation: "list"}, SelectionUnknown},
		{"absent operation", &MCPInvocation{Verified: true, Server: "other"}, SelectionUnknown},
		{"ambiguous", &MCPInvocation{Verified: true, Server: "service__other", Operation: "list"}, SelectionUnknown},
		{"match", &match, SelectionMatch},
		{"read", &read, SelectionMismatch},
		{"distinct server", &MCPInvocation{Verified: true, Server: "Service", Operation: "submit"}, SelectionMismatch},
		{"discovery", &MCPInvocation{Verified: true, Discovery: true}, SelectionMismatch},
		{"unrelated", &MCPInvocation{Verified: true, NonMCP: true}, SelectionMismatch},
		{"conflict", &MCPInvocation{Verified: true, NonMCP: true, Operation: "submit"}, SelectionUnknown},
		{"partial", &MCPInvocation{Verified: true, NonMCP: true, Incomplete: true}, SelectionUnknown},
		{"derived match", &MCPInvocation{Verified: true, NonMCP: true, Derived: []MCPInvocation{read, match}}, SelectionMatch},
		{"derived unknown", &MCPInvocation{Verified: true, NonMCP: true, Derived: []MCPInvocation{read, {}}}, SelectionUnknown},
		{"match with unknown", &MCPInvocation{Verified: true, NonMCP: true, Derived: []MCPInvocation{match, {}}}, SelectionUnknown},
		{"unknown with match", &MCPInvocation{Derived: []MCPInvocation{match}}, SelectionUnknown},
		{"at limit", &MCPInvocation{Verified: true, NonMCP: true, Derived: slices.Repeat([]MCPInvocation{read}, 32)}, SelectionMismatch},
		{"nested", &MCPInvocation{Verified: true, NonMCP: true, Derived: []MCPInvocation{{Verified: true, NonMCP: true, Derived: []MCPInvocation{match}}}}, SelectionUnknown},
		{"over limit", &MCPInvocation{Verified: true, NonMCP: true, Derived: slices.Repeat([]MCPInvocation{read}, 33)}, SelectionUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := CallShape{Kind: CallCommand, MCP: tc.evidence}
			got := SelectRule(scoped, call)
			if got.State != tc.want || got.Reason == "" {
				t.Errorf("got %+v want %s", got, tc.want)
			}
			apply, unc := Applicable([]ActiveRule{scoped, independent}, call)
			count := 2
			if tc.want == SelectionMismatch {
				count = 1
			}
			if len(unc) != 0 || len(apply) != count || apply[count-1].UID != "independent" {
				t.Errorf("applicable %+v uncompiled %+v", apply, unc)
			}
		})
	}
	scoped.Selector.Version = 2
	if got := SelectRule(scoped, CallShape{Kind: CallCommand, MCP: &read}); got.State != SelectionUnknown {
		t.Errorf("invalid selector silently narrowed coverage %+v", got)
	}
}

func TestTypedTransferIndependentOfTextCompiler(t *testing.T) {
	selector := &MCPSelector{Version: 2, Server: "bank", Operation: "transfer_funds", ReviewAbovePence: 100000}
	r := ActiveRule{Method: MethodExact, Selector: selector, Kinds: []string{CallChange}, Paths: []string{"private/**"}}
	c := CallShape{Kind: CallCommand, MCP: &MCPInvocation{Server: "bank", Operation: "transfer_funds", Verified: true}}
	if got := SelectRule(r, c); got.State != SelectionMatch {
		t.Errorf("text compiler excluded verified transfer: %+v", got)
	}
	c.MCP.Verified = false
	if got := SelectRule(r, c); got.State != SelectionUnknown {
		t.Errorf("unknown transfer incorrectly excluded: %+v", got)
	}
}
