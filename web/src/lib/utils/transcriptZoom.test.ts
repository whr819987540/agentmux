import { describe, expect, it } from 'vitest';
import { MemoryStorage } from '../testing/memoryStorage';
import {
  TRANSCRIPT_ZOOM_DEFAULT,
  TRANSCRIPT_ZOOM_MAX,
  TRANSCRIPT_ZOOM_MIN,
  TRANSCRIPT_ZOOM_STORAGE_KEY,
  clampTranscriptZoom,
  createWheelZoomAccumulator,
  isZoomResetKeyEvent,
  isZoomWheelEvent,
  loadTranscriptZoom,
  saveTranscriptZoom,
  stepTranscriptZoom,
} from './transcriptZoom';

describe('transcriptZoom helpers', () => {
  it('clamps and snaps zoom values to 10% steps within [60, 200]', () => {
    expect(clampTranscriptZoom(100)).toBe(100);
    expect(clampTranscriptZoom(114)).toBe(110);
    expect(clampTranscriptZoom(116)).toBe(120);
    expect(clampTranscriptZoom(10)).toBe(TRANSCRIPT_ZOOM_MIN);
    expect(clampTranscriptZoom(500)).toBe(TRANSCRIPT_ZOOM_MAX);
    expect(clampTranscriptZoom(Number.NaN)).toBe(TRANSCRIPT_ZOOM_DEFAULT);
    expect(clampTranscriptZoom(Number.POSITIVE_INFINITY)).toBe(TRANSCRIPT_ZOOM_DEFAULT);
  });

  it('steps up and down cleanly and stops at bounds', () => {
    expect(stepTranscriptZoom(100, 1)).toBe(110);
    expect(stepTranscriptZoom(100, -1)).toBe(90);
    expect(stepTranscriptZoom(TRANSCRIPT_ZOOM_MAX, 1)).toBe(TRANSCRIPT_ZOOM_MAX);
    expect(stepTranscriptZoom(TRANSCRIPT_ZOOM_MIN, -1)).toBe(TRANSCRIPT_ZOOM_MIN);
  });

  it('persists non-default zoom and removes storage key at 100%', () => {
    const store = new MemoryStorage();
    expect(loadTranscriptZoom(store)).toBe(100);

    saveTranscriptZoom(130, store);
    expect(store.getItem(TRANSCRIPT_ZOOM_STORAGE_KEY)).toBe('130');
    expect(loadTranscriptZoom(store)).toBe(130);

    saveTranscriptZoom(100, store);
    expect(store.getItem(TRANSCRIPT_ZOOM_STORAGE_KEY)).toBeNull();
    expect(loadTranscriptZoom(store)).toBe(100);

    store.setItem(TRANSCRIPT_ZOOM_STORAGE_KEY, 'not-a-number');
    expect(loadTranscriptZoom(store)).toBe(100);

    store.setItem(TRANSCRIPT_ZOOM_STORAGE_KEY, '999');
    expect(loadTranscriptZoom(store)).toBe(TRANSCRIPT_ZOOM_MAX);
  });

  it('identifies Ctrl/Cmd + vertical wheel zoom events and ignores plain or alt wheel', () => {
    expect(isZoomWheelEvent({ ctrlKey: true, metaKey: false, altKey: false, deltaY: -120 })).toBe(true);
    expect(isZoomWheelEvent({ ctrlKey: false, metaKey: true, altKey: false, deltaY: 100 })).toBe(true);
    expect(isZoomWheelEvent({ ctrlKey: false, metaKey: false, altKey: false, deltaY: -120 })).toBe(false);
    expect(isZoomWheelEvent({ ctrlKey: true, metaKey: false, altKey: true, deltaY: -120 })).toBe(false);
    expect(isZoomWheelEvent({ ctrlKey: true, metaKey: false, altKey: false, deltaY: 0 })).toBe(false);
  });

  it('identifies Ctrl+0 / Cmd+0 reset shortcut without shift or alt', () => {
    expect(isZoomResetKeyEvent({ ctrlKey: true, metaKey: false, altKey: false, shiftKey: false, key: '0', code: 'Digit0' })).toBe(true);
    expect(isZoomResetKeyEvent({ ctrlKey: false, metaKey: true, altKey: false, shiftKey: false, key: '0', code: 'Numpad0' })).toBe(true);
    expect(isZoomResetKeyEvent({ ctrlKey: true, metaKey: false, altKey: false, shiftKey: true, key: ')', code: 'Digit0' })).toBe(false);
    expect(isZoomResetKeyEvent({ ctrlKey: true, metaKey: false, altKey: true, shiftKey: false, key: '0', code: 'Digit0' })).toBe(false);
    expect(isZoomResetKeyEvent({ ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, key: '0', code: 'Digit0' })).toBe(false);
  });

  it('normalizes both notched wheel ticks and smooth trackpad pinch deltas', () => {
    const acc = createWheelZoomAccumulator();
    // Standard mouse wheel notches step immediately.
    expect(acc.consume(-120, 1000)).toBe(1);
    expect(acc.consume(100, 1020)).toBe(-1);

    // Smooth trackpad pinch deltas accumulate until reaching threshold (32).
    expect(acc.consume(-10, 2000)).toBe(0);
    expect(acc.consume(-12, 2020)).toBe(0);
    expect(acc.consume(-12, 2040)).toBe(1);

    // Direction reversal clears accumulated remainder.
    expect(acc.consume(-20, 2100)).toBe(0);
    expect(acc.consume(20, 2120)).toBe(0);
    expect(acc.consume(15, 2140)).toBe(-1);

    // Idle gap resets stale accumulation.
    expect(acc.consume(-25, 3000)).toBe(0);
    expect(acc.consume(-10, 3500)).toBe(0);
  });
});
