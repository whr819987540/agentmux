import type { ShortcutActionId, ShortcutMap } from '../types';
import type { KeyLikeEvent } from './terminalKeys';

export type ShortcutCategoryId = 'layout' | 'navigation' | 'session';

export interface ShortcutActionMeta {
  id: ShortcutActionId;
  category: ShortcutCategoryId;
  label: string;
  description: string;
  defaultBinding: string;
}

export interface ParsedShortcut {
  ctrl: boolean;
  alt: boolean;
  shift: boolean;
  meta: boolean;
  key: string;
  canonical: string;
}

export interface ShortcutWarning {
  severity: 'warning' | 'info';
  message: string;
}

export interface ShortcutCaptureResult {
  kind: 'captured' | 'modifier-only' | 'cancelled' | 'invalid';
  shortcut?: string;
  error?: string;
}

export const SHORTCUT_CATEGORIES: Array<{ id: ShortcutCategoryId; label: string }> = [
  { id: 'layout', label: '外观与布局' },
  { id: 'navigation', label: '终端导航与跳转' },
  { id: 'session', label: '会话操作' },
];

export const SHORTCUT_ACTIONS: ShortcutActionMeta[] = [
  {
    id: 'font_zoom_in',
    category: 'layout',
    label: '增大终端字号',
    description: '放大终端字体尺寸（默认支持 Ctrl++ / Ctrl+= 与小键盘 +）',
    defaultBinding: 'Ctrl++',
  },
  {
    id: 'font_zoom_out',
    category: 'layout',
    label: '减小终端字号',
    description: '缩小终端字体尺寸（默认保留 Ctrl+Shift+- 供终端撤销）',
    defaultBinding: 'Ctrl+-',
  },
  {
    id: 'toggle_sidebar',
    category: 'layout',
    label: '折叠 / 展开侧边栏',
    description: '快速折叠或展开左侧会话树面板以扩大终端视野',
    defaultBinding: 'Ctrl+Shift+B',
  },
  {
    id: 'toggle_project_tags',
    category: 'layout',
    label: '显隐侧边栏项目名',
    description: '切换当前工作区（或「全部」视图）终端条目末尾是否显示项目名，每个工作区单独记忆；隐藏后可扩大标题显示空间',
    defaultBinding: 'Ctrl+Shift+L',
  },
  {
    id: 'nav_back',
    category: 'navigation',
    label: '返回上一个终端',
    description: '按访问历史后退到上一次打开的活跃终端（也支持鼠标后退键）',
    defaultBinding: 'Ctrl+Shift+ArrowLeft',
  },
  {
    id: 'nav_forward',
    category: 'navigation',
    label: '前进到下一个终端',
    description: '按访问历史前进到下一次打开的活跃终端（也支持鼠标前进键）',
    defaultBinding: 'Ctrl+Shift+ArrowRight',
  },
  {
    id: 'nav_list_prev',
    category: 'navigation',
    label: '切换到列表上一个终端',
    description: '在当前工作区（或项目 / 全部视图）侧边栏的终端列表中向上移动一项，到顶后回到末尾；不同于按访问历史后退',
    defaultBinding: 'Alt+Shift+ArrowLeft',
  },
  {
    id: 'nav_list_next',
    category: 'navigation',
    label: '切换到列表下一个终端',
    description: '在当前工作区（或项目 / 全部视图）侧边栏的终端列表中向下移动一项，到底后回到开头；不同于按访问历史前进',
    defaultBinding: 'Alt+Shift+ArrowRight',
  },
  {
    id: 'jump_urgent',
    category: 'navigation',
    label: '跳转到下一个提醒',
    description: '优先跳到等待审批 / 输入的会话，其次是已完成但未读的会话',
    defaultBinding: 'Ctrl+Shift+G',
  },
  {
    id: 'quick_switch',
    category: 'navigation',
    label: '快速切换终端',
    description: '按名称、项目或 $ID 查找并切换到任意终端，等待输入的会话排在最前',
    defaultBinding: 'Ctrl+Shift+K',
  },
  {
    id: 'new_project_terminal',
    category: 'session',
    label: '同项目新建终端',
    description: '在本终端对应的项目与目录下直接再开一个独立终端并进入',
    defaultBinding: 'Ctrl+Shift+ArrowDown',
  },
];

export const SHORTCUT_ACTION_MAP: Record<ShortcutActionId, ShortcutActionMeta> =
  SHORTCUT_ACTIONS.reduce(
    (acc, item) => {
      acc[item.id] = item;
      return acc;
    },
    {} as Record<ShortcutActionId, ShortcutActionMeta>,
  );

/**
 * R3-M-06: the defaults no longer take keys the terminal needs. xterm.js never sends
 * Ctrl+Shift+<letter> to the PTY, and Ctrl+Shift+arrows (CSI 1;6 X) are unbound in bash,
 * zsh, tmux and Claude Code. Avoided on purpose:
 * - keys a page cannot take from the browser: Ctrl+Shift+N/T/W/Tab (Chromium's
 *   kReservedCommandIds), the quit key Ctrl+Shift+Q and Firefox's private window
 *   Ctrl+Shift+P;
 * - the DevTools keys Ctrl+Shift+I/J/C: a page can intercept them, but wherever a shortcut
 *   is not dispatched (in a text field, under a dialog) they would open DevTools;
 * - the input-method keys Ctrl+Shift+U/E/F (IBus Unicode / emoji, fcitx), the terminal
 *   copy / paste Ctrl+Shift+C/V and the hard reload Ctrl+Shift+R;
 * - #61's Alt+Shift+arrows.
 * Where a shortcut is not dispatched, the browser's own action runs: Ctrl+Shift+B shows the
 * bookmarks bar, Ctrl+Shift+G is "find previous", Ctrl+Shift+L folds Chrome's vertical tabs
 * (Edge: paste and go).
 */
export const DEFAULT_SHORTCUTS: ShortcutMap = {
  font_zoom_in: 'Ctrl++',
  font_zoom_out: 'Ctrl+-',
  toggle_sidebar: 'Ctrl+Shift+B',
  toggle_project_tags: 'Ctrl+Shift+L',
  nav_back: 'Ctrl+Shift+ArrowLeft',
  nav_forward: 'Ctrl+Shift+ArrowRight',
  nav_list_prev: 'Alt+Shift+ArrowLeft',
  nav_list_next: 'Alt+Shift+ArrowRight',
  new_project_terminal: 'Ctrl+Shift+ArrowDown',
  jump_urgent: 'Ctrl+Shift+G',
  // R3-M-13: Ctrl+K is the shell's kill-line; with Shift it never reaches the terminal.
  quick_switch: 'Ctrl+Shift+K',
};

/**
 * R3-M-06: the previous defaults, which took tmux's prefix (Ctrl+B), readline's
 * previous-history (Ctrl+P), word movement (Alt+arrows) and Meta keys (Alt+N) from the
 * terminal. The server moves a stored binding still equal to one of these to the new default
 * once (internal/store migrateLegacyShortcutDefaults); the Web UI announces the change.
 */
export const LEGACY_DEFAULT_SHORTCUTS: Partial<ShortcutMap> = {
  toggle_sidebar: 'Ctrl+B',
  toggle_project_tags: 'Ctrl+P',
  nav_back: 'Alt+ArrowLeft',
  nav_forward: 'Alt+ArrowRight',
  new_project_terminal: 'Alt+ArrowDown',
  jump_urgent: 'Alt+N',
};

/** The actions whose default changed in R3-M-06. */
export const MIGRATED_SHORTCUT_ACTIONS = Object.keys(LEGACY_DEFAULT_SHORTCUTS) as ShortcutActionId[];

const TERMINAL_CTRL_KEY_USES: Record<string, string> = {
  A: '行首',
  B: 'tmux 前缀、光标左移、Claude Code 转入后台',
  D: 'EOF / 退出 Shell',
  E: '行尾',
  F: '光标右移',
  K: '删除至行尾',
  L: '清屏',
  N: '下一条历史',
  P: '上一条历史',
  R: '历史搜索',
  U: '删除至行首',
  W: '删除前一个词',
  Z: '挂起进程',
};

/**
 * R3-M-06: whether a binding takes a key the terminal would otherwise receive (shortcuts are
 * handled before the PTY). Returns what is lost, or null when the terminal never sees the key.
 */
export function describeTerminalKeyCapture(binding: string): string | null {
  const parsed = parseShortcut(binding);
  if (!parsed || parsed.meta) return null;
  const { ctrl, alt, shift, key } = parsed;
  const label = formatShortcutLabel(binding);
  const isLetter = /^[A-Z]$/.test(key);
  const isArrow = key.startsWith('Arrow');
  if (ctrl && !alt && !shift && isLetter) {
    const use = TERMINAL_CTRL_KEY_USES[key];
    return `终端里的 ${label}${use ? `（${use}）` : ''}将无法使用`;
  }
  if (alt && !ctrl && (isLetter || /^[0-9]$/.test(key))) {
    return `终端里的 ${label}（Shell / Emacs 的 Meta 键）将无法使用`;
  }
  if (!shift && (alt || ctrl) && !(alt && ctrl) && (key === 'ArrowLeft' || key === 'ArrowRight')) {
    return `终端里的 ${label}（按词移动光标）将无法使用`;
  }
  if (alt && !ctrl && !shift && isArrow) {
    return `终端里的 ${label} 将无法使用`;
  }
  if (!ctrl && !alt && !shift && FUNCTION_KEYS.has(key)) {
    return `终端里的 ${label}（htop、mc 等全屏程序会用到）将无法使用`;
  }
  return null;
}

const MODIFIER_KEYS = new Set([
  'Control',
  'Shift',
  'Alt',
  'Meta',
  'OS',
  'AltGraph',
  'CapsLock',
  'NumLock',
  'ScrollLock',
]);

const FUNCTION_KEYS = new Set([
  'F1',
  'F2',
  'F3',
  'F4',
  'F5',
  'F6',
  'F7',
  'F8',
  'F9',
  'F10',
  'F11',
  'F12',
]);

const NAMED_KEY_ALIASES: Record<string, string> = {
  arrowleft: 'ArrowLeft',
  left: 'ArrowLeft',
  arrowright: 'ArrowRight',
  right: 'ArrowRight',
  arrowup: 'ArrowUp',
  up: 'ArrowUp',
  arrowdown: 'ArrowDown',
  down: 'ArrowDown',
  tab: 'Tab',
  enter: 'Enter',
  return: 'Enter',
  space: 'Space',
  spacebar: 'Space',
  backspace: 'Backspace',
  delete: 'Delete',
  del: 'Delete',
  home: 'Home',
  end: 'End',
  pageup: 'PageUp',
  pgup: 'PageUp',
  pagedown: 'PageDown',
  pgdn: 'PageDown',
  insert: 'Insert',
  ins: 'Insert',
  plus: '+',
  equal: '+',
  minus: '-',
};

const CODE_TO_CANONICAL_KEY: Record<string, string> = {
  Equal: '+',
  NumpadAdd: '+',
  Minus: '-',
  NumpadSubtract: '-',
  BracketLeft: '[',
  BracketRight: ']',
  Backslash: '\\',
  Semicolon: ';',
  Quote: "'",
  Comma: ',',
  Period: '.',
  Slash: '/',
  Backquote: '`',
  Space: 'Space',
  Tab: 'Tab',
  Enter: 'Enter',
  NumpadEnter: 'Enter',
  Backspace: 'Backspace',
  Delete: 'Delete',
  ArrowLeft: 'ArrowLeft',
  ArrowRight: 'ArrowRight',
  ArrowUp: 'ArrowUp',
  ArrowDown: 'ArrowDown',
  Home: 'Home',
  End: 'End',
  PageUp: 'PageUp',
  PageDown: 'PageDown',
  Insert: 'Insert',
};

const PUNCTUATION_KEYS = new Set(['-', '[', ']', '\\', ';', "'", ',', '.', '/', '`']);

export function normalizeKeyToken(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;

  if (trimmed.length === 1) {
    const ch = trimmed;
    if (/^[a-zA-Z]$/.test(ch)) return ch.toUpperCase();
    if (/^[0-9]$/.test(ch)) return ch;
    if (ch === '+' || ch === '=') return '+';
    if (PUNCTUATION_KEYS.has(ch)) return ch;
    return null;
  }

  const lower = trimmed.toLowerCase();
  if (NAMED_KEY_ALIASES[lower]) {
    return NAMED_KEY_ALIASES[lower];
  }

  const upper = trimmed.toUpperCase();
  if (FUNCTION_KEYS.has(upper)) {
    return upper;
  }

  return null;
}

export function keyFromEventCode(code?: string): string | null {
  if (!code) return null;
  if (CODE_TO_CANONICAL_KEY[code]) {
    return CODE_TO_CANONICAL_KEY[code];
  }
  const keyMatch = /^Key([A-Z])$/.exec(code);
  if (keyMatch) return keyMatch[1];
  const digitMatch = /^Digit([0-9])$/.exec(code);
  if (digitMatch) return digitMatch[1];
  if (FUNCTION_KEYS.has(code)) return code;
  return null;
}

export function extractCanonicalKeyFromEvent(ev: KeyLikeEvent): string | null {
  const rawKey = ev.key ?? '';
  if (MODIFIER_KEYS.has(rawKey)) {
    return null;
  }
  if (rawKey === 'Escape') {
    return 'Escape';
  }
  if (rawKey === ' ') {
    return 'Space';
  }
  if (rawKey === '+' || rawKey === '=') {
    return '+';
  }
  if (rawKey === '-' || (rawKey === '_' && ev.code === 'Minus')) {
    return '-';
  }

  // Prefer explicit ASCII letter / digit / named key when unambiguous,
  // falling back to physical `code` for IME ('Process'/'Unidentified'),
  // shifted digits ('!' on Digit1), numpad ('Add'/'Subtract'), or Option dead keys.
  const normalizedKey = normalizeKeyToken(rawKey);
  if (normalizedKey) {
    return normalizedKey;
  }

  return keyFromEventCode(ev.code);
}

export function buildCanonicalShortcut(parts: {
  ctrl: boolean;
  alt: boolean;
  shift: boolean;
  meta: boolean;
  key: string;
}): string {
  let shift = parts.shift;
  // '+' is shifted '=' on standard keyboards; canonicalize Ctrl+Shift++ to Ctrl++
  // so Ctrl+= and Ctrl+Shift+= always collapse to one binding.
  if (parts.key === '+' && shift && (parts.ctrl || parts.alt || parts.meta)) {
    shift = false;
  }
  const tokens: string[] = [];
  if (parts.ctrl) tokens.push('Ctrl');
  if (parts.alt) tokens.push('Alt');
  if (shift) tokens.push('Shift');
  if (parts.meta) tokens.push('Meta');
  tokens.push(parts.key);
  return tokens.join('+');
}

export function parseShortcut(raw: string): ParsedShortcut | null {
  const trimmed = (raw ?? '').trim();
  if (!trimmed) return null;

  let modParts: string[] = [];
  let mainKeyRaw = '';

  if (trimmed.endsWith('++')) {
    mainKeyRaw = '+';
    const prefix = trimmed.slice(0, -2);
    if (prefix) {
      modParts = prefix.split('+');
    }
  } else if (trimmed === '+') {
    mainKeyRaw = '+';
  } else {
    const split = trimmed.split('+');
    mainKeyRaw = split[split.length - 1] ?? '';
    modParts = split.slice(0, -1);
  }

  let ctrl = false;
  let alt = false;
  let shift = false;
  let meta = false;

  for (const mp of modParts) {
    switch (mp.trim().toLowerCase()) {
      case 'ctrl':
      case 'control':
        ctrl = true;
        break;
      case 'alt':
      case 'option':
        alt = true;
        break;
      case 'shift':
        shift = true;
        break;
      case 'meta':
      case 'cmd':
      case 'command':
      case 'super':
      case 'win':
        meta = true;
        break;
      default:
        return null;
    }
  }

  const key = normalizeKeyToken(mainKeyRaw);
  if (!key) return null;

  if (key === '+' && shift && (ctrl || alt || meta)) {
    shift = false;
  }

  if (!ctrl && !alt && !meta && !FUNCTION_KEYS.has(key)) {
    return null;
  }

  const canonical = buildCanonicalShortcut({ ctrl, alt, shift, meta, key });
  return { ctrl, alt, shift, meta, key, canonical };
}

export function normalizeShortcut(raw: string): string {
  const parsed = parseShortcut(raw);
  return parsed ? parsed.canonical : '';
}

export function mergeShortcuts(partial?: Partial<Record<string, string>> | null): ShortcutMap {
  const out: ShortcutMap = { ...DEFAULT_SHORTCUTS };
  if (!partial || typeof partial !== 'object') {
    return out;
  }
  for (const action of SHORTCUT_ACTIONS) {
    const raw = partial[action.id];
    if (typeof raw !== 'string') continue;
    const trimmed = raw.trim();
    if (trimmed === '') {
      out[action.id] = '';
    } else {
      const norm = normalizeShortcut(trimmed);
      out[action.id] = norm || action.defaultBinding;
    }
  }
  return out;
}

export function areShortcutsDefault(shortcuts: ShortcutMap): boolean {
  for (const action of SHORTCUT_ACTIONS) {
    if ((shortcuts[action.id] ?? '') !== action.defaultBinding) {
      return false;
    }
  }
  return true;
}

/**
 * Captures a user keystroke while recording a new shortcut in Settings.
 */
export function captureShortcutFromEvent(ev: KeyLikeEvent): ShortcutCaptureResult {
  if (ev.isComposing) {
    return { kind: 'modifier-only' };
  }

  const rawKey = ev.key ?? '';
  if (MODIFIER_KEYS.has(rawKey)) {
    return { kind: 'modifier-only' };
  }

  if (rawKey === 'Escape' && !ev.ctrlKey && !ev.altKey && !ev.shiftKey && !ev.metaKey) {
    return { kind: 'cancelled' };
  }

  const key = extractCanonicalKeyFromEvent(ev);
  if (!key || key === 'Escape') {
    return {
      kind: 'invalid',
      error: '不支持该按键，请尝试字母、数字、方向键或功能键组合',
    };
  }

  if (!ev.ctrlKey && !ev.altKey && !ev.metaKey && !FUNCTION_KEYS.has(key)) {
    return {
      kind: 'invalid',
      error: '请搭配 Ctrl / Alt / Meta 修饰键使用，或直接使用 F1–F12 功能键',
    };
  }

  const canonical = buildCanonicalShortcut({
    ctrl: ev.ctrlKey,
    alt: ev.altKey,
    shift: ev.shiftKey,
    meta: ev.metaKey,
    key,
  });

  return { kind: 'captured', shortcut: canonical };
}

/**
 * Formats currently held modifier keys during recording (e.g. "Ctrl + Shift + ...").
 */
export function formatHeldModifiers(ev: KeyLikeEvent): string {
  const mods: string[] = [];
  if (ev.ctrlKey) mods.push('Ctrl');
  if (ev.altKey) mods.push('Alt');
  if (ev.shiftKey) mods.push('Shift');
  if (ev.metaKey) mods.push('Meta');
  return mods.length > 0 ? `${mods.join(' + ')} + ...` : '请按下新快捷键...';
}

const DISPLAY_KEY_LABELS: Record<string, string> = {
  ArrowLeft: '←',
  ArrowRight: '→',
  ArrowUp: '↑',
  ArrowDown: '↓',
  Space: 'Space',
  Escape: 'Esc',
  Backspace: 'Backspace',
  Delete: 'Del',
  PageUp: 'PgUp',
  PageDown: 'PgDn',
  Insert: 'Ins',
};

export function formatShortcutParts(binding: string): string[] {
  const parsed = parseShortcut(binding);
  if (!parsed) return [];
  const parts: string[] = [];
  if (parsed.ctrl) parts.push('Ctrl');
  if (parsed.alt) parts.push('Alt');
  if (parsed.shift) parts.push('Shift');
  if (parsed.meta) parts.push('Meta');
  parts.push(DISPLAY_KEY_LABELS[parsed.key] ?? parsed.key);
  return parts;
}

export function formatShortcutLabel(binding: string): string {
  const parts = formatShortcutParts(binding);
  if (parts.length === 0) return '未绑定';
  return parts.join('+');
}

/**
 * Checks whether a KeyboardEvent matches a configured shortcut binding.
 */
export function matchesShortcut(ev: KeyLikeEvent, binding: string): boolean {
  if (!binding || ev.isComposing) return false;
  const parsed = parseShortcut(binding);
  if (!parsed) return false;

  if (
    ev.ctrlKey !== parsed.ctrl ||
    ev.altKey !== parsed.alt ||
    ev.metaKey !== parsed.meta
  ) {
    return false;
  }

  const key = extractCanonicalKeyFromEvent(ev);
  if (!key) return false;

  // For '+' without required Shift (e.g. Ctrl++), accept both Ctrl+= (shift=false),
  // Ctrl+Shift+= (shift=true), and Ctrl+NumpadAdd (shift=false).
  if (parsed.key === '+' && !parsed.shift) {
    return key === '+';
  }

  if (ev.shiftKey !== parsed.shift) {
    return false;
  }

  return key === parsed.key;
}

export function findMatchingShortcutAction(
  ev: KeyLikeEvent,
  shortcuts: ShortcutMap,
): ShortcutActionId | null {
  for (const action of SHORTCUT_ACTIONS) {
    const binding = shortcuts[action.id];
    if (binding && matchesShortcut(ev, binding)) {
      return action.id;
    }
  }
  return null;
}

/**
 * Detects duplicate in-app shortcut assignments across all actions.
 * Returns a map from each conflicting action to the other action(s) sharing its binding.
 */
export function findAppConflicts(
  shortcuts: ShortcutMap,
): Map<ShortcutActionId, ShortcutActionId[]> {
  const byBinding = new Map<string, ShortcutActionId[]>();
  for (const action of SHORTCUT_ACTIONS) {
    const norm = normalizeShortcut(shortcuts[action.id] ?? '');
    if (!norm) continue;
    const list = byBinding.get(norm) ?? [];
    list.push(action.id);
    byBinding.set(norm, list);
  }

  const conflicts = new Map<ShortcutActionId, ShortcutActionId[]>();
  for (const ids of byBinding.values()) {
    if (ids.length < 2) continue;
    for (const id of ids) {
      conflicts.set(
        id,
        ids.filter((other) => other !== id),
      );
    }
  }
  return conflicts;
}

const RESERVED_SHORTCUT_WARNINGS: Record<string, ShortcutWarning> = {
  'Ctrl+C': {
    severity: 'warning',
    message: '与终端智能复制 / SIGINT 中断按键重叠，终端聚焦时将优先触发本功能',
  },
  'Ctrl+V': {
    severity: 'warning',
    message: '与终端粘贴快捷键重叠，终端聚焦时将优先触发本功能',
  },
  'Ctrl+B': {
    severity: 'info',
    message: '与 tmux 默认前缀键重叠，终端聚焦时将优先触发本功能（如需给 tmux 使用可修改此键）',
  },
  'Ctrl+P': {
    severity: 'info',
    message: '与终端上一条历史命令 / 浏览器打印快捷键重叠，已由本功能接管（如需透传可修改此键）',
  },
  'Ctrl+D': {
    severity: 'warning',
    message: '与终端 EOF / 退出 Shell 快捷键重叠，终端聚焦时将优先触发本功能',
  },
  'Ctrl+Z': {
    severity: 'warning',
    message: '与终端挂起进程 (SIGTSTP) 快捷键重叠，终端聚焦时将优先触发本功能',
  },
  'Ctrl+R': {
    severity: 'warning',
    message: '与终端历史搜索 / 浏览器刷新快捷键重叠',
  },
  'Ctrl+L': {
    severity: 'warning',
    message: '与终端清屏 / 浏览器地址栏快捷键重叠',
  },
  'Ctrl+A': {
    severity: 'warning',
    message: '与终端行首跳转 / 全选快捷键重叠',
  },
  'Ctrl+E': {
    severity: 'warning',
    message: '与终端行尾跳转快捷键重叠',
  },
  'Ctrl+U': {
    severity: 'warning',
    message: '与终端清空当前行快捷键重叠',
  },
  'Ctrl+K': {
    severity: 'warning',
    message: '与终端删除至行尾快捷键重叠',
  },
  'Ctrl+W': {
    severity: 'warning',
    message: '在普通浏览器中通常被关闭标签页强制拦截（桌面客户端可用，且与终端删词重叠）',
  },
  'Ctrl+T': {
    severity: 'warning',
    message: '在普通浏览器中通常被新建标签页强制拦截（桌面客户端可用）',
  },
  'Ctrl+N': {
    severity: 'warning',
    message: '在普通浏览器中通常被新建窗口强制拦截（桌面客户端可用）',
  },
  'Ctrl+Tab': {
    severity: 'warning',
    message: '在普通浏览器中通常被切换标签页强制拦截（桌面客户端可用）',
  },
  'Ctrl+Shift+Tab': {
    severity: 'warning',
    message: '在普通浏览器中通常被切换标签页强制拦截（桌面客户端可用）',
  },
  // R3-M-06: the Ctrl+Shift keys a page cannot take from the browser, and the DevTools keys.
  'Ctrl+Shift+N': {
    severity: 'warning',
    message: '在普通浏览器中被新建无痕窗口强制拦截（桌面客户端可用）',
  },
  'Ctrl+Shift+T': {
    severity: 'warning',
    message: '在普通浏览器中被恢复已关闭标签页强制拦截（桌面客户端可用）',
  },
  'Ctrl+Shift+W': {
    severity: 'warning',
    message: '在普通浏览器中被关闭窗口强制拦截（桌面客户端可用）',
  },
  'Ctrl+Shift+Q': {
    severity: 'warning',
    message: '在普通浏览器中可能被退出浏览器强制拦截（桌面客户端可用）',
  },
  'Ctrl+Shift+P': {
    severity: 'warning',
    message: 'Firefox 中被新建隐私窗口强制拦截；Chrome 中是打印',
  },
  'Ctrl+Shift+I': {
    severity: 'info',
    message: '浏览器开发者工具快捷键：在输入框里或对话框打开时按下会打开开发者工具',
  },
  'Ctrl+Shift+J': {
    severity: 'info',
    message: '浏览器开发者工具（控制台）快捷键：在输入框里或对话框打开时按下会打开开发者工具',
  },
  'Ctrl+Shift+C': {
    severity: 'info',
    message: '浏览器开发者工具（检查元素）快捷键，也是很多终端的复制键',
  },
  'Alt+F4': {
    severity: 'warning',
    message: '与操作系统关闭窗口快捷键冲突，可能无法正常触发',
  },
};

/**
 * Returns a non-blocking warning if a binding overlaps a common terminal or browser key.
 */
export function getReservedShortcutWarning(binding: string): ShortcutWarning | null {
  const norm = normalizeShortcut(binding);
  if (!norm) return null;
  return RESERVED_SHORTCUT_WARNINGS[norm] ?? null;
}

/**
 * Checks whether an event target is an editable form control (excluding xterm's hidden textarea).
 */
export function isEditableFormTarget(target: EventTarget | null | undefined): boolean {
  if (!target || typeof target !== 'object') return false;
  const el = target as {
    tagName?: string;
    isContentEditable?: boolean;
    classList?: { contains?(cls: string): boolean };
  };
  if (el.classList?.contains?.('xterm-helper-textarea')) {
    return false;
  }
  const tag = (el.tagName ?? '').toUpperCase();
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') {
    return true;
  }
  return Boolean(el.isContentEditable);
}

export interface ShortcutEventLike extends KeyLikeEvent {
  target?: EventTarget | null;
  preventDefault(): void;
  stopPropagation?(): void;
}

/** `repeat`: the key is held down and this is an automatic repetition. */
export type ShortcutDispatchHandlers = Partial<Record<ShortcutActionId, (repeat?: boolean) => void>>;

export const handledShortcutEvents = new WeakSet<object>();

const NON_REPEATABLE_ACTIONS = new Set<ShortcutActionId>([
  'toggle_sidebar',
  'toggle_project_tags',
]);

/**
 * Dispatches configured cockpit shortcuts inside TerminalPane's custom key event handler.
 * Handles keydown/keypress/keyup so xterm suppresses matched shortcuts and never forwards them to PTY.
 */
export function handleTerminalShortcut(
  ev: ShortcutEventLike,
  shortcuts: ShortcutMap,
  handlers: ShortcutDispatchHandlers,
  disabled = false,
): boolean {
  if (disabled) return false;
  const action = findMatchingShortcutAction(ev, shortcuts);
  if (!action) return false;

  if (ev.type === 'keydown') {
    if (!handledShortcutEvents.has(ev)) {
      handledShortcutEvents.add(ev);
      if (!(ev.repeat && NON_REPEATABLE_ACTIONS.has(action))) {
        handlers[action]?.(ev.repeat === true);
      }
    }
    ev.preventDefault();
    ev.stopPropagation?.();
  }
  return true;
}

/**
 * Dispatches configured cockpit shortcuts at window level, deduplicating against
 * TerminalPane via handledShortcutEvents so each keydown runs strictly once.
 */
export function handleGlobalShortcut(
  ev: ShortcutEventLike,
  shortcuts: ShortcutMap,
  handlers: ShortcutDispatchHandlers,
  options?: {
    disabled?: boolean;
    allowInEditable?: Set<ShortcutActionId>;
  },
): ShortcutActionId | null {
  if (options?.disabled) return null;
  const action = findMatchingShortcutAction(ev, shortcuts);
  if (!action) return null;

  if (isEditableFormTarget(ev.target) && !options?.allowInEditable?.has(action)) {
    return null;
  }

  ev.preventDefault();
  if (handledShortcutEvents.has(ev)) {
    return null;
  }
  handledShortcutEvents.add(ev);
  if (ev.repeat && NON_REPEATABLE_ACTIONS.has(action)) {
    return null;
  }
  handlers[action]?.(ev.repeat === true);
  return action;
}
