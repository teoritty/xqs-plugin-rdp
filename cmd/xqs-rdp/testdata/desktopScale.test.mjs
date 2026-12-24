// DesktopScaleFactor is a PERCENT inside the Display Control channel: ironrdp
// refuses to encode anything outside 100..=500 ("Desktop scale factor is out
// of range"), and the RDPEDDC spec defines only 100/140/180 as desktop scale
// factors. Passing devicePixelRatio straight through (1.0, 1.25, 1.5) is out
// of range on the wire and used to end the session.

import test from 'node:test';
import assert from 'node:assert/strict';
import { scaleFactorPercent } from '../../../ui/desktopScale.js';

const ALLOWED = new Set([100, 140, 180]);

for (const dpr of [0, 0.5, 1, 1.25, 1.35, 1.5, 1.75, 2, 3, 5]) {
  test(`scale factor for dpr ${dpr} is a spec value`, () => {
    const pct = scaleFactorPercent(dpr);
    assert.ok(ALLOWED.has(pct), `${pct} is not one of 100/140/180`);
    assert.ok(pct >= 100 && pct <= 500, 'ironrdp rejects anything outside 100..=500');
  });
}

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
