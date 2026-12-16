package lms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type Verification struct {
	Provider             string `json:"provider"`
	Model                string `json:"model"`
	Effort               string `json:"effort"`
	Verified             bool   `json:"verified"`
	SubscriptionVerified bool   `json:"subscription_verified"`
	RuntimeSource        string `json:"runtime_source,omitempty"`
	RuntimeVersion       string `json:"runtime_version,omitempty"`
	AccountProfile       string `json:"account_profile,omitempty"`
	AuthMode             string `json:"auth_mode"`
	ServedModel          string `json:"served_model,omitempty"`
	Code                 string `json:"code,omitempty"`
	Reason               string `json:"reason,omitempty"`
}

// VerifySelection exercises the production queue, isolated CLI and response
// decoder with a fixed structured request. A native login check confirms
// the auth method, while billing attribution requires provider usage evidence.
func VerifySelection(ctx context.Context, s Selection, requireBundled bool) Verification {
	v := Verification{Provider: s.Provider, Model: s.Model, Effort: s.Effort, AuthMode: AuthUnknown}
	fail := func(code, reason string) Verification {
		v.Code, v.Reason = code, reason
		return v
	}
	rt, err := providerRuntime(s.Provider)
	if err != nil {
		return fail(CodeModelNotReady, "cannot locate or verify the provider runtime")
	}
	v.RuntimeSource, v.RuntimeVersion = rt.Source, rt.Version
	if requireBundled && !rt.Pinned() {
		return fail(CodeModelNotReady, "this action requires a verified runtime bundled with OpenBox Desktop")
	}
	unlock, err := lockProviderAuth(s.Provider)
	if err != nil {
		if errors.Is(err, errProviderAuthBusy) {
			return fail(CodeBusy, err.Error())
		}
		return fail(CodeUnavailable, "could not lock the provider for model verification")
	}
	defer unlock()
	profile := nativeProfile(s.Provider)
	digest := sha256.Sum256([]byte(profile))
	v.AccountProfile = hex.EncodeToString(digest[:])
	ctx, cancel := context.WithTimeout(ctx, DefaultDeadline)
	defer cancel()
	var accountGeneration string
	if rt.Pinned() {
		state, mode, reason := bundledAuthStatus(ctx, s.Provider, rt.Path)
		v.AuthMode = mode
		if state != SignedIn {
			return fail(CodeModelNotReady, reason)
		}
		accountGeneration = bundledAccountGeneration(s.Provider)
	}
	check := &Operation{
		Name: "availability", schemaName: "model-verification",
		Instructions: "Return the requested JSON object only.",
		Input:        "Return a JSON object with the property ok set to true.",
		Schema:       json.RawMessage("{\"type\":\"object\",\"properties\":{\"ok\":{\"type\":\"boolean\"}},\"required\":[\"ok\"],\"additionalProperties\":false}"),
	}
	_, err = schedule(ctx, Session{}, check, func(ctx context.Context, started func(int) error) (Result, error) {
		reply, err := executeCLI(ctx, s, check, started)
		if err != nil {
			return nil, err
		}
		var result struct{ OK bool }
		if reply.Executable != rt.Path || profile != nativeProfile(s.Provider) {
			return nil, &Error{Code: CodeModelNotReady, Message: "provider runtime or account profile changed during verification"}
		}
		if err := check.validateJSON(reply.Answer); err != nil || json.Unmarshal(reply.Answer, &result) != nil || !result.OK {
			return nil, invalidOutput("provider did not return the requested structured response")
		}
		v.ServedModel = reply.Served
		return nil, nil
	})
	if err != nil {
		var failure *Error
		if errors.As(err, &failure) {
			return fail(failure.Code, verificationMessage(failure))
		}
		return fail(CodeUnavailable, "could not complete the model verification")
	}
	if rt.Pinned() {
		current, err := providerRuntime(s.Provider)
		if err != nil || current != rt || accountGeneration != bundledAccountGeneration(s.Provider) {
			return fail(CodeModelNotReady, "provider runtime or sign-in changed during verification")
		}
		state, mode, _ := bundledAuthStatus(ctx, s.Provider, current.Path)
		if state != SignedIn || mode != v.AuthMode {
			return fail(CodeModelNotReady, "provider sign-in changed during verification")
		}
	}
	v.Verified = true
	return v
}

func verificationMessage(e *Error) string {
	switch e.Code {
	case CodeTimeout:
		return "the model verification timed out"
	case CodeQueuePressure, CodeBusy:
		return "the inference queue is busy"
	case CodeRefusal:
		return "the selected model declined the verification request"
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("model verification failed (%s)", strings.ReplaceAll(e.Code, "_", " "))
}
