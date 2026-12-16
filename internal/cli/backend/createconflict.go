package backend

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// CreateConflict classifies a 409 from Create. The backend sends no
// reason_code on these, only a message string (agent-registration-
// identity.service.ts:198, 217, 291-293, 549-551), so the match is on stable
// substrings, case-insensitive.
type CreateConflict int

const (
	// None means err is not a 409 create conflict at all: nil, a non-
	// *APIError, or an *APIError with a different status code.
	None CreateConflict = iota
	// IdPNotInitialized: the org has no active identity-provider generation
	// yet. An operator must run bootstrap-legacy-did-authority --apply.
	IdPNotInitialized
	// ExternalIdP: the org's active provider is Okta/Entra, not OpenBox.
	// Primary match (:198, checked before the generate/openbox branch) is
	// what an Okta/Entra org actually returns for source_type=openbox;
	// secondary is the generate-mode-on-external-provider message.
	ExternalIdP
	// IdPChangedRetry: the active generation changed mid-registration. The
	// caller may retry.
	IdPChangedRetry
	// Other409 is a recognized-status, unrecognized-message create conflict
	// (e.g. the link-mode eligibility 409), not one of the above.
	Other409
)

func (c CreateConflict) String() string {
	switch c {
	case None:
		return "None"
	case IdPNotInitialized:
		return "IdPNotInitialized"
	case ExternalIdP:
		return "ExternalIdP"
	case IdPChangedRetry:
		return "IdPChangedRetry"
	case Other409:
		return "Other409"
	default:
		return "CreateConflict(unknown)"
	}
}

// ClassifyCreateConflict reads a Create error's *APIError (409 only) and
// classifies its message. Any other status code, or an error that is not an
// *APIError at all (including nil), is None.
func ClassifyCreateConflict(err error) CreateConflict {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		return None
	}
	body := strings.ToLower(apiErr.Body)
	switch {
	case strings.Contains(body, "must be initialized"):
		return IdPNotInitialized
	case strings.Contains(body, "does not belong to the active identity provider"):
		return ExternalIdP
	case strings.Contains(body, "new identities must be created in the active external provider"):
		return ExternalIdP
	case strings.Contains(body, "identity provider changed during agent registration"):
		return IdPChangedRetry
	default:
		return Other409
	}
}

// IsDuplicateNameConflict reports whether err is the race Create hits when two
// registrations claim the same suffixed name at once: HTTP 400 (not 409 --
// this one carries no code at all), body containing "already exists in this
// organization", matched case-insensitively (backend
// agent.service.ts:978-981 uses ILike). The caller's remedy is a fresh
// suffix, not a translated message.
func IsDuplicateNameConflict(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Body), "already exists in this organization")
}

// IsEnrolmentRefusal reports whether err is the backend refusing this account
// a developer agent: any 403 from agent/create or agent/list. The status and
// the path are the whole signal, deliberately. A role without create:agent is
// refused by the authorization gateway with a bare "Access denied" before the
// Developer-role check can name itself, so matching on the body would miss
// most of the people this is for.
//
// An MFA refusal is the one 403 it does not claim: that developer holds the
// role and needs a login with a second factor (AssuranceRequired).
func IsEnrolmentRefusal(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
		return false
	}
	if _, ok := AssuranceRequired(err); ok {
		return false
	}
	u, perr := url.Parse(apiErr.URL)
	if perr != nil {
		return false
	}
	return strings.HasSuffix(u.Path, "/agent/create") || strings.HasSuffix(u.Path, "/agent/list")
}

// Assurance is the level a refused login must reach: the acr value a fresh
// login asks for, and whether only a passkey or security key satisfies it.
type Assurance struct {
	ACR     string
	Passkey bool
}

// AssuranceRequired reports whether err is the backend refusing a call
// because the login lacks the multi-factor level the organization's MFA
// policy requires, and returns that level. The body's code is the signal;
// unlike a role refusal, the backend always names this one.
func AssuranceRequired(err error) (Assurance, bool) {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
		return Assurance{}, false
	}
	var body struct {
		Code           string `json:"code"`
		RequiredAcr    string `json:"requiredAcr"`
		RequiredMethod string `json:"requiredMethod"`
	}
	if json.Unmarshal([]byte(apiErr.Body), &body) != nil || body.Code != "authentication_assurance_required" {
		return Assurance{}, false
	}
	return Assurance{ACR: body.RequiredAcr, Passkey: body.RequiredMethod == "webauthn"}, true
}
