/**
 * One-click update: the Linux server and the desktop client (Windows / Linux) in one go.
 *
 * The two updaters stay separate (the server swaps its own binary through `/api/update/*`, the
 * desktop client downloads its installer through Tauri commands), so the Web UI running inside
 * the desktop client overlaps their downloads and coordinates the final restarts:
 *
 *   1. both sides download and verify SHA-256 in parallel (`applyUpdate` on the server and
 *      `prepare_desktop_update` in the desktop backend, which stages the verified package as
 *      `ready_to_install` without quitting the client);
 *   2. the server restarts first and this page reloads once it is back (meanwhile the Rust
 *      backend keeps the desktop download/staged package alive across the WebView reload);
 *   3. the reloaded page finds the intent saved in step 1 and calls `start_desktop_update`,
 *      which immediately applies the staged package (or promotes an in-flight download to apply
 *      as soon as verification finishes). Older desktop builds without `prepare_desktop_update`
 *      automatically fall back to starting the desktop download in step 3.
 *
 * Coordinating restarts ensures server progress and errors remain visible until the server is
 * confirmed on the target version; a failed server update cancels the intent and discards any
 * staged desktop package so the client never moves ahead alone.
 */
import type { UpdateStatus } from '../types';
import type { DesktopUpdateSnapshot } from './modalsTreeHelpers';

/** What one-click does for one side: update it, leave it (current), or send the user to GitHub. */
export type OneClickPart = 'update' | 'current' | 'manual' | 'unknown';

export interface OneClickPlan {
  server: OneClickPart;
  desktop: OneClickPart;
  serverTarget: string;
  desktopTarget: string;
}

export interface OneClickIntent {
  /** Server version when the one-click update started. */
  serverFrom: string;
  /** Server version the update is installing; the desktop step waits for it. */
  serverTarget: string;
  /** Desktop version to install once the server is on `serverTarget`. */
  desktopTarget: string;
  /** `Date.now()` when saved. */
  createdAt: number;
}

export type OneClickResumeDecision =
  | { kind: 'none' }
  | { kind: 'wait' }
  | { kind: 'desktop'; intent: OneClickIntent }
  | { kind: 'abort'; reason: string };

export const ONE_CLICK_INTENT_STORAGE_KEY = 'agentmux.oneClickUpdate.v1';
/** A server download on a slow link takes minutes; an hour-old intent is a leftover. */
export const ONE_CLICK_INTENT_TTL_MS = 30 * 60 * 1000;

/** `0.8.1`, `v0.8.1` and ` V0.8.1 ` all become `v0.8.1`; empty stays empty. */
export function normalizeVersionTag(raw: string | null | undefined): string {
  const v = (raw ?? '').trim();
  if (!v) return '';
  if (v[0] === 'v' || v[0] === 'V') return `v${v.slice(1)}`;
  return `v${v}`;
}

function serverPart(status: UpdateStatus | null | undefined): OneClickPart {
  if (!status) return 'unknown';
  if (status.update_available && status.latest_version) {
    return status.can_self_update ? 'update' : 'manual';
  }
  return status.state === 'up_to_date' ? 'current' : 'unknown';
}

function desktopPart(snap: DesktopUpdateSnapshot | null | undefined): OneClickPart {
  if (!snap) return 'unknown';
  if (snap.update_available && snap.latest_version) {
    return snap.can_auto_install ? 'update' : 'manual';
  }
  return snap.phase === 'up_to_date' ? 'current' : 'unknown';
}

/** Decides what one-click does on each side from the latest checks. */
export function planOneClickUpdate(
  server: UpdateStatus | null | undefined,
  desktop: DesktopUpdateSnapshot | null | undefined,
): OneClickPlan {
  return {
    server: serverPart(server),
    desktop: desktopPart(desktop),
    serverTarget: normalizeVersionTag(server?.update_available ? server.latest_version : ''),
    desktopTarget: normalizeVersionTag(desktop?.update_available ? desktop.latest_version : ''),
  };
}

/** True when at least one side has an update one-click can install by itself. */
export function oneClickHasWork(plan: OneClickPlan): boolean {
  return plan.server === 'update' || plan.desktop === 'update';
}

/** The toast when one-click has nothing to install, or `''` when it does. */
export function describeOneClickNothingToDo(plan: OneClickPlan): string {
  if (oneClickHasWork(plan)) return '';
  const notes: string[] = [];
  if (plan.server === 'manual') notes.push('服务端需前往 GitHub 手动下载更新');
  if (plan.desktop === 'manual') notes.push('桌面客户端需前往 GitHub 手动下载更新');
  if (notes.length > 0) return `无法自动更新：${notes.join('；')}`;
  if (plan.server === 'unknown' || plan.desktop === 'unknown') {
    const which = [plan.server === 'unknown' ? '服务端' : '', plan.desktop === 'unknown' ? '桌面客户端' : '']
      .filter(Boolean)
      .join('与');
    return `未能获取${which}的最新版本信息，请稍后重试`;
  }
  return '服务端与桌面客户端均已是最新版本';
}

/** The part one-click cannot do by itself, said next to what it does; `''` if none. */
export function describeOneClickManualPart(plan: OneClickPlan): string {
  if (plan.server === 'manual') return '服务端当前环境不支持自动替换，请前往 GitHub 手动更新服务端';
  if (plan.desktop === 'manual') return '桌面客户端无法自动安装，请前往 GitHub 手动下载新版客户端';
  return '';
}

type StorageLike = Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>;

function defaultStorage(): StorageLike | null {
  try {
    return typeof localStorage === 'undefined' ? null : localStorage;
  } catch {
    return null;
  }
}

export function saveOneClickIntent(
  intent: OneClickIntent,
  storage: StorageLike | null = defaultStorage(),
): void {
  try {
    storage?.setItem(ONE_CLICK_INTENT_STORAGE_KEY, JSON.stringify(intent));
  } catch {
    // storage full or blocked: the desktop step then needs a second click
  }
}

export function clearOneClickIntent(storage: StorageLike | null = defaultStorage()): void {
  try {
    storage?.removeItem(ONE_CLICK_INTENT_STORAGE_KEY);
  } catch {
    // ignore
  }
}

/** The saved intent, or null when missing, malformed or older than the TTL (then removed). */
export function loadOneClickIntent(
  now: number = Date.now(),
  storage: StorageLike | null = defaultStorage(),
): OneClickIntent | null {
  let raw: string | null = null;
  try {
    raw = storage?.getItem(ONE_CLICK_INTENT_STORAGE_KEY) ?? null;
  } catch {
    return null;
  }
  if (!raw) return null;
  let parsed: Partial<OneClickIntent> | null = null;
  try {
    parsed = JSON.parse(raw) as Partial<OneClickIntent>;
  } catch {
    parsed = null;
  }
  const valid =
    parsed &&
    typeof parsed.serverTarget === 'string' &&
    parsed.serverTarget.trim() !== '' &&
    typeof parsed.desktopTarget === 'string' &&
    typeof parsed.createdAt === 'number' &&
    Number.isFinite(parsed.createdAt) &&
    now - parsed.createdAt >= 0 &&
    now - parsed.createdAt <= ONE_CLICK_INTENT_TTL_MS;
  if (!valid || !parsed) {
    clearOneClickIntent(storage);
    return null;
  }
  return {
    serverFrom: normalizeVersionTag(parsed.serverFrom),
    serverTarget: normalizeVersionTag(parsed.serverTarget),
    desktopTarget: normalizeVersionTag(parsed.desktopTarget),
    createdAt: parsed.createdAt as number,
  };
}

/**
 * What a server status means for a saved intent.
 *
 * `serverUpdateRunningHere` is true while this page itself has a server update in flight
 * (between the apply request and the reload): then only an `error` ends the intent, since an
 * `available` frame can still arrive from before the server picked the update up.
 */
export function decideOneClickResume(
  intent: OneClickIntent | null,
  status: UpdateStatus | null | undefined,
  serverUpdateRunningHere: boolean,
): OneClickResumeDecision {
  if (!intent || !status) return { kind: 'none' };
  const current = normalizeVersionTag(status.current_version);
  if (current && current === intent.serverTarget) {
    // The server is on the new version: whatever it reports now, its part is done.
    return { kind: 'desktop', intent };
  }
  if (status.state === 'error') {
    const detail = (status.last_error || '').trim();
    return {
      kind: 'abort',
      reason: detail
        ? `服务端更新失败（${detail}），已取消桌面客户端更新`
        : '服务端更新失败，已取消桌面客户端更新',
    };
  }
  if (
    serverUpdateRunningHere ||
    status.state === 'checking' ||
    status.state === 'downloading' ||
    status.state === 'installing' ||
    status.state === 'restarting'
  ) {
    return { kind: 'wait' };
  }
  return {
    kind: 'abort',
    reason: `服务端未更新到 ${intent.serverTarget}（当前 ${current || '未知版本'}），已取消桌面客户端更新`,
  };
}
