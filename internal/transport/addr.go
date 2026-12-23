package transport

import "fmt"

// Addr is a synthetic address for the channel pipe.
//
// A channel has neither an IP nor a port: the other end is built and held by
// the host, and the plugin inside an AppContainer has no network rights at
// all. But net.Conn must return addresses and crypto/tls asks for them, so an
// honest answer is needed instead of nil — which would hand the caller a panic.
//
// The network is named xqs-channel rather than faking tcp: an address that
// looks real would mislead both in logs and in the debugger.
type Addr struct {
	Purpose   string
	ChannelID uint32
}

func (a Addr) Network() string { return "xqs-channel" }

func (a Addr) String() string {
	if a.Purpose == "" {
		return fmt.Sprintf("channel/%d", a.ChannelID)
	}
	return fmt.Sprintf("%s/%d", a.Purpose, a.ChannelID)
}
