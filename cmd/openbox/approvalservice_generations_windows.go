//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"golang.org/x/sys/windows"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// generationsMu serializes the service's reads and writes of the
// generation files, so two advances never lose one another's step.
var generationsMu sync.Mutex

// sidRE is a Windows account SID as a string, the generation file's name.
var sidRE = regexp.MustCompile(`^S-1-[0-9]+(-[0-9]+)+$`)

// maxGenerationsFile bounds a generation file the service reads.
const maxGenerationsFile = 1 << 20

// serveGenerations answers a generations request from the client process
// pid, which the caller already checked is the signed engine: the state is
// that process's Windows account's own, in a file beside the service key
// that only the system account can open.
func serveGenerations(pid uint32, req approvalRequest) approvalReply {
	sid, err := processUserSID(pid)
	if err != nil {
		return approvalReply{Error: approvalErrUnavailable, Detail: "the client's account cannot be identified"}
	}
	dir := filepath.Join(filepath.Dir(devconfig.ApprovalServiceKeyFile()), "seal-generations")
	path := filepath.Join(dir, sid+".json")
	generationsMu.Lock()
	defer generationsMu.Unlock()
	load := func() (weakening.Doc, error) {
		f, err := os.Open(path)
		if errors.Is(err, fs.ErrNotExist) {
			return weakening.Doc{}, nil
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, maxGenerationsFile+1))
		if err != nil {
			return nil, err
		}
		if len(raw) > maxGenerationsFile {
			return nil, weakening.ErrTooLarge
		}
		return weakening.DecodeDoc(raw)
	}
	save := func(doc weakening.Doc) error {
		raw, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if err := requireAdminFolder(dir); err != nil {
			return err
		}
		return writeProtectedFile(path, raw, approvalKeyFileSDDL)
	}
	return answerGenerations(req, load, save)
}

// processUserSID is the account SID of process pid's token.
func processUserSID(pid uint32) (string, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", fmt.Errorf("cannot open the client process: %w", err)
	}
	defer windows.CloseHandle(p)
	var tok windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &tok); err != nil {
		return "", fmt.Errorf("cannot open the client's token: %w", err)
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		return "", err
	}
	sid := u.User.Sid.String()
	if !sidRE.MatchString(sid) {
		return "", fmt.Errorf("the client's account %q is not a SID", sid)
	}
	return sid, nil
}
