package lms

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type goldenLine struct {
	Name     string          `json:"name"`
	Request  json.RawMessage `json:"request"`
	Response json.RawMessage `json:"response"`
}

func strictDecode(t *testing.T, raw []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("strict decode %s into %T: %v", raw, v, err)
	}
}

func canonical(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("canonical %s: %v", raw, err)
	}
	return v
}

func assertSameJSON(t *testing.T, what string, want, got []byte) {
	t.Helper()
	if !reflect.DeepEqual(canonical(t, want), canonical(t, got)) {
		t.Errorf("%s does not round-trip:\n want %s\n  got %s", what, want, got)
	}
}

// payloadFor and resultFor name the typed struct each op decodes into, so the
// round trip goes through the types a caller actually uses, not RawMessage.
func payloadFor(op string) any {
	switch op {
	case OpExtract:
		return &ExtractPayload{}
	case OpJudge:
		return &JudgePayload{}
	case OpDrift:
		return &DriftPayload{}
	case OpStatus:
		return &StatusPayload{}
	}
	return nil
}

func resultFor(op, schema string) any {
	switch op {
	case OpExtract:
		if schema == SchemaConstraintCheck {
			return &ConstraintCheckResult{}
		}
		return &ExtractResult{}
	case OpJudge:
		if schema == FamilyAdjudication {
			return &AdjudicationResult{}
		}
		return &JudgeResult{}
	case OpDrift:
		return &DriftResult{}
	case OpStatus:
		return &StatusResult{}
	}
	return nil
}

func readGoldens(t *testing.T) []goldenLine {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "golden", "*.jsonl"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden files (err %v)", err)
	}
	var out []goldenLine
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 0, 64<<10), MaxLineBytes)
		for sc.Scan() {
			if len(bytes.TrimSpace(sc.Bytes())) == 0 {
				continue
			}
			var g goldenLine
			if err := json.Unmarshal(sc.Bytes(), &g); err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			out = append(out, g)
		}
		if err := sc.Err(); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		fh.Close()
	}
	return out
}

func TestProtocolGolden_RoundTrip(t *testing.T) {
	lines := readGoldens(t)
	if len(lines) < 12 {
		t.Fatalf("read %d golden lines, want at least 12", len(lines))
	}
	for _, g := range lines {
		t.Run(g.Name, func(t *testing.T) {
			var req Request
			strictDecode(t, g.Request, &req)
			p := payloadFor(req.Op)
			if p == nil {
				t.Fatalf("unknown op %q", req.Op)
			}
			strictDecode(t, req.Payload, p)
			typed, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			req.Payload = typed
			reqOut, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			assertSameJSON(t, "request", g.Request, reqOut)

			var resp Response
			strictDecode(t, g.Response, &resp)
			if resp.V != ProtocolVersion || resp.ID != req.ID {
				t.Fatalf("response v=%d id=%q, want v=1 id=%q", resp.V, resp.ID, req.ID)
			}
			if resp.OK {
				if resp.Error != nil {
					t.Fatal("ok response carries an error")
				}
				schema := ""
				switch payload := p.(type) {
				case *ExtractPayload:
					schema = payload.Schema
				case *JudgePayload:
					schema = payload.Family
				}
				r := resultFor(req.Op, schema)
				strictDecode(t, resp.Result, r)
				typedResult, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				resp.Result = typedResult
			} else if resp.Error == nil || resp.Result != nil {
				t.Fatal("error response must carry error and no result")
			}
			respOut, err := json.Marshal(resp)
			if err != nil {
				t.Fatal(err)
			}
			assertSameJSON(t, "response", g.Response, respOut)

			// The golden request is a valid request exactly when the helper
			// did not refuse it as bad_request.
			verr := req.Validate()
			refused := !resp.OK && resp.Error.Code == CodeBadRequest
			if (verr != nil) != refused {
				t.Errorf("Validate() = %v, helper refused as bad_request = %v", verr, refused)
			}
		})
	}
}

func TestProtocol_SessionIdentityRequired(t *testing.T) {
	payload := json.RawMessage(`{}`)
	good := testSession("s")
	broken := map[string]func(*Session){
		"no session":      func(s *Session) { s.SessionID = "" },
		"no provider":     func(s *Session) { s.Provider = "" },
		"bad provider":    func(s *Session) { s.Provider = "Claude Code" },
		"no agent":        func(s *Session) { s.AgentID = "" },
		"raw checkout":    func(s *Session) { s.CheckoutKey = "/work/example-fe" },
		"long run id":     func(s *Session) { s.RunID = strings.Repeat("r", 129) },
		"negative prompt": func(s *Session) { s.PromptRevision = -1 },
	}
	for _, op := range []string{OpExtract, OpJudge, OpDrift} {
		for name, mutate := range broken {
			s := good
			mutate(&s)
			err := Request{V: 1, ID: "x", Session: s, Op: op, BudgetMS: 1000, Payload: payload}.Validate()
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != CodeBadRequest {
				t.Errorf("%s with %s: Validate() = %v, want bad_request", op, name, err)
			}
		}
		if err := (Request{V: 1, ID: "x", Session: good, Op: op, BudgetMS: 1000, Payload: payload}).Validate(); err != nil {
			t.Errorf("%s with a full identity: Validate() = %v", op, err)
		}
	}
	if err := (Request{V: 1, ID: "x", Op: OpStatus, BudgetMS: 1000, Payload: payload}).Validate(); err != nil {
		t.Errorf("status needs no identity: Validate() = %v", err)
	}
	if err := (Request{V: 1, ID: "x", Session: good, Op: OpStatus, BudgetMS: 1000, Payload: payload}).Validate(); err == nil {
		t.Error("status carrying a session identity validated")
	}

	// The client refuses locally, before it dials anything.
	c := &Client{Respond: func(context.Context, Request) (Result, error) { panic("dispatched an invalid request") }}
	_, err := c.Do(t.Context(), Session{}, OpExtract, ExtractPayload{Schema: SchemaSessionGoal, Revision: 1, Prompts: []string{"hi"}})
	var pe *Error
	if !errors.As(err, &pe) || pe.Code != CodeBadRequest {
		t.Errorf("Client.Do without session id = %v, want bad_request", err)
	}
}
