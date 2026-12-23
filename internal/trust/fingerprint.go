// Package trust answers the one question: is this the right server.
//
// The question is not cosmetic. CredSSP's public-key binding protects the
// conversation with whoever we are actually talking to. If we do not check
// who that is, the binding honestly protects a conversation with an attacker,
// and the whole NLA construction becomes decoration. Hence this package
// defaults to refusal.
package trust

import (
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"fmt"
)

// fingerprintPrefix names the algorithm right in the value.
//
// Bare base64 is impossible to interpret a year later: nobody knows what it
// is a hash of or what computed it. The prefix makes the value self-describing
// and keeps a path to switching algorithms without silently breaking old pins.
const fingerprintPrefix = "SHA256:"

// Fingerprint computes the fingerprint over the certificate's
// SubjectPublicKeyInfo.
//
// It is the key that is hashed, not the whole certificate: a server may
// reissue a certificate with the same key (term extension), and demanding a
// fresh user confirmation in that case would train users to confirm key
// changes without looking — exactly the habit this check exists to prevent.
func Fingerprint(certDER []byte) (string, error) {
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return "", fmt.Errorf("trust: сертификат не разбирается: %w", err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return fingerprintPrefix + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

// SubjectPublicKey returns the BIT STRING contents of the
// SubjectPublicKeyInfo — the public key itself, without the algorithm-identifier
// wrapper.
//
// This is NOT the same as the fingerprint material above, and the difference
// is deliberate, not sloppiness:
//
//   - Fingerprint hashes the SubjectPublicKeyInfo as a whole. That is the
//     convention for pinning (RFC 6698, HPKP): the included algorithm
//     identifier rules out key collisions across different algorithms.
//   - CredSSP binds to the BIT STRING contents. That is not our choice but
//     what the server does: both IronRDP (subject_public_key.as_bytes()) and
//     FreeRDP (i2d_PublicKey) take the key this way. Computing the binding
//     over other material simply fails to match the server.
//
// The function lives here rather than in credssp so that certificate parsing
// stays in one package: credssp receives ready bytes and knows nothing about
// x509.
func SubjectPublicKey(certDER []byte) ([]byte, error) {
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("trust: сертификат не разбирается: %w", err)
	}
	var spki struct {
		Algorithm pkix.AlgorithmIdentifier
		PublicKey asn1.BitString
	}
	rest, err := asn1.Unmarshal(cert.RawSubjectPublicKeyInfo, &spki)
	if err != nil {
		return nil, fmt.Errorf("trust: SubjectPublicKeyInfo не разбирается: %w", err)
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("trust: после SubjectPublicKeyInfo осталось %d байт", len(rest))
	}
	if len(spki.PublicKey.Bytes) == 0 {
		return nil, errors.New("trust: пустой открытый ключ в сертификате")
	}
	return spki.PublicKey.Bytes, nil
}
