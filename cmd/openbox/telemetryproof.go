package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/telemetry"
)

// The receiver's port is fixed, so on a shared computer another account can hold
// it while the receiver is down, and a connection alone cannot tell the two
// apart. The receiver therefore answers a random challenge with a key only this
// account can read. This finds a stranger when something looks. It cannot stop a
// coding tool from sending its telemetry there, and it proves nothing against a
// program of the same account.
const telemetryProofKeyFile = "telemetry-listener.key"

type listenerOwner int

const (
	// listenerUnproven: no key yet (a receiver from before this check), or no
	// answer in time.
	listenerUnproven listenerOwner = iota
	listenerOurs
	listenerForeign
)

// foreignTelemetry says what a foreign listener means and how to find it.
func foreignTelemetry(addr string) string {
	return "another program is answering on " + addr + " in place of Catalyst's telemetry service, so your coding " +
		"tools may be sending it their telemetry. Find it with `sudo lsof -nP -iTCP -sTCP:LISTEN` (macOS) or " +
		"`netstat -ano` (Windows), stop it, then run `openbox init` again"
}

// telemetryProof answers a challenge for the receiver at addr with this
// account's key, which it keeps from one start to the next. A new key is only
// held in memory: the receiver calls save once it holds the port. Saved sooner,
// a start that fails because an older OpenBox service still has the port would
// make that service, which cannot answer, look like another program.
func telemetryProof(addr string) (prove func(nonce string) string, save func() error, err error) {
	home, err := devconfig.Home()
	if err != nil {
		return nil, nil, err
	}
	path := filepath.Join(home, telemetryProofKeyFile)
	save = func() error { return nil }
	key, err := readProofKey(path)
	if err != nil {
		key = make([]byte, sha256.Size)
		if _, err := rand.Read(key); err != nil {
			return nil, nil, err
		}
		save = func() error {
			if err := os.MkdirAll(home, 0o700); err != nil {
				return err
			}
			return atomicfile.Write(path, []byte(hex.EncodeToString(key)), 0o600)
		}
	}
	return func(nonce string) string { return proofFor(key, addr, nonce) }, save, nil
}

func readProofKey(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err == nil && len(key) != sha256.Size {
		err = io.ErrUnexpectedEOF
	}
	return key, err
}

func proofFor(key []byte, addr, nonce string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, "telemetry\n"+addr+"\n"+nonce)
	return hex.EncodeToString(mac.Sum(nil))
}

// telemetryListenerFn is what every report and setup asks. A test that fakes the
// fixed port replaces it too, so it never reaches the developer's own receiver.
var telemetryListenerFn = telemetryListener

// telemetryListener asks the program at addr, which accepts connections, whether
// it is this account's receiver.
func telemetryListener(addr string) listenerOwner {
	home, err := devconfig.Home()
	if err != nil {
		return listenerUnproven
	}
	key, err := readProofKey(filepath.Join(home, telemetryProofKeyFile))
	if err != nil {
		return listenerUnproven
	}
	nonce := rand.Text()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+telemetry.ListenerProofPath+"?nonce="+nonce, nil)
	if err != nil {
		return listenerUnproven
	}
	// No proxy and no redirect: only the program on this port may answer.
	resp, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return listenerUnproven
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(io.LimitReader(resp.Body, 2*sha256.Size+1))
	if err != nil {
		return listenerUnproven
	}
	if !hmac.Equal(got, []byte(proofFor(key, addr, nonce))) {
		return listenerForeign
	}
	return listenerOurs
}
