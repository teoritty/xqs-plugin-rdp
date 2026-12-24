package main

import (
	"os"
	"os/exec"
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

// The desktop grid is device pixels and the component maps one desktop pixel
// to one CSS pixel — it has no notion of dpr (no devicePixelRatio anywhere in
// the vendored bundle). So the size must be requested in device pixels, and
// on a scaled display the canvas must be CSS-fit by 1/dpr ("real" there draws
// CSS pixels over the panel: a 1.5x picture on a 150% monitor, which is the
// "everything huge after a resize" report).
func TestBootJsSizesTheDesktopInDevicePixels(t *testing.T) {
	src := readBootJS(t)
	if !strings.Contains(src, "physicalSize(") {
		t.Fatal("ui/boot.js must size the desktop as CSS px x dpr (physicalSize)")
	}
	if strings.Contains(src, "setAttribute('scale', 'real')") {
		t.Fatal("ui/boot.js must not pin the display mode to real; on a scaled display that draws the picture at CSS dimensions and grows it by dpr")
	}
	if !strings.Contains(src, "scaleMode()") {
		t.Fatal("ui/boot.js must pick fit/real by devicePixelRatio (scaleMode)")
	}
}

// DesktopScaleFactor is a percent inside the Display Control channel (ironrdp
// refuses to encode outside 100..=500, and the session ends over the failed
// encode). boot.js must map devicePixelRatio through scaleFactorPercent
// instead of handing the ratio to the protocol — that is what killed the
// session on "Desktop scale factor is out of range".
func TestBootJsScalesWithProtocolPercents(t *testing.T) {
	src := readBootJS(t)
	if strings.Contains(src, "resize(width, height, scale)") {
		t.Fatal("ui/boot.js passes devicePixelRatio straight to resize — it is a ratio, the protocol wants a percent")
	}
	if !strings.Contains(src, "scaleFactorPercent") {
		t.Fatal("ui/boot.js must map the ratio through scaleFactorPercent")
	}

	// The mapping itself is pure, so test it directly rather than grep it.
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; the mapping test is skipped")
	}
	out, err := exec.Command(node, "--test", "testdata/desktopScale.test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test testdata/desktopScale.test.mjs: %v\n%s", err, out)
	}
}
