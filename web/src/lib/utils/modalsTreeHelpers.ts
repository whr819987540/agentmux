import type { Preferences, Profile, ShortcutMap, TreeNode, UpdateStatus } from '../types';
import { SHORTCUT_ACTIONS } from './shortcuts';

export interface DesktopUpdateSnapshot {
  current_version?: string;
  latest_version?: string | null;
  update_available?: boolean;
  phase?: string;
  can_auto_install?: boolean;
  auto_install_reason?: string | null;
  downloaded_bytes?: number;
  total_bytes?: number;
  asset_size?: number | null;
  last_error?: string | null;
}

export type UpdateBadgeVariant = 'available' | 'ok' | 'error' | 'checking';

export interface UpdateBadgeInfo {
  variant: UpdateBadgeVariant;
  label: string;
  title?: string;
}

export type ServerUpdateModalView =
  | 'none'
  | 'available'
  | 'checking'
  | 'up_to_date'
  | 'idle'
  | 'error';

/**
 * H-06: Returns a stable, unique key for an item in the collapsed sidebar list.
 * Prefers tmux session identity (with creation timestamp when present) so two
 * collapsed sessions sharing the same av_session_id never collide in Svelte {#each}.
 */
export function collapsedItemKey(
  item: Pick<TreeNode, 'node_key' | 'tmux_session_id' | 'tmux_created_at'>,
): string {
  const tmuxId = item.tmux_session_id?.trim();
  if (tmuxId) {
    return typeof item.tmux_created_at === 'number' && item.tmux_created_at > 0
      ? `tmux:${tmuxId}:${item.tmux_created_at}`
      : `tmux:${tmuxId}`;
  }
  return item.node_key;
}

/**
 * M-08 / L-19: Only agent sessions ('agy', 'claude', or 'codex') can be reparented via
 * AgentsView continuations. Plain 'shell' / 'other' nodes must not expose the action.
 */
export function canReparentNode(node: Pick<TreeNode, 'agent_type'> | null | undefined): boolean {
  if (!node) return false;
  return node.agent_type === 'agy' || node.agent_type === 'claude' || node.agent_type === 'codex';
}

export interface DeriveProfileSelection {
  agentType: 'agy' | 'claude' | 'codex' | 'shell';
  profileId: string;
  lastAgyProfileId: string;
}

/**
 * M-14: Transitions DeriveModal's Agent/Profile selector cleanly between AGY profiles,
 * Claude, Codex, and Shell while remembering the last chosen AGY profile.
 */
export function resolveDeriveProfileSelection(
  selectedValue: string,
  currentLastAgyProfileId: string,
  agyProfiles: Profile[],
): DeriveProfileSelection {
  const fallbackAgy =
    (currentLastAgyProfileId &&
      agyProfiles.some((p) => p.id === currentLastAgyProfileId) &&
      currentLastAgyProfileId) ||
    agyProfiles[0]?.id ||
    'agy';

  if (selectedValue === 'claude') {
    return {
      agentType: 'claude',
      profileId: 'claude',
      lastAgyProfileId: fallbackAgy,
    };
  }
  if (selectedValue === 'codex') {
    return {
      agentType: 'codex',
      profileId: 'codex',
      lastAgyProfileId: fallbackAgy,
    };
  }
  if (selectedValue === 'shell') {
    return {
      agentType: 'shell',
      profileId: '',
      lastAgyProfileId: fallbackAgy,
    };
  }
  const nextAgy = selectedValue || fallbackAgy;
  return {
    agentType: 'agy',
    profileId: nextAgy,
    lastAgyProfileId: nextAgy,
  };
}

/**
 * M-14: Normalizes default AGY profile for SettingsModal so stale non-AGY values
 * (such as 'claude' or 'codex') fall back to the first available AGY profile.
 */
export function normalizeDefaultAgyProfile(
  current: string | undefined,
  agyProfiles: Profile[],
): string {
  const trimmed = (current ?? '').trim();
  if (agyProfiles.length === 0) {
    return trimmed && trimmed !== 'claude' && trimmed !== 'codex' ? trimmed : 'agy';
  }
  if (trimmed && agyProfiles.some((p) => p.id === trimmed)) {
    return trimmed;
  }
  return agyProfiles[0].id;
}

/**
 * L-09: Classifies what status panel UpdateModal should display.
 * Never reports 'up_to_date' when checking, idle, or in error state.
 */
export function classifyServerUpdateModalView(
  status: Pick<UpdateStatus, 'state' | 'update_available'> | null | undefined,
  checkingUpdates: boolean,
): ServerUpdateModalView {
  if (!status) return 'none';
  if (status.update_available) return 'available';
  if (checkingUpdates || status.state === 'checking') return 'checking';
  if (status.state === 'error') return 'error';
  if (status.state === 'up_to_date') return 'up_to_date';
  if (status.state === 'idle') return 'idle';
  return 'checking';
}

/**
 * R3-M-10: the server update's progress (0–100). Installing and restarting count as done
 * downloading; 0 also means "unknown size".
 */
export function serverUpdateProgressPercent(
  status: Pick<UpdateStatus, 'state' | 'total_bytes' | 'asset_size' | 'download_bytes'> | null | undefined,
  restarting: boolean,
): number {
  if (!status) return 0;
  if (restarting || status.state === 'installing' || status.state === 'restarting') return 100;
  const total = status.total_bytes || status.asset_size || 0;
  const downloaded = status.download_bytes || 0;
  if (total <= 0) return 0;
  return Math.min(100, Math.round((downloaded / total) * 100));
}

/**
 * L-09: Classifies the Linux server update badge in SettingsModal.
 */
export function classifyServerUpdateBadge(
  status: Pick<UpdateStatus, 'state' | 'update_available' | 'latest_version' | 'last_error'> | null | undefined,
  checkingUpdates: boolean,
  serverBusy: boolean,
  hasAvailableUpdate: boolean,
): UpdateBadgeInfo | null {
  if (serverBusy) {
    return { variant: 'available', label: '更新中...' };
  }
  if (checkingUpdates || status?.state === 'checking') {
    return { variant: 'checking', label: '检查中...' };
  }
  if (status?.state === 'error') {
    return { variant: 'error', label: '检查失败', title: status.last_error || '' };
  }
  if (hasAvailableUpdate && status?.latest_version) {
    return { variant: 'available', label: `可更新至 ${status.latest_version}` };
  }
  if (status?.state === 'up_to_date' && !status.update_available) {
    return { variant: 'ok', label: '已是最新' };
  }
  return null;
}

/**
 * Progress (0–100) for the desktop client's own download/verify/ready/install stages.
 * Returns 0 when not downloading or total size is unknown.
 */
export function desktopUpdateProgressPercent(
  snap: DesktopUpdateSnapshot | null | undefined,
): number {
  if (!snap) return 0;
  if (
    snap.phase === 'verifying' ||
    snap.phase === 'ready_to_install' ||
    snap.phase === 'installing'
  ) {
    return 100;
  }
  const total = snap.total_bytes || snap.asset_size || 0;
  const downloaded = snap.downloaded_bytes || 0;
  if (total <= 0) return 0;
  return Math.min(100, Math.round((downloaded / total) * 100));
}

function isDesktopInstallingPhase(phase: string | undefined): boolean {
  return phase === 'downloading' || phase === 'verifying' || phase === 'installing';
}

/**
 * L-09: Classifies the Windows desktop client update badge in SettingsModal.
 */
export function classifyDesktopUpdateBadge(
  snap: DesktopUpdateSnapshot | null | undefined,
  checkingDesktop: boolean,
): UpdateBadgeInfo | null {
  if (snap?.phase === 'ready_to_install') {
    return { variant: 'available', label: '已下载待安装' };
  }
  if (isDesktopInstallingPhase(snap?.phase)) {
    return { variant: 'available', label: '更新中...' };
  }
  if (checkingDesktop || snap?.phase === 'checking') {
    return { variant: 'checking', label: '检查中...' };
  }
  if (snap?.phase === 'error') {
    return { variant: 'error', label: '检查失败', title: snap.last_error || '' };
  }
  if (snap?.update_available && snap?.latest_version) {
    return { variant: 'available', label: `可更新至 ${snap.latest_version}` };
  }
  if (snap?.phase === 'up_to_date' && !snap.update_available) {
    return { variant: 'ok', label: '已是最新' };
  }
  return null;
}

/**
 * L-09: Formats the toast message after invoking desktop `check_for_updates`.
 * Returns null when the snapshot is neither available, error, checking, installing,
 * nor confirmed up_to_date (preventing false "已是最新版本" toasts).
 */
export function formatDesktopCheckUpdateToast(
  snap: DesktopUpdateSnapshot | null | undefined,
): string | null {
  if (!snap) return null;
  if (snap.phase === 'error') {
    return `检查桌面客户端更新失败: ${snap.last_error || '未知错误'}`;
  }
  if (snap.phase === 'checking') {
    return '正在检查桌面客户端更新，请稍候...';
  }
  if (snap.phase === 'ready_to_install') {
    return '桌面客户端更新包已下载并校验完成，可立即安装';
  }
  if (isDesktopInstallingPhase(snap.phase)) {
    return '桌面客户端正在更新中，请在更新窗口查看进度';
  }
  if (snap.update_available && snap.latest_version) {
    return `发现桌面客户端新版本 ${snap.latest_version}`;
  }
  if (snap.last_error) {
    return `检查桌面客户端更新失败: ${snap.last_error}`;
  }
  if (snap.phase === 'up_to_date') {
    return snap.current_version
      ? `桌面客户端已是最新版本 (${snap.current_version})`
      : '桌面客户端已是最新版本';
  }
  return null;
}

type ScalarPreferenceKey = Exclude<keyof Preferences, 'shortcuts'>;

const SCALAR_PREFERENCE_KEYS: readonly ScalarPreferenceKey[] = [
  'launch_mode',
  'profile_strategy',
  'default_profile',
  'inject_parent_context',
  'context_prompt_template',
  'theme',
  'terminal_theme',
  'selected_row_style',
  'font_size',
  'notify_on_waiting',
  'notify_on_done',
  'detach_other_clients',
  'auto_check_updates',
  'auto_restore_sessions',
  'type_filter_whole_tree',
  'upload_max_mb',
  'skipped_update_version',
];

export function areShortcutMapsEqual(
  a: ShortcutMap | undefined,
  b: ShortcutMap | undefined,
): boolean {
  const keys = new Set<string>([
    ...SHORTCUT_ACTIONS.map((item) => item.id),
    ...Object.keys(a ?? {}),
    ...Object.keys(b ?? {}),
  ]);
  for (const key of keys) {
    const valA = (a as Record<string, string | undefined> | undefined)?.[key] ?? '';
    const valB = (b as Record<string, string | undefined> | undefined)?.[key] ?? '';
    if (valA !== valB) return false;
  }
  return true;
}

/**
 * L-14: Computes a minimal Partial<Preferences> patch containing ONLY fields
 * that changed relative to the modal's baseline snapshot, avoiding clobbering
 * concurrent updates to untouched fields (e.g. theme, skipped_update_version).
 */
export function diffPreferences(baseline: Preferences, draft: Preferences): Partial<Preferences> {
  const patch: Partial<Preferences> = {};
  for (const key of SCALAR_PREFERENCE_KEYS) {
    if (draft[key] !== baseline[key]) {
      (patch as Record<string, unknown>)[key] = draft[key];
    }
  }
  if (!areShortcutMapsEqual(baseline.shortcuts, draft.shortcuts)) {
    patch.shortcuts = { ...draft.shortcuts };
  }
  return patch;
}

function flattenNodes(roots: TreeNode[]): TreeNode[] {
  const out: TreeNode[] = [];
  const walk = (nodes: TreeNode[]): void => {
    for (const node of nodes) {
      out.push(node);
      if (node.children?.length) {
        walk(node.children);
      }
    }
  };
  walk(roots);
  return out;
}

export interface ExcludedReparentSets {
  nodeKeys: Set<string>;
  tmuxIds: Set<string>;
  avIds: Set<string>;
}

/**
 * L-14: Collects all node_keys, tmux_session_ids, and av_session_ids that must
 * NOT be chosen as a parent of `target`:
 * 1. `target` itself
 * 2. All descendants of `target` (walking both `target.children` and its tree copy in `roots`)
 * 3. Any duplicate node sharing a non-empty `av_session_id` with `target` or any descendant
 *    (and transitively their subtrees to prevent continuation cycles).
 */
export function collectExcludedReparentSets(
  roots: TreeNode[],
  target: TreeNode,
): ExcludedReparentSets {
  const nodeKeys = new Set<string>();
  const tmuxIds = new Set<string>();
  const avIds = new Set<string>();
  const visited = new Set<TreeNode>();

  const collectSubtree = (node: TreeNode): void => {
    if (visited.has(node)) return;
    visited.add(node);
    if (node.node_key) nodeKeys.add(node.node_key);
    if (node.tmux_session_id) tmuxIds.add(node.tmux_session_id);
    if (node.av_session_id) avIds.add(node.av_session_id);
    for (const child of node.children ?? []) {
      collectSubtree(child);
    }
  };

  collectSubtree(target);

  const allNodes = flattenNodes(roots);
  let changed = true;
  while (changed) {
    changed = false;
    const prevKeyCount = nodeKeys.size;
    const prevTmuxCount = tmuxIds.size;
    const prevAvCount = avIds.size;
    const prevVisitedCount = visited.size;

    for (const node of allNodes) {
      const matchesExcluded =
        (node.node_key !== '' && nodeKeys.has(node.node_key)) ||
        (typeof node.tmux_session_id === 'string' &&
          node.tmux_session_id !== '' &&
          tmuxIds.has(node.tmux_session_id)) ||
        (typeof node.av_session_id === 'string' &&
          node.av_session_id !== '' &&
          avIds.has(node.av_session_id));
      if (matchesExcluded) {
        collectSubtree(node);
      }
    }

    if (
      nodeKeys.size !== prevKeyCount ||
      tmuxIds.size !== prevTmuxCount ||
      avIds.size !== prevAvCount ||
      visited.size !== prevVisitedCount
    ) {
      changed = true;
    }
  }

  return { nodeKeys, tmuxIds, avIds };
}

/**
 * L-14: Filters candidate parent nodes for ReparentModal.
 */
export function filterReparentCandidates(roots: TreeNode[], target: TreeNode): TreeNode[] {
  const excluded = collectExcludedReparentSets(roots, target);
  return flattenNodes(roots).filter((node) => {
    if (!node.av_session_id) return false;
    if (node.node_key && excluded.nodeKeys.has(node.node_key)) return false;
    if (node.tmux_session_id && excluded.tmuxIds.has(node.tmux_session_id)) return false;
    if (excluded.avIds.has(node.av_session_id)) return false;
    return true;
  });
}

export interface SidebarResizeControllerOptions {
  onResizeWidth: (width: number) => void;
  onResizingChange?: (resizing: boolean) => void;
  railWidth?: number;
  minWidth?: number;
  maxWidth?: number;
  win?: Pick<Window, 'addEventListener' | 'removeEventListener'>;
  body?: { style: { cursor: string; userSelect: string } };
}

export interface SidebarResizeController {
  start: (e?: Pick<MouseEvent, 'preventDefault'>) => void;
  stop: () => void;
  isResizing: () => boolean;
}

/**
 * L-10: Manages sidebar drag-resize listeners and document.body cursor/userSelect state,
 * guaranteeing full cleanup on mouseup, window blur, sidebar collapse, or component destroy.
 */
export function createSidebarResizeController(
  opts: SidebarResizeControllerOptions,
): SidebarResizeController {
  const railWidth = opts.railWidth ?? 52;
  const minWidth = opts.minWidth ?? 230;
  const maxWidth = opts.maxWidth ?? 520;
  let activeCleanup: (() => void) | null = null;
  let resizing = false;

  const stop = (): void => {
    if (activeCleanup) {
      const cleanup = activeCleanup;
      activeCleanup = null;
      cleanup();
    }
    if (resizing) {
      resizing = false;
      opts.onResizingChange?.(false);
    }
  };

  const start = (e?: Pick<MouseEvent, 'preventDefault'>): void => {
    e?.preventDefault();
    stop();

    const win = opts.win ?? (typeof window !== 'undefined' ? window : undefined);
    const body = opts.body ?? (typeof document !== 'undefined' ? document.body : undefined);
    if (!win) return;

    resizing = true;
    opts.onResizingChange?.(true);

    const prevCursor = body ? body.style.cursor : '';
    const prevUserSelect = body ? body.style.userSelect : '';
    if (body) {
      body.style.cursor = 'col-resize';
      body.style.userSelect = 'none';
    }

    const onMove = (moveEv: Event) => {
      const clientX = (moveEv as MouseEvent).clientX;
      const clamped = Math.min(maxWidth, Math.max(minWidth, clientX - railWidth));
      opts.onResizeWidth(clamped);
    };
    const onEnd = () => {
      stop();
    };

    win.addEventListener('mousemove', onMove);
    win.addEventListener('mouseup', onEnd);
    win.addEventListener('blur', onEnd);

    activeCleanup = () => {
      win.removeEventListener('mousemove', onMove);
      win.removeEventListener('mouseup', onEnd);
      win.removeEventListener('blur', onEnd);
      if (body) {
        body.style.cursor = prevCursor === 'col-resize' ? '' : prevCursor;
        body.style.userSelect = prevUserSelect === 'none' ? '' : prevUserSelect;
      }
    };
  };

  return {
    start,
    stop,
    isResizing: () => resizing,
  };
}

export interface SaveSettingsOptions {
  baseline: Preferences;
  draft: Preferences;
  agyProfiles: Profile[];
  savePreferences: (patch: Partial<Preferences>) => Promise<void>;
}

/**
 * L-14: Saves SettingsModal changes safely: computes the minimal
 * diffPreferences(baseline, normalizedDraft) so untouched fields (such as theme or
 * skipped_update_version) are never overwritten, and returns the saved patch. (R2-M-02: the
 * access token is no longer editable here; the page never holds it.)
 */
export async function saveSettingsChanges(
  opts: SaveSettingsOptions,
): Promise<Partial<Preferences>> {
  const normalizedDraft: Preferences = {
    ...opts.draft,
    default_profile: normalizeDefaultAgyProfile(opts.draft.default_profile, opts.agyProfiles),
    shortcuts: { ...opts.draft.shortcuts },
  };
  const patch = diffPreferences(opts.baseline, normalizedDraft);

  if (Object.keys(patch).length > 0) {
    await opts.savePreferences(patch);
  }

  return patch;
}
