//go:build windows

package testrun

import (
	"fmt"
	"os"
)

type inputRoot struct{}

func openInputRoot(string) (*inputRoot, error) {
	return nil, fmt.Errorf("nonfollowing captured workspace opens are not supported on Windows")
}
func (*inputRoot) Close() error { return nil }
func (*inputRoot) OpenRegular(string, int64) (*os.File, os.FileInfo, error) {
	return nil, nil, fmt.Errorf("captured workspace opens are unsupported")
}
func (*inputRoot) OpenDirectory(string) (*os.File, error) {
	return nil, fmt.Errorf("captured workspace opens are unsupported")
}
