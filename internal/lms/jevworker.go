package lms

import (
	"bufio"
	"context"
	"crypto/sha256"
	wire "encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const (
	JevWorkerCommand = "jev-worker"
	jevIdle          = time.Minute
)

// One private rendezvous per user and scorer revision. No prompts, responses,
// model paths or selectable commands are persisted in the lock directory.
func jevWorkerDir() (string, error) {
	root, err := jevRuntimeRoot()
	if err != nil || len(JevScorerSHA256) != 64 {
		return "", jevNativeUnavailable()
	}
	key := sha256.Sum256([]byte(devconfig.AdminEnginePath() + "\x00" + JevScorerSHA256 + "\x00" + JevGPUScorerSHA256))
	dir := filepath.Join(root, fmt.Sprintf("openbox-jev-%x", key[:12]))
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if fi, err := os.Lstat(dir); err != nil || !ownPrivateDir(fi) {
		return "", jevNativeUnavailable()
	}
	return dir, nil
}

// LaunchJevWorker starts the protected worker without waiting for inference.
func LaunchJevWorker() error {
	engine := devconfig.AdminEnginePath()
	if devconfig.CheckAdminOwned(engine) != nil {
		return jevNativeUnavailable()
	}
	cmd := exec.Command(engine, JevWorkerCommand)
	cmd.Dir = filepath.Dir(engine)
	// Do not keep provider credentials or hook-specific configuration alive
	// in a process shared with the next agent. Keep only OS path coordinates.
	cmd.Env = []string{}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "SystemRoot", "APPDATA", "LOCALAPPDATA", "USERPROFILE"} {
		if value := os.Getenv(key); filepath.IsAbs(value) {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	detachJevWorker(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func scoreSharedJev(ctx context.Context, large bool, payload []byte) ([]byte, error) {
	dir, err := jevWorkerDir()
	if err != nil {
		return nil, jevNativeUnavailable()
	}
	raw, err := exchangeJev(ctx, dir, devconfig.AdminEnginePath(), large, payload, LaunchJevWorker)
	if ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return nil, &Error{Code: CodeTimeout}
	}
	if err != nil {
		return nil, jevNativeUnavailable()
	}
	return raw, nil
}

// Queue on the client's deadline before connecting. A new worker can be
// started only before sending a frame. Never replay evidence after a write.
func exchangeJev(ctx context.Context, dir, engine string, large bool, payload []byte, start func() error) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultDeadline)
	defer cancel()
	lock := flock.New(filepath.Join(dir, "request.lock"))
	if ok, err := lock.TryLockContext(ctx, jevSlotPoll); err != nil || !ok {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, jevNativeUnavailable()
	}
	defer lock.Unlock()
	conn, err := dialJev(ctx, dir)
	if err != nil {
		if ctx.Err() != nil || start() != nil {
			return nil, jevNativeUnavailable()
		}
		startup, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		for err != nil {
			select {
			case <-startup.Done():
				return nil, jevNativeUnavailable()
			case <-time.After(jevSlotPoll):
				conn, err = dialJev(startup, dir)
			}
		}
	}
	defer conn.Close()
	// A private directory or DACL alone cannot identify the signed engine.
	pid := jevPeerPID(conn)
	if pid <= 0 {
		return nil, jevNativeUnavailable()
	}
	peer, err := os.Stat(processExecutable(pid))
	if err != nil {
		return nil, jevNativeUnavailable()
	}
	trusted, err := os.Stat(engine)
	if err != nil || !os.SameFile(peer, trusted) {
		return nil, jevNativeUnavailable()
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	frame := make([]byte, 9, 10+len(payload))
	wire.BigEndian.PutUint64(frame, uint64(deadline.UnixNano()))
	if large {
		frame[8] = 1
	}
	frame = append(frame, payload...)
	if _, err = conn.Write(append(frame, '\n')); err != nil {
		return nil, err
	}
	return bufio.NewReaderSize(conn, jevMaxResponseBytes+1).ReadSlice('\n')
}

// RunJevWorker is the managed engine's private, on-demand child entry point.
func RunJevWorker() error {
	if !devconfig.RunningAdminEngine() {
		return jevNativeUnavailable()
	}
	dir, err := jevWorkerDir()
	if err != nil {
		return err
	}
	executable := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), JevBundleDir, jevExecutableName())
	return serveJev(dir, executable, jevIdle)
}

func serveJev(dir, executable string, idle time.Duration) error {
	weight, err := InstalledJevWeight(filepath.Dir(executable))
	if err != nil {
		return err
	}
	owner := flock.New(filepath.Join(dir, "worker.lock"))
	if ok, err := owner.TryLock(); err != nil || !ok {
		return err
	}
	defer owner.Unlock()
	listener, err := listenJev(dir)
	if err != nil {
		return err
	}
	defer listener.Close()
	large := weight.Name == JevLargeFile
	return serveJevRequests(listener, executable, large, idle, startJevGPU(dir, executable, large))
}

func serveJevRequests(listener net.Listener, executable string, large bool, idle time.Duration, gpu *jevGPU) error {
	defer gpu.close()
	var session *jevNativeSession
	defer func() {
		if session != nil {
			session.close()
		}
	}()
	for {
		// The idle timer runs only during Accept, never during inference.
		timer := time.AfterFunc(idle, func() { _ = listener.Close() })
		conn, err := gpu.accept(listener, &session)
		timer.Stop()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) {
				return nil
			}
			return err
		}
		if gpu.cancel != nil && !gpu.healthy() {
			gpu.cancel()
			if session != nil && session.executable != executable {
				session.close()
				session = nil
			}
		}
		accelerated := session != nil && session.executable != executable
		session = handleJev(conn, executable, large, session)
		if accelerated && session == nil {
			gpu.failed()
		}
	}
}

func handleJev(conn net.Conn, executable string, large bool, session *jevNativeSession) *jevNativeSession {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	var header [9]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil || header[8] > 1 || (header[8] == 1) != large {
		return session
	}
	deadline := time.Unix(0, int64(wire.BigEndian.Uint64(header[:])))
	if deadline.Before(time.Now()) || deadline.After(time.Now().Add(DefaultDeadline)) {
		return session
	}
	_ = conn.SetDeadline(deadline)
	reader := bufio.NewReaderSize(conn, jevMaxRequestBytes+1)
	frame, err := reader.ReadSlice('\n')
	if err != nil || len(frame) < 2 {
		return session
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	// Disconnecting cancels a wedged decode as well as the client's wait.
	go func() {
		var b [1]byte
		_, _ = conn.Read(b[:])
		cancel()
	}()
	if session == nil {
		session = &jevNativeSession{ctx: context.Background(), executable: executable, large: large}
	}
	judge := jevStyleActionJudge{executable: session.executable, large: large, gpu: session.executable != executable}
	raw, err := session.score(ctx, judge, frame[:len(frame)-1])
	if err == nil {
		_, err = decodeJevStyleScore(raw)
	}
	if err != nil {
		session.close()
		return nil
	}
	_, _ = conn.Write(raw)
	return session
}
