import { describe, expect, it } from 'vitest';
import { computeMenuPosition, pointAnchor } from './floatingMenu';

describe('R3-L-09: tree menu placement', () => {
  const VW = 1200;
  const VH = 800;

  it('opens below the anchor, right edges aligned, as before', () => {
    const pos = computeMenuPosition({ left: 260, right: 280, top: 100, bottom: 120 }, 220, 300, VW, VH);
    expect(pos).toEqual({ left: 60, top: 122, above: false });
  });

  it('aligns on the left edge when the right-aligned menu would leave the window', () => {
    const pos = computeMenuPosition({ left: 40, right: 60, top: 100, bottom: 120 }, 220, 300, VW, VH);
    expect(pos.left).toBe(40);
  });

  it('flips above the bottom rows instead of running past the window', () => {
    const pos = computeMenuPosition({ left: 260, right: 280, top: 700, bottom: 720 }, 220, 300, VW, VH);
    expect(pos).toEqual({ left: 60, top: 398, above: true });
  });

  it('is clamped inside the window when it fits neither below nor above', () => {
    const pos = computeMenuPosition(pointAnchor(1199, 300), 220, 600, VW, VH);
    expect(pos.left).toBe(VW - 220 - 6);
    expect(pos.top).toBe(VH - 600 - 6);
    expect(pos.above).toBe(false);
  });
});
