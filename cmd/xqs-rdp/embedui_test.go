package main

import (
	"os"
	"strings"
	"testing"
)

// ui/boot.js is browser code with no harness of its own, and two of its
// requirements are invisible at compile time and silent at runtime when they
// break — the session simply never adapts to the panel. These guards keep
// them from drifting out.

func readBootJS(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../ui/boot.js")
	if err != nil {
		t.Fatalf("read ui/boot.js: %v", err)
	}
	return string(b)
}

// The desktop can only be resized over the Display Control static channel,
// and the vendored wasm keeps it off by default (use_display_control: false
// in the SessionBuilder defaults). Without the displayControl(true) extension
// every resize() call is a silent no-op — the panel resizes, the desktop
// stays where it was. Verified against the pinned bundle: the wasm carries
// the string "Display Control Virtual Channel is not available" precisely
// for this case.
func TestBootJsEnablesDisplayControl(t *testing.T) {
	src := readBootJS(t)
	if !strings.Contains(src, "displayControl") {
		t.Fatal("ui/boot.js never mentions displayControl — resize cannot work without the channel")
	}
	if !strings.Contains(src, "displayControl(true)") {
		t.Fatal("ui/boot.js must pass displayControl(true) at connect time")
	}
	// displayControl lives in the RDP backend bundle, not the web component one.
	importLine := ""
	for _, line := range strings.Split(src, "\n") {
		if strings.Contains(line, "displayControl") && strings.Contains(line, "import") {
			importLine = line
			break
		}
	}
	if importLine == "" || !strings.Contains(importLine, "iron-remote-desktop-rdp.js") {
		t.Fatalf("displayControl must be imported from the RDP backend bundle, got %q", importLine)
	}
}

// The host re-sends embed.viewport when it measures the panel, but the iframe
// is the only party that sees its own box change immediately (fullscreen
// toggle, drag to another monitor, DPI change). Without an observer of its
// own the page only ever resizes when the host bothers to look.
func TestBootJsTracksOwnViewport(t *testing.T) {
	src := readBootJS(t)
	if !strings.Contains(src, "ResizeObserver") {
		t.Fatal("ui/boot.js must observe its own size with a ResizeObserver")
	}
	if !strings.Contains(src, "matchMedia") {
		t.Fatal("ui/boot.js must watch devicePixelRatio changes (drag between monitors leaves the size alone)")
	}
}
