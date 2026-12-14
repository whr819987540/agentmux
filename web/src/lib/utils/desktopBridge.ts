/**
 * R3-H-04 (Web): the Windows desktop client keeps its own notification channel (a background
 * SSE stream that raises the system toasts). When that channel is down the user gets no
 * toasts at all, so the Web top bar says so.
 *
 * Contract (desktop PR #74): every webview receives `agentmux://notification-status` with a
 * NotificationStatusSnapshot; `get_notification_status` returns the current one. Only
 * `channel_alert === true` shows the warning: a missing field (older desktop build), a
 * missing `window.__TAURI__` (plain browser) or any other value shows nothing.
 */

import type { DesktopUpdateSnapshot } from './modalsTreeHelpers';

export const NOTIFICATION_STATUS_EVENT = 'agentmux://notification-status';

export interface DesktopChannelStatus {
  /** The desktop client wants the user to know its channel is down. */
  alert: boolean;
  /** `channel_state` as sent (connected, reconnecting, auth_failed, tls_error...). */
  state: string;
  /** Human-readable reason, if any. */
  detail: string;
}

type TauriInvoke = (cmd: string, args?: Record<string, unknown>) => Promise<unknown>;
type TauriListen = (
  event: string,
  cb: (ev: { payload?: unknown }) => void,
) => Promise<() => void>;

interface TauriGlobal {
  core?: { invoke?: TauriInvoke };
  event?: { listen?: TauriListen };
}

function tauriGlobal(): TauriGlobal | null {
  if (typeof window === 'undefined') return null;
  const t = (window as unknown as { __TAURI__?: TauriGlobal }).__TAURI__;
  return t && typeof t === 'object' ? t : null;
}

/** Reads a NotificationStatusSnapshot; null when it carries no channel information. */
export function parseDesktopChannelStatus(payload: unknown): DesktopChannelStatus | null {
  if (!payload || typeof payload !== 'object') return null;
  const p = payload as { channel_alert?: unknown; channel_state?: unknown; channel_detail?: unknown };
  if (!('channel_alert' in p) && !('channel_state' in p)) return null;
  return {
    alert: p.channel_alert === true,
    state: typeof p.channel_state === 'string' ? p.channel_state : '',
    detail: typeof p.channel_detail === 'string' ? p.channel_detail.trim() : '',
  };
}

const CHANNEL_STATE_LABELS: Record<string, string> = {
  unconfigured: '尚未配置服务地址',
  connecting: '正在连接',
  reconnecting: '正在重连',
  auth_failed: '鉴权失败',
  tls_error: '证书校验失败',
  redirected: '地址被重定向',
  error: '连接出错',
};

/** Tooltip for the top-bar warning: the state in words, plus the client's own reason. */
export function describeDesktopChannel(status: DesktopChannelStatus): string {
  const label = CHANNEL_STATE_LABELS[status.state] ?? (status.state || '已断开');
  const base = `桌面客户端的通知通道${label}：会话等待输入或完成时不会弹出系统通知`;
  return status.detail ? `${base}（${status.detail}）` : base;
}

/**
 * Follows the desktop client's channel status. Does nothing (and never calls `onStatus`)
 * outside the desktop client or when the bridge refuses. Returns the unsubscribe function.
 */
export async function subscribeDesktopChannelStatus(
  onStatus: (status: DesktopChannelStatus | null) => void,
): Promise<() => void> {
  const tauri = tauriGlobal();
  if (!tauri) return () => {};
  let unlisten: (() => void) | null = null;
  let stopped = false;
  let gotEvent = false;
  try {
    if (typeof tauri.event?.listen === 'function') {
      unlisten = await tauri.event.listen(NOTIFICATION_STATUS_EVENT, (ev) => {
        if (stopped) return;
        gotEvent = true;
        onStatus(parseDesktopChannelStatus(ev?.payload));
      });
    }
  } catch {
    // listen not permitted (older desktop build): no status
  }
  try {
    if (typeof tauri.core?.invoke === 'function') {
      const initial = await tauri.core.invoke('get_notification_status');
      // An event that arrived meanwhile is newer than this reply.
      if (!stopped && !gotEvent) onStatus(parseDesktopChannelStatus(initial));
    }
  } catch {
    // command missing in older desktop builds
  }
  return () => {
    stopped = true;
    unlisten?.();
  };
}

/** Opens the desktop client's settings window (where the server address and CA live). */
export async function openDesktopSettings(): Promise<boolean> {
  const invoke = tauriGlobal()?.core?.invoke;
  if (typeof invoke !== 'function') return false;
  try {
    await invoke('open_settings_dialog');
    return true;
  } catch {
    return false;
  }
}

/** Emitted by the desktop updater on every phase / progress change (desktop `updater.rs`). */
export const DESKTOP_UPDATE_STATUS_EVENT = 'agentmux://update-status';

/** True inside the desktop client (the Tauri bridge is injected into the page). */
export function hasDesktopBridge(): boolean {
  if (typeof tauriGlobal()?.core?.invoke === 'function') return true;
  if (typeof window === 'undefined') return false;
  const internals = (window as unknown as { __TAURI_INTERNALS__?: { invoke?: unknown } })
    .__TAURI_INTERNALS__;
  return typeof internals?.invoke === 'function';
}

/** Reads a desktop UpdateStatusSnapshot; null when the payload is not one. */
export function parseDesktopUpdateSnapshot(payload: unknown): DesktopUpdateSnapshot | null {
  if (!payload || typeof payload !== 'object') return null;
  const p = payload as Record<string, unknown>;
  if (typeof p.phase !== 'string' && typeof p.update_available !== 'boolean') return null;
  return payload as DesktopUpdateSnapshot;
}

/**
 * Follows the desktop client's own updater (one-click update shows both sides). Does nothing
 * outside the desktop client. Returns the unsubscribe function.
 */
export async function subscribeDesktopUpdateStatus(
  onStatus: (snap: DesktopUpdateSnapshot) => void,
): Promise<() => void> {
  const tauri = tauriGlobal();
  if (!tauri) return () => {};
  let unlisten: (() => void) | null = null;
  let stopped = false;
  let gotEvent = false;
  try {
    if (typeof tauri.event?.listen === 'function') {
      unlisten = await tauri.event.listen(DESKTOP_UPDATE_STATUS_EVENT, (ev) => {
        if (stopped) return;
        const snap = parseDesktopUpdateSnapshot(ev?.payload);
        if (!snap) return;
        gotEvent = true;
        onStatus(snap);
      });
    }
  } catch {
    // listen not permitted: the initial snapshot below still works
  }
  try {
    if (typeof tauri.core?.invoke === 'function') {
      const snap = parseDesktopUpdateSnapshot(await tauri.core.invoke('get_update_status'));
      if (snap && !stopped && !gotEvent) onStatus(snap);
    }
  } catch {
    // command missing in older desktop builds
  }
  return () => {
    stopped = true;
    unlisten?.();
  };
}
