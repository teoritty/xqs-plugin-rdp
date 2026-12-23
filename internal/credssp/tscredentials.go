package credssp

import (
	"encoding/asn1"
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

// credTypePassword — TSPasswordCreds (MS-CSSP 2.2.1.2.1).
const credTypePassword = 1

// TSCredentials (MS-CSSP 2.2.1.2):
//
//	TSCredentials ::= SEQUENCE {
//	    credType    [0] INTEGER,
//	    credentials [1] OCTET STRING   -- DER TSPasswordCreds
//	}
type tsCredentialsDER struct {
	CredType    int    `asn1:"explicit,tag:0"`
	Credentials []byte `asn1:"explicit,tag:1"`
}

// TSPasswordCreds (MS-CSSP 2.2.1.2.1). The strings inside are UTF-16LE.
type tsPasswordCredsDER struct {
	DomainName []byte `asn1:"explicit,tag:0"`
	UserName   []byte `asn1:"explicit,tag:1"`
	Password   []byte `asn1:"explicit,tag:2"`
}

// EncodeCredentials packs the credentials into TSCredentials.
//
// The password is taken as []byte and NOT copied into a string: a string
// cannot be zeroed in Go, and any string copy of the password would outlive
// us in the heap until garbage collection. The intermediate UTF-16
// representation is zeroed right here.
//
// The caller remains the owner of password and must zero it themselves: this
// package does not know whether the password is needed further.
func EncodeCredentials(domain, username string, password []byte) ([]byte, error) {
	pwUTF16 := utf16LEFromBytes(password)
	// The intermediate copy of the password lives only until the end of the
	// function.
	defer clearBytes(pwUTF16)

	inner, err := asn1.Marshal(tsPasswordCredsDER{
		DomainName: utf16LEFromString(domain),
		UserName:   utf16LEFromString(username),
		Password:   pwUTF16,
	})
	if err != nil {
		return nil, fmt.Errorf("credssp: сборка TSPasswordCreds: %w", err)
	}
	// inner carries the password in the clear; it will be encrypted by the
	// caller and must be zeroed by that same caller afterwards. See
	// handshake.go.
	out, err := asn1.Marshal(tsCredentialsDER{
		CredType:    credTypePassword,
		Credentials: inner,
	})
	if err != nil {
		clearBytes(inner)
		return nil, fmt.Errorf("credssp: сборка TSCredentials: %w", err)
	}
	clearBytes(inner)
	return out, nil
}

// utf16LEFromString encodes a string as UTF-16LE without a BOM and without a
// trailing NUL — exactly as MS-CSSP expects.
func utf16LEFromString(s string) []byte {
	return encodeUTF16LE(utf16.Encode([]rune(s)))
}

// utf16LEFromBytes does the same for a password without creating a string
// copy of it.
//
// Decoding runs straight over the bytes via utf8.DecodeRune. The tempting
// `[]rune(string(b))` is shorter but materializes the password in an
// immutable string that cannot be zeroed: it would sit in the heap until
// garbage collection, i.e. exactly as long as we do not control.
func utf16LEFromBytes(b []byte) []byte {
	runes := make([]rune, 0, len(b))
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		runes = append(runes, r)
		i += size
	}
	u := utf16.Encode(runes)
	out := encodeUTF16LE(u)
	// The intermediate representations of the password live no longer than
	// the call.
	for i := range runes {
		runes[i] = 0
	}
	for i := range u {
		u[i] = 0
	}
	return out
}

func encodeUTF16LE(u []uint16) []byte {
	out := make([]byte, 0, len(u)*2)
	for _, c := range u {
		out = append(out, byte(c), byte(c>>8))
	}
	return out
}

// clearBytes zeroes a slice. A separate function so the intent reads at the
// call site and it cannot be "optimized away" while reading the code.
func clearBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
