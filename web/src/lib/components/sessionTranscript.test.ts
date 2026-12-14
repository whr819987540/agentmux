import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { TranscriptPage, TreeNode } from '../types';
import GhostCard from './GhostCard.svelte';

function ghostNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'av:claude-abc',
    kind: 'ghost',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#D97706',
    title: '修复登录',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/home/u/projects/agentmux',
    av_session_id: 'claude-abc',
    raw_cid: 'claude-abc',
    state: 'ghost',
    unread_done: false,
    message_count: 3,
    children: [],
    ...overrides,
  };
}

function page(overrides: Partial<TranscriptPage> = {}): TranscriptPage {
  return {
    session_id: 'claude-abc',
    messages: [],
    has_more: false,
    next_before: 0,
    ...overrides,
  };
}

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

async function settle(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await new Promise((r) => setTimeout(r, 0));
    flushSync();
  }
}

describe('GhostCard transcript', () => {
  let target: HTMLDivElement;
  let instance: Record<string, unknown> | null = null;
  let urls: string[];

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    urls = [];
  });

  afterEach(() => {
    if (instance) unmount(instance);
    instance = null;
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    target.remove();
  });

  function stubFetch(handler: (url: URL) => Response): void {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(String(input), 'http://localhost/');
        urls.push(url.pathname + url.search);
        return handler(url);
      }),
    );
  }

  async function open(node: TreeNode): Promise<void> {
    instance = mount(GhostCard, { target, props: { node } });
    flushSync();
    await settle();
  }

  it('shows the newest page with tool calls folded, and HTML stays text', async () => {
    stubFetch(() =>
      json(
        200,
        page({
          messages: [
            {
              ordinal: 4,
              role: 'user',
              timestamp: '2026-12-14T10:00:00Z',
              segments: [{ kind: 'text', text: '<img src=x onerror="window.__pwned=1"> 修一下' }],
            },
            {
              ordinal: 5,
              role: 'assistant',
              segments: [
                { kind: 'tool', tool: 'Bash', label: 'Run tests', text: '$ go test ./...' },
                { kind: 'tool', tool: 'Read', label: 'a.go' },
              ],
            },
            {
              ordinal: 6,
              role: 'assistant',
              segments: [{ kind: 'text', text: '已修复。\n```go\nfunc a() {}\n```' }],
            },
          ],
        }),
      ),
    );
    await open(ghostNode());

    expect(urls[0]).toBe('/api/transcript?id=claude-abc&limit=40');
    const transcript = target.querySelector('[data-testid="ghost-transcript"]')!;
    const msgs = transcript.querySelectorAll('.msg');
    expect(msgs).toHaveLength(2);
    expect(msgs[0].querySelector('.who')?.textContent).toBe('你');
    expect(msgs[0].querySelector('.msg-text')?.textContent).toContain('<img src=x');
    expect(transcript.querySelector('img')).toBeNull();
    expect(msgs[1].querySelector('.who')?.textContent).toBe('Claude');
    expect(msgs[1].querySelector('pre.msg-code')?.textContent).toBe('func a() {}');

    const activity = transcript.querySelector<HTMLDetailsElement>('details.activity')!;
    expect(activity.open).toBe(false);
    expect(activity.querySelector('summary')?.textContent).toContain('2 个工具调用');
    expect(activity.querySelectorAll('.entry')).toHaveLength(2);
    expect(transcript.querySelector('.edge-mark')?.textContent).toBe('会话开始');
  });

  it('loads older messages before the first one and prepends them', async () => {
    stubFetch((url) => {
      if (url.searchParams.get('before') === '20') {
        return json(
          200,
          page({
            messages: [{ ordinal: 19, role: 'user', segments: [{ kind: 'text', text: 'older' }] }],
            has_more: false,
            next_before: 19,
          }),
        );
      }
      return json(
        200,
        page({
          messages: [{ ordinal: 20, role: 'assistant', segments: [{ kind: 'text', text: 'newer' }] }],
          has_more: true,
          next_before: 20,
        }),
      );
    });
    await open(ghostNode());

    const more = target.querySelector<HTMLButtonElement>('.edge .link-btn')!;
    expect(more.textContent).toContain('加载更早的消息');
    more.click();
    await settle();

    expect(urls).toContain('/api/transcript?id=claude-abc&before=20&limit=40');
    const texts = [...target.querySelectorAll('.msg-text')].map((n) => n.textContent);
    expect(texts).toEqual(['older', 'newer']);
    expect(target.querySelector('.edge-mark')?.textContent).toBe('会话开始');
  });

  it('explains a missing session and retries', async () => {
    let calls = 0;
    stubFetch(() => {
      calls += 1;
      if (calls === 1) return json(404, { error: 'AgentsView has no session with this id' });
      return json(200, page({ messages: [{ ordinal: 0, role: 'user', segments: [{ kind: 'text', text: 'hi' }] }] }));
    });
    await open(ghostNode());

    const err = target.querySelector('.state.error')!;
    expect(err.textContent).toContain('AgentsView 中没有找到这个会话');
    err.querySelector<HTMLButtonElement>('button')!.click();
    await settle();
    expect(target.querySelector('.msg-text')?.textContent).toBe('hi');
  });

  it('does not ask for a transcript without an AgentsView session id', async () => {
    stubFetch(() => json(200, page()));
    await open(ghostNode({ av_session_id: undefined }));
    expect(urls).toEqual([]);
    expect(target.querySelector('.no-transcript')?.textContent).toContain('没有 AgentsView 会话 ID');
  });
});
