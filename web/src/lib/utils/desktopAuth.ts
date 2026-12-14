/**
 * R3-L-03 (Web): the desktop client's token hand-over, seen from the page.
 *
 * The desktop init script (PR #81) defines `window.__agentmuxTakeDesktopToken` on every
 * document load unless sessionStorage holds `agentmux:desktop-token-handover = suppressed`
 * (the flag lives as long as the main webview).
 * - Signing out sets the flag, so the reload after it does not sign straight back in.
 * - Signing in by hand clears it, so later reloads hand the token over again.
 * - A 401 in the middle of a session (cookie expired or revoked) reloads the page once in the
 *   desktop client: the init script hands the token over again and the gate signs in by
 *   itself. A second 401 soon after stays on the token form (no reload loop).
 */

export const DESKTOP_TOKEN_HANDOVER_KEY = 'agentmux:desktop-token-handover';
/** When the last automatic re-sign-in reload happened (ms since epoch). */
export const DESKTOP_REAUTH_RELOAD_KEY = 'agentmux:desktop-reauth-reload-at';
/** A 401 within this long after an automatic reload is "the same 401 again". */
export const DESKTOP_REAUTH_RELOAD_WINDOW_MS = 10 * 60_000;

/** Indirection so tests can observe reloads (jsdom's location.reload cannot be spied on). */
export const pageActions = {
  reload: (): void => {
    window.location.reload();
  },
};

function storage(): Storage | null {
  try {
    return typeof sessionStorage !== 'undefined' ? sessionStorage : null;
  } catch {
    return null;
  }
}

export function isDesktopClient(): boolean {
  return typeof window !== 'undefined' && Boolean((window as unknown as { __TAURI__?: unknown }).__TAURI__);
}

/** After signing out: the next document load must not hand the desktop token over. */
export function suppressDesktopTokenHandover(): void {
  try {
    storage()?.setItem(DESKTOP_TOKEN_HANDOVER_KEY, 'suppressed');
  } catch {
    // ignore
  }
}

/** After signing in by hand: hand the desktop token over again on later loads. */
export function allowDesktopTokenHandover(): void {
  try {
    storage()?.removeItem(DESKTOP_TOKEN_HANDOVER_KEY);
  } catch {
    // ignore
  }
}

export function isDesktopTokenHandoverSuppressed(): boolean {
  try {
    return storage()?.getItem(DESKTOP_TOKEN_HANDOVER_KEY) === 'suppressed';
  } catch {
    return false;
  }
}

/**
 * On a 401 in the middle of a session: in the desktop client (and unless the user signed out),
 * reload once so the init script hands the token over again. Returns true when the page is
 * reloading; false means "show the token form" (plain browser, signed out, storage
 * unavailable, or the same 401 again shortly after an automatic reload).
 */
export function reloadForDesktopReauth(now = Date.now()): boolean {
  if (!isDesktopClient() || isDesktopTokenHandoverSuppressed()) return false;
  const store = storage();
  if (!store) return false;
  try {
    const last = Number(store.getItem(DESKTOP_REAUTH_RELOAD_KEY) || 0);
    if (last > 0 && now - last < DESKTOP_REAUTH_RELOAD_WINDOW_MS) return false;
    store.setItem(DESKTOP_REAUTH_RELOAD_KEY, String(now));
  } catch {
    return false;
  }
  pageActions.reload();
  return true;
}
