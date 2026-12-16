import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import { installMemoryStorage } from '../testing/memoryStorage';
import type { TranscriptPage, TreeNode } from '../types';
import { TRANSCRIPT_ZOOM_STORAGE_KEY } from '../utils/transcriptZoom';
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
    installMemoryStorage(vi.stubGlobal);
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

  it('renders AgentsView-style Markdown safely (headings, lists, tables, links, bash wrappers, XML blocks) with zero raw HTML injection', async () => {
    const md = [
      '## 排查结果',
      '',
      '已修复 **登录校验** 与 `token` 解析，见 [文档](https://example.com/docs) 与 [非法链接](javascript:alert(1))。',
      '',
      '- [x] 修复 `auth.go`',
      '- [ ] 补充压测',
      '',
      '| 文件 | 状态 |',
      '|:---|---:|',
      '| `a.go`<br>line2 | **OK** |',
      '',
      '> 引用说明',
      '',
      '<bash-input>go test ./...</bash-input>',
      '<bash-stdout>ok all</bash-stdout>',
      '',
      '<system-reminder>',
      'internal note',
      '</system-reminder>',
      '',
      '![screenshot](https://cdn.example/s.png) <script>window.__xss=1</script>',
    ].join('\n');

    stubFetch(() =>
      json(
        200,
        page({
          messages: [{ ordinal: 1, role: 'assistant', segments: [{ kind: 'text', text: md }] }],
        }),
      ),
    );
    await open(ghostNode());

    const transcript = target.querySelector('[data-testid="ghost-transcript"]')!;
    expect(transcript.querySelector('h2')?.textContent).toBe('排查结果');
    expect(transcript.querySelector('strong')?.textContent).toBe('登录校验');
    expect(transcript.querySelector('code.md-inline-code')?.textContent).toBe('token');

    // Safe link works; unsafe javascript: link stays inert text.
    const links = [...transcript.querySelectorAll('a')];
    const docLink = links.find((a) => a.textContent?.trim() === '文档');
    expect(docLink?.getAttribute('href')).toBe('https://example.com/docs');
    expect(docLink?.getAttribute('target')).toBe('_blank');
    expect(docLink?.getAttribute('rel')).toBe('noopener noreferrer');
    expect(links.some((a) => (a.getAttribute('href') ?? '').startsWith('javascript:'))).toBe(false);
    expect(transcript.textContent).toContain('非法链接');

    // Task list checkboxes rendered.
    const boxes = [...transcript.querySelectorAll<HTMLInputElement>('input.md-task-box')];
    expect(boxes.map((b) => b.checked)).toEqual([true, false]);

    // GFM table + safe <br> rendered.
    expect(transcript.querySelectorAll('table th')).toHaveLength(2);
    expect(transcript.querySelector('table td br')).not.toBeNull();
    expect(transcript.querySelector('blockquote')?.textContent?.trim()).toBe('引用说明');

    // Bash wrapper code blocks + unknown XML block.
    const codeBlocks = [...transcript.querySelectorAll('[data-code-block]')];
    expect(codeBlocks).toHaveLength(2);
    expect(codeBlocks[0].getAttribute('data-language')).toBe('shell');
    expect(codeBlocks[0].querySelector('pre.msg-code')?.textContent).toBe('!go test ./...');
    expect(codeBlocks[1].querySelector('pre.msg-code')?.textContent).toBe('ok all');
    expect(transcript.querySelector('pre.unknown-xml-block')?.textContent).toContain(
      '<system-reminder>',
    );

    // Zero raw HTML/image/script injection.
    expect(transcript.querySelector('script')).toBeNull();
    expect(transcript.querySelector('img')).toBeNull();
    expect(transcript.textContent).toContain('<script>window.__xss=1</script>');
    expect(transcript.textContent).toContain('[图片: screenshot]');
  });

  it('supports code block collapse/expand and clipboard copy for code blocks and messages', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });

    stubFetch(() =>
      json(
        200,
        page({
          messages: [
            {
              ordinal: 1,
              role: 'assistant',
              segments: [{ kind: 'text', text: '测试代码：\n```go\nfmt.Println("hi")\n```' }],
            },
          ],
        }),
      ),
    );
    await open(ghostNode());

    const transcript = target.querySelector('[data-testid="ghost-transcript"]')!;
    const toggleBtn = transcript.querySelector<HTMLButtonElement>('.code-toggle')!;
    expect(toggleBtn.getAttribute('aria-expanded')).toBe('true');
    expect(transcript.querySelector('pre.msg-code')?.textContent).toBe('fmt.Println("hi")');

    // Collapse shows preview and hides <pre>.
    toggleBtn.click();
    flushSync();
    expect(toggleBtn.getAttribute('aria-expanded')).toBe('false');
    expect(transcript.querySelector('pre.msg-code')).toBeNull();
    expect(transcript.querySelector('.code-preview')?.textContent).toContain('fmt.Println("hi")');

    // Expand back and copy code.
    toggleBtn.click();
    flushSync();
    const copyCodeBtn = transcript.querySelector<HTMLButtonElement>('.code-copy')!;
    copyCodeBtn.click();
    await settle();
    expect(writeText).toHaveBeenCalledWith('fmt.Println("hi")');
    expect(copyCodeBtn.textContent).toContain('已复制');

    // Copy whole message source.
    const copyMsgBtn = transcript.querySelector<HTMLButtonElement>('.msg-copy')!;
    copyMsgBtn.click();
    await settle();
    expect(writeText).toHaveBeenLastCalledWith('测试代码：\n```go\nfmt.Println("hi")\n```');
  });

  it('zooms only the rendered transcript on Ctrl+wheel, supports Ctrl+0 reset, and never changes terminal font_size', async () => {
    const initialTerminalFont = appStore.preferences.font_size;
    stubFetch(() =>
      json(
        200,
        page({
          messages: [{ ordinal: 1, role: 'assistant', segments: [{ kind: 'text', text: '缩放测试文本' }] }],
        }),
      ),
    );
    await open(ghostNode());

    const transcript = target.querySelector<HTMLDivElement>('[data-testid="ghost-transcript"]')!;
    const log = transcript.querySelector<HTMLDivElement>('.log')!;
    expect(log.dataset.zoom).toBe('100');
    expect(target.querySelector('[data-testid="transcript-zoom-pill"]')).toBeNull();

    // Plain wheel without Ctrl does not zoom or prevent default scrolling.
    const plainWheel = new WheelEvent('wheel', { deltaY: -120, bubbles: true, cancelable: true });
    transcript.dispatchEvent(plainWheel);
    flushSync();
    expect(plainWheel.defaultPrevented).toBe(false);
    expect(log.dataset.zoom).toBe('100');

    // Ctrl+wheel up zooms transcript in to 110%, then 120%.
    const zoomIn1 = new WheelEvent('wheel', {
      deltaY: -120,
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    });
    transcript.dispatchEvent(zoomIn1);
    await settle();
    expect(zoomIn1.defaultPrevented).toBe(true);
    expect(log.dataset.zoom).toBe('110');
    expect(log.style.getPropertyValue('--transcript-zoom')).toBe('1.1');

    const zoomIn2 = new WheelEvent('wheel', {
      deltaY: -120,
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    });
    transcript.dispatchEvent(zoomIn2);
    await settle();
    expect(log.dataset.zoom).toBe('120');
    expect(localStorage.getItem(TRANSCRIPT_ZOOM_STORAGE_KEY)).toBe('120');

    // Floating zoom pill appears and supports +/-/reset clicks; terminal font size is untouched.
    const pill = target.querySelector('[data-testid="transcript-zoom-pill"]')!;
    expect(pill.textContent).toContain('120%');
    expect(appStore.preferences.font_size).toBe(initialTerminalFont);

    const plusBtn = pill.querySelector<HTMLButtonElement>('button[aria-label="放大会话内容"]')!;
    plusBtn.click();
    await settle();
    expect(log.dataset.zoom).toBe('130');
    expect(log.style.getPropertyValue('--transcript-zoom')).toBe('1.3');

    const minusBtn = pill.querySelector<HTMLButtonElement>('button[aria-label="缩小会话内容"]')!;
    minusBtn.click();
    await settle();
    expect(log.dataset.zoom).toBe('120');

    // Ctrl+wheel down steps back to 110%.
    const zoomOut = new WheelEvent('wheel', {
      deltaY: 120,
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    });
    transcript.dispatchEvent(zoomOut);
    await settle();
    expect(log.dataset.zoom).toBe('110');

    // Ctrl+0 inside an <input> does not hijack typing.
    const input = document.createElement('input');
    document.body.appendChild(input);
    try {
      const inputReset = new KeyboardEvent('keydown', {
        key: '0',
        code: 'Digit0',
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      input.dispatchEvent(inputReset);
      await settle();
      expect(log.dataset.zoom).toBe('110');
    } finally {
      input.remove();
    }

    // Ctrl+0 on window resets back to 100% and clears storage key.
    const resetEv = new KeyboardEvent('keydown', {
      key: '0',
      code: 'Digit0',
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    });
    window.dispatchEvent(resetEv);
    await settle();
    expect(resetEv.defaultPrevented).toBe(true);
    expect(log.dataset.zoom).toBe('100');
    expect(localStorage.getItem(TRANSCRIPT_ZOOM_STORAGE_KEY)).toBeNull();
    expect(appStore.preferences.font_size).toBe(initialTerminalFont);
  });
});
