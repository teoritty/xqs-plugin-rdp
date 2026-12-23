// Package session drives the lifecycle of a single embed session: from
// session.connect down to teardown, including how the secret is handled.
//
// It knows nothing about CredSSP or the RDP message format — that is
// internal/proxy's concern. Only the order of steps lives here, and what
// happens when one of them fails.
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"xqs-plugin-rdp/internal/credssp"
	"xqs-plugin-rdp/internal/proxy"
)

// defaultPort matches contributions.connectionProtocols[].defaultPort.
// The host substitutes it itself when no port is given, but it would be wrong
// to rely on that unchecked: port = 0 in a dial would look like "any port".
const defaultPort = 3389

// connectParams — the session.connect payload (docs/plugin-api.md).
type connectParams struct {
	SessionID    string            `json:"sessionId"`
	ConnectionID string            `json:"connectionId"`
	Protocol     string            `json:"protocol"`
	Host         string            `json:"host"`
	Port         int               `json:"port"`
	Username     string            `json:"username"`
	Fields       map[string]string `json:"fields"`
}

// request — a parsed and validated connection request.
type request struct {
	sessionID string
	target    proxy.Target
}

var errNoSessionID = errors.New("session: в session.connect нет sessionId")

// parseConnect parses the parameters and assembles the connection target.
//
// The password is extracted as []byte and right here stops existing as a
// string as far as that is possible: a string from JSON cannot be zeroed
// out, and that limitation should be named out loud, not pretended away.
func parseConnect(raw json.RawMessage) (request, error) {
	var p connectParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return request{}, fmt.Errorf("session: разбор session.connect: %w", err)
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return request{}, errNoSessionID
	}
	host := strings.TrimSpace(p.Host)
	if host == "" {
		return request{}, errors.New("session: в session.connect нет host")
	}
	port := p.Port
	if port == 0 {
		port = defaultPort
	}
	if port < 1 || port > 65535 {
		return request{}, fmt.Errorf("session: недопустимый порт %d", port)
	}

	username := strings.TrimSpace(p.Fields["username"])
	if username == "" {
		// The host puts the connection login in a separate field; our form
		// field takes priority, but it must not be left empty.
		username = strings.TrimSpace(p.Username)
	}
	if username == "" {
		return request{}, errors.New("session: не задано имя пользователя")
	}

	return request{
		sessionID: p.SessionID,
		target: proxy.Target{
			Address: net.JoinHostPort(host, strconv.Itoa(port)),
			// VerifyPeer is filled in by the lifecycle: it has the bus to
			// the core and the session ID, while this is parameter parsing
			// only.
			Credentials: credssp.Credentials{
				Domain:   strings.TrimSpace(p.Fields["domain"]),
				Username: username,
				Password: []byte(p.Fields["password"]),
			},
		},
	}, nil
}

// zeroCredentials zeros out the password.
//
// Called on EVERY exit path, including error paths: a secret that survives a
// failed connection is no better than one that survives a successful one.
func zeroCredentials(c *credssp.Credentials) {
	for i := range c.Password {
		c.Password[i] = 0
	}
	c.Password = nil
}
