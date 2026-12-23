// Command xqs-rdp — the xQuakShell RDP plugin.
//
// This is the composition root: it only wires packages together and contains
// no logic. Everything that can think lives in internal/.
package main

import (
	"errors"
	"log/slog"
	"os"

	"xqs-plugin-rdp/internal/ipc"
	"xqs-plugin-rdp/internal/lifecycle"
	"xqs-plugin-rdp/internal/session"
	"xqs-plugin-rdp/internal/transport"
)

func main() {
	// stdout is taken by the channel bus — any byte outside a frame breaks
	// the protocol and costs us the process. Logs go only to stderr.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))

	if code := run(); code != 0 {
		os.Exit(code)
	}
}

func run() int {
	dispatcher := ipc.NewDispatcher(os.Stdout)

	// The transport calls the host and sends bytes; the session calls the
	// host and opens channels. Both take interfaces, and this is the only
	// place where it becomes visible that one and the same dispatcher stands
	// behind them.
	channels := transport.NewManager(dispatcher)
	dispatcher.OnChannel(channels.OnFrame)

	sessions := session.NewManager(dispatcher, channels)
	sessions.Register(dispatcher)

	manager := lifecycle.NewManager()
	manager.Register(dispatcher)

	served := make(chan error, 1)
	go func() { served <- dispatcher.Serve(os.Stdin) }()

	select {
	case <-manager.Done():
		// Normal termination after shutdown from the core. We close the
		// channels ourselves: the core no longer expects messages from us,
		// but the relay goroutines are waiting for the close.
		slog.Info("xqs-rdp: shutdown requested, exiting")
		channels.CloseAll()
		return 0
	case err := <-served:
		channels.CloseAll()
		return exitCodeFor(err)
	}
}

// exitCodeFor tells apart two ends of the stream that are easy to confuse:
// the core closed stdio (that is the end of work) and we violated the
// protocol (that is a defect, and it must be visible in the exit code, not
// drown in the log).
func exitCodeFor(err error) int {
	switch {
	case err == nil:
		slog.Info("xqs-rdp: host closed stdio, exiting")
		return 0
	case errors.Is(err, ipc.ErrProtocol):
		slog.Error("xqs-rdp: protocol violation on the bus", "err", err.Error())
		return 2
	default:
		slog.Error("xqs-rdp: bus read failed", "err", err.Error())
		return 1
	}
}

// declaredPluginAPI — the Plugin API version the code reports. A test checks
// it against requires.pluginApi in the manifest.
func declaredPluginAPI() string { return lifecycle.APIVersion() }
