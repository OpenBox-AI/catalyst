//go:build !darwin

package desktopapproval

import (
	"context"
	"errors"
	"net"
)

// DialogSigningRequirement is empty on platforms without a native dialog.
func DialogSigningRequirement() string                        { return "" }
func dialogSupported() bool                                   { return false }
func ownCDHash(context.Context) string                        { return "" }
func trustedPeer(context.Context, *net.UnixConn, string) bool { return false }
func showDialog(context.Context, string, request) bool        { return false }
func listen(string) (*net.UnixListener, error) {
	return nil, errors.New("native Desktop approval is unavailable")
}
