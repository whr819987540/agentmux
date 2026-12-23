import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, WORKSPACE_COLORS, appStore } from '../stores/app.svelte';
import type { TreeNode, Workspace, WorkspaceMember } from '../types';
import { chooseTree, isTreeChecked } from '../utils/workspaceTreeSelection';
import WorkspaceModal from './WorkspaceModal.svelte';

/** A session tmux just started: AgentsView does not know it yet. */
function fresh(n: number, title: string, overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: `tmux:$${n}:100`,
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '#888',
    title,
    project: 'agentmux',
    project_color: '#888',
    cwd: '/tmp/work',
    tmux_session_id: `$${n}`,
    tmux_created_at: 100,
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

/** The same session once AgentsView lists it: another node_key. */
function listed(n: number, title: string, av = `claude-code:${n}`, overrides: Partial<TreeNode> = {}): TreeNode {
  return fresh(n, title, { node_key: `av:${av}`, av_session_id: av, ...overrides });
}

const tmuxMember = (n: number): WorkspaceMember => ({
  member_key: `tmux:$${n}:100`,
  tmux_session_id: `$${n}`,
  tmux_created_at: 100,
});

function makeWorkspace(members: WorkspaceMember[], overrides: Partial<Workspace> = {}): Workspace {
  return {
    id: 'ws-1',
    name: 'Alpha',
    color: WORKSPACE_COLORS[0],
    description: '',
    sort_order: 0,
    members,
    created_at: '',
    updated_at: '',
    ...overrides,
  };
}

describe('Round 4: the trees ticked in the workspace dialog', () => {
  let target: HTMLDivElement;
  let mounted: Array<Record<string, unknown>> = [];

  function setRoots(...roots: TreeNode[]): void {
    appStore.tree = { roots, collapsed: [], unread_count: 0, projects: [], synced_at: '' };
    flushSync();
  }

  function openDialog(): void {
    mounted.push(mount(WorkspaceModal, { target }) as Record<string, unknown>);
    flushSync();
  }

  const card = (title: string) =>
    Array.from(target.querySelectorAll<HTMLElement>('.picker-tree-card')).find((c) =>
      c.textContent?.includes(title),
    )!;
  const checkedTitles = () =>
    Array.from(target.querySelectorAll('.picker-tree-card.checked .picker-root-title')).map((el) =>
      el.textContent?.trim(),
    );

  function click(el: Element): void {
    el.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }));
    flushSync();
  }

  function type(selector: string, value: string): void {
    const input = target.querySelector<HTMLInputElement>(selector)!;
    input.value = value;
    input.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();
  }

  async function submit(): Promise<void> {
    target.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    await Promise.resolve();
    flushSync();
  }

  function spyOnUpdate() {
    return vi.spyOn(appStore, 'saveUpdatedWorkspace').mockResolvedValue(makeWorkspace([]));
  }

  function clickBackdrop(): void {
    const backdrop = target.querySelector<HTMLElement>('.modal-backdrop')!;
    backdrop.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
    click(backdrop);
  }

  beforeEach(() => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('{}', { status: 200 })));
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.preferences = { ...DEFAULT_PREFERENCES };
    appStore.configuredProjects = [];
    appStore.exitedChildrenScopes = [];
    appStore.activeWorkspaceId = '';
    appStore.workspaces = [];
    appStore.toastMessage = '';
    setRoots();
  });

  afterEach(() => {
    for (const inst of mounted) unmount(inst);
    mounted = [];
    target.remove();
    appStore.closeWorkspaceModal();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('R4-webui-04: a member tree stays ticked when its node_key changes, and is not removed on save', async () => {
    setRoots(fresh(1, 'one'), listed(2, 'two'));
    appStore.workspaces = [makeWorkspace([tmuxMember(1)])];
    appStore.openEditWorkspaceModal('ws-1');
    openDialog();
    type('#ws-name', 'Renamed');
    expect(checkedTitles()).toEqual(['one']);

    setRoots(listed(1, 'one'), listed(2, 'two'));
    expect(checkedTitles()).toEqual(['one']);
    // R1 H-08: the form is not reset by the tree update.
    expect(target.querySelector<HTMLInputElement>('#ws-name')!.value).toBe('Renamed');

    const save = spyOnUpdate();
    await submit();
    const [, payload, removed] = save.mock.calls[0];
    expect(payload.members?.map((m) => m.member_key)).toEqual(['av:claude-code:1']);
    expect(removed).toEqual([]);
  });

  it('R4-webui-04: ticks and unticks made by hand survive a node_key change too', async () => {
    setRoots(fresh(1, 'one'), fresh(2, 'two'));
    appStore.workspaces = [makeWorkspace([tmuxMember(1)])];
    appStore.openEditWorkspaceModal('ws-1');
    openDialog();
    click(card('one'));
    click(card('two'));
    expect(checkedTitles()).toEqual(['two']);

    // Listed by AgentsView, then `/clear`: the key changes twice.
    setRoots(listed(1, 'one'), listed(2, 'two'));
    setRoots(listed(1, 'one', 'claude-code:1b'), listed(2, 'two', 'claude-code:2b'));
    expect(checkedTitles()).toEqual(['two']);

    const save = spyOnUpdate();
    await submit();
    const [, payload, removed] = save.mock.calls[0];
    expect(payload.members?.map((m) => m.member_key)).toEqual(['av:claude-code:2b']);
    expect(removed?.map((r) => r.title)).toEqual(['one']);
  });

  it('R4-webui-04: trees that join the workspace while the dialog is open are kept', async () => {
    const child = listed(2, 'child');
    setRoots(listed(1, 'parent', undefined, { children: [child] }), listed(3, 'other'));
    const members = [1, 2].map((n) => ({ member_key: `av:claude-code:${n}`, av_session_id: `claude-code:${n}` }));
    appStore.workspaces = [makeWorkspace(members)];
    appStore.openEditWorkspaceModal('ws-1');
    openDialog();
    expect(checkedTitles()).toEqual(['parent']);

    // The parent is destroyed (its child becomes a root) and another window adds a tree.
    setRoots(child, listed(3, 'other'));
    appStore.workspaces = [
      makeWorkspace([...members, { member_key: 'av:claude-code:3', av_session_id: 'claude-code:3' }]),
    ];
    flushSync();
    expect(checkedTitles()).toEqual(['child', 'other']);

    const save = spyOnUpdate();
    await submit();
    expect(save.mock.calls[0][2]).toEqual([]);
  });

  it('R4-webui-04: a new workspace gets the tree it was opened for after its node_key changed', async () => {
    setRoots(fresh(1, 'one'), listed(2, 'two'));
    appStore.openCreateWorkspaceModal(appStore.tree.roots[0]);
    openDialog();
    type('#ws-name', 'New');
    setRoots(listed(1, 'one'), listed(2, 'two'));
    expect(checkedTitles()).toEqual(['one']);

    const save = vi.spyOn(appStore, 'saveNewWorkspace').mockResolvedValue(makeWorkspace([]));
    await submit();
    expect(save.mock.calls[0][0].members?.map((m) => m.member_key)).toEqual(['av:claude-code:1']);
  });

  it('R4-webui-04: an exited tree picked for a new workspace is listed once after it was revived', async () => {
    const exited = listed(1, 'old', 'claude-code:old', {
      kind: 'ghost',
      state: 'ghost',
      tmux_session_id: undefined,
      tmux_created_at: undefined,
    });
    appStore.workspaces = [
      makeWorkspace([{ member_key: exited.node_key, av_session_id: 'claude-code:old', lifecycle_state: 'retained' }]),
    ];
    appStore.tree = {
      ...appStore.tree,
      inactive_workspace_trees: [
        { workspace_id: 'ws-1', tree_key: exited.node_key, status: 'retained', root: exited },
      ],
    };
    appStore.openCreateWorkspaceModal(exited);
    openDialog();
    type('#ws-name', 'New');
    expect(checkedTitles()).toEqual(['old']);

    setRoots(fresh(7, 'revived', { av_session_id: 'claude-code:old' }));
    expect(checkedTitles()).toEqual(['revived']);
    expect(target.querySelectorAll('.picker-tree-card')).toHaveLength(1);

    const save = vi.spyOn(appStore, 'saveNewWorkspace').mockResolvedValue(makeWorkspace([]));
    await submit();
    const members = save.mock.calls[0][0].members ?? [];
    expect(members.map((m) => [m.member_key, m.tmux_session_id])).toEqual([['av:claude-code:old', '$7']]);
    expect(members[0].lifecycle_state).toBeUndefined();
  });

  it('R4-webui-04: a reused tmux id is another session; split and merged trees follow their sessions', () => {
    const picked = [chooseTree(fresh(1, 'one'), true)];
    expect(isTreeChecked(listed(1, 'one'), picked, [])).toBe(true);
    expect(isTreeChecked(fresh(1, 'reused', { node_key: 'tmux:$1:999', tmux_created_at: 999 }), picked, [])).toBe(false);

    const child = listed(2, 'child');
    const tree = listed(1, 'parent', undefined, { children: [child] });
    const members = [tmuxMember(1), tmuxMember(2)];
    // Unticked as a whole, then split: both halves stay unticked. The newest choice comes first.
    const unticked = [chooseTree(tree, false)];
    expect(isTreeChecked(child, unticked, members)).toBe(false);
    expect(isTreeChecked(child, [chooseTree(child, true), ...unticked], members)).toBe(true);
    // A ticked tree moved under one that was left alone brings that tree along, as members do.
    const merged = listed(3, 'other', undefined, { children: [child] });
    expect(isTreeChecked(merged, [chooseTree(child, true)], [])).toBe(true);
    expect(isTreeChecked(merged, [chooseTree(child, false)], members)).toBe(false);
    expect(isTreeChecked(merged, [chooseTree(child, false)], [tmuxMember(3)])).toBe(true);
  });

  it('R4-webui-07: Enter in the tree search box does not submit the form', () => {
    setRoots(listed(1, 'one'));
    appStore.openCreateWorkspaceModal();
    openDialog();
    const press = (selector: string) => {
      const ev = new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true });
      target.querySelector(selector)!.dispatchEvent(ev);
      return ev.defaultPrevented; // the browser submits the form unless this is true
    };
    expect(press('.search-input')).toBe(true);
    expect(press('#ws-name')).toBe(false);
  });

  it('R4-webui-08: a backdrop click keeps picked trees and a picked colour, and closes an unchanged form', () => {
    setRoots(fresh(1, 'one'), listed(2, 'two'));
    appStore.openCreateWorkspaceModal(appStore.tree.roots[0]);
    openDialog();

    click(card('two'));
    clickBackdrop();
    expect(appStore.workspaceModalOpen).toBe(true);
    expect(appStore.toastMessage).toContain('未保存');

    click(card('two'));
    const swatches = target.querySelectorAll<HTMLElement>('.swatch');
    const original = target.querySelector('.swatch.selected')!;
    click(swatches[3]);
    clickBackdrop();
    expect(appStore.workspaceModalOpen).toBe(true);

    // Everything is back as it was opened; a tree update in between is not a change of the user's.
    click(original);
    setRoots(listed(1, 'one'), listed(2, 'two'), listed(3, 'three'));
    clickBackdrop();
    expect(appStore.workspaceModalOpen).toBe(false);
  });
});
