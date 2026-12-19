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
      pending = loader().then(
        (mod) => {
          // R3-L-27: the chunks load again, so a later failure may reload once more.
          clearChunkReloadMark();
          return mod;
        },
        (err: unknown) => {
          pending = null;
          throw err;
        },
      );
    }
    return pending;
  };
}

/**
 * R3-L-27: sessionStorage mark of the automatic reload after a chunk failed to load. When the
 * server binary is replaced behind an open page (outside the in-app update, which reloads by
 * itself), the old page asks for chunk names that no longer exist: one reload fetches the new
 * index.html and its chunks. If the reloaded page fails again, the mark is still there and
 * the error with its manual "refresh" button shows instead of reloading in a loop.
 */
export const CHUNK_RELOAD_MARK_KEY = 'agentmux:chunk-reload';

function sessionStore(): Storage | null {
  try {
    return typeof sessionStorage !== 'undefined' ? sessionStorage : null;
  } catch {
    return null;
  }
}

export function clearChunkReloadMark(): void {
  try {
    sessionStore()?.removeItem(CHUNK_RELOAD_MARK_KEY);
  } catch {
    // ignore
  }
}

/** Whether the server answers right now (a reload during an outage would lose the page). */
async function serverReachable(): Promise<boolean> {
  if (typeof fetch !== 'function') return false;
  try {
    const res = await fetch('./', { cache: 'no-store', credentials: 'same-origin' });
    return res.ok;
  } catch {
    return false;
  }
}

/**
 * Called when a chunk failed to load. Reloads the page (resolving true) unless this tab
 * already reloaded for that reason and the chunks have not loaded since, sessionStorage is
 * unavailable (no way to stop a loop), or the server does not answer (the failure is the
 * network, and a reload would only replace the app with the browser's error page).
 */
export async function reloadOnceAfterChunkError(
  reload: () => void = () => window.location.reload(),
  reachable: () => Promise<boolean> = serverReachable,
): Promise<boolean> {
  const store = sessionStore();
  if (!store) return false;
  try {
    if (store.getItem(CHUNK_RELOAD_MARK_KEY)) return false;
  } catch {
    return false;
  }
  if (!(await reachable())) return false;
  try {
    store.setItem(CHUNK_RELOAD_MARK_KEY, String(Date.now()));
  } catch {
    return false;
  }
  reload();
  return true;
}

export const loadTerminalPane = lazyModule(() =>
  import('./components/TerminalPane.svelte').then((m) => m.default),
);

/** All dialogs in one chunk: they are small, and prefetched together after sign-in. */
export const loadModals = lazyModule(() => import('./components/modals'));

/** Read-only ghost card + transcript Markdown renderer, kept out of the main bundle. */
export const loadGhostCard = lazyModule(() =>
  import('./components/GhostCard.svelte').then((m) => m.default),
);

/** Markdown note editor (reuses the transcript renderer chunk's Markdown code). */
export const loadNotePane = lazyModule(() =>
  import('./components/NotePane.svelte').then((m) => m.default),
);

type IdleScheduler = (cb: () => void) => void;

/** Prefetches the split chunks after sign-in: the terminal now, dialogs & ghost transcript when idle. */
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
    void loadGhostCard().catch(() => {});
  });
}
