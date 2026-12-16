package constraints

import (
	"errors"
	"regexp"
	"strings"
)

// MCPSelector pins a rule to one operation on a configured server. Both
// identifiers are exact and case-sensitive. No field is a pattern.
type MCPSelector struct {
	Version   int    `json:"version" yaml:"version"`
	Server    string `json:"server" yaml:"server"`
	Operation string `json:"operation" yaml:"operation"`
	// Version 2 requires review above this GBP threshold or for a new payee.
	ReviewAbovePence int64 `json:"review_above_pence,omitempty" yaml:"review_above_pence,omitempty"`
}

var mcpIdentifier = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

func validMCPIdentifier(s string) bool {
	return len(s) <= 128 && mcpIdentifier.MatchString(s) && !strings.Contains(s, "__")
}

// Validate rejects unknown revisions and ambiguous flattened tool names.
func (s MCPSelector) Validate() error {
	switch s.Version {
	case 1:
		if s.ReviewAbovePence != 0 {
			return errors.New("review_above_pence requires selector version 2")
		}
	case 2:
		if s.Operation != "transfer_funds" || s.ReviewAbovePence <= 0 {
			return errors.New("selector version 2 requires transfer_funds and a positive review_above_pence")
		}
	default:
		return errors.New("unsupported MCP selector version")
	}
	if !validMCPIdentifier(s.Server) || !validMCPIdentifier(s.Operation) {
		return errors.New("MCP selector requires exact server and operation identifiers (1–128 ASCII letters, digits, dots, hyphens or underscores, without double underscores)")
	}
	return nil
}

// MCPInvocation is internal mapper evidence. Set Verified only after checking
// the server binding and operation contract, or for a proven discovery or
// unrelated native action. Never decode this evidence from tool arguments.
// Derived lists additional operations in flat form. Mark incomplete coverage
// explicitly when an operation could have been missed.
type MCPInvocation struct {
	BindingDigest string `json:"-"`
	// ExecutionCWD is the verified server working directory, never a path
	// inferred from the hook process or supplied by tool arguments.
	ExecutionCWD                            string `json:"-"`
	Server, Operation                       string
	Verified, Discovery, NonMCP, Incomplete bool
	Derived                                 []MCPInvocation
}

type SelectionState string

const (
	SelectionMatch    SelectionState = "match"
	SelectionMismatch SelectionState = "mismatch"
	SelectionUnknown  SelectionState = "unknown"
)

// Selection explains the pre-filter without including tool input or identity.
// Only a mismatch permits dropping a rule. Unknown needs explicit handling.
type Selection struct {
	State  SelectionState
	Reason string
}

const maxDerivedOperations = 32

func (s MCPSelector) selectInvocation(call *MCPInvocation) Selection {
	if s.Validate() != nil {
		return Selection{SelectionUnknown, "invalid operation selector"}
	}
	if call == nil || len(call.Derived) > maxDerivedOperations {
		return Selection{SelectionUnknown, "operation evidence unavailable or exceeds limit"}
	}
	result := s.selectOne(call)
	for i := range call.Derived {
		child := &call.Derived[i]
		if len(child.Derived) > 0 {
			return Selection{SelectionUnknown, "nested operation evidence"}
		}
		// A known match cannot discharge a second, unresolved operation.
		next := s.selectOne(child)
		if next.State == SelectionUnknown {
			return next
		}
		if next.State == SelectionMatch && result.State == SelectionMismatch {
			result = next
		}
	}
	return result
}

func (s MCPSelector) selectOne(call *MCPInvocation) Selection {
	switch {
	case !call.Verified || call.Incomplete:
		return Selection{SelectionUnknown, "operation evidence unverified or incomplete"}
	case call.Discovery || call.NonMCP:
		if call.Discovery && call.NonMCP || call.Server != "" || call.Operation != "" {
			return Selection{SelectionUnknown, "conflicting operation evidence"}
		}
		if call.Discovery {
			return Selection{SelectionMismatch, "verified discovery"}
		}
		return Selection{SelectionMismatch, "verified unrelated native action"}
	case !validMCPIdentifier(call.Server) || !validMCPIdentifier(call.Operation):
		return Selection{SelectionUnknown, "missing or ambiguous operation identity"}
	case s.Server != call.Server || s.Operation != call.Operation:
		return Selection{SelectionMismatch, "different verified server or operation"}
	default:
		return Selection{SelectionMatch, "verified server and operation"}
	}
}
