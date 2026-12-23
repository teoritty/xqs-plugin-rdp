package credssp

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
)

// CredSSP versions.
//
// Since version 5 the public-key binding is computed as a hash with a client
// nonce — the fix for CVE-2018-0886, whose previous scheme allowed a captured
// exchange to be reused. We announce 6 and require at least 5 from the server.
const (
	// Version — what we announce.
	Version = 6
	// MinServerVersion — below this the server counts as unpatched.
	//
	// Refusing here is deliberate. Supporting the old scheme is technically
	// easy, but it would mean silently accepting a known vulnerability for
	// servers that have not been updated since 2018. The user asked for a
	// secure connection.
	MinServerVersion = 5
	// NonceLen — client nonce length (MS-CSSP 3.1.5).
	NonceLen = 32
)

// Binding magic strings (MS-CSSP 3.1.5). The trailing NUL byte is part of the
// hashed data — without it everything matches except the result.
var (
	clientToServerMagic = []byte("CredSSP Client-To-Server Binding Hash\x00")
	serverToClientMagic = []byte("CredSSP Server-To-Client Binding Hash\x00")
)

// ErrServerTooOld — the server announced a CredSSP version without the
// CVE-2018-0886 fix.
var ErrServerTooOld = errors.New("credssp: сервер объявил версию CredSSP ниже 5 (без исправления CVE-2018-0886)")

// ErrPubKeyMismatch — the server did not prove it holds the key we bound to.
// That is either an interception or a divergence between implementations; in
// both cases continuing is not allowed.
var ErrPubKeyMismatch = errors.New("credssp: сервер не подтвердил привязку к своему открытому ключу")

// NewNonce returns the client nonce.
func NewNonce() ([]byte, error) {
	n := make([]byte, NonceLen)
	if _, err := rand.Read(n); err != nil {
		return nil, fmt.Errorf("credssp: nonce: %w", err)
	}
	return n, nil
}

// CheckServerVersion checks the version the server announced.
func CheckServerVersion(v int) error {
	if v < MinServerVersion {
		return fmt.Errorf("%w: объявлена версия %d", ErrServerTooOld, v)
	}
	return nil
}

// ClientServerHash computes the value the client puts in pubKeyAuth.
//
// pubKey is the BIT STRING contents from the server certificate's
// SubjectPublicKeyInfo (trust.SubjectPublicKey). Not the whole SPKI: the
// material is defined by the server, not by us.
func ClientServerHash(nonce, pubKey []byte) []byte {
	return bindingHash(clientToServerMagic, nonce, pubKey)
}

// ServerClientHash computes the value the server is obliged to return.
func ServerClientHash(nonce, pubKey []byte) []byte {
	return bindingHash(serverToClientMagic, nonce, pubKey)
}

func bindingHash(magic, nonce, pubKey []byte) []byte {
	h := sha256.New()
	h.Write(magic)
	h.Write(nonce)
	h.Write(pubKey)
	return h.Sum(nil)
}

// VerifyServerHash compares what the server returned with what it was obliged
// to return.
//
// The comparison is constant-time: the value is derived from the NTLM session
// secret, and a timing leak in the comparison is a leak about that secret.
func VerifyServerHash(got, nonce, pubKey []byte) error {
	want := ServerClientHash(nonce, pubKey)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrPubKeyMismatch
	}
	return nil
}
