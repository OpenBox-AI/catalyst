package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/prompt"
)

func TestMachineInputReadsOneObject(t *testing.T) {
	in, err := readMachineInput(strings.NewReader(`{"backend_url":"https://api.example","organization":"acme","confirm":true}`))
	if err != nil {
		t.Fatalf("readMachineInput: %v", err)
	}
	if in.BackendURL == nil || *in.BackendURL != "https://api.example" || in.Organization == nil || !in.Confirm || in.CoreURL != nil {
		t.Fatalf("input = %+v", in)
	}
}

func TestMachineInputEmptyStdinIsNoAnswers(t *testing.T) {
	for _, body := range []string{"", "  \n"} {
		in, err := readMachineInput(strings.NewReader(body))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if in.Confirm || in.BackendURL != nil {
			t.Fatalf("%q: input = %+v", body, in)
		}
	}
}

func TestMachineInputRejectsUnknownFieldsTrailingDataAndOversize(t *testing.T) {
	for name, body := range map[string]string{
		"unknown":  `{"api_key":"x"}`,
		"trailing": `{"confirm":true}{"confirm":false}`,
		"array":    `[]`,
		"oversize": `{"organization":"` + strings.Repeat("a", 70<<10) + `"}`,
	} {
		if _, err := readMachineInput(strings.NewReader(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMachineInputPrompterAnswersByKey(t *testing.T) {
	org := "acme"
	p := &machinePrompter{in: machineInput{Organization: &org, Confirm: true}, out: &strings.Builder{}}
	if got, err := p.Line(prompt.KeyOrganization, "Organization", "old"); err != nil || got != "acme" {
		t.Fatalf("organization = %q, %v", got, err)
	}
	if ok, err := p.Confirm(prompt.KeyConfirm, "Proceed?", false); err != nil || !ok {
		t.Fatalf("confirm = %v, %v", ok, err)
	}
	// Anything not answered is a no: an unanswered question never registers,
	// adopts or removes anything.
	if ok, err := p.Confirm(prompt.KeyAdoptExisting, "Adopt?", false); err != nil || ok {
		t.Fatalf("adopt = %v, %v", ok, err)
	}
	_, err := p.Line(prompt.KeyBackendURL, "Backend URL", "https://api.openbox.ai")
	var mie *machineInputError
	if !errors.As(err, &mie) || mie.code != "missing_input" || mie.fields["key"] != "backend_url" || mie.exit != exitUsage {
		t.Fatalf("missing backend_url: err = %v", err)
	}
	if _, err := p.Secret(prompt.KeyAPIKey, "API key", false); !errors.As(err, &mie) {
		t.Fatalf("secret: err = %v, want a missing_input error", err)
	}
}

func TestMachineInputMissingAnswerIsAnErrorEvent(t *testing.T) {
	isolateHome(t)
	a, out, errb := testApp(nil)
	a.newPrompt = a.machinePrompt
	secret := "acme-" + testTokenSuffix
	a.stdin = strings.NewReader(`{"core_url":"https://core.example","organization":"` + secret + `"}`)
	code := a.run([]string{"auth", "--json"})
	if code != exitUsage {
		t.Fatalf("exit = %d, want %d; stderr=%s", code, exitUsage, errb)
	}
	docs := requireMachineLines(t, out.String())
	last := docs[len(docs)-1]
	if last["event"] != "error" || last["code"] != "missing_input" || last["key"] != "backend_url" {
		t.Fatalf("last event = %v", last)
	}
	if strings.Contains(out.String()+errb.String(), secret) {
		t.Fatal("an answer was echoed")
	}
}

func TestGovernedSessionMarkerNamesTheFirstSetVariable(t *testing.T) {
	if got := governedSessionMarker(func(string) string { return "" }); got != "" {
		t.Fatalf("empty env = %q", got)
	}
	for _, m := range governedSessionMarkers {
		env := map[string]string{m: "1"}
		if got := governedSessionMarker(func(k string) string { return env[k] }); got != m {
			t.Errorf("%s set: got %q", m, got)
		}
	}
}
