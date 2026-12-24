// ui/boot.js — mounts ironrdp-web in the embed iframe (embedEntry:
// ui/rdp.html).
//
// Vendored client: @devolutions/iron-remote-desktop-rdp 0.7.0,
// see ui/vendor/ironrdp/VERSION.
//
// This page's role in the threat model: it is UNTRUSTED. The password
// never reaches it and cannot reach it — NLA is performed entirely by the
// plugin, and the browser attaches to an already-authenticated stream.
// All that is here is the tunnel address and placeholder credentials.
//
// Work goes through the standard <iron-remote-desktop> web component, not
// the low-level SessionBuilder. This is not a matter of style: the
// component carries all the input plumbing — mouse, wheel, keyboard with
// scan codes, sticky modifiers, key release on focus loss. A hand-built
// page did show the picture but had no input at all, and the scan-code
// table would have had to be rewritten next to an existing one.

import { init, Backend, displayControl, enableCredssp } from './vendor/ironrdp/iron-remote-desktop-rdp.js';
// Imported for its side effect: the module registers <iron-remote-desktop>.
import './vendor/ironrdp/iron-remote-desktop.js';
import { physicalSize, scaleFactorPercent } from './desktopScale.js';

const statusEl = document.getElementById('status');
const mountEl = document.getElementById('session');

function setStatus(text, isError) {
  if (!statusEl) return;
  statusEl.textContent = text;
  statusEl.classList.toggle('error', Boolean(isError));
  statusEl.style.display = text ? 'flex' : 'none';
}

/**
 * tunnelUrl is derived from the page's own address.
 *
 * The host loads the iframe BY uiUrl, and uiUrl and tunnelUrl are minted
 * together from a single token and share the /embed/s/<token>/ prefix. So
 * the tunnel address is already in window.location, and no separate
 * hand-off is needed (the "how does the iframe learn tunnelUrl" step is
 * not described explicitly in the core documentation).
 *
 * The tunnel name is "main": the only one we register. RDP virtual
 * channels are multiplexed inside the protocol itself, so a second
 * tunnel is not needed.
 */
function tunnelUrlFromLocation() {
  const marker = '/embed/s/';
  const path = window.location.pathname;
  const at = path.indexOf(marker);
  if (at < 0) {
    throw new Error(`страница загружена не из embed-брокера: ${path}`);
  }
  const rest = path.slice(at + marker.length);
  const token = rest.split('/')[0];
  if (!token) {
    throw new Error(`в адресе страницы нет токена: ${path}`);
  }
  const scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${scheme}//${window.location.host}${marker}${token}/tunnel/main`;
}

// The panel size the host reported last, and the component's live control
// surface.
//
// The message listener is installed BEFORE connecting on purpose: the host
// sends embed.viewport right after mounting the panel, i.e. before the
// session comes up. Having missed that message, we would have asked the
// server for the default size, and the first thing the user would see
// would be a desktop of the wrong resolution, stretched over the panel.
let viewport = null;
let userInteraction = null;

// currentViewport measures our own window first: it is the only size that
// updates on every panel change, while the host's embed.viewport arrives
// when the host notices — and the value it carries goes stale the moment it
// is stored. The host's numbers are used only when the window reports
// nothing, which is what a hidden panel looks like from inside.
//
// The size goes out in DEVICE pixels. The desktop is a grid of real pixels
// and the canvas fills the panel at one desktop pixel per device pixel
// (fit mode divides the CSS box by exactly dpr, see scaleMode below);
// window.innerWidth is CSS px, so asking for the CSS size asked for a
// smaller desktop than the panel has pixels — the picture then filled the
// panel by growing, and everything looked huge on a scaled display.
function currentViewport() {
  const cssWidth = window.innerWidth || (viewport && viewport.widthPx) || 0;
  const cssHeight = window.innerHeight || (viewport && viewport.heightPx) || 0;
  const dpr = window.devicePixelRatio || (viewport && viewport.devicePixelRatio) || 1;
  const size = physicalSize(cssWidth, cssHeight, dpr);
  return { width: clampDesktop(size.width), height: clampDesktop(size.height), scale: dpr };
}

/**
 * clampDesktop brings the size to one that RDP agrees to call a
 * resolution.
 *
 * Evenness is required, and the lower bound exists because a narrow panel
 * (collapsed tab, dragged splitter) would otherwise turn into a request
 * like 40x10 — the server answers such a request with a refusal, and
 * instead of a picture the user would get a torn session.
 */
function clampDesktop(value) {
  const v = Math.floor(Number(value) || 0);
  const bounded = Math.min(Math.max(v, 200), 4096);
  return bounded - (bounded % 2);
}

// The host talks to the page through postMessage. Exactly three messages
// are documented; everything else is ignored silently, not "handled just
// in case".
window.addEventListener('message', (event) => {
  const data = event.data;
  if (!data || data.source !== 'xquakshell-host') return;

  switch (data.type) {
    case 'embed.viewport':
      viewport = data;
      applyViewport();
      break;
    case 'embed.suspend':
      // Do NOT tear down the WebSocket: this is a direct requirement of
      // the core documentation. Only rendering is suspended — the
      // connection stays alive.
      if (userInteraction) userInteraction.setVisibility(false);
      break;
    case 'embed.resume':
      if (userInteraction) userInteraction.setVisibility(true);
      break;
    default:
      break;
  }
});

// The last size we asked for. Both the host's embed.viewport and our own
// observer can report the same state twice (a message and an observer event
// arrive for one drag), and a duplicate Monitor Layout for a server that
// already sits at that size is traffic for nothing.
let lastAppliedSize = '';

function applyViewport() {
  if (!userInteraction) return;
  const { width, height, scale } = currentViewport();
  // devicePixelRatio never goes to the protocol as-is: DesktopScaleFactor is
  // a percent, and ironrdp ends the session over an out-of-range one. The
  // mapping to the spec values (100/140/180) lives in desktopScale.js.
  const factor = scaleFactorPercent(scale);
  const key = `${width}x${height}@${factor}`;
  if (key === lastAppliedSize) return;
  lastAppliedSize = key;
  try {
    userInteraction.resize(width, height, factor);
  } catch (e) {
    // The server may not support Display Control. That is no reason to
    // drop the session: the resolution simply stays the one we connected
    // with, and the component centers the picture (flexcenter). Undo the
    // dedup key as well, so a later retry of the same size is not swallowed.
    lastAppliedSize = '';
    console.warn('resize отклонён сервером:', e);
  }
}

// watchOwnViewport keeps the page in step with the panel by itself: an
// embed.viewport message only arrives when the host gets around to measuring,
// while ResizeObserver fires for every change of our box — a window resize,
// fullscreen toggled off, a drag to a bigger monitor. The size of the picture
// is not its own input (html and body are locked to 100% and overflow is
// hidden), so a desktop resize never loops back into another observer event.
function watchOwnViewport() {
  new ResizeObserver(() => applyViewport()).observe(document.documentElement);
  watchResolutionChanges();
}

// Display mode as a number the component understands (its ScreenScale:
// Fit = 1, Full = 2, Real = 3 — Full stretches and is never wanted).
function scaleMode() {
  return (window.devicePixelRatio || 1) > 1 ? 1 : 3;
}

// The mode is chosen at creation from the current ratio; dragging the window
// to a monitor with another ratio changes the ratio without changing the
// element, so the mode has to follow — the component re-lays the canvas out
// from scaleObservable.
function syncScaleMode() {
  if (userInteraction) userInteraction.setScale(scaleMode());
}

// Dragging to a monitor with different scaling changes devicePixelRatio while
// the panel's pixel size may not change at all — and the desktop wants to
// match the ratio, not just the box. matchMedia resolves one exact ratio, so
// after it fires we subscribe again for the next one.
function watchResolutionChanges() {
  const query = window.matchMedia(`(resolution: ${window.devicePixelRatio}dppx)`);
  query.addEventListener('change', () => {
    syncScaleMode();
    applyViewport();
    watchResolutionChanges();
  }, { once: true });
}

// Start observing immediately: applyViewport has nothing to resize until the
// session is up, but the observer must already be watching when the panel
// starts moving.
watchOwnViewport();

async function main() {
  await init('info');

  const tunnelUrl = tunnelUrlFromLocation();

  // The element is created here rather than sitting in the markup. Static
  // imports run before the module body, so an element from the markup
  // comes up and broadcasts ready before we can subscribe — the
  // subscription never fired at all, and the page hung on
  // "Connecting…" forever.
  const sessionEl = document.createElement('iron-remote-desktop');
  // The display mode depends on the display's own scaling:
  //
  //   dpr = 1   — "real": desktop px land on device px one for one, and if
  //               the server refused to change the resolution the old
  //               picture stays whole and centered rather than stretched.
  //   dpr > 1   — "fit": the desktop was requested in device pixels and the
  //               canvas is CSS-scaled by exactly 1/dpr — that is still one
  //               desktop pixel per device pixel, just not written at CSS
  //               dimensions. "real" on a scaled display draws CSS-sized
  //               pixels over the panel, i.e. physically 1.5x too big at
  //               150%, which is the stretched picture the rdp.html comment
  //               warns about; the component itself knows no dpr at all.
  //
  // flexcenter centers the picture in both modes. A move to a monitor with
  // another ratio switches the mode live; see syncScaleMode.
  sessionEl.setAttribute('scale', scaleMode());
  sessionEl.setAttribute('flexcenter', '');
  const ready = new Promise((resolve) => {
    sessionEl.addEventListener('ready', (event) => resolve(event.detail.irgUserInteraction), { once: true });
  });
  mountEl.appendChild(sessionEl);

  // Assigning module starts the component's initialization and leads to
  // ready.
  sessionEl.module = Backend;
  userInteraction = await ready;

  setStatus('Authenticating…');

  const { width, height } = currentViewport();
  const config = userInteraction
    .configBuilder()
    // The plugin ignores both the address and the token from the
    // RDCleanPath request: it takes the address from
    // session.connect.fields, and authorization was already done by the
    // core token in the tunnel URL itself. The values here are
    // placeholders, and this is not sloppiness: whatever the untrusted
    // page writes cannot be trusted.
    .withDestination('0.0.0.0:3389')
    .withProxyAddress(tunnelUrl)
    .withAuthToken('unused')
    // This page has no credentials and never will. The fields are
    // mandatory but get into neither NLA nor the logon: NLA is completed
    // by the plugin, and logon happens with delegated TSCredentials.
    .withUsername('-')
    .withPassword('-')
    // The resolution is requested to match the panel size: fitting the
    // picture with scaling is not the same as showing it as is.
    .withDesktopSize({ width, height })
    // Display Control is the static channel the desktop is resized over.
    // It is OFF by default in the vendored wasm (use_display_control: false),
    // and with it off userInteraction.resize() never reaches the server at
    // all — the wasm even carries the warning "Display Control Virtual
    // Channel is not available" for that case. This is what makes the
    // session follow the panel; the proxy relays the channel untouched, the
    // plugin does not have to know about it.
    .withExtension(displayControl(true))
    // Cutoff point: the browser does not request NLA. Dropping this flag
    // breaks the whole scheme; see internal/proxy/mcs.go for why.
    .withExtension(enableCredssp(false))
    .build();

  userInteraction.onWarningCallback((text) => console.warn('ironrdp:', text));

  const session = await userInteraction.connect(config);
  setStatus('');

  // The component does not enable visibility itself — the host does.
  //
  // Not cosmetics: the hidden state puts pointer-events: none on the
  // wrapper, i.e. the mouse never reaches the canvas at all. Verified on
  // the test stand: the hidden class is removed by exactly this call.
  userInteraction.setVisibility(true);

  // Focus — otherwise the keyboard stays silent until the first click on
  // the panel. A user who opened the tab and started typing is entitled
  // to expect that the typing goes through.
  focusSession(sessionEl);

  applyViewport();

  // run() is the active phase: it is where frames are decoded and reach
  // the canvas. Without it the connection completes successfully, the
  // server sends updates, and the screen stays black — connect() brings
  // the session up but does not drive it.
  //
  // We wait here: a return means the session has ended, and the user
  // needs to be told why.
  const termination = await session.run();
  setStatus(`Session ended: ${termination.reason()}`);
}

// focusSession gives the component focus and takes it back after tab
// switches: a session that lost focus stops accepting the keyboard while
// still looking usable.
function focusSession(el) {
  el.focus();
  window.addEventListener('focus', () => el.focus());
  el.addEventListener('mousedown', () => el.focus());
}

main().catch((e) => {
  // IronError carries backtrace() with the real cause, kind() and, for
  // RDCleanPath, details. Showing them matters more than hiding them:
  // without them the user sees an empty screen and nothing else.
  //
  // backtrace() comes first here and is mandatory. String(e) on an
  // IronError gives "[object Object]" — that is exactly what was shown
  // when the client rejected the proxy's response, and the cause
  // ("client advertised SSL, but server selected HYBRID") took a
  // separate test stand to uncover.
  console.error(e);
  setStatus(describeError(e), true);
});

function describeError(e) {
  const parts = [];
  try {
    if (e && typeof e.backtrace === 'function') parts.push(e.backtrace());
  } catch (_) {
    // Not an IronError — take what there is, further below.
  }
  try {
    if (e && typeof e.kind === 'function') parts.push(`kind=${e.kind()}`);
  } catch (_) {
    // Same here.
  }
  if (parts.length === 0) {
    parts.push(e && e.message ? e.message : String(e));
  }
  return parts.join(' | ');
}
