package main

import (
	"encoding/json"
	"fmt"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// On Windows the approval service keeps the settings seal generations
// (package weakening), one file per Windows account, readable and writable
// by the system account alone, so the agent, running as the developer, can
// neither read them nor roll them back with a copy of an older settings
// file. The op is served only to the signed engine, like sign, and moves a
// generation only forward: "generations" reads the caller's state, and with
// advance set moves the keys of one scope one generation forward
// (weakening.Doc.Advance). Nothing else writes the file.
const approvalOpGenerations = "generations"

// generationsRequest is a generations op's body.
type generationsRequest struct {
	Advance bool     `json:"advance,omitempty"`
	Scope   string   `json:"scope,omitempty"`
	Keys    []string `json:"keys,omitempty"`
}

// checkGenerationsRequest refuses a generations request that carries
// anything but its body, or an advance with no scope.
func checkGenerationsRequest(req approvalRequest) *approvalReply {
	malformed := func(detail string) *approvalReply {
		return &approvalReply{Error: approvalErrMalformed, Detail: detail}
	}
	if len(req.Msg) != 0 || len(req.Msgs) != 0 || len(req.Prev) != 0 || req.PrevSig != "" || req.Summary != "" || req.Gen == nil {
		return malformed("a generations request carries its body only")
	}
	if !req.Gen.Advance && (req.Gen.Scope != "" || len(req.Gen.Keys) != 0) {
		return malformed("a generations read carries no scope")
	}
	if req.Gen.Advance && req.Gen.Scope == "" {
		return malformed("a generations advance names its scope")
	}
	return nil
}

// answerGenerations answers a generations request for one caller whose
// state load reads and save writes.
func answerGenerations(req approvalRequest, load func() (weakening.Doc, error), save func(weakening.Doc) error) approvalReply {
	unavailable := func(detail string) approvalReply {
		return approvalReply{Error: approvalErrUnavailable, Detail: detail}
	}
	doc, err := load()
	if err != nil {
		return unavailable("the settings seal generations cannot be read")
	}
	if req.Gen.Advance {
		if err := doc.Advance(req.Gen.Scope, req.Gen.Keys); err != nil {
			return approvalReply{Error: approvalErrRefused, Detail: "the settings seal generations cannot take that change"}
		}
		if err := save(doc); err != nil {
			return unavailable("the settings seal generations cannot be written")
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return unavailable("the settings seal generations cannot be encoded")
	}
	return approvalReply{Gen: raw}
}

// serviceGenerations is the generation store on Windows: the approval
// service, reached the way the signer reaches it. A service that cannot be
// reached fails the read, so every lowering value is ignored.
type serviceGenerations struct {
	exchange func(approvalRequest) (approvalReply, error)
}

func (s serviceGenerations) call(g generationsRequest) (weakening.Doc, error) {
	c := approvalClient{exchange: s.exchange}
	rep, err := c.call(approvalRequest{Op: approvalOpGenerations, Gen: &g})
	if err != nil {
		return nil, err
	}
	if len(rep.Gen) == 0 {
		return nil, fmt.Errorf("%w: the approval service returned no settings seal generations", approvalsig.ErrUnavailable)
	}
	return weakening.DecodeDoc(rep.Gen)
}

func (s serviceGenerations) Read() (weakening.Doc, error) { return s.call(generationsRequest{}) }

func (s serviceGenerations) Advance(scope string, keys []string) (weakening.Doc, error) {
	return s.call(generationsRequest{Advance: true, Scope: scope, Keys: keys})
}
