// DesktopScaleFactor is a PERCENT inside the Display Control channel: ironrdp
// refuses to encode anything outside 100..=500 ("Desktop scale factor is out
// of range"), and the RDPEDDC spec defines only 100/140/180 as desktop scale
// factors. Passing devicePixelRatio straight through (1.0, 1.25, 1.5) is out
// of range on the wire and used to end the session.

import test from 'node:test';
import assert from 'node:assert/strict';
import { scaleFactorPercent, physicalSize } from '../../../ui/desktopScale.js';

const ALLOWED = new Set([100, 140, 180]);

for (const dpr of [0, 0.5, 1, 1.25, 1.35, 1.5, 1.75, 2, 3, 5]) {
  test(`scale factor for dpr ${dpr} is a spec value`, () => {
    const pct = scaleFactorPercent(dpr);
    assert.ok(ALLOWED.has(pct), `${pct} is not one of 100/140/180`);
    assert.ok(pct >= 100 && pct <= 500, 'ironrdp rejects anything outside 100..=500');
  });
}

// The desktop is made of device pixels and the viewer draws one desktop pixel
// per device pixel, so the size must be asked in device pixels: the panel's
// CSS size is 1/dpr of its device size, and asking for the CSS size gives a
// small desktop stretched over a big HiDPI monitor — "everything huge after a
// resize".
test('physicalSize multiplies the CSS panel by dpr', () => {
  assert.deepEqual(physicalSize(1280, 720, 1), { width: 1280, height: 720 });
  assert.deepEqual(physicalSize(1280, 720, 1.5), { width: 1920, height: 1080 });
  assert.deepEqual(physicalSize(1280, 720, 1.25), { width: 1600, height: 900 });
  // Fractional products round; the even/clamp rules are boot.js's clampDesktop.
  assert.deepEqual(physicalSize(333, 222, 1.25), { width: 416, height: 278 });
  assert.deepEqual(physicalSize(0, 0, 1.5), { width: 0, height: 0 }, 'hidden panel stays zero');
  assert.deepEqual(physicalSize(1280, 720, 0), { width: 1280, height: 720 }, 'a broken dpr must not zero the size');
});

test('scale factor grows with dpr, never shrinks', () => {
  assert.equal(scaleFactorPercent(1), 100);
  assert.equal(scaleFactorPercent(1.5), 140); // 150 is nearer 140 than 180
  assert.equal(scaleFactorPercent(2), 180);
  assert.ok(
    scaleFactorPercent(1.25) <= scaleFactorPercent(1.5) &&
      scaleFactorPercent(1.5) <= scaleFactorPercent(2),
    'ordering must be monotone',
  );
});
