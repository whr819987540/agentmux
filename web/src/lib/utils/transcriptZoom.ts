/**
 * Zoom controller for the read-only ghost session transcript pane.
 * Affects only the rendered transcript content (never the terminal font size
 * or the surrounding AgentMux chrome).
 */

export const TRANSCRIPT_ZOOM_STORAGE_KEY = 'agentmux:transcript-zoom';
export const TRANSCRIPT_ZOOM_MIN = 60;
export const TRANSCRIPT_ZOOM_MAX = 200;
export const TRANSCRIPT_ZOOM_STEP = 10;
export const TRANSCRIPT_ZOOM_DEFAULT = 100;

export interface WheelZoomEventLike {
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  deltaY: number;
}

export interface ResetZoomKeyEventLike {
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
  key: string;
  code?: string;
}

/** Clamps a transcript zoom percentage to [60, 200] rounded to 10% steps. */
export function clampTranscriptZoom(percent: number): number {
  if (!Number.isFinite(percent)) return TRANSCRIPT_ZOOM_DEFAULT;
  const snapped = Math.round(percent / TRANSCRIPT_ZOOM_STEP) * TRANSCRIPT_ZOOM_STEP;
  return Math.min(TRANSCRIPT_ZOOM_MAX, Math.max(TRANSCRIPT_ZOOM_MIN, snapped));
}

/** Steps zoom in (+1) or out (-1) by one 10% increment, clamped to bounds. */
export function stepTranscriptZoom(current: number, direction: -1 | 1): number {
  return clampTranscriptZoom(clampTranscriptZoom(current) + direction * TRANSCRIPT_ZOOM_STEP);
}

function defaultStorage(): Storage | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

/** Loads the remembered transcript zoom percentage from localStorage. */
export function loadTranscriptZoom(
  storage: Pick<Storage, 'getItem'> | null = defaultStorage(),
): number {
  if (!storage) return TRANSCRIPT_ZOOM_DEFAULT;
  try {
    const raw = storage.getItem(TRANSCRIPT_ZOOM_STORAGE_KEY);
    if (raw === null || raw.trim() === '') return TRANSCRIPT_ZOOM_DEFAULT;
    const parsed = Number(raw);
    if (!Number.isFinite(parsed)) return TRANSCRIPT_ZOOM_DEFAULT;
    return clampTranscriptZoom(parsed);
  } catch {
    return TRANSCRIPT_ZOOM_DEFAULT;
  }
}

/** Persists the transcript zoom percentage (clearing the key at default 100%). */
export function saveTranscriptZoom(
  percent: number,
  storage: Pick<Storage, 'setItem' | 'removeItem'> | null = defaultStorage(),
): void {
  if (!storage) return;
  const clamped = clampTranscriptZoom(percent);
  try {
    if (clamped === TRANSCRIPT_ZOOM_DEFAULT) {
      storage.removeItem(TRANSCRIPT_ZOOM_STORAGE_KEY);
    } else {
      storage.setItem(TRANSCRIPT_ZOOM_STORAGE_KEY, String(clamped));
    }
  } catch {
    // Ignore storage quota or private-mode errors.
  }
}

/** Whether a wheel event carries the zoom modifier (Ctrl/Cmd + vertical wheel). */
export function isZoomWheelEvent(ev: WheelZoomEventLike): boolean {
  return (ev.ctrlKey || ev.metaKey) && !ev.altKey && ev.deltaY !== 0;
}

/** Whether a keydown event is Ctrl+0 / Cmd+0 (reset transcript zoom to 100%). */
export function isZoomResetKeyEvent(ev: ResetZoomKeyEventLike): boolean {
  if (!(ev.ctrlKey || ev.metaKey) || ev.altKey || ev.shiftKey) return false;
  return ev.key === '0' || ev.code === 'Digit0' || ev.code === 'Numpad0';
}

export interface WheelZoomAccumulator {
  /** Consumes a wheel deltaY (< 0 zooms in -> +1, > 0 zooms out -> -1). */
  consume(deltaY: number, nowMs?: number): -1 | 0 | 1;
  reset(): void;
}

/**
 * Normalizes both notched mouse wheels (|deltaY| >= 40 -> immediate 1 step per notch)
 * and smooth trackpad pinch/scroll gestures (accumulates small deltas until threshold).
 */
export function createWheelZoomAccumulator(opts?: {
  notchThreshold?: number;
  smoothThreshold?: number;
  idleResetMs?: number;
}): WheelZoomAccumulator {
  const notchThreshold = opts?.notchThreshold ?? 40;
  const smoothThreshold = opts?.smoothThreshold ?? 32;
  const idleResetMs = opts?.idleResetMs ?? 200;

  let acc = 0;
  let lastTs = 0;

  return {
    consume(deltaY: number, nowMs: number = Date.now()): -1 | 0 | 1 {
      if (!Number.isFinite(deltaY) || deltaY === 0) return 0;

      if (Math.abs(deltaY) >= notchThreshold) {
        acc = 0;
        lastTs = nowMs;
        return deltaY < 0 ? 1 : -1;
      }

      if (lastTs > 0 && nowMs - lastTs > idleResetMs) {
        acc = 0;
      }
      // Reset immediately when gesture reverses direction.
      if ((acc > 0 && deltaY < 0) || (acc < 0 && deltaY > 0)) {
        acc = 0;
      }
      lastTs = nowMs;
      acc += deltaY;

      if (Math.abs(acc) < smoothThreshold) return 0;
      const step: -1 | 1 = acc < 0 ? 1 : -1;
      acc = 0;
      return step;
    },
    reset(): void {
      acc = 0;
      lastTs = 0;
    },
  };
}
