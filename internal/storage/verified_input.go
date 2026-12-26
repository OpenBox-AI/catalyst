package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/gofrs/flock"
)

// WithVerifiedInput holds a lease through consumption. Pins must come from a
// trusted build manifest independent of the directory supplying the bytes.
// Never adopt a staging directory or link a writable output into this store.
func (s *Store) WithVerifiedInput(variant string, pins map[string]string, source string, consume func(string) error) error {
	if !Supported || variant == "" || len(pins) == 0 || len(pins) > maxOutputs {
		return errOperationProtected
	}
	names := make([]string, 0, len(pins))
	for name, pin := range pins {
		raw, err := hex.DecodeString(pin)
		if err != nil || len(raw) != sha256.Size || hex.EncodeToString(raw) != pin || !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
			return errOperationProtected
		}
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	fmt.Fprintf(h, "v1%q", variant)
	for _, name := range names {
		fmt.Fprintf(h, "%q%s", name, pins[name])
	}
	key := hex.EncodeToString(h.Sum(nil))
	cache := filepath.Join(s.Root, "cache")
	if err := os.MkdirAll(s.Root, 0700); err != nil {
		return err
	}
	if resolveDir(cache) != cache {
		return errOperationProtected
	}
	if err := privateDir(cache); err != nil {
		return err
	}
	lease := flock.New(filepath.Join(cache, key+".lock"))
	if err := lease.Lock(); err != nil {
		return err
	}
	defer lease.Unlock()
	dir := filepath.Join(cache, key)
	verify := func(root string) error {
		id, err := lstatIdent(root)
		if err != nil || id.Kind != "dir" || id.Uid != ownUID() {
			return errOperationProtected
		}
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != len(names) {
			return errOperationProtected
		}
		for _, name := range names {
			if err := readPinned(filepath.Join(root, name), pins[name], io.Discard); err != nil {
				return err
			}
		}
		return nil
	}
	if verify(dir) == nil {
		return consume(dir)
	}
	// Preserve a damaged entry for inspection. Never replace a disputed object.
	_, statErr := os.Lstat(dir)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if !filepath.IsAbs(source) || resolveDir(source) != source {
		return errOperationProtected
	}
	tmp, err := os.MkdirTemp(cache, ".admit-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, name := range names {
		dst, err := os.OpenFile(filepath.Join(tmp, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
		if err != nil {
			return err
		}
		if err := errors.Join(readPinned(filepath.Join(source, name), pins[name], dst), dst.Close()); err != nil {
			return err
		}
	}
	if err := verify(tmp); err != nil {
		return err
	}
	if statErr == nil {
		return consume(tmp)
	}
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	if err := verify(dir); err != nil {
		return err
	}
	return consume(dir)
}

func readPinned(path, pin string, dst io.Writer) error {
	id, err := lstatIdent(path)
	if err != nil || id.Kind != "file" || id.Links != 1 || id.Uid != ownUID() {
		return errOperationProtected
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(io.MultiWriter(dst, h), f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != pin {
		return errOperationProtected
	}
	return nil
}
