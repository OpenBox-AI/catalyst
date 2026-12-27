//go:build windows

package providerruntime

import (
	"errors"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// verifyTrust runs WinVerifyTrust's Authenticode policy on the file: the
// embedded signature must match the file's contents and chain to a root
// Windows trusts for code signing. Revocation is not fetched, so the check
// works offline. It returns the certificate Windows verified, read from that
// same check.
func verifyTrust(path string) ([]byte, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	file := &windows.WinTrustFileInfo{Size: uint32(unsafe.Sizeof(windows.WinTrustFileInfo{})), FilePath: name}
	data := &windows.WinTrustData{
		Size:             uint32(unsafe.Sizeof(windows.WinTrustData{})),
		UIChoice:         windows.WTD_UI_NONE,
		RevocationChecks: windows.WTD_REVOKE_NONE,
		UnionChoice:      windows.WTD_CHOICE_FILE,
		StateAction:      windows.WTD_STATEACTION_VERIFY,

		FileOrCatalogOrBlobOrSgnrOrCert: unsafe.Pointer(file),
	}
	verifyErr := windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	var signer []byte
	if verifyErr == nil {
		if signer, _ = SignerCertificate(data.StateData, nil); signer == nil {
			verifyErr = errors.New("could not identify the signer Windows verified")
		}
	}
	data.StateAction = windows.WTD_STATEACTION_CLOSE
	_ = windows.WinVerifyTrustEx(windows.InvalidHWND, &windows.WINTRUST_ACTION_GENERIC_VERIFY_V2, data)
	runtime.KeepAlive(file)
	return signer, verifyErr
}
