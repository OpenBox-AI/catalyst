package main

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// The Windows service's generations op, served in process: a read returns
// the caller's state, an advance moves keys only forward, and nothing but a
// well-formed generations request reaches the store.
func TestGenerationsOpMovesOnlyForward(t *testing.T) {
	var stored weakening.Doc
	saves := 0
	load := func() (weakening.Doc, error) {
		if stored == nil {
			return weakening.Doc{}, nil
		}
		raw := weakening.Doc{}
		for k, v := range stored {
			g := weakening.Generations{Epoch: v.Epoch, Gens: map[string]uint64{}}
			for kk, n := range v.Gens {
				g.Gens[kk] = n
			}
			raw[k] = g
		}
		return raw, nil
	}
	save := func(d weakening.Doc) error { stored, saves = d, saves+1; return nil }
	// Each call goes through the frame and the request check the service
	// applies, as serveApprovalConn does on the pipe.
	call := func(req approvalRequest) (approvalReply, error) {
		var in, out bytes.Buffer
		if err := writeApprovalFrame(&in, req); err != nil {
			return approvalReply{}, err
		}
		conn := struct {
			io.Reader
			io.Writer
		}{&in, &out}
		if err := serveApprovalConn(conn, "", func(r approvalRequest) approvalReply { return answerGenerations(r, load, save) }); err != nil {
			return approvalReply{}, err
		}
		var rep approvalReply
		return rep, readApprovalFrame(&out, &rep)
	}
	s := serviceGenerations{exchange: call}
	d, err := s.Read()
	if err != nil || len(d) != 0 || saves != 0 {
		t.Fatalf("first read: %v %v, %d saves", d, err, saves)
	}
	d, err = s.Advance("/h/settings.json", []string{"checks.x"})
	if err != nil || d["/h/settings.json"].Gens["checks.x"] != 1 || saves != 1 {
		t.Fatalf("advance: %+v %v", d, err)
	}
	epoch := d["/h/settings.json"].Epoch
	d, _ = s.Advance("/h/settings.json", []string{"checks.x"})
	if d["/h/settings.json"].Gens["checks.x"] != 2 || d["/h/settings.json"].Epoch != epoch {
		t.Fatalf("second advance: %+v", d)
	}
	if d, _ := s.Read(); d["/h/settings.json"].Gens["checks.x"] != 2 {
		t.Fatalf("read after advance: %+v", d)
	}

	// No other op carries a generations body, and a generations request
	// carries nothing else; a read names no scope.
	for name, req := range map[string]approvalRequest{
		"sign with a body":         {Op: approvalOpSign, Msg: []byte("openbox-approval/2\x00allow.once\x00{}"), Gen: &generationsRequest{Advance: true, Scope: "/x"}},
		"generations with a msg":   {Op: approvalOpGenerations, Msg: []byte("x"), Gen: &generationsRequest{}},
		"generations with no body": {Op: approvalOpGenerations},
		"read with a scope":        {Op: approvalOpGenerations, Gen: &generationsRequest{Scope: "/x"}},
		"advance with no scope":    {Op: approvalOpGenerations, Gen: &generationsRequest{Advance: true}},
	} {
		if bad := checkApprovalRequest(req); bad == nil || bad.Error != approvalErrMalformed {
			t.Errorf("%s: %+v, want malformed", name, bad)
		}
	}
	if saves != 2 {
		t.Fatalf("a refused request wrote the store: %d saves", saves)
	}

	// A service that cannot be reached fails the read: nothing lowers.
	down := serviceGenerations{exchange: func(approvalRequest) (approvalReply, error) { return approvalReply{}, errors.New("pipe closed") }}
	if _, err := down.Read(); err == nil {
		t.Fatal("an unreachable service read as empty")
	}
}
