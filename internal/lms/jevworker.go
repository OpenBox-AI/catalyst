package lms

import (
	"context"
	"crypto/sha256"
	wire "encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
)

const (
	JevWorkerCommand = "jev-worker"
	jevIdle          = time.Minute
)

// One private rendezvous per user and scorer revision. No prompts, responses,
// model paths or selectable commands are persisted in the lock directory.
func jevWorkerDir() (string, error) {
	dir, err := jevWorkerPath()
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if fi, err := os.Lstat(dir); err != nil || !ownPrivateDir(fi) {
		return "", jevNativeUnavailable()
	}
	return dir, nil
}

func jevWorkerPath() (string, error) {
	root, err := jevRuntimeRoot()
	if err != nil || len(JevScorerSHA256) != 64 {
		return "", jevNativeUnavailable()
	}
	key := sha256.Sum256([]byte(devconfig.AdminEnginePath() + "\x00" + JevScorerSHA256 + "\x00" + JevGPUScorerSHA256))
	// Keep upgraded hooks off a still-busy serial worker
	// after a scheduler upgrade, even when the scorer binaries have not changed.
	// v4: the worker proves itself first, which a v3 worker would not do.
	return filepath.Join(root, fmt.Sprintf("openbox-jev-v4-%x", key[:12])), nil
}

// LaunchJevWorker starts the protected worker without waiting for inference.
func LaunchJevWorker() error {
	engine := devconfig.AdminEnginePath()
	if devconfig.CheckAdminOwned(engine) != nil {
		return jevNativeUnavailable()
	}
	cmd := exec.Command(engine, JevWorkerCommand)
	cmd.Dir = filepath.Dir(engine)
	cmd.Env = jevWorkerEnv()
	detachJevWorker(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// Keep only absolute path coordinates, including the home against which
// the receiving worker checks audit references. Never inherit credentials.
func jevWorkerEnv() []string {
	env := []string{}
	for _, key := range []string{"HOME", devconfig.EnvHome, "XDG_CONFIG_HOME", "SystemRoot", "APPDATA", "LOCALAPPDATA", "USERPROFILE"} {
		if value := os.Getenv(key); filepath.IsAbs(value) {
			env = append(env, key+"="+value)
		}
	}
	return env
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

// Dial a running worker directly. Only cold starts need the launch lock.
func connectJev(ctx context.Context, dir string, start func() error) (net.Conn, error) {
	if conn, err := dialJev(ctx, dir); err == nil {
		return conn, nil
	}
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
	return conn, nil
}

// Never replay evidence after a write.
func exchangeJev(ctx context.Context, dir, engine string, large bool, payload []byte, start func() error) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultDeadline)
	defer cancel()
	conn, err := connectJev(ctx, dir, start)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	frame := make([]byte, 9, 10+len(payload)+len(approvalsig.Challenge{}))
	wire.BigEndian.PutUint64(frame, uint64(deadline.UnixNano()))
	if large {
		frame[8] = 1
	}
	return askJev(conn, engine, frame, payload)
}

// RunJevWorker is the managed engine's private, on-demand child entry point.
func RunJevWorker(sink SecurityAuditSink) error {
	if !devconfig.RunningAdminEngine() {
		return jevNativeUnavailable()
	}
	dir, err := jevWorkerDir()
	if err != nil {
		return err
	}
	executable := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), JevBundleDir, jevExecutableName())
	return serveJev(dir, executable, jevIdle, sink)
}

func serveJev(dir, executable string, idle time.Duration, sinks ...SecurityAuditSink) error {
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
	// Without the key the worker still serves: it refuses each caller at the
	// opening proof, at once and before any request is sent, where a worker
	// that ended would leave every caller waiting out its launch. It answers
	// once the key can be read, and loads no GPU model it cannot use.
	gpu := &jevGPU{}
	if loadJevKey() == nil {
		gpu = startJevGPU(dir, executable, large)
	}
	return serveJevRequests(listener, executable, large, idle, gpu, sinks...)
}
