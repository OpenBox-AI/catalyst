package lms

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

// JevKeyCheckCommand makes the managed engine say whether it can load the
// key its Jev worker signs with. Only the engine can tell: the store decides
// by the program that asks, and a locked store still lists the key.
const JevKeyCheckCommand = "jev-key-check"

// jevKeyProblemPrefix starts the check's one line of output. An engine that
// does not know the command prints no such line, and needs no key.
const jevKeyProblemPrefix = "jev-key-unavailable: "

// loadJevKey loads the key the worker signs with, where it signs.
func loadJevKey() error {
	if !jevSignedVerdicts {
		return nil
	}
	return approvalsig.ProcessPeerSigner(approvalsig.RoleJevVerdict).Load()
}

// RunJevKeyCheck is the engine's half of JevKeyProblem. It signs nothing.
func RunJevKeyCheck(out io.Writer) {
	if err := loadJevKey(); err != nil {
		fmt.Fprintln(out, jevKeyProblemPrefix+strings.ReplaceAll(err.Error(), "\n", ": "))
	}
}

// JevKeyProblem is why the installed engine's Jev worker cannot start for
// want of the approval key, or "" when it can or no key is needed.
func JevKeyProblem(ctx context.Context) string {
	engine := devconfig.AdminEnginePath()
	if !jevSignedVerdicts || ResolveActionJudge("").Checker.Reason != "" || devconfig.CheckAdminOwned(engine) != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, engine, JevKeyCheckCommand)
	cmd.Dir = filepath.Dir(engine)
	cmd.Env = jevWorkerEnv()
	out, _ := cmd.Output()
	reason, ok := strings.CutPrefix(string(out), jevKeyProblemPrefix)
	if !ok {
		return ""
	}
	return strings.TrimSpace(reason)
}

// Where the operating system cannot say which program serves the worker's
// socket (jevSignedVerdicts), the worker signs each answer with the approval
// key, over the engine's fresh challenge, the request it answers and the
// answer, and the engine acts only on one that verifies. A stranger serving
// the socket in the worker's place cannot sign, and a genuine answer to
// another request or from an earlier exchange does not verify.

// jevProofID is an answer's signed request id: the request's bytes are what
// each signature binds, so the id only names the channel. jevReadyID is the
// worker's first line, over the challenge alone: the engine sends the request
// only after it verifies, so a stranger serving the socket alone never sees
// what is being scored. It does not hide the request from a relay that
// forwards to the genuine worker (the worker signs a ready proof for any
// engine); the proofs keep such a relay from changing or replaying an answer,
// not from reading the request.
const (
	jevProofID = "jev"
	jevReadyID = "jev.ready"
)

// askJev sends header and payload to the worker serving conn, once the worker
// is known to be engine's, and returns its one-line answer.
func askJev(conn net.Conn, engine string, header, payload []byte) ([]byte, error) {
	// A private directory or DACL alone cannot identify the signed engine.
	if !jevPeerTrusted(conn, engine) {
		return nil, jevNativeUnavailable()
	}
	reply := bufio.NewReaderSize(conn, jevMaxResponseBytes+1)
	frame := header
	var challenge approvalsig.Challenge
	if jevSignedVerdicts {
		var err error
		if challenge, err = approvalsig.NewChallenge(); err != nil {
			return nil, jevNativeUnavailable()
		}
		if _, err := conn.Write(append(header, challenge[:]...)); err != nil {
			return nil, err
		}
		ready, err := reply.ReadSlice('\n')
		if err != nil {
			return nil, err
		}
		if checkJevReady(challenge, string(ready[:len(ready)-1])) != nil {
			return nil, jevNativeUnavailable()
		}
		frame = make([]byte, 0, len(payload)+1)
	}
	if _, err := conn.Write(append(append(frame, payload...), '\n')); err != nil {
		return nil, err
	}
	line, err := reply.ReadSlice('\n')
	if err != nil || !jevSignedVerdicts {
		return line, err
	}
	answer := append([]byte(nil), line...)
	sig, err := reply.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	if checkJevVerdict(challenge, payload, answer, string(sig[:len(sig)-1])) != nil {
		return nil, jevNativeUnavailable()
	}
	return answer, nil
}

// proveJev is the worker's half of askJev's opening: it reads the engine's
// challenge and answers it with the ready proof.
func proveJev(conn net.Conn) (c approvalsig.Challenge, err error) {
	if !jevSignedVerdicts {
		return c, nil
	}
	if _, err = io.ReadFull(conn, c[:]); err != nil {
		return c, err
	}
	ready, err := signJevReady(c)
	if err != nil {
		return c, err
	}
	_, err = conn.Write([]byte(ready + "\n"))
	return c, err
}

// answer sends line, which ends in a newline, and where the engine needs it
// the signature that binds it to this request. line may be a scorer's own
// buffer, so it is copied before the signature is added.
func (r *jevRequest) answer(line []byte) error {
	if jevSignedVerdicts {
		sig, err := signJevVerdict(r.challenge, r.payload, line)
		if err != nil {
			return err
		}
		line = append(append(append([]byte(nil), line...), sig...), '\n')
	}
	_, err := r.conn.Write(line)
	return err
}

func signJevReady(c approvalsig.Challenge) (string, error) {
	return approvalsig.ProcessPeerSigner(approvalsig.RoleJevVerdict).Sign(c, jevReadyID, nil)
}

func checkJevReady(c approvalsig.Challenge, sig string) error {
	return approvalsig.VerifyProcessPeer(approvalsig.RoleJevVerdict, c, jevReadyID, nil, sig)
}

func signJevVerdict(c approvalsig.Challenge, request, verdict []byte) (string, error) {
	return approvalsig.ProcessPeerSigner(approvalsig.RoleJevVerdict).Sign(c, jevProofID, approvalsig.AnswerPayload(request, verdict))
}

func checkJevVerdict(c approvalsig.Challenge, request, verdict []byte, sig string) error {
	return approvalsig.VerifyProcessPeer(approvalsig.RoleJevVerdict, c, jevProofID, approvalsig.AnswerPayload(request, verdict), sig)
}
