package trust

import (
	"crypto/x509"
	"fmt"
)

// PeerMaterial returns the bytes by which the core recognizes this server —
// the certificate's SubjectPublicKeyInfo.
//
// Exactly the SPKI, not the whole certificate: a server may reissue a
// certificate with the same key (term extension), and demanding a fresh user
// confirmation in that case would train users to confirm key changes without
// looking — exactly what this whole check protects against.
//
// And exactly the SPKI, not the bare key: the included algorithm identifier
// rules out key collisions across algorithms (RFC 6698, HPKP). The material
// for the CredSSP binding comes from a different function — see
// SubjectPublicKey and the explanation there of why these are two different
// values, not sloppiness.
//
// The core computes the fingerprint itself, the same way as Fingerprint below,
// over the material we sent. So what the user sees in the dialog matches what
// we write to the log.
func PeerMaterial(certDER []byte) ([]byte, error) {
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("trust: сертификат не разбирается: %w", err)
	}
	return cert.RawSubjectPublicKeyInfo, nil
}
