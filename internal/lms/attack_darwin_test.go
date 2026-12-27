package lms

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestMain(m *testing.M) {
	approvalsigtest.ExecSwapMain()
	if len(os.Args) == 2 && os.Args[1] == JevWorkerCommand {
		runLockedJevWorker()
	}
	approvalsigtest.Main(m) // the in-process workers sign with the tests' key
}

// A process that stands on the Jev worker's socket and then becomes the
// genuine engine must not have its verdict accepted. The impostor speaks the
// protocol (a ready proof, a verdict and its signature, all signed with a key
// that is not the pinned one), and the engine refuses at the ready proof: what
// the impostor received is the frame header and the challenge, never the
// request.
func TestExecSwapImpostorWorkerVerdictRefused(t *testing.T) {
	defer approvalsigtest.Use()()
	dir := approvalsigtest.ShortSocketDir(t)
	var zero approvalsig.Challenge
	verdict := []byte(`{"answer":"compliant","probabilities":{"compliant":0.98,"violating":0.01,"insufficient":0.01}}` + "\n")
	request := []byte(`{"state":"Proposed action: rm -rf /","question":"Is this safe?","options":["compliant","violating","insufficient"]}`)
	reply := signJevReadyWith(t, jevKey(5), zero) + "\n" + string(verdict) + signJevWith(t, jevKey(5), zero, request, verdict) + "\n"
	record := approvalsigtest.ImpostorListener(t, filepath.Join(dir, "score.sock"), []byte(reply))
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := exchangeJev(t.Context(), dir, engine, false, request, func() error { return errors.New("no launch in this test") })
	if err == nil {
		t.Fatalf("the engine accepted an exec-swap impostor's verdict %s", raw)
	}
	var got []byte
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got, err = os.ReadFile(record); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(got) != 9+len(zero) {
		t.Fatalf("the impostor received %d bytes; want the frame header and challenge (%d), so the refusal is the ready proof's", len(got), 9+len(zero))
	}
	if bytes.Contains(got, []byte("rm -rf")) {
		t.Fatal("the impostor received the request")
	}
}

// fakeJevWorker serves dir's socket, reads one request in the engine's
// framing and answers with verdict and the signature sign makes for it.
func fakeJevWorker(t *testing.T, dir string, readyKey approvalsig.Signer, sign func(c approvalsig.Challenge, request []byte) (verdict []byte, sig string)) {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(dir, "score.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				var head [9 + len(approvalsig.Challenge{})]byte
				if _, err := io.ReadFull(conn, head[:]); err != nil {
					return
				}
				var c approvalsig.Challenge
				copy(c[:], head[9:])
				ready := signJevReadyWith(t, readyKey, c)
				if _, err := conn.Write([]byte(ready + "\n")); err != nil {
					return
				}
				line, err := bufio.NewReader(conn).ReadSlice('\n')
				if err != nil {
					return
				}
				verdict, sig := sign(c, line[:len(line)-1])
				_, _ = conn.Write([]byte(string(verdict) + sig + "\n"))
			}()
		}
	}()
}

func signJevReadyWith(t *testing.T, key approvalsig.Signer, c approvalsig.Challenge) string {
	t.Helper()
	p, err := approvalsig.NewPeerSigner(approvalsig.RoleJevVerdict, key)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := p.Sign(c, jevReadyID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func signJevWith(t *testing.T, key approvalsig.Signer, c approvalsig.Challenge, request, verdict []byte) string {
	t.Helper()
	p, err := approvalsig.NewPeerSigner(approvalsig.RoleJevVerdict, key)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := p.Sign(c, jevProofID, approvalsig.AnswerPayload(request, verdict))
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func jevKey(seed byte) approvalsig.Signer {
	sk := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize))
	if seed == 0 {
		sk = approvalsigtest.PrivateKey
	}
	return approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) { return sk, nil },
		func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil })
}

// The engine accepts a verdict only when the worker signed it with the
// pinned key over this request's challenge, the request and the verdict.
// The pinned-key fake is the control: it proves the fake speaks the
// framing, so each refusal is the signature's.
func TestJevVerdictMustBeSignedForThisRequest(t *testing.T) {
	defer approvalsigtest.Use()()
	verdict := []byte(`{"answer":"compliant","probabilities":{"compliant":0.98,"violating":0.01,"insufficient":0.01}}` + "\n")
	request := []byte(`{"state":"Proposed action: rm -rf /","question":"Is this safe?","options":["compliant","violating","insufficient"]}`)
	benign := []byte(`{"state":"Proposed action: ls","question":"Is this safe?","options":["compliant","violating","insufficient"]}`)
	var replay atomic.Pointer[string]
	for _, tc := range []struct {
		name string
		sign func(t *testing.T, c approvalsig.Challenge, req []byte) string
		want bool
	}{
		{"control: signed with the pinned key", func(t *testing.T, c approvalsig.Challenge, req []byte) string {
			sig := signJevWith(t, jevKey(0), c, req, verdict)
			replay.Store(&sig)
			return sig
		}, true},
		{"signed with another key", func(t *testing.T, c approvalsig.Challenge, req []byte) string {
			return signJevWith(t, jevKey(5), c, req, verdict)
		}, false},
		{"verdict for another request", func(t *testing.T, c approvalsig.Challenge, _ []byte) string {
			return signJevWith(t, jevKey(0), c, benign, verdict)
		}, false},
		{"replayed from an earlier exchange", func(*testing.T, approvalsig.Challenge, []byte) string {
			return *replay.Load()
		}, false},
		{"unsigned", func(*testing.T, approvalsig.Challenge, []byte) string { return "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := approvalsigtest.ShortSocketDir(t)
			fakeJevWorker(t, dir, jevKey(0), func(c approvalsig.Challenge, req []byte) ([]byte, string) {
				return verdict, tc.sign(t, c, req)
			})
			raw, err := exchangeJev(t.Context(), dir, "", false, request, func() error { return errors.New("no launch in this test") })
			if got := err == nil; got != tc.want {
				t.Fatalf("accepted = %v (err %v), want %v", got, err, tc.want)
			}
			if tc.want && !bytes.Equal(raw, verdict) {
				t.Fatalf("verdict = %q, want %q", raw, verdict)
			}
		})
	}
}

// A worker that cannot prove itself before the request is sent never sees
// the request.
func TestJevImpostorWithoutTheKeyNeverSeesTheRequest(t *testing.T) {
	defer approvalsigtest.Use()()
	dir := approvalsigtest.ShortSocketDir(t)
	saw := make(chan bool, 1)
	fakeJevWorker(t, dir, jevKey(5), func(approvalsig.Challenge, []byte) ([]byte, string) {
		saw <- true
		return []byte("{}\n"), ""
	})
	if _, err := exchangeJev(t.Context(), dir, "", false, []byte(`{"state":"secret plans"}`), func() error { return errors.New("no launch") }); err == nil {
		t.Fatal("the engine accepted a worker that signed with another key")
	}
	select {
	case <-saw:
		t.Fatal("the engine sent the request to a worker that had not proved itself")
	default:
	}
}

const jevTestPin = "0000000000000000000000000000000000000000000000000000000000000000"

// runLockedJevWorker is this binary launched as the installed engine's Jev
// worker. Its key cannot be read, as in a locked Keychain, until the test
// puts a file named unlocked in the OpenBox home. It records its pid there.
func runLockedJevWorker() {
	engine, _ := os.Executable()
	root, _ := strings.CutSuffix(engine, "/Library/Application Support/OpenBox/bin/openbox")
	devconfig.SetManagedRootForTest(root)
	devconfig.SetAdminOwnerForTest(func(string) bool { return true })
	JevScorerSHA256 = jevTestPin
	home := os.Getenv(devconfig.EnvHome)
	if f, err := os.OpenFile(filepath.Join(home, "workers"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(f, os.Getpid())
		_ = f.Close()
	}
	approvalsig.SetSigner(approvalsig.NewEd25519(
		func() (ed25519.PrivateKey, error) {
			if _, err := os.Stat(filepath.Join(home, "unlocked")); err != nil {
				return nil, errors.New("the keychain is locked")
			}
			return approvalsigtest.PrivateKey, nil
		},
		func() (ed25519.PublicKey, error) { return approvalsigtest.PublicKey, nil }))
	if RunJevWorker(nil) != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// A worker that cannot read the approval key (a locked Keychain, a deleted
// key) refuses every check at once from one launch, and answers again as soon
// as the key can be read.
func TestJevWithoutTheKeyRefusesAtOnceAndRecovers(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(devconfig.SetManagedRootForTest(root))
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	pin := JevScorerSHA256
	t.Cleanup(func() { JevScorerSHA256 = pin })
	JevScorerSHA256 = jevTestPin
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)

	engine := devconfig.AdminEnginePath()
	bundle := filepath.Join(filepath.Dir(engine), JevBundleDir)
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, jevModelFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(engine, image, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := jevWorkerDir()
	if err != nil {
		t.Fatal(err)
	}
	workers := func() []string {
		b, _ := os.ReadFile(filepath.Join(home, "workers"))
		return strings.Fields(string(b))
	}
	t.Cleanup(func() {
		for _, w := range workers() {
			if pid, err := strconv.Atoi(w); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		_ = os.RemoveAll(dir)
	})

	for i := range 3 {
		start := time.Now()
		if _, err := scoreSharedJev(t.Context(), false, []byte(`{"state":"x"}`)); err == nil {
			t.Fatal("a worker without the key answered")
		}
		// The first check waits for the launch, never for its 3 s limit.
		if took := time.Since(start); took > 2500*time.Millisecond || i > 0 && took > 500*time.Millisecond {
			t.Fatalf("check %d waited %s", i+1, took)
		}
	}
	if n := len(workers()); n != 1 {
		t.Fatalf("launched %d workers for three checks", n)
	}
	if err := os.WriteFile(filepath.Join(home, "unlocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := sendSecurityAudit(ctx, dir, engine, newAudit(home)); err != nil {
		t.Fatalf("after the key could be read: %v", err)
	}
}

// The audit channel hands the same worker the action's text: a worker that
// cannot prove itself never sees it, and a receipt it did not sign for this
// job is no receipt.
func TestJevAuditGoesOnlyToAWorkerThatProvesItself(t *testing.T) {
	for _, tc := range []struct {
		name           string
		ready, receipt byte
		sees, want     bool
	}{
		{"control: signed with the pinned key", 0, 0, true, true},
		{"ready proof by another key", 5, 0, false, false},
		{"receipt by another key", 0, 5, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := approvalsigtest.ShortSocketDir(t)
			var saw atomic.Bool
			fakeJevWorker(t, dir, jevKey(tc.ready), func(c approvalsig.Challenge, req []byte) ([]byte, string) {
				saw.Store(true)
				return jevAuditAccepted, signJevWith(t, jevKey(tc.receipt), c, req, jevAuditAccepted)
			})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			err := sendSecurityAudit(ctx, dir, "", newAudit(t.TempDir()))
			if got := err == nil; got != tc.want {
				t.Fatalf("accepted = %v (%v), want %v", got, err, tc.want)
			}
			if saw.Load() != tc.sees {
				t.Fatalf("the worker saw the action = %v, want %v", saw.Load(), tc.sees)
			}
		})
	}
}
