import type {
  Profile,
  RecoverableSession,
  RestoreArchiveRequest,
  RestoreArchiveResponse,
  RestoreKind,
} from '../types';

/** What a restore brings back and what it does not: shown wherever restores are offered. */
export const RECOVERY_SCOPE_NOTE =
  '只恢复 Agent 所在的 pane：Agent 用原账号 resume 接回对话，Shell 在原目录新开；其他窗口 / pane 和滚动历史不会恢复，原始启动命令也不会重新执行。';

/** Identifies the current set of recoverable sessions, so a dismissed banner returns when it changes. */
export function recoverableSetKey(sessions: readonly RecoverableSession[]): string {
  return sessions
    .map((s) => s.id)
    .sort((a, b) => a - b)
    .join(',');
}

export function shouldShowRecoveryBanner(
  sessions: readonly RecoverableSession[] | undefined,
  dismissedKey: string,
): boolean {
  if (!sessions?.length) return false;
  return recoverableSetKey(sessions) !== dismissedKey;
}

export function restoreKindLabel(kind: RestoreKind | string): string {
  switch (kind) {
    case 'resume':
      return '接回对话';
    case 'fresh_agent':
      return '重新启动 Agent';
    default:
      return '新开 Shell';
  }
}

/** One line describing what restoring this session will run. */
export function describeRestore(session: RecoverableSession): string {
  if (session.restore_kind === 'shell') {
    return `在 ${session.cwd || '项目目录'} 新开 Shell`;
  }
  if (session.restore_kind === 'fresh_agent') {
    const cmd = session.restore_command?.trim();
    return cmd ? `${cmd}（未记录对话 ID，不带初始提示词启动）` : '未记录对话 ID，不带初始提示词启动';
  }
  return session.restore_command?.trim() || '--resume 接回对话';
}

/** Accounts the user may pick for a restored agent session (same agent type only). */
export function profilesForSession(
  session: Pick<RecoverableSession, 'agent_type'>,
  profiles: readonly Profile[],
): Profile[] {
  if (session.agent_type !== 'agy' && session.agent_type !== 'claude' && session.agent_type !== 'codex') return [];
  return profiles.filter((p) => (p.agent_type || 'agy') === session.agent_type);
}

/**
 * Whether the account picker is worth showing: an AGY session whose account was not detected,
 * or whose recorded account is no longer configured.
 */
export function needsProfileChoice(
  session: RecoverableSession,
  profiles: readonly Profile[],
): boolean {
  if (session.restore_kind === 'shell' || session.agent_type !== 'agy') return false;
  const options = profilesForSession(session, profiles);
  if (options.length <= 1) return false;
  return !session.profile_detected || !options.some((p) => p.id === session.profile_id);
}

/**
 * Builds a restore request. Only accounts the user actually changed are sent: an unchanged
 * picker leaves the server free to resolve the account from the conversation file on disk.
 */
export function buildRestoreRequest(
  sessions: readonly RecoverableSession[],
  selectedIds: readonly number[] | 'all',
  profileChoices: Readonly<Record<number, string>>,
): RestoreArchiveRequest {
  const wanted = selectedIds === 'all' ? null : new Set(selectedIds);
  const ids: number[] = [];
  const profiles: Record<string, string> = {};
  for (const s of sessions) {
    if (wanted && !wanted.has(s.id)) continue;
    ids.push(s.id);
    const choice = profileChoices[s.id]?.trim();
    if (choice && choice !== s.profile_id) {
      profiles[String(s.id)] = choice;
    }
  }
  const req: RestoreArchiveRequest = wanted ? { ids } : { all: true };
  if (Object.keys(profiles).length > 0) {
    req.profiles = profiles;
  }
  return req;
}

/** R4F-17: a session that runs again, but without everything it had. */
export interface RestoreWarning {
  id: number;
  name: string;
  items: { text: string; raw: string }[];
}

/** What a restore warning means to the user, by how the server's text starts. */
const RESTORE_WARNING_TEXTS: [prefix: string, text: string][] = [
  ['move workspace membership', '没有回到原来的工作区，可在会话菜单里重新加入'],
  ['move notes', '笔记没有跟过来，可在「孤立笔记」里重新挂到这个会话'],
  ['move manual order', '手动排序没有保留'],
  ['move pending continuation', '与父会话的关系没有恢复，可在会话菜单里重新设置'],
  ['re-create pending continuation', '与父会话的关系没有恢复，可在会话菜单里重新设置'],
  ['re-collapse', '恢复前是收起的，这次没有重新收起'],
  ['record restored session', '启动信息没有存下来，下次丢失时可能无法恢复它'],
  ['mark archived session restored', '没有标记为已恢复，它可能仍出现在待恢复列表里，请不要重复恢复'],
];

export function describeRestoreWarning(raw: string): string {
  const known = RESTORE_WARNING_TEXTS.find(([prefix]) => raw.startsWith(prefix));
  return known ? known[1] : '有一项信息没有恢复，见详情';
}

export interface RestoreSummary {
  message: string;
  failedIds: number[];
  warnings: RestoreWarning[];
  /** The restored session to focus when exactly one was restored. */
  focusNodeKey: string;
  focusTmuxSessionId: string;
}

export function summarizeRestoreResult(
  res: RestoreArchiveResponse,
  sessions: readonly RecoverableSession[],
): RestoreSummary {
  const nameOf = (id: number): string =>
    sessions.find((s) => s.id === id)?.session_name || `#${id}`;
  const results = res.results ?? [];
  const ok = results.filter((r) => r.ok);
  const failed = results.filter((r) => !r.ok);
  let message: string;
  if (results.length === 0) {
    message = '没有可恢复的会话';
  } else if (failed.length === 0) {
    message = `已恢复 ${ok.length} 个会话`;
  } else {
    const details = failed
      .slice(0, 3)
      .map((r) => `${nameOf(r.id)}: ${r.error || '未知错误'}`)
      .join('；');
    const more = failed.length > 3 ? ` 等 ${failed.length} 个` : '';
    message =
      ok.length > 0
        ? `已恢复 ${ok.length} 个会话，${failed.length} 个失败（${details}${more}）`
        : `恢复失败（${details}${more}）`;
  }
  const warnings = ok
    .filter((r) => r.warnings?.length)
    .map((r) => ({
      id: r.id,
      name: nameOf(r.id),
      items: r.warnings!.map((raw) => ({ text: describeRestoreWarning(raw), raw })),
    }));
  if (warnings.length > 0) message += `；其中 ${warnings.length} 个会话有部分信息没有恢复`;
  const single = ok.length === 1 ? ok[0] : undefined;
  return {
    message,
    failedIds: failed.map((r) => r.id),
    warnings,
    focusNodeKey: single?.node_key ?? '',
    focusTmuxSessionId: single?.tmux_session_id ?? '',
  };
}

/** Short local time for "lost at" display (falls back to the raw value). */
export function formatLostAt(value: string): string {
  if (!value) return '';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return value;
  const pad = (n: number): string => String(n).padStart(2, '0');
  return `${d.getMonth() + 1}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}
