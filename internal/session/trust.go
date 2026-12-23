package session

import (
	"context"
	"encoding/base64"
	"fmt"
)

// Asking the core to trust the server's identity.
//
// A separate file rather than a line in lifecycle.go: the trust boundary
// runs here, and it is worth reading whole — not hunting for it between
// embed registration and handing out credits.

// trustTimeout — the deadline for the trust.verifyPeer call.
//
// It does not include waiting on the user. The core answers right away:
// "trusted" or "no, the question has been asked", and the human decision
// arrives later over a separate connection. Hence the ordinary short RPC
// deadline here, not minutes.
const trustTimeout = rpcTimeout

type verifyPeerParams struct {
	SessionID string `json:"sessionId"`
	// Subject — our notion of who we are talking to. The core checks it
	// against the connection record and then works with its own version. A
	// mismatch means refusal: if we think we are talking to one host but
	// were sent to another, that is either a defect or an attack.
	Subject string `json:"subject"`
	// MaterialBase64 — the observed bytes. The core computes the
	// fingerprint: sending a finished one would allow showing one value
	// while storing another.
	MaterialBase64 string `json:"materialBase64"`
}

type verifyPeerResult struct {
	Trusted bool `json:"trusted"`
}

// verifyPeer asks the core about this session's server.
//
// Returning false is not an error: at that moment the core has already shown
// the user the question and moved the session into awaiting-decision state.
// It becomes an error higher up, and exactly one the caller must tell apart
// from a failure.
func (m *Manager) verifyPeer(parent context.Context, sessionID, subject string, material []byte) (bool, error) {
	ctx, cancel := context.WithTimeout(parent, trustTimeout)
	defer cancel()

	var res verifyPeerResult
	err := m.host.Call(ctx, "trust.verifyPeer", verifyPeerParams{
		SessionID:      sessionID,
		Subject:        subject,
		MaterialBase64: base64.StdEncoding.EncodeToString(material),
	}, &res)
	if err != nil {
		return false, fmt.Errorf("session: trust.verifyPeer: %w", err)
	}
	return res.Trusted, nil
}
