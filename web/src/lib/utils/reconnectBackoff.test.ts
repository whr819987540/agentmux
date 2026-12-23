import { afterEach, describe, expect, it, vi } from 'vitest';
import { AUTH_REQUEST_TIMEOUT_MS, RequestTimeoutError, checkSession, createSession } from '../api';
import { isBrowserOffline, reconnectDelayMs } from './reconnectBackoff';

describe('R3-L-18: reconnectDelayMs', () => {
  it('doubles from 1 s and caps at 30 s by default', () => {
    const delays = Array.from({ length: 8 }, (_, i) => reconnectDelayMs(i, {}, () => 0));
    expect(delays).toEqual([1000, 2000, 4000, 8000, 16_000, 30_000, 30_000, 30_000]);
  });

  it('jitter only shortens the delay, by at most the jitter fraction', () => {
    expect(reconnectDelayMs(10, { maxMs: 30_000 }, () => 0.999_999)).toBe(24_000);
    expect(reconnectDelayMs(0, { jitter: 0.5 }, () => 1)).toBe(500);
    for (let i = 0; i < 50; i += 1) {
      const d = reconnectDelayMs(i % 8);
      expect(d).toBeGreaterThanOrEqual(800);
      expect(d).toBeLessThanOrEqual(30_000);
    }
  });

  it('survives huge attempt counts', () => {
    expect(reconnectDelayMs(10_000, {}, () => 0)).toBe(30_000);
  });
});

describe('R3-L-18: isBrowserOffline', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('is true only when the browser says it is offline', () => {
    vi.stubGlobal('location', { hostname: 'mux.example.com' });
    vi.stubGlobal('navigator', { onLine: false });
    expect(isBrowserOffline()).toBe(true);
    vi.stubGlobal('navigator', { onLine: true });
    expect(isBrowserOffline()).toBe(false);
    vi.stubGlobal('navigator', {});
    expect(isBrowserOffline()).toBe(false);
  });

  it('R4-webstore-10: does not count for a server on this machine', () => {
    vi.stubGlobal('navigator', { onLine: false });
    for (const hostname of ['localhost', 'mux.localhost', '127.0.0.1', '127.8.0.1', '[::1]']) {
      vi.stubGlobal('location', { hostname });
      expect(isBrowserOffline(), hostname).toBe(false);
    }
    for (const hostname of ['192.168.1.7', 'localhost.example.com', '127.0.0.1.example.com', '']) {
      vi.stubGlobal('location', { hostname });
      expect(isBrowserOffline(), hostname).toBe(true);
    }
  });
});

describe('R3-L-05: auth requests time out instead of hanging', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  function hangingFetch() {
    const signals: AbortSignal[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(
        (_input: string, init?: RequestInit) =>
          new Promise<Response>((_resolve, reject) => {
            const signal = init?.signal;
            if (signal) {
              signals.push(signal);
              signal.addEventListener('abort', () =>
                reject(new DOMException('The operation was aborted.', 'AbortError')),
              );
            }
          }),
      ),
    );
    return signals;
  }

  it('checkSession rejects with RequestTimeoutError after AUTH_REQUEST_TIMEOUT_MS', async () => {
    vi.useFakeTimers();
    const signals = hangingFetch();
    const pending = checkSession();
    const outcome = pending.then(
      () => 'resolved',
      (err: unknown) => err,
    );
    await vi.advanceTimersByTimeAsync(AUTH_REQUEST_TIMEOUT_MS - 1);
    expect(signals[0]?.aborted).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    const err = await outcome;
    expect(err).toBeInstanceOf(RequestTimeoutError);
    expect((err as Error).message).toContain('超时');
  });

  it('createSession times out the same way', async () => {
    vi.useFakeTimers();
    hangingFetch();
    const outcome = createSession('tok').then(
      () => 'resolved',
      (err: unknown) => err,
    );
    await vi.advanceTimersByTimeAsync(AUTH_REQUEST_TIMEOUT_MS);
    expect(await outcome).toBeInstanceOf(RequestTimeoutError);
  });

  it('a prompt answer is not affected and leaves no timer behind', async () => {
    vi.useFakeTimers();
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ authenticated: true }), { status: 200 })),
    );
    await expect(checkSession()).resolves.toBe(true);
    expect(vi.getTimerCount()).toBe(0);
  });
});
