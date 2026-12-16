package lms

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

const (
	jevLargeModel  = "Jev-Style-2B-Decision-v4.2-Q4_K_M"
	JevLargeFile   = jevLargeModel + ".gguf"
	jevLargeSHA256 = "70e6bf86783bcc5ebcf37f0eb6db7dd92a25ed16dc017ba1411e0695c9cd073e"
	jevModelFile   = jevStyleModel + ".gguf"
	jevModelSHA256 = "0a19bc29bacc33e0d871146c8612b24dd14c2ed2e61cedeb7a928b0852628bac"
)

// JevScorerSHA256 is set by the desktop sidecar build when it packages a
// native scorer. The installed, signed engine authenticates the resource.
var JevScorerSHA256 string

// JevGPUScorerSHA256 pins the optional GPU sibling in the signed engine.
// An empty pin requires a CPU-only package.
var JevGPUScorerSHA256 string

// JevGPUExecutableName is the fixed GPU companion name in the Jev bundle.
func JevGPUExecutableName() string {
	if runtime.GOOS == "windows" {
		return "openbox-jev-gpu.exe"
	}
	return "openbox-jev-gpu"
}

func jevExecutableName() string {
	if runtime.GOOS == "windows" {
		return "openbox-jev.exe"
	}
	return "openbox-jev"
}

// JevWeight identifies a pinned installation artifact.
type JevWeight struct {
	Name, URL, SHA256 string
	Size              int64
}

// JevModelRelease is the OpenBox-AI/catalyst release that serves the pinned
// weights, copied there unchanged from the publisher by the mirror-jev-models
// workflow. Each file keeps its installed name and its pinned SHA-256.
const JevModelRelease = "https://github.com/OpenBox-AI/catalyst/releases/download/jev-models-v2/"

var smallWeight = JevWeight{jevModelFile, JevModelRelease + jevModelFile,
	jevModelSHA256, 529296864}
var largeWeight = JevWeight{JevLargeFile, JevModelRelease + JevLargeFile,
	jevLargeSHA256, 1274396128}

// PinnedJevWeight resolves an artifact identity without trusting supplied paths or URLs.
func PinnedJevWeight(name string) (JevWeight, error) {
	for _, w := range []JevWeight{smallWeight, largeWeight} {
		if w.Name == name {
			return w, nil
		}
	}
	return JevWeight{}, errors.New("unknown Jev model")
}

// InitialJevWeight is consulted only when creating a new installation.
func InitialJevWeight() JevWeight {
	if jevHasHeadroom(jevMemory()) {
		return largeWeight
	}
	return smallWeight
}

// InstalledJevWeight identifies the single local model without probing memory.
func InstalledJevWeight(dir string) (JevWeight, error) {
	var selected JevWeight
	for _, w := range []JevWeight{smallWeight, largeWeight} {
		fi, err := os.Lstat(filepath.Join(dir, w.Name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return JevWeight{}, err
		}
		if !fi.Mode().IsRegular() || selected.Name != "" {
			return JevWeight{}, errors.New("invalid or ambiguous Jev installation")
		}
		selected = w
	}
	if selected.Name == "" {
		return JevWeight{}, errors.New("missing installed Jev model")
	}
	return selected, nil
}

// VerifyJevPackage accepts only the scorers pinned by this desktop engine.
func VerifyJevPackage(dir string) error { return verifyJevContents(dir, false) }

// VerifyStagedJevBundle verifies all installed scorers and exactly one model.
func VerifyStagedJevBundle(dir string) error { return verifyJevContents(dir, true) }

func verifyJevContents(dir string, installed bool) error {
	if len(JevScorerSHA256) != 64 {
		return errors.New("this engine has no Jev scorer pin")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	pins := map[string]string{jevExecutableName(): JevScorerSHA256}
	if JevGPUScorerSHA256 != "" {
		pins[JevGPUExecutableName()] = JevGPUScorerSHA256
	}
	if installed {
		w, err := InstalledJevWeight(dir)
		if err != nil {
			return err
		}
		pins[w.Name] = w.SHA256
	}
	if len(entries) != len(pins) {
		return errors.New("unexpected Jev bundle contents")
	}
	for _, entry := range entries {
		name := entry.Name()
		want, ok := pins[name]
		if !ok || !entry.Type().IsRegular() {
			return errors.New("unexpected Jev bundle entry")
		}
		if err := verifyJevFile(filepath.Join(dir, name), want); err != nil {
			return err
		}
	}
	return nil
}

func verifyJevFile(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	limit := int64(600 << 20)
	if want == jevLargeSHA256 {
		limit = 1300 << 20
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, limit))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if n == limit || hex.EncodeToString(h.Sum(nil)) != want {
		return fmt.Errorf("unexpected checksum for %s", filepath.Base(path))
	}
	return nil
}

func jevHasHeadroom(total, available uint64) bool {
	// Windows reports usable physical RAM after hardware reservations.
	return total >= 15<<30 && available >= 4<<30
}
