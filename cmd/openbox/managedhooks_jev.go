package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Only a new protected directory permits a download. An incomplete or
// untrusted existing installation must never cause automatic replacement.
func stageJevWeight(dst, tmp string, ap activation.AdminPlan) error {
	if err := lms.VerifyJevPackage(tmp); err != nil {
		return err
	}
	fi, err := os.Lstat(dst)
	if os.IsNotExist(err) {
		if ap.SetupID != "" {
			w, err := lms.PinnedJevWeight(ap.JevModel)
			if err != nil {
				return err
			}
			return copyPreparedJev(ap, tmp, w)
		}
		return fetchInitialJev(tmp, lms.InitialJevWeight())
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() || isLinkLike(dst) {
		return errors.New("invalid protected Jev directory")
	}
	if err := checkAdminEngineDir(dst); err != nil {
		return err
	}
	weight, err := lms.InstalledJevWeight(dst)
	if err != nil {
		return err
	}
	// The protected staging directory is on the same filesystem. Keep the
	// original file through the atomic scorer swap, including rollback.
	src := filepath.Join(dst, weight.Name)
	f, info, err := openEngineFile(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := checkAdminCopy(f, info); err != nil {
		return err
	}
	if isLinkLike(src) {
		return errors.New("invalid Jev model link")
	}
	return os.Link(src, filepath.Join(tmp, weight.Name))
}

var fetchInitialJev = downloadJevWeight

func downloadJevWeight(dir string, w lms.JevWeight) error {
	return fetchJev(context.Background(), w, func(body io.Reader) error { return saveJevWeight(dir, w, body) })
}

func fetchJev(ctx context.Context, w lms.JevWeight, save func(io.Reader) error) error {
	client := http.Client{Timeout: 9 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		host := req.URL.Hostname()
		if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil || !jevDownloadHost(host) {
			return errors.New("unexpected Jev download redirect")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.URL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not download %s from OpenBox releases", w.Name)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || (resp.ContentLength >= 0 && resp.ContentLength != w.Size) {
		return fmt.Errorf("unexpected download response for %s (HTTP %d)", w.Name, resp.StatusCode)
	}
	return save(resp.Body)
}

// GitHub serves a release file by redirecting to its asset storage.
func jevDownloadHost(host string) bool {
	switch host {
	case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return true
	}
	return false
}

func saveJevWeight(dir string, w lms.JevWeight, r io.Reader) error {
	return writeJevWeight(filepath.Join(dir, w.Name), w, r, 0644)
}

func writeJevWeight(path string, w lms.JevWeight, r io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, w.Size+1))
	if err == nil && (n != w.Size || hex.EncodeToString(h.Sum(nil)) != w.SHA256) {
		err = fmt.Errorf("invalid size or checksum for %s", w.Name)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Chmod(path, mode)
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// The package digest covers the scorer. Check the extra installed model
// against its own pin before comparing the remaining tree with the package.
func installedEngineDigest(dst string) (string, error) {
	if filepath.Base(dst) != lms.JevBundleDir {
		return engineTreeDigest(dst, checkAdminCopy)
	}
	if err := checkAdminEngineDir(dst); err != nil {
		return "", err
	}
	w, err := lms.InstalledJevWeight(dst)
	if err != nil {
		return "", err
	}
	return checkedTreeDigest(dst, checkAdminCopy, w)
}
