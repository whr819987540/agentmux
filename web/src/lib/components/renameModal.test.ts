import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import type { SessionAgent, SessionAgentsResponse, TreeNode } from '../types';
import RenameModal from './RenameModal.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$20:100',
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#D98A36',
    title: '实现登录',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/home/u/projects/agentmux',
    tmux_session_id: '$20',
    tmux_session_name: 'agentmux-1',
    agent_pane_id: '%30',
    av_session_id: 'cid-a',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

function makeAgent(overrides: Partial<SessionAgent> = {}): SessionAgent {
  return {
    pane_id: '%30',
    window_id: '@20',
    active: true,
    agent_type: 'claude',
    profile_id: 'claude',
    av_session_id: 'cid-a',
    cwd: '/home/u/projects/agentmux',
    display_name: '实现登录',
    in_agentsview: true,
    ...overrides,
  };
}

interface Call {
  method: string;
  url: string;
  body: unknown;
}

describe('RenameModal: tmux and agent session names', () => {
  let target: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];
  let calls: Call[];
  let agentsResponse: SessionAgentsResponse;
  let agentRenameStatus: number;

  function jsonResponse(status: number, body: unknown): Response {
    return new Response(body === undefined ? null : JSON.stringify(body), {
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

  async function open(node: TreeNode): Promise<void> {
    appStore.renameTargetNode = node;
    const instance = mount(RenameModal, { target, props: { node } });
    mounted.push(instance);
    flushSync();
    await settle();
  }

  function setInput(selector: string, value: string): void {
    const input = target.querySelector<HTMLInputElement>(selector)!;
    input.value = value;
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
  }

  async function submit(): Promise<void> {
    target
      .querySelector<HTMLFormElement>('form.modal-form')!
      .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
    await settle();
  }

  const writes = () => calls.filter((c) => c.method !== 'GET');

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.authChecking = false;
    appStore.authAuthenticated = true;
    appStore.renameTargetNode = null;
    appStore.toastMessage = '';
    appStore.tree = { roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    calls = [];
    agentRenameStatus = 200;
    agentsResponse = {
      tmux_session_id: '$20',
      tmux_session_name: 'agentmux-1',
      agents: [makeAgent()],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? 'GET').toUpperCase();
        const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
        calls.push({ method, url, body });
        if (url.includes('/agents')) return jsonResponse(200, agentsResponse);
        if (url.includes('/agent-name')) {
          if (agentRenameStatus !== 200) {
            return jsonResponse(agentRenameStatus, { error: 'AgentsView has not indexed this agent session yet' });
          }
          const b = body as { av_session_id: string; name: string };
          return jsonResponse(200, { av_session_id: b.av_session_id, display_name: b.name });
        }
        if (url.includes('/rename')) return new Response(null, { status: 204 });
        if (url.includes('api/tree')) {
          return jsonResponse(200, { roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' });
        }
        return jsonResponse(200, {});
      }),
    );
  });

  afterEach(() => {
    while (mounted.length > 0) {
      const comp = mounted.pop();
      try {
        if (comp) unmount(comp);
      } catch {
        // already unmounted
      }
    }
    target.remove();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('with one agent: preselects it and renames only the agent in AgentsView', async () => {
    const node = makeNode();
    await open(node);

    expect(calls[0]).toMatchObject({ method: 'GET', url: './api/sessions/%2420/agents' });
    expect(target.querySelector('h3')?.textContent).toBe('重命名会话');
    expect(target.querySelectorAll('input[type="radio"]')).toHaveLength(0);
    const agentInput = target.querySelector<HTMLInputElement>('#rename-agent-input')!;
    expect(agentInput.value).toBe('实现登录');

    setInput('#rename-agent-input', '  修复登录 bug ');
    await submit();

    expect(writes()).toEqual([
      {
        method: 'PATCH',
        url: './api/sessions/%2420/agent-name',
        body: { av_session_id: 'cid-a', name: '修复登录 bug' },
      },
    ]);
    expect(appStore.renameTargetNode).toBeNull();
    expect(appStore.toastMessage).toBe('已重命名 agent 会话，并同步到 AgentsView');
  });

  it('renames the tmux session first, then the agent, when both changed', async () => {
    const node = makeNode();
    await open(node);

    setInput('#rename-input', 'login');
    setInput('#rename-agent-input', '登录');
    await submit();

    expect(writes().map((c) => [c.url, c.body])).toEqual([
      ['./api/sessions/%2420/rename', { name: 'login', full: false }],
      ['./api/sessions/%2420/agent-name', { av_session_id: 'cid-a', name: '登录' }],
    ]);
    expect(appStore.toastMessage).toBe('已重命名 tmux 会话和 agent 会话，并同步到 AgentsView');
  });

  it('with several agents: asks which one to rename before saving', async () => {
    agentsResponse.agents = [
      makeAgent(),
      makeAgent({
        pane_id: '%31',
        window_id: '@21',
        active: false,
        av_session_id: 'cid-b',
        display_name: '写测试',
        cwd: '/home/u/projects/agentmux/web',
      }),
      makeAgent({ pane_id: '%32', av_session_id: 'cid-c', display_name: '', in_agentsview: false, active: false }),
    ];
    const node = makeNode();
    await open(node);

    const radios = target.querySelectorAll<HTMLInputElement>('input[type="radio"]');
    expect(radios).toHaveLength(4); // three agents + "不重命名"
    expect(Array.from(radios).some((r) => r.checked)).toBe(false);
    expect(radios[2].disabled).toBe(true);
    expect(target.textContent).toContain('此终端中有 3 个 agent 会话');
    expect(target.textContent).toContain('树中显示');
    expect(target.textContent).toContain('AgentsView 尚未收录');
    expect(target.querySelector('#rename-agent-input')).toBeNull();

    // Saving without a choice is refused and nothing is written.
    setInput('#rename-input', 'login');
    await submit();
    expect(target.querySelector('.error-box')?.textContent).toContain('请选择要重命名哪一个');
    expect(writes()).toHaveLength(0);
    expect(appStore.renameTargetNode).toEqual(node);

    radios[1].click();
    flushSync();
    const agentInput = target.querySelector<HTMLInputElement>('#rename-agent-input')!;
    expect(agentInput.value).toBe('写测试');
    setInput('#rename-agent-input', '补前端测试');
    await submit();

    expect(writes().map((c) => [c.url, c.body])).toEqual([
      ['./api/sessions/%2420/rename', { name: 'login', full: false }],
      ['./api/sessions/%2420/agent-name', { av_session_id: 'cid-b', name: '补前端测试' }],
    ]);
    expect(appStore.renameTargetNode).toBeNull();
  });

  it('with several agents: "不重命名 agent 会话" renames only the tmux session', async () => {
    agentsResponse.agents = [makeAgent(), makeAgent({ pane_id: '%31', av_session_id: 'cid-b' })];
    await open(makeNode());

    const radios = target.querySelectorAll<HTMLInputElement>('input[type="radio"]');
    radios[radios.length - 1].click();
    flushSync();
    setInput('#rename-input', 'login');
    await submit();

    expect(writes().map((c) => c.url)).toEqual(['./api/sessions/%2420/rename']);
  });

  it('without agents: works as a plain tmux rename', async () => {
    agentsResponse.agents = [];
    await open(makeNode({ agent_type: 'shell', av_session_id: undefined }));

    expect(target.textContent).toContain('此终端中没有检测到 agent 会话');
    setInput('#rename-input', 'build');
    target.querySelector<HTMLInputElement>('.checkbox-row input')!.click();
    flushSync();
    await submit();

    expect(writes()).toEqual([
      { method: 'PATCH', url: './api/sessions/%2420/rename', body: { name: 'build', full: true } },
    ]);
  });

  it('keeps the modal open and says the tmux part is done when the agent rename fails', async () => {
    agentRenameStatus = 404;
    const node = makeNode();
    await open(node);

    setInput('#rename-input', 'login');
    setInput('#rename-agent-input', '登录');
    await submit();

    const err = target.querySelector('.error-box')?.textContent ?? '';
    expect(err).toContain('tmux 会话已重命名');
    expect(err).toContain('AgentsView has not indexed this agent session yet');
    expect(appStore.renameTargetNode).toEqual(node);
  });

  it('closes without writing when nothing changed', async () => {
    await open(makeNode());
    await submit();
    expect(writes()).toHaveLength(0);
    expect(appStore.renameTargetNode).toBeNull();
  });
});
