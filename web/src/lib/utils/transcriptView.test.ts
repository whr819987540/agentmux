import { describe, expect, it } from 'vitest';
import type { TranscriptMessage } from '../types';
import {
  activitySummary,
  activityToolNames,
  buildTranscriptItems,
  formatTranscriptTime,
  messageCopyText,
  splitCodeFences,
  toolCategory,
  transcriptRoleBadge,
  transcriptRoleLabel,
  type ActivityItem,
  type MessageItem,
} from './transcriptView';

function msg(ordinal: number, role: string, segments: TranscriptMessage['segments']): TranscriptMessage {
  return { ordinal, role, timestamp: `2026-12-14T10:0${ordinal % 10}:00Z`, segments };
}

describe('splitCodeFences', () => {
  it('splits text and fenced code, keeping the language', () => {
    const parts = splitCodeFences('Run this:\n\n```bash\ngo test ./...\n```\n\nThen check.');
    expect(parts).toEqual([
      { type: 'text', text: 'Run this:' },
      { type: 'code', text: 'go test ./...', lang: 'bash' },
      { type: 'text', text: 'Then check.' },
    ]);
  });

  it('treats an unclosed fence as code to the end', () => {
    expect(splitCodeFences('a\n```\nx\ny')).toEqual([
      { type: 'text', text: 'a' },
      { type: 'code', text: 'x\ny', lang: '' },
    ]);
  });

  it('keeps inner indentation and drops empty text parts', () => {
    expect(splitCodeFences('\n\n  indented\n\n')).toEqual([{ type: 'text', text: '  indented' }]);
    expect(splitCodeFences('')).toEqual([]);
  });
});

describe('buildTranscriptItems', () => {
  it('folds runs of tool calls and text-less thinking into one activity row', () => {
    const items = buildTranscriptItems([
      msg(0, 'user', [{ kind: 'text', text: 'fix the bug' }]),
      msg(1, 'assistant', [
        { kind: 'thinking', text: 'plan' },
        { kind: 'tool', tool: 'Bash', label: 'List files', text: '$ ls' },
      ]),
      msg(2, 'assistant', [{ kind: 'tool', tool: 'Read', label: 'a.go' }]),
      msg(3, 'assistant', [{ kind: 'tool', tool: 'Bash', label: 'Run tests', truncated: true }]),
      msg(4, 'assistant', [{ kind: 'text', text: 'Fixed.' }]),
    ]);
    expect(items.map((i) => i.type)).toEqual(['message', 'activity', 'message']);
    const act = items[1] as ActivityItem;
    expect(act.toolCount).toBe(3);
    expect(act.thinkingCount).toBe(1);
    expect(act.entries.map((e) => e.type)).toEqual(['thinking', 'tool', 'tool', 'tool']);
    expect(act.entries[3].truncated).toBe(true);
    expect(activitySummary(act)).toBe('3 个工具调用 · 思考 1 次');
    expect(activityToolNames(act)).toEqual(['Bash', 'Read']);
  });

  it('keeps thinking inside a bubble when the message also has text, in order', () => {
    const items = buildTranscriptItems([
      msg(5, 'assistant', [
        { kind: 'thinking', text: 'why' },
        { kind: 'text', text: 'Because ```x``` is fine' },
        { kind: 'tool', tool: 'Edit', label: 'b.go' },
        { kind: 'text', text: 'Done.', truncated: true },
      ]),
    ]);
    expect(items.map((i) => i.type)).toEqual(['message', 'activity', 'message']);
    const first = items[0] as MessageItem;
    expect(first.parts.map((p) => p.type)).toEqual(['thinking', 'text']);
    const last = items[2] as MessageItem;
    expect(last.truncated).toBe(true);
    // The text after the tool row is the same message: its header is not repeated.
    expect(last.continued).toBe(false);
    expect(new Set(items.map((i) => i.key)).size).toBe(items.length);
  });

  it('marks consecutive messages of the same role as continued', () => {
    const items = buildTranscriptItems([
      msg(0, 'user', [{ kind: 'text', text: 'one' }]),
      msg(1, 'user', [{ kind: 'text', text: 'two' }]),
      msg(2, 'assistant', [{ kind: 'text', text: 'three' }]),
      msg(3, 'assistant', [{ kind: 'tool', tool: 'Bash' }]),
      msg(4, 'assistant', [{ kind: 'text', text: 'four' }]),
    ]) as MessageItem[];
    expect(items.filter((i) => i.type === 'message').map((i) => i.continued)).toEqual([
      false,
      true,
      false,
      false,
    ]);
  });

  it('keys stay stable when an older page is prepended', () => {
    const newer = [msg(10, 'user', [{ kind: 'text', text: 'later' }])];
    const before = buildTranscriptItems(newer).map((i) => i.key);
    const after = buildTranscriptItems([msg(9, 'assistant', [{ kind: 'text', text: 'earlier' }]), ...newer]);
    expect(after.map((i) => i.key)).toContain(before[0]);
  });
});

describe('formatTranscriptTime', () => {
  const now = new Date(2026, 11, 14, 18, 30);
  it('shows the time today, the date this year, the year otherwise', () => {
    expect(formatTranscriptTime(new Date(2026, 11, 14, 9, 5).toISOString(), now)).toBe('09:05');
    expect(formatTranscriptTime(new Date(2026, 2, 3, 23, 59).toISOString(), now)).toBe('03-03 23:59');
    expect(formatTranscriptTime(new Date(2025, 0, 1, 0, 0).toISOString(), now)).toBe('2025-01-01 00:00');
  });

  it('returns empty for missing or bad input', () => {
    expect(formatTranscriptTime(undefined, now)).toBe('');
    expect(formatTranscriptTime('not a date', now)).toBe('');
  });
});

describe('transcriptRoleLabel', () => {
  it('names the user and the agent', () => {
    expect(transcriptRoleLabel('user', 'claude')).toBe('你');
    expect(transcriptRoleLabel('assistant', 'claude')).toBe('Claude');
    expect(transcriptRoleLabel('assistant', 'codex')).toBe('Codex');
    expect(transcriptRoleLabel('assistant', 'agy', 'agy4')).toBe('AGY4');
    expect(transcriptRoleLabel('assistant', '')).toBe('Agent');
  });

  it('produces single-letter role badges, tool categories, and copyable message text', () => {
    expect(transcriptRoleBadge('user')).toBe('U');
    expect(transcriptRoleBadge('assistant')).toBe('A');
    expect(transcriptRoleBadge('custom')).toBe('C');

    expect(toolCategory('Read')).toBe('read');
    expect(toolCategory('Grep')).toBe('read');
    expect(toolCategory('Edit')).toBe('edit');
    expect(toolCategory('apply_patch')).toBe('edit');
    expect(toolCategory('Bash')).toBe('bash');
    expect(toolCategory('exec_command')).toBe('bash');
    expect(toolCategory('Subagent')).toBe('task');
    expect(toolCategory('Skill')).toBe('tool');
    expect(toolCategory('UnknownCustom')).toBe('other');

    const items = buildTranscriptItems([
      msg(1, 'assistant', [
        { kind: 'thinking', text: 'secret plan' },
        { kind: 'text', text: 'Answer\n```go\nfunc f() {}\n```' },
      ]),
    ]);
    const bubble = items[0] as MessageItem;
    expect(messageCopyText(bubble)).toBe('Answer\n```go\nfunc f() {}\n```');
  });
});
