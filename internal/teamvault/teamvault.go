// Package teamvault is the client of the organization's Team Vault on the platform (
// docs/architecture.md): the accounts a developer may ask for, this machine's
// enrolment, and grants, each request and fetch signed with the machine's approval key. The
// signing itself is the caller's (Signer), so this package never reaches the key.
package teamvault

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// The record kinds the platform checks signatures of.
const (
	KindGrant = "team-vault-grant"
	KindFetch = "team-vault-fetch"
)

// Signer signs payload, a record's JSON exactly as it is sent, as a record of kind. It returns
// the signature in approvalsig's format.
type Signer func(kind string, payload []byte) (string, error)

// Client calls the Team Vault endpoints. Token hands out a bearer for every call but Enroll,
// which takes one from a fresh sign-in.
type Client struct {
	Base  string
	Token func(ctx context.Context) (string, error)
	HC    *http.Client
}

// Account is a Team Vault account as a developer sees it.
type Account struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Kind          string         `json:"kind"` // api_key, github, aws
	Description   string         `json:"description,omitempty"`
	Sensitive     bool           `json:"sensitive"`
	Status        string         `json:"status"`
	Config        map[string]any `json:"config"`
	MaxTTLSeconds int            `json:"max_ttl_seconds"`
}

// Device is an enrolled machine.
type Device struct {
	ID         string     `json:"id"`
	PublicKey  string     `json:"public_key"`
	Label      string     `json:"label,omitempty"`
	EnrolledAt *time.Time `json:"enrolled_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
}

// Grant is one request for an account, and what became of it.
type Grant struct {
	ID                  string         `json:"id"`
	AccountID           string         `json:"account_id"`
	AccountName         string         `json:"account_name"`
	AccountKind         string         `json:"account_kind"`
	RequesterName       string         `json:"requester_name,omitempty"`
	DeviceID            string         `json:"device_id"`
	SessionRef          string         `json:"session_ref,omitempty"`
	Purpose             string         `json:"purpose"`
	Scope               map[string]any `json:"scope,omitempty"`
	TTLSeconds          int            `json:"ttl_seconds"`
	Status              string         `json:"status"` // pending_approval, approved, denied, fetched, revoked, expired
	DecisionNote        string         `json:"decision_note,omitempty"`
	FetchedAt           *time.Time     `json:"fetched_at,omitempty"`
	CredentialExpiresAt *time.Time     `json:"credential_expires_at,omitempty"`
	RequestExpiresAt    *time.Time     `json:"request_expires_at,omitempty"`
	CreatedAt           *time.Time     `json:"created_at,omitempty"`
}

// Issued is a fetched credential. It is never written anywhere.
type Issued struct {
	GrantID    string `json:"grant_id"`
	Credential struct {
		Kind      string            `json:"kind"`
		Values    map[string]string `json:"values"`
		ExpiresAt *time.Time        `json:"expires_at"`
	} `json:"credential"`
}

// Signed is a record signed by an enrolled machine, as the platform takes it.
type Signed struct {
	DeviceID  string `json:"device_id"`
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

// GrantRequest is what a grant request asks for.
type GrantRequest struct {
	AccountID  string
	TTLSeconds int
	SessionRef string
	Purpose    string
	Scope      map[string]any
}

type grantPayload struct {
	V          int            `json:"v"`
	DeviceID   string         `json:"device_id"`
	Nonce      string         `json:"nonce"`
	IssuedAt   int64          `json:"issued_at"`
	AccountID  string         `json:"account_id"`
	TTLSeconds int            `json:"ttl_seconds"`
	SessionRef string         `json:"session_ref,omitempty"`
	Purpose    string         `json:"purpose"`
	Scope      map[string]any `json:"scope,omitempty"`
}

type fetchPayload struct {
	V        int    `json:"v"`
	DeviceID string `json:"device_id"`
	Nonce    string `json:"nonce"`
	IssuedAt int64  `json:"issued_at"`
	GrantID  string `json:"grant_id"`
}

// SignGrant is a signed grant request from device.
func SignGrant(sign Signer, deviceID string, r GrantRequest, now time.Time) (Signed, error) {
	return signRecord(sign, KindGrant, deviceID, grantPayload{V: 1, DeviceID: deviceID, Nonce: nonce(),
		IssuedAt: now.Unix(), AccountID: r.AccountID, TTLSeconds: r.TTLSeconds, SessionRef: r.SessionRef,
		Purpose: r.Purpose, Scope: r.Scope})
}

// SignFetch is a signed fetch of grantID's credential from device.
func SignFetch(sign Signer, deviceID, grantID string, now time.Time) (Signed, error) {
	return signRecord(sign, KindFetch, deviceID, fetchPayload{V: 1, DeviceID: deviceID, Nonce: nonce(),
		IssuedAt: now.Unix(), GrantID: grantID})
}

func signRecord(sign Signer, kind, deviceID string, payload any) (Signed, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Signed{}, err
	}
	sig, err := sign(kind, raw)
	if err != nil {
		return Signed{}, fmt.Errorf("sign the %s record with this machine's approval key: %w", kind, err)
	}
	return Signed{DeviceID: deviceID, Payload: string(raw), Signature: sig}, nil
}

func nonce() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// PlanErrorCode is the platform's answer to a call its organization's plan does not cover.
const PlanErrorCode = "feature_not_licensed"

// Error is the platform refusing a call, with its reason.
type Error struct {
	Status int
	// Code is the platform's machine-readable reason, when it gave one.
	Code    string
	Message string
	// Backend is the platform that refused, which decides where a plan refusal sends
	// the administrator.
	Backend string
}

// NeedsPlan reports a refusal because the organization's plan lacks the Team Vault.
func (e *Error) NeedsPlan() bool {
	return e.Status == http.StatusForbidden && e.Code == PlanErrorCode
}

// Is lets errors.Is(err, vaultlane.ErrTeamPlan) see a plan refusal.
func (e *Error) Is(target error) bool { return target == vaultlane.ErrTeamPlan && e.NeedsPlan() }

func (e *Error) Error() string {
	if e.NeedsPlan() {
		return vaultlane.ErrTeamPlan.Error() + ". " + devconfig.TeamPlanAdvice(e.Backend)
	}
	if e.Message == "" {
		return fmt.Sprintf("the Team Vault answered HTTP %d", e.Status)
	}
	return "the Team Vault refused: " + e.Message
}

// ErrNotLoggedIn is a call with no login to make it with.
var ErrNotLoggedIn = errors.New("not logged in: run `openbox auth`")

func (c *Client) do(ctx context.Context, bearer, method, path string, body, out any) error {
	if bearer == "" {
		if c.Token == nil {
			return ErrNotLoggedIn
		}
		tok, err := c.Token(ctx)
		if err != nil {
			return err
		}
		bearer = tok
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HC
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := workloadauth.NoRedirects(hc).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Message any `json:"message"`
			Code    any `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		code, _ := e.Code.(string)
		msg := ""
		switch m := e.Message.(type) {
		case string:
			msg = m
		case []any:
			parts := make([]string, 0, len(m))
			for _, p := range m {
				parts = append(parts, fmt.Sprint(p))
			}
			msg = strings.Join(parts, "; ")
		}
		return &Error{Status: resp.StatusCode, Code: code, Message: msg, Backend: c.Base}
	}
	if out != nil {
		// The backend wraps every response: {"status":200,"data":<payload>}.
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return err
		}
		if len(env.Data) == 0 {
			return fmt.Errorf("%s %s: the Team Vault's answer had no data", method, path)
		}
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

// Accounts lists the accounts the developer may ask for.
func (c *Client) Accounts(ctx context.Context) ([]Account, error) {
	var out []Account
	return out, c.do(ctx, "", http.MethodGet, "/team-vault/accounts", nil, &out)
}

// Enroll registers this machine's approval public key, with a bearer from a fresh sign-in.
func (c *Client) Enroll(ctx context.Context, bearer, publicKey, label string) (*Device, error) {
	if bearer == "" {
		return nil, errors.New("enrolling needs a fresh sign-in")
	}
	var out Device
	body := map[string]string{"public_key": publicKey}
	if label != "" {
		body["label"] = label
	}
	return &out, c.do(ctx, bearer, http.MethodPost, "/team-vault/devices", body, &out)
}

// Devices lists the developer's enrolled machines.
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	var out []Device
	return out, c.do(ctx, "", http.MethodGet, "/team-vault/devices", nil, &out)
}

// Grants lists the developer's grants.
func (c *Client) Grants(ctx context.Context) ([]Grant, error) {
	var out []Grant
	return out, c.do(ctx, "", http.MethodGet, "/team-vault/grants", nil, &out)
}

// Grant reads one grant.
func (c *Client) Grant(ctx context.Context, id string) (*Grant, error) {
	var out Grant
	return &out, c.do(ctx, "", http.MethodGet, "/team-vault/grants/"+url.PathEscape(id), nil, &out)
}

// Request asks for a grant with a signed record.
func (c *Client) Request(ctx context.Context, rec Signed) (*Grant, error) {
	var out Grant
	return &out, c.do(ctx, "", http.MethodPost, "/team-vault/grants", rec, &out)
}

// Fetch collects an approved grant's credential with a signed record. It works once.
func (c *Client) Fetch(ctx context.Context, grantID string, rec Signed) (*Issued, error) {
	var out Issued
	return &out, c.do(ctx, "", http.MethodPost, "/team-vault/grants/"+url.PathEscape(grantID)+"/credential", rec, &out)
}

// Revoke ends a grant.
func (c *Client) Revoke(ctx context.Context, grantID string) error {
	return c.do(ctx, "", http.MethodPost, "/team-vault/grants/"+url.PathEscape(grantID)+"/revoke", map[string]string{}, nil)
}

// ---- this machine's enrolment ----

// EnrolmentFile is this machine's enrolment, in the OpenBox home.
const EnrolmentFile = "team-vault.json"

// Enrolment is which enrolled device this machine is, and on which platform. It holds no
// secret: the key it names stays where the approval key lives.
type Enrolment struct {
	DeviceID   string    `json:"device_id"`
	PublicKey  string    `json:"public_key"`
	BackendURL string    `json:"backend_url"`
	Label      string    `json:"label,omitempty"`
	EnrolledAt time.Time `json:"enrolled_at"`
}

// ErrNotEnrolled is a machine that has not been enrolled.
var ErrNotEnrolled = errors.New("this machine is not enrolled in the Team Vault: run `openbox vault team enroll`")

// LoadEnrolment reads this machine's enrolment.
func LoadEnrolment(home string) (*Enrolment, error) {
	raw, err := os.ReadFile(filepath.Join(home, EnrolmentFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotEnrolled
	}
	if err != nil {
		return nil, err
	}
	var e Enrolment
	if err := json.Unmarshal(raw, &e); err != nil || e.DeviceID == "" {
		return nil, fmt.Errorf("%s is damaged: run `openbox vault team enroll` again", EnrolmentFile)
	}
	return &e, nil
}

// SaveEnrolment writes this machine's enrolment (write, then rename).
func SaveEnrolment(home string, e Enrolment) error {
	raw, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(home, EnrolmentFile)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
