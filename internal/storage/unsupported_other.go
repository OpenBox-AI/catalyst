//go:build !darwin && !linux

package storage

import (
	"errors"
	"time"
)

// Supported says whether cleanup runs on this system: not on Windows, like
// the resource lane it reports to.
const Supported = false

var (
	errOtherVolume = errors.New("on another volume")
	errChanged     = errors.New("no longer the file the session created")
)

type ident struct {
	Dev, Ino   uint64
	Generation string
	Uid        uint32
	Kind       string
	Birth      time.Time
}

func lstatIdent(string) (ident, error) { return ident{}, ErrUnsupported }

func ownUID() uint32 { return 0 }

func moveExact(string, *ident, string, string) error { return ErrUnsupported }
