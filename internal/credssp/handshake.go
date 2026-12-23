package credssp

import (
	"errors"
	"fmt"
	"io"

	"github.com/bodgit/ntlmssp"
)

// maxTSRequest is the ceiling for a single TSRequest.
//
// The length comes from a server we have not authenticated with yet, i.e. an
// untrusted side. Without a ceiling the first server we meet could order an
// allocation of any size.
const maxTSRequest = 64 << 10

// NTSTATUS codes the server actually returns at this step.
const (
	statusLogonFailure        uint32 = 0xC000006D
	statusAccountRestriction  uint32 = 0xC000006E
	statusInvalidLogonHours   uint32 = 0xC000006F
	statusInvalidWorkstation  uint32 = 0xC0000070
	statusPasswordExpired     uint32 = 0xC0000071
	statusAccountDisabled     uint32 = 0xC0000072
	statusAccountLockedOut    uint32 = 0xC0000234
	statusPasswordMustChange  uint32 = 0xC0000224
	statusLogonTypeNotGranted uint32 = 0xC000015B
)

// ErrRejected — the server returned an errorCode.
type ErrRejected struct {
	// Code is an NTSTATUS. Stored as uint32, not int: in DER it arrives signed,
	// and 0xC000006D reads as -0x3fffff93 — a value that neither identifies the
	// status nor can be found in the documentation.
	Code uint32
}

func (e *ErrRejected) Error() string {
	return fmt.Sprintf("credssp: сервер отклонил аутентификацию: %s (NTSTATUS %#08x)", ntstatusText(e.Code), e.Code)
}

// ntstatusText turns a status into something the user can act on. "Wrong
// login or password" and "account locked out" require different actions, and
// telling them apart is the only reason this table exists.
func ntstatusText(code uint32) string {
	switch code {
	case statusLogonFailure:
		return "неверный логин или пароль"
	case statusAccountRestriction:
		return "учётной записи запрещён этот вход"
	case statusInvalidLogonHours:
		return "вход запрещён в это время суток"
	case statusInvalidWorkstation:
		return "вход с этой рабочей станции запрещён"
	case statusPasswordExpired:
		return "срок действия пароля истёк"
	case statusAccountDisabled:
		return "учётная запись отключена"
	case statusAccountLockedOut:
		return "учётная запись заблокирована"
	case statusPasswordMustChange:
		return "пароль требуется сменить"
	case statusLogonTypeNotGranted:
		return "у учётной записи нет права на удалённый вход"
	default:
		return "причина неизвестна"
	}
}

// Credentials — what we authenticate with.
//
// Password is []byte, not string, and the caller owns it: the package does
// not zero it, because it does not know whether the password is needed later
// (for example, for a retry).
type Credentials struct {
	Domain   string
	Username string
	Password []byte
}

// Authenticate performs the full CredSSP exchange over an already
// established TLS connection.
//
// rw — the cleartext stream inside the TLS tunnel to the server.
//
// serverPubKey — the BIT STRING contents from the server certificate's
// SubjectPublicKeyInfo (trust.SubjectPublicKey), NOT the whole SPKI structure
// and not the fingerprint material. That is how Windows, IronRDP and FreeRDP
// all take the key; computing the binding over the full SPKI gets a TLS abort
// from the server — verified.
//
// Exchange order (MS-CSSP 3.1.5), three messages from us and two from the
// server:
//
//  1. client → negoTokens[NTLM NEGOTIATE]
//  2. server → negoTokens[NTLM CHALLENGE]
//  3. client → negoTokens[NTLM AUTHENTICATE] + clientNonce + pubKeyAuth
//  4. server → pubKeyAuth = Wrap(ServerClientHash)
//  5. client → authInfo = Wrap(TSCredentials)
//
// The key subtlety is step 3: AUTHENTICATE and pubKeyAuth travel in ONE
// TSRequest. Sending AUTHENTICATE separately and waiting for a reply does
// not work: the server answers only once it has the binding, so both sides
// end up waiting for the other. Verified on a live server — with a wrong
// password this is invisible, because the server refuses immediately; the
// defect shows up exactly when authentication succeeds.
//
// Step 4 is not a formality: it proves that whoever holds the NTLM session
// key also holds the certificate key. Skipping it means accepting that anyone
// could have been sitting between us and the server.
//
// The exchange is spelled out explicitly rather than as a "loop until done":
// NTLM has exactly three messages, and a generalized loop would only pretend
// there could be more while laying out the real three incorrectly. Kerberos,
// with its variable number of steps, is a separate implementation and a
// separate function.
func Authenticate(rw io.ReadWriter, serverPubKey []byte, creds Credentials) error {
	if len(serverPubKey) == 0 {
		return errors.New("credssp: пустой открытый ключ сервера")
	}

	client, err := ntlmssp.NewClient(
		ntlmssp.SetUserInfo(creds.Username, string(creds.Password)),
		ntlmssp.SetDomain(creds.Domain),
	)
	if err != nil {
		return fmt.Errorf("credssp: инициализация NTLM: %w", err)
	}

	// Step 1: NTLM NEGOTIATE.
	negotiate, err := client.Authenticate(nil, nil)
	if err != nil {
		return fmt.Errorf("credssp: NTLM negotiate: %w", err)
	}
	if err := writeTSRequest(rw, TSRequest{Version: Version, NegoToken: negotiate}); err != nil {
		return err
	}

	// Step 2: NTLM CHALLENGE.
	challenge, err := readTSRequest(rw)
	if err != nil {
		return err
	}
	if challenge.HasError {
		return &ErrRejected{Code: uint32(challenge.ErrorCode)}
	}
	// The server announces its version in the very first reply; check right
	// away so we do not carry an unpatched server to the end of the exchange.
	if err := CheckServerVersion(challenge.Version); err != nil {
		return err
	}
	if len(challenge.NegoToken) == 0 {
		return errors.New("credssp: сервер не прислал NTLM CHALLENGE")
	}

	// Step 3: NTLM AUTHENTICATE together with the key binding — one message.
	authenticate, err := client.Authenticate(challenge.NegoToken, nil)
	if err != nil {
		return fmt.Errorf("credssp: NTLM authenticate: %w", err)
	}
	if !client.Complete() {
		return errors.New("credssp: NTLM не завершился за три сообщения")
	}
	session := client.SecuritySession()
	if session == nil {
		return errors.New("credssp: NTLM завершён без сессионной безопасности — нечем шифровать учётные данные")
	}

	nonce, err := NewNonce()
	if err != nil {
		return err
	}
	sealedHash, err := wrap(session, ClientServerHash(nonce, serverPubKey))
	if err != nil {
		return fmt.Errorf("credssp: упаковка pubKeyAuth: %w", err)
	}
	if err := writeTSRequest(rw, TSRequest{
		Version:     Version,
		NegoToken:   authenticate,
		PubKeyAuth:  sealedHash,
		ClientNonce: nonce,
	}); err != nil {
		return err
	}

	// Step 4: the server must prove it holds the key.
	resp, err := readTSRequest(rw)
	if err != nil {
		return err
	}
	if resp.HasError {
		return &ErrRejected{Code: uint32(resp.ErrorCode)}
	}
	if len(resp.PubKeyAuth) == 0 {
		return errors.New("credssp: сервер не подтвердил привязку к открытому ключу")
	}
	serverHash, err := unwrap(session, resp.PubKeyAuth)
	if err != nil {
		return fmt.Errorf("credssp: распаковка ответа сервера: %w", err)
	}
	if err := VerifyServerHash(serverHash, nonce, serverPubKey); err != nil {
		return err
	}

	// Step 5: the credentials. The cleartext form lives only until encryption.
	plain, err := EncodeCredentials(creds.Domain, creds.Username, creds.Password)
	if err != nil {
		return err
	}
	defer clearBytes(plain)
	sealedCreds, err := wrap(session, plain)
	if err != nil {
		return fmt.Errorf("credssp: упаковка учётных данных: %w", err)
	}
	return writeTSRequest(rw, TSRequest{Version: Version, AuthInfo: sealedCreds})
}

// wrap encrypts and signs per the NTLM GSS-unwrap rules.
//
// MS-CSSP expects the signature BEFORE the encrypted data, while Wrap returns
// them separately. The order here is not cosmetic: swapped, it produces a
// message the server rejects without explanation.
func wrap(s *ntlmssp.SecuritySession, plaintext []byte) ([]byte, error) {
	sealed, signature, err := s.Wrap(plaintext)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(signature)+len(sealed))
	out = append(out, signature...)
	out = append(out, sealed...)
	return out, nil
}

// ntlmSignatureLen is the NTLM signature length (MS-NLMP 2.2.2.9, version 1).
const ntlmSignatureLen = 16

func unwrap(s *ntlmssp.SecuritySession, wrapped []byte) ([]byte, error) {
	if len(wrapped) < ntlmSignatureLen {
		return nil, fmt.Errorf("credssp: сообщение %d байт короче подписи NTLM", len(wrapped))
	}
	return s.Unwrap(wrapped[ntlmSignatureLen:], wrapped[:ntlmSignatureLen])
}

func writeTSRequest(w io.Writer, r TSRequest) error {
	raw, err := r.Marshal()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		return fmt.Errorf("credssp: отправка TSRequest: %w", err)
	}
	return nil
}

// readTSRequest reads exactly one TSRequest.
//
// TSRequest is a DER SEQUENCE whose length is known from the header, so we
// read the header and then exactly the body. Reading "whatever is given" is
// not possible here: the next messages follow the TSRequest in the same
// stream.
func readTSRequest(r io.Reader) (TSRequest, error) {
	header, bodyLen, err := readDERHeader(r)
	if err != nil {
		return TSRequest{}, err
	}
	if bodyLen > maxTSRequest {
		return TSRequest{}, fmt.Errorf("credssp: TSRequest %d байт сверх потолка %d", bodyLen, maxTSRequest)
	}
	buf := make([]byte, len(header)+bodyLen)
	copy(buf, header)
	if _, err := io.ReadFull(r, buf[len(header):]); err != nil {
		return TSRequest{}, fmt.Errorf("credssp: чтение TSRequest: %w", err)
	}
	return UnmarshalTSRequest(buf)
}

// readDERHeader reads the DER tag and length, returning the bytes read and the
// body length.
func readDERHeader(r io.Reader) ([]byte, int, error) {
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, 0, fmt.Errorf("credssp: чтение заголовка TSRequest: %w", err)
	}
	if head[0] != 0x30 {
		return nil, 0, fmt.Errorf("credssp: ожидался DER SEQUENCE, получен тег %#x", head[0])
	}
	header := []byte{head[0], head[1]}

	if head[1] < 0x80 {
		return header, int(head[1]), nil
	}
	n := int(head[1] & 0x7F)
	if n == 0 || n > 4 {
		return nil, 0, fmt.Errorf("credssp: неподдерживаемая форма длины DER (%d байт)", n)
	}
	lenBytes := make([]byte, n)
	if _, err := io.ReadFull(r, lenBytes); err != nil {
		return nil, 0, fmt.Errorf("credssp: чтение длины TSRequest: %w", err)
	}
	header = append(header, lenBytes...)
	length := 0
	for _, b := range lenBytes {
		length = length<<8 | int(b)
	}
	if length < 0 {
		return nil, 0, errors.New("credssp: отрицательная длина TSRequest")
	}
	return header, length, nil
}
