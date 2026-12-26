//go:build !darwin

package relaykey

import (
	"crypto"
	"errors"
)

var errUnsupported = errors.New("Secure Enclave relay keys require macOS")

func Generate(string) (crypto.Signer, []byte, error) { return nil, nil, errUnsupported }
func Open(string, []byte) (crypto.Signer, error)     { return nil, errUnsupported }
