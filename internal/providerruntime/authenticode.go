package providerruntime

import (
	"bytes"
	"crypto/x509"
	"debug/pe"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
)

// maxCertificateTable bounds what is read from an executable's security
// directory. Vendor signatures are tens of kilobytes.
const maxCertificateTable = 1 << 20

var (
	oidSignedData     = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2}
	errNoAuthenticode = errors.New("the executable has no Authenticode signature")
)

// authenticodeSigner is the common name of the certificate that signed the
// executable's embedded Authenticode signature. It reads the signature only;
// whether Windows trusts it is winVerifyTrust's decision.
func authenticodeSigner(r io.ReaderAt, bin *pe.File) (string, error) {
	var dir pe.DataDirectory
	switch h := bin.OptionalHeader.(type) {
	case *pe.OptionalHeader64:
		if h.NumberOfRvaAndSizes > pe.IMAGE_DIRECTORY_ENTRY_SECURITY {
			dir = h.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
		}
	case *pe.OptionalHeader32:
		if h.NumberOfRvaAndSizes > pe.IMAGE_DIRECTORY_ENTRY_SECURITY {
			dir = h.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY]
		}
	}
	if dir.VirtualAddress == 0 || dir.Size < 8 || dir.Size > maxCertificateTable {
		return "", errNoAuthenticode
	}
	// The security directory's address is a file offset, not an RVA.
	table := make([]byte, dir.Size)
	if _, err := r.ReadAt(table, int64(dir.VirtualAddress)); err != nil {
		return "", errNoAuthenticode
	}
	length := binary.LittleEndian.Uint32(table)
	revision := binary.LittleEndian.Uint16(table[4:])
	kind := binary.LittleEndian.Uint16(table[6:])
	// WIN_CERT_REVISION_2_0 holding WIN_CERT_TYPE_PKCS_SIGNED_DATA.
	if length < 8 || length > dir.Size || revision != 0x0200 || kind != 0x0002 {
		return "", errNoAuthenticode
	}
	return signedDataSigner(table[8:length])
}

// signedDataSigner finds the one signer of a PKCS #7 SignedData among the
// certificates it carries and returns that certificate's common name.
func signedDataSigner(der []byte) (string, error) {
	var info struct {
		Type    asn1.ObjectIdentifier
		Content asn1.RawValue
	}
	// Authenticode pads the structure to eight bytes; the padding is ignored.
	if _, err := asn1.Unmarshal(der, &info); err != nil || !info.Type.Equal(oidSignedData) ||
		info.Content.Class != asn1.ClassContextSpecific || info.Content.Tag != 0 {
		return "", errNoAuthenticode
	}
	var signed asn1.RawValue
	if _, err := asn1.Unmarshal(info.Content.Bytes, &signed); err != nil || signed.Tag != asn1.TagSequence {
		return "", errNoAuthenticode
	}
	parts, err := elements(signed.Bytes)
	if err != nil || len(parts) < 4 {
		return "", errNoAuthenticode
	}
	var certs []*x509.Certificate
	for _, p := range parts[3 : len(parts)-1] {
		if p.Class != asn1.ClassContextSpecific || p.Tag != 0 {
			continue
		}
		raws, err := elements(p.Bytes)
		if err != nil {
			return "", errNoAuthenticode
		}
		for _, raw := range raws {
			if cert, err := x509.ParseCertificate(raw.FullBytes); err == nil {
				certs = append(certs, cert)
			}
		}
	}
	signers, err := elements(parts[len(parts)-1].Bytes)
	if err != nil || parts[len(parts)-1].Tag != asn1.TagSet || len(signers) != 1 {
		return "", errNoAuthenticode
	}
	fields, err := elements(signers[0].Bytes)
	if err != nil || len(fields) < 2 {
		return "", errNoAuthenticode
	}
	match, err := signerMatcher(fields[1])
	if err != nil {
		return "", err
	}
	for _, cert := range certs {
		if match(cert) {
			if cert.Subject.CommonName == "" {
				return "", errNoAuthenticode
			}
			return cert.Subject.CommonName, nil
		}
	}
	return "", errNoAuthenticode
}

// signerMatcher reads a SignerIdentifier: an issuer and serial number, or a
// subject key identifier.
func signerMatcher(sid asn1.RawValue) (func(*x509.Certificate) bool, error) {
	if sid.Class == asn1.ClassContextSpecific && sid.Tag == 0 {
		key := sid.Bytes
		return func(c *x509.Certificate) bool { return len(key) > 0 && bytes.Equal(c.SubjectKeyId, key) }, nil
	}
	parts, err := elements(sid.Bytes)
	if err != nil || sid.Tag != asn1.TagSequence || len(parts) != 2 {
		return nil, errNoAuthenticode
	}
	serial := new(big.Int)
	if _, err := asn1.Unmarshal(parts[1].FullBytes, &serial); err != nil {
		return nil, errNoAuthenticode
	}
	issuer := parts[0].FullBytes
	return func(c *x509.Certificate) bool {
		return c.SerialNumber.Cmp(serial) == 0 && bytes.Equal(c.RawIssuer, issuer)
	}, nil
}

func elements(b []byte) ([]asn1.RawValue, error) {
	var out []asn1.RawValue
	for len(b) > 0 {
		var v asn1.RawValue
		rest, err := asn1.Unmarshal(b, &v)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		b = rest
	}
	return out, nil
}
