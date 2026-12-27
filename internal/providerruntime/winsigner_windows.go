//go:build windows

package providerruntime

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wintrust          = windows.NewLazySystemDLL("wintrust.dll")
	procTrustProvider = wintrust.NewProc("WTHelperProvDataFromStateData")
	procTrustSigner   = wintrust.NewProc("WTHelperGetProvSignerFromChain")
)

// CRYPT_PROVIDER_SGNR from wintrust.h. The provider owns this structure
// and the certificate chain until WTD_STATEACTION_CLOSE.
type trustProviderSigner struct {
	size               uint32
	verifyAsOf         windows.Filetime
	certCount          uint32
	certs              uintptr
	signerType         uint32
	signerInfo         uintptr
	signerError        uint32
	counterSignerCount uint32
	counterSigners     uintptr
	chain              *windows.CertChainContext
}

// SignerCertificate reads the signer from the same WinVerifyTrust operation
// that checked the file digest: state is its StateData, before
// WTD_STATEACTION_CLOSE, and trustErr its result. Reopening the file and
// looking up a certificate by serial number can select a different certificate
// from the one Windows verified. The bytes are a copy; nil means the signer
// could not be identified. selfSigned reports a chain of that one certificate
// with no other fault.
func SignerCertificate(state windows.Handle, trustErr error) (der []byte, selfSigned bool) {
	if state == 0 || procTrustProvider.Find() != nil || procTrustSigner.Find() != nil {
		return nil, false
	}
	provider, _, _ := procTrustProvider.Call(uintptr(state))
	if provider == 0 {
		return nil, false
	}
	addr, _, _ := procTrustSigner.Call(provider, 0, 0, 0)
	signer := *(**trustProviderSigner)(unsafe.Pointer(&addr))
	if signer == nil || uintptr(signer.size) < unsafe.Sizeof(*signer) || signer.chain == nil {
		return nil, false
	}
	chain := signer.chain
	if chain.ChainCount == 0 || chain.Chains == nil || *chain.Chains == nil {
		return nil, false
	}
	primary := *chain.Chains
	if primary.NumElements == 0 || primary.Elements == nil || *primary.Elements == nil {
		return nil, false
	}
	leaf := (*primary.Elements).CertContext
	if leaf == nil || leaf.EncodedCert == nil || leaf.Length == 0 {
		return nil, false
	}
	// Only an otherwise valid, single-certificate chain can qualify for
	// the self-signed release pin. Never accept a missing issuer, another
	// trust failure, or an additional error hidden by the top-level status.
	selfSigned = chain.ChainCount == 1 && primary.NumElements == 1 &&
		((trustErr == nil && chain.TrustStatus.ErrorStatus == 0) ||
			(trustErr == syscall.Errno(windows.CERT_E_UNTRUSTEDROOT) &&
				chain.TrustStatus.ErrorStatus == windows.CERT_TRUST_IS_UNTRUSTED_ROOT))
	return append([]byte(nil), unsafe.Slice(leaf.EncodedCert, leaf.Length)...), selfSigned
}
