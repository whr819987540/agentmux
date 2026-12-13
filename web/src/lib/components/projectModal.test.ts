import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setSessionProject, setStoredToken } from '../api';
import { appStore } from '../stores/app.svelte';
import type { TreeNode } from '../types';
import ProjectModal from './ProjectModal.svelte';
import TreeNodeItem from './TreeNodeItem.svelte';

function makeNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'tmux:$201:100',
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#D98A36',
    title: '当前代码Bug分类汇总',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/home/u/projects/agentsview',
    tmux_session_id: '$201',
    tmux_session_name: 'agentmux-1',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

describe('manual project reassignment', () => {
  let target: HTMLDivElement;
  const mounted: Array<Record<string, unknown>> = [];

  function mountComponent(
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    Component: any,
    props: Record<string, unknown>,
  ): Record<string, unknown> {
    const instance = mount(Component, { target, props });
    mounted.push(instance);
    flushSync();
    return instance;
  }

  function submit(): void {
    target
      .querySelector<HTMLFormElement>('form.modal-form')!
      .dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    flushSync();
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    setStoredToken('secret-tok');
    appStore.authChecking = false;
    appStore.authAuthenticated = true;
    appStore.projectTargetNode = null;
    appStore.toastMessage = '';
    appStore.configuredProjects = [
      { name: 'agentmux', path: '~/projects/agentmux', expanded_path: '/home/u/projects/agentmux', color: '#1565C0' },
      { name: 'agentsview', path: '~/projects/agentsview', expanded_path: '/home/u/projects/agentsview', color: '#6A1B9A' },
    ];
    appStore.tree = { roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' };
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

  it('prefills the current project, suggests the cwd project, and submits the chosen project', async () => {
    const node = makeNode();
    appStore.projectTargetNode = node;
    const spy = vi.spyOn(appStore, 'changeNodeProject').mockResolvedValue();

    mountComponent(ProjectModal, { node });

    const input = target.querySelector<HTMLInputElement>('#project-input')!;
    expect(input.value).toBe('agentmux');
    expect(target.textContent).toContain('agentmux-1');
    expect(target.textContent).toContain('/home/u/projects/agentsview');

    const suggest = target.querySelector<HTMLButtonElement>('.cwd-suggest')!;
    expect(suggest.textContent).toContain('agentsview');
    suggest.click();
    flushSync();
    expect(input.value).toBe('agentsview');
    // Suggestion disappears once it is the chosen project.
    expect(target.querySelector('.cwd-suggest')).toBeNull();
    expect(target.querySelector('.proj-chip.selected')?.textContent).toContain('agentsview');

    submit();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledWith(node, 'agentsview', true);
  });

  it('submits an empty project (auto inference) and honours the rename opt-out', async () => {
    const node = makeNode();
    appStore.projectTargetNode = node;
    const spy = vi.spyOn(appStore, 'changeNodeProject').mockResolvedValue();

    mountComponent(ProjectModal, { node });

    const input = target.querySelector<HTMLInputElement>('#project-input')!;
    input.value = '   ';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    const checkbox = target.querySelector<HTMLInputElement>('.checkbox-row input')!;
    checkbox.click();
    flushSync();
    expect(target.querySelector('.btn.primary')?.textContent).toContain('改为自动推断');

    submit();
    await Promise.resolve();
    expect(spy).toHaveBeenCalledWith(node, '', false);
  });

  it('shows the server error and keeps the modal open when saving fails', async () => {
    const node = makeNode();
    appStore.projectTargetNode = node;
    vi.spyOn(appStore, 'changeNodeProject').mockRejectedValue(new Error('tmux session not found'));

    mountComponent(ProjectModal, { node });
    submit();
    await new Promise((r) => setTimeout(r, 0));
    flushSync();

    expect(target.querySelector('.error-box')?.textContent).toContain('tmux session not found');
    expect(appStore.projectTargetNode).toEqual(node);
  });

  it('TreeNodeItem offers the action only for live tmux sessions', () => {
    const live = makeNode();
    mountComponent(TreeNodeItem, {
      node: live,
      depth: 0,
      openMenuKey: live.node_key,
      onToggleMenu: () => {},
      onRequestKill: () => {},
    });
    const item = Array.from(target.querySelectorAll<HTMLButtonElement>('.node-menu .menu-item')).find((b) =>
      b.textContent?.includes('修改所属项目...'),
    );
    expect(item).toBeTruthy();
    item!.click();
    flushSync();
    expect(appStore.projectTargetNode).toEqual(live);

    target.innerHTML = '';
    const ghost = makeNode({
      node_key: 'av:claude:ghost',
      kind: 'ghost',
      tmux_session_id: undefined,
      av_session_id: 'claude:ghost',
    });
    mountComponent(TreeNodeItem, {
      node: ghost,
      depth: 0,
      openMenuKey: ghost.node_key,
      onToggleMenu: () => {},
      onRequestKill: () => {},
    });
    expect(target.querySelector('.node-menu')?.textContent ?? '').not.toContain('修改所属项目...');
  });

  it('setSessionProject PATCHes the project endpoint and changeNodeProject reports the outcome', async () => {
    const fetchMock = vi.fn().mockImplementation(
      async () =>
        new Response(JSON.stringify({ project: 'agentsview', tmux_session_name: 'agentsview-2', renamed: true }), {
          status: 200,
        }),
    );
    vi.stubGlobal('fetch', fetchMock);

    const res = await setSessionProject('$201', 'agentsview', true);
    expect(res).toEqual({ project: 'agentsview', tmux_session_name: 'agentsview-2', renamed: true });
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('./api/sessions/%24201/project');
    expect(init.method).toBe('PATCH');
    expect(JSON.parse(String(init.body))).toEqual({ project: 'agentsview', rename_auto_name: true });

    const refreshSpy = vi.spyOn(appStore, 'refreshTree').mockResolvedValue();
    const node = makeNode();
    appStore.projectTargetNode = node;
    await appStore.changeNodeProject(node, ' agentsview ', true);
    expect(JSON.parse(String((fetchMock.mock.calls[1] as [string, RequestInit])[1].body))).toEqual({
      project: 'agentsview',
      rename_auto_name: true,
    });
    expect(refreshSpy).toHaveBeenCalledWith(true);
    expect(appStore.projectTargetNode).toBeNull();
    expect(appStore.toastMessage).toContain('agentsview');
    expect(appStore.toastMessage).toContain('agentsview-2');
  });
});
