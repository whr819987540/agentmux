import type { TranscriptMessage } from '../types';

/**
 * View model of the read-only transcript a ghost node shows (a session whose tmux terminal is
 * gone). Message text stays plain text: it is untrusted, so nothing is rendered as HTML, only
 * fenced code blocks get a monospace box. Tool calls, and thinking that comes without any text,
 * fold into one "activity" row per run, so a long stretch of tool use takes a single line.
 */

export interface BubblePart {
  type: 'text' | 'code' | 'thinking';
  text: string;
  /** Fence info string of a code block ("go", "bash", …). */
  lang?: string;
}

export interface MessageItem {
  type: 'message';
  key: string;
  ordinal: number;
  role: string;
  timestamp?: string;
  parts: BubblePart[];
  /** Some part was cut short by the server. */
  truncated: boolean;
  /** The previous item is a message of the same role: its header is not repeated. */
  continued: boolean;
}

export interface ActivityEntry {
  type: 'tool' | 'thinking';
  key: string;
  tool?: string;
  label?: string;
  text: string;
  truncated: boolean;
}

export interface ActivityItem {
  type: 'activity';
  key: string;
  entries: ActivityEntry[];
  toolCount: number;
  thinkingCount: number;
}

export type TranscriptItem = MessageItem | ActivityItem;

const FENCE = '```';

/** Splits message text into plain-text and fenced-code parts. An unclosed fence runs to the end. */
export function splitCodeFences(text: string): BubblePart[] {
  const parts: BubblePart[] = [];
  const lines = text.split('\n');
  let buf: string[] = [];
  let inCode = false;
  let lang = '';

  const flush = (): void => {
    if (inCode) {
      parts.push({ type: 'code', text: buf.join('\n'), lang });
    } else {
      const body = buf.join('\n').replace(/^\n+|\n+$/g, '');
      if (body.trim() !== '') parts.push({ type: 'text', text: body });
    }
    buf = [];
  };

  for (const line of lines) {
    const trimmed = line.trim();
    if (!inCode && trimmed.startsWith(FENCE)) {
      flush();
      inCode = true;
      lang = trimmed.slice(FENCE.length).trim();
      continue;
    }
    if (inCode && trimmed.startsWith(FENCE) && trimmed.replace(/`/g, '') === '') {
      flush();
      inCode = false;
      lang = '';
      continue;
    }
    buf.push(line);
  }
  if (inCode || buf.length > 0) flush();
  return parts;
}

/** Turns transcript messages (oldest first) into the rows the transcript view renders. */
export function buildTranscriptItems(messages: TranscriptMessage[]): TranscriptItem[] {
  const items: TranscriptItem[] = [];
  let lastMessage: MessageItem | null = null;

  for (const msg of messages) {
    const hasText = msg.segments.some((s) => s.kind === 'text');
    msg.segments.forEach((seg, i) => {
      const key = `${msg.ordinal}-${i}`;
      const last = items[items.length - 1];

      if (seg.kind === 'tool' || (seg.kind === 'thinking' && !hasText)) {
        let group: ActivityItem;
        if (last && last.type === 'activity') {
          group = last;
        } else {
          group = { type: 'activity', key: `a-${key}`, entries: [], toolCount: 0, thinkingCount: 0 };
          items.push(group);
        }
        group.entries.push({
          type: seg.kind === 'tool' ? 'tool' : 'thinking',
          key,
          tool: seg.tool,
          label: seg.label,
          text: seg.text ?? '',
          truncated: Boolean(seg.truncated),
        });
        if (seg.kind === 'tool') group.toolCount += 1;
        else group.thinkingCount += 1;
        return;
      }

      let bubble: MessageItem;
      if (last && last.type === 'message' && last.ordinal === msg.ordinal) {
        bubble = last;
      } else {
        bubble = {
          type: 'message',
          key: `m-${key}`,
          ordinal: msg.ordinal,
          role: msg.role,
          timestamp: msg.timestamp,
          parts: [],
          truncated: false,
          continued: Boolean(lastMessage && lastMessage.role === msg.role && last === lastMessage),
        };
        items.push(bubble);
        lastMessage = bubble;
      }
      if (seg.kind === 'thinking') {
        bubble.parts.push({ type: 'thinking', text: seg.text ?? '' });
      } else {
        bubble.parts.push(...splitCodeFences(seg.text ?? ''));
      }
      if (seg.truncated) bubble.truncated = true;
    });
  }
  return items;
}

/** One-line summary of a folded activity row, e.g. "12 个工具调用 · 思考 3 次". */
export function activitySummary(item: ActivityItem): string {
  const bits: string[] = [];
  if (item.toolCount > 0) bits.push(`${item.toolCount} 个工具调用`);
  if (item.thinkingCount > 0) bits.push(`思考 ${item.thinkingCount} 次`);
  return bits.join(' · ');
}

/** The distinct tool names of an activity row, most used first, at most `max`. */
export function activityToolNames(item: ActivityItem, max = 4): string[] {
  const counts = new Map<string, number>();
  for (const e of item.entries) {
    if (e.type !== 'tool' || !e.tool) continue;
    counts.set(e.tool, (counts.get(e.tool) ?? 0) + 1);
  }
  return [...counts.entries()]
    .sort((a, b) => b[1] - a[1])
    .slice(0, max)
    .map(([name]) => name);
}

function pad2(n: number): string {
  return String(n).padStart(2, '0');
}

/** Message time in local time: "HH:MM" today, "MM-DD HH:MM" this year, else with the year. */
export function formatTranscriptTime(iso: string | undefined, now: Date = new Date()): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const hm = `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return hm;
  }
  const md = `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  if (d.getFullYear() === now.getFullYear()) return `${md} ${hm}`;
  return `${d.getFullYear()}-${md} ${hm}`;
}

/** Display name of a transcript role: the user, or the agent of the session. */
export function transcriptRoleLabel(role: string, agentType: string, profileId = ''): string {
  if (role === 'user') return '你';
  if (role === 'assistant') {
    if (agentType === 'claude') return 'Claude';
    if (agentType === 'codex') return 'Codex';
    if (agentType === 'agy') return (profileId || 'agy').toUpperCase();
    return agentType || 'Agent';
  }
  return role;
}
