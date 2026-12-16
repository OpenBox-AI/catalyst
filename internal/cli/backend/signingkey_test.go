package backend

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
)

func TestBundleSigningKeyReadsWrappedAndBareBodies(t *testing.T) {
	for name, body := range map[string]string{
		"wrapped": `{"status":200,"data":{"organization_id":"acme","signing_key_id":"k1","public_key":"cHVi"}}`,
		"bare":    `{"organization_id":"acme","signing_key_id":"k1","public_key":"cHVi"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var gotPath, gotAuth, gotClient string
			srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath, gotAuth, gotClient = r.Method+" "+r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("x-openbox-client")
				_, _ = io.WriteString(w, body)
			}))
			k, err := New(srv.URL, "user-token", "openbox-cli").BundleSigningKey(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if gotPath != "GET /safety-check/bundle/signing-key" || gotAuth != "Bearer user-token" || gotClient != "openbox-cli" {
				t.Errorf("request = %q auth=%q client=%q", gotPath, gotAuth, gotClient)
			}
			if *k != (SigningKey{OrganizationID: "acme", SigningKeyID: "k1", PublicKey: "cHVi"}) {
				t.Fatalf("key = %+v", *k)
			}
		})
	}
}

func TestBundleSigningKeyNotConfiguredIsA404(t *testing.T) {
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"signingKeyMissing"}`)
	}))
	_, err := New(srv.URL, "user-token", "openbox-cli").BundleSigningKey(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
		t.Fatalf("err = %v, want a 404 *APIError", err)
	}
}

func TestRetractLedgerRecordPostsWithTheCSRFPair(t *testing.T) {
	b := &csrfBackend{t: t}
	var gotPath string
	inner := b.handler()
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/csrf" {
			inner.ServeHTTP(w, r)
			return
		}
		gotPath = r.Method + " " + r.URL.Path
		if r.Header.Get("x-csrf-token") == "" {
			t.Error("retract carried no CSRF token")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	const uid = "0b6f7c4e-6a3a-4c8e-9a8a-1f2d3c4b5a69"
	if err := New(srv.URL, "user-token", "openbox-cli").RetractLedgerRecord(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	if gotPath != "POST /constraints/ledger/"+uid+"/retract" {
		t.Fatalf("request = %q", gotPath)
	}
}
