//go:build !unix

package fixtureroot

import "os"

func openForInspection(name string) (*os.File, error) { return os.Open(name) }
