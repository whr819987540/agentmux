/**
 * R3-L-18: reconnect pacing shared by the SSE stream, the terminal WebSocket and the startup
 * session check. A fixed 3 s retry (SSE) or an endless 8 s cap (terminal) cost ~1,200 SSE
 * reconnects + session probes and ~450 WebSocket handshakes per hour of outage.
 */
export interface BackoffOptions {
  /** First delay (attempt 0). */
  baseMs?: number;
  /** Upper bound before jitter. */
  maxMs?: number;
  /** Fraction of the delay that is randomized away, so clients do not retry in lockstep. */
  jitter?: number;
}

export const DEFAULT_RECONNECT_BASE_MS = 1000;
export const DEFAULT_RECONNECT_MAX_MS = 30_000;

/**
 * Delay before reconnect attempt `attempt` (0-based): base · 2^attempt capped at `maxMs`, then
 * reduced by up to `jitter` of itself ("equal jitter"), so it never exceeds the cap.
 */
export function reconnectDelayMs(
  attempt: number,
  opts: BackoffOptions = {},
  random: () => number = Math.random,
): number {
  const base = opts.baseMs ?? DEFAULT_RECONNECT_BASE_MS;
  const max = opts.maxMs ?? DEFAULT_RECONNECT_MAX_MS;
  const jitter = Math.min(1, Math.max(0, opts.jitter ?? 0.2));
  const exp = Math.min(30, Math.max(0, Math.floor(attempt)));
  const raw = Math.min(max, base * 2 ** exp);
  return Math.round(raw * (1 - jitter * random()));
}

const LOOPBACK_HOST = /^(?:(?:.+\.)?localhost|127(?:\.\d{1,3}){3}|\[::1\])$/i;

/**
 * Whether the browser is sure it has no network (navigator.onLine === false), so a retry can
 * only fail. R4-webstore-10: a server on this machine stays reachable without a network.
 */
export function isBrowserOffline(): boolean {
  if (typeof navigator === 'undefined' || navigator.onLine !== false) return false;
  return !(typeof location !== 'undefined' && LOOPBACK_HOST.test(location.hostname ?? ''));
}

/** Whether the page is hidden (background tab, minimized window). */
export function isPageHidden(): boolean {
  return typeof document !== 'undefined' && document.hidden === true;
}
