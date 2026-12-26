// Package relaykey is the in-process Secure Enclave bridge for the isolated
// relay. The launcher must authenticate the library and protect wrapped key
// references against both disclosure and substitution.
package relaykey

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ebitengine/purego"
)

const maxReference = 4096

type bridge struct {
	generate func(*byte, int) int
	public   func(*byte, int, *byte, int) int
	sign     func(*byte, int, *byte, int, *byte, int) int
}

// Keep Swift code loaded for the lifetime of the process, including across
// policy refreshes. The launcher supplies one protected path per process.
var libraryCache struct {
	sync.Mutex
	path string
	api  *bridge
}

func load(path string) (*bridge, error) {
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return nil, errors.New("invalid relay key library path")
	}
	libraryCache.Lock()
	defer libraryCache.Unlock()
	if libraryCache.api != nil {
		if path != libraryCache.path {
			return nil, errors.New("relay key library path changed")
		}
		return libraryCache.api, nil
	}
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, errors.New("cannot load relay key library")
	}
	api := new(bridge)
	for name, target := range map[string]any{
		"openbox_relay_generate": &api.generate,
		"openbox_relay_public":   &api.public,
		"openbox_relay_sign":     &api.sign,
	} {
		addr, err := purego.Dlsym(h, name)
		if err != nil || addr == 0 {
			_ = purego.Dlclose(h)
			return nil, errors.New("incomplete relay key library")
		}
		purego.RegisterFunc(target, addr)
	}
	libraryCache.path, libraryCache.api = path, api
	return api, nil
}

type signer struct {
	api     *bridge
	wrapped []byte
	public  *ecdsa.PublicKey
}

func (s *signer) Public() crypto.PublicKey { return s.public }

func (s *signer) Sign(_ io.Reader, digest []byte, opts crypto.SignerOpts) ([]byte, error) {
	if opts == nil || opts.HashFunc() != crypto.SHA256 || len(digest) != sha256.Size {
		return nil, errors.New("relay key requires a SHA-256 digest")
	}
	var der [72]byte // two 33-byte signed integers and DER framing
	n := s.api.sign(&s.wrapped[0], len(s.wrapped), &digest[0], len(digest), &der[0], len(der))
	if n <= 0 || n > len(der) || !ecdsa.VerifyASN1(s.public, digest, der[:n]) {
		return nil, errors.New("Secure Enclave relay signing failed")
	}
	return der[:n], nil
}

// Generate creates a device-bound key and checks that its reference reopens.
func Generate(library string) (crypto.Signer, []byte, error) {
	api, err := load(library)
	if err != nil {
		return nil, nil, err
	}
	var ref [maxReference]byte
	n := api.generate(&ref[0], len(ref))
	if n <= 0 || n > len(ref) {
		return nil, nil, errors.New("Secure Enclave relay key creation failed")
	}
	s, err := Open(library, ref[:n])
	if err != nil {
		return nil, nil, err
	}
	return s, ref[:n:n], nil
}

// Open restores a key from a protected opaque reference on the same Mac.
func Open(library string, wrapped []byte) (crypto.Signer, error) {
	if len(wrapped) == 0 || len(wrapped) > maxReference {
		return nil, errors.New("invalid relay key reference length")
	}
	api, err := load(library)
	if err != nil {
		return nil, err
	}
	var point [65]byte
	ref := bytes.Clone(wrapped)
	if api.public(&ref[0], len(ref), &point[0], len(point)) != len(point) {
		return nil, errors.New("cannot restore Secure Enclave relay key")
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point[:])
	if err != nil {
		return nil, err
	}
	return &signer{api, ref, pub}, nil
}
