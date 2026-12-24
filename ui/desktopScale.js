// ui/desktopScale.js — the one piece of boot.js that can be unit-tested
// outside a browser, so it lives on its own. Pure: no DOM, no imports.

// The Display Control channel carries the desktop scale factor as a PERCENT,
// and ironrdp refuses to encode a value outside 100..=500 ("Desktop scale
// factor is out of range" — the session ends over it). RDPEDDC (MS-RDPBCGR
// 2.2.2.2.3.1) defines exactly three desktop scale factors: 100, 140 and 180;
// a server advertises which of them it supports, so anything else is a value
// the server was never asked to honour.
//
// devicePixelRatio is a ratio (1.0, 1.25, 1.5) — handing it to the protocol
// straight is what produced the out-of-range error. Map it to the nearest
// spec value; an exact tie (a 160% ratio sits midway between 140 and 180)
// goes to the smaller, so the choice is deterministic.
const FACTORS = [100, 140, 180];

// The desktop is measured in device pixels, and the viewer maps one desktop
// pixel to one device pixel (fit mode scales the canvas by exactly 1/dpr, so
// the two agree). window.innerWidth is CSS px — on a 150% display that is 2/3
// of the device px. Requesting the CSS size asks for a small desktop and the
// picture then fills the big physical panel by growing, which is what makes
// everything look huge after a resize.
export function physicalSize(cssWidth, cssHeight, devicePixelRatio) {
  const dpr = Number(devicePixelRatio) || 1;
  return {
    width: Math.round((Number(cssWidth) || 0) * dpr),
    height: Math.round((Number(cssHeight) || 0) * dpr),
  };
}

export function scaleFactorPercent(devicePixelRatio) {
  const dpr = Number(devicePixelRatio) || 1;
  let best = FACTORS[0];
  let bestGap = Math.abs(dpr * 100 - best);
  for (const factor of FACTORS.slice(1)) {
    const gap = Math.abs(dpr * 100 - factor);
    // Strictly less, not less-or-equal: walking the factors low to high, the
    // first one wins a tie — the smaller scale.
    if (gap < bestGap) {
      best = factor;
      bestGap = gap;
    }
  }
  return best;
}
