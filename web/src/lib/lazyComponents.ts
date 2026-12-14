/**
 * R3-L-21: code-split entry points. xterm (core + WebGL addon, ~390 KB) and the dialogs
 * (~100 KB) used to sit in the main bundle, so even the login screen downloaded and parsed
 * them. They now load on demand, and are prefetched once the user is signed in.
 */

/**
 * Wraps a dynamic import: one request however often it is called, and a failed load (for
 * example a chunk that a server update removed while this page stayed open) can be retried.
 */
export function lazyModule<T>(loader: () => Promise<T>): () => Promise<T> {
  let pending: Promise<T> | null = null;
  return () => {
    if (!pending) {
      pending = loader().catch((err: unknown) => {
        pending = null;
        throw err;
      });
    }
    return pending;
  };
}

export const loadTerminalPane = lazyModule(() =>
  import('./components/TerminalPane.svelte').then((m) => m.default),
);

/** All dialogs in one chunk: they are small, and prefetched together after sign-in. */
export const loadModals = lazyModule(() => import('./components/modals'));

type IdleScheduler = (cb: () => void) => void;

/** Prefetches the split chunks after sign-in: the terminal now, the dialogs when idle. */
export function prefetchAppChunks(
  idle: IdleScheduler = (cb) => {
    const ric = (globalThis as { requestIdleCallback?: (cb: () => void, opts?: { timeout: number }) => void })
      .requestIdleCallback;
    if (typeof ric === 'function') ric(cb, { timeout: 5000 });
    else setTimeout(cb, 1500);
  },
): void {
  void loadTerminalPane().catch(() => {});
  idle(() => {
    void loadModals().catch(() => {});
  });
}
