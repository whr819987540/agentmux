import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DEFAULT_PREFERENCES, appStore } from '../stores/app.svelte';
import type { TreeNode } from '../types';
import { DEFAULT_SHORTCUTS } from '../utils/shortcuts';
import GhostCard from './GhostCard.svelte';
import ReviveModal from './ReviveModal.svelte';

function makeGhostNode(overrides: Partial<TreeNode> = {}): TreeNode {
  return {
    node_key: 'av:antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
    kind: 'ghost',
    agent_type: 'agy',
    profile_id: 'agy4',
    profile_color: '#00838F',
    profile_detected: true,
    title: 'Cloud Transmission and Simulation Issues',
    project: 'autodl-tmp',
    project_color: '#00838F',
    cwd: '/home/whr-pc-ubuntu/projects/autodl-tmp',
    av_session_id: 'antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
    raw_cid: 'da5e2417-9a71-403e-9b0b-95fffd087fd4',
    state: 'ghost',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

async function flushPromises(): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushSync();
}

describe('GhostCard + ReviveModal UI integration', () => {
  let target: HTMLDivElement;
  const mountedComponents: Array<Record<string, unknown>> = [];

  function mountComponent<P extends Record<string, unknown>>(
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    Component: any,
    props?: P,
    container: HTMLElement = target,
  ): Record<string, unknown> {
    const instance = mount(Component, { target: container, props });
    mountedComponents.push(instance);
    flushSync();
    return instance;
  }

  beforeEach(() => {
    target = document.createElement('div');
    document.body.appendChild(target);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.reviveTargetNode = null;
    appStore.workspaces = [];
    appStore.activeWorkspaceId = '';
    appStore.profiles = [
      { id: 'agy', label: 'agy', color: '#1565C0', agent_type: 'agy' },
      { id: 'agy2', label: 'agy2', color: '#E65100', agent_type: 'agy' },
      { id: 'agy4', label: 'agy4', color: '#00838F', agent_type: 'agy' },
      { id: 'claude', label: 'claude', color: '#D97706', agent_type: 'claude' },
    ];
    appStore.preferences = {
      ...DEFAULT_PREFERENCES,
      default_profile: 'agy',
      shortcuts: { ...DEFAULT_SHORTCUTS },
    };
  });

  afterEach(() => {
    while (mountedComponents.length > 0) {
      const comp = mountedComponents.pop();
      if (comp) {
        unmount(comp);
      }
    }
    appStore.reviveTargetNode = null;
    appStore.disconnectSSE();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    target.remove();
  });

  it('opens ReviveModal from GhostCard instead of firing revive immediately', () => {
    const ghost = makeGhostNode();
    const fetchMock = vi.fn(
      async (_input: RequestInfo | URL) =>
        new Response(
          JSON.stringify({ session_id: ghost.av_session_id, messages: [], has_more: false, next_before: 0 }),
          { status: 200 },
        ),
    );
    vi.stubGlobal('fetch', fetchMock);

    mountComponent(GhostCard, { node: ghost });

    expect(target.querySelector('.profile-pill')?.textContent?.trim()).toBe('agy4');
    const reviveBtn = target.querySelector<HTMLButtonElement>('.btn.revive');
    expect(reviveBtn).not.toBeNull();
    reviveBtn!.click();
    flushSync();

    // The card reads the transcript (GET /api/transcript); nothing may revive yet.
    const revivePosts = fetchMock.mock.calls.filter(([input]) =>
      String(input).includes('/api/sessions/revive'),
    );
    expect(revivePosts).toHaveLength(0);
    expect(appStore.reviveTargetNode?.node_key).toBe(ghost.node_key);
  });

  it('pre-selects detected agy4 profile, updates command on profile switch, supports custom command & reset, and submits', async () => {
    const ghost = makeGhostNode();
    appStore.reviveTargetNode = ghost;

    const revivePosts: Record<string, unknown>[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/api/sessions/revive')) {
        revivePosts.push(JSON.parse(String(init?.body ?? '{}')));
        return new Response(
          JSON.stringify({
            node_key: ghost.node_key,
            tmux_session_id: '$88',
            tmux_session_name: 'autodl-tmp-15',
          }),
          { status: 200 },
        );
      }
      if (url.includes('/api/tree')) {
        return new Response(
          JSON.stringify({
            roots: [],
            collapsed: [],
            unread_count: 0,
            projects: ['autodl-tmp'],
            synced_at: '',
          }),
          { status: 200 },
        );
      }
      return new Response(null, { status: 204 });
    });
    vi.stubGlobal('fetch', fetchMock);

    mountComponent(ReviveModal, { node: ghost });

    // Detected banner shown with agy4
    const banner = target.querySelector('.detect-banner.detected');
    expect(banner?.textContent).toContain('conversations/da5e2417-9a71-403e-9b0b-95fffd087fd4.db');
    expect(banner?.textContent).toContain('agy4');

    const cmdInput = target.querySelector<HTMLInputElement>('#revive-command')!;
    expect(cmdInput.value).toBe('agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4');

    // Switch profile pill to agy2 -> default command updates automatically
    const pills = Array.from(target.querySelectorAll<HTMLButtonElement>('.profile-pill-btn'));
    const agy2Pill = pills.find((el) => el.textContent?.includes('agy2'));
    const agy4Pill = pills.find((el) => el.textContent?.includes('agy4'));
    expect(agy2Pill).toBeDefined();
    expect(agy4Pill).toBeDefined();

    agy2Pill!.click();
    flushSync();
    expect(cmdInput.value).toBe('agy2 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4');

    // Edit command manually -> shows reset link and preserves custom command across profile clicks
    cmdInput.value = 'AGY4_PROXY_PROFILE=none agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4 --model pro';
    cmdInput.dispatchEvent(new Event('input', { bubbles: true }));
    flushSync();

    const resetBtn = target.querySelector<HTMLButtonElement>('.reset-link');
    expect(resetBtn).not.toBeNull();

    agy4Pill!.click();
    flushSync();
    expect(cmdInput.value).toBe(
      'AGY4_PROXY_PROFILE=none agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4 --model pro',
    );

    // Switch launch mode to shell and submit custom command
    const modeBtns = Array.from(target.querySelectorAll<HTMLButtonElement>('.mode-btn'));
    const shellBtn = modeBtns.find((el) => el.textContent?.includes('Shell'));
    shellBtn!.click();
    flushSync();

    const submitBtn = target.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    submitBtn.click();
    await flushPromises();

    expect(revivePosts).toHaveLength(1);
    expect(revivePosts[0]).toEqual({
      av_session_id: ghost.av_session_id,
      raw_cid: ghost.raw_cid,
      agent_type: 'agy',
      profile_id: 'agy4',
      launch_mode: 'shell',
      command: 'AGY4_PROXY_PROFILE=none agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4 --model pro',
      cwd: ghost.cwd,
      project: ghost.project,
    });
    expect(appStore.reviveTargetNode).toBeNull();
  });

  it('R2-L-25: cannot be closed while the revive request is in flight and shows the failure afterwards', async () => {
    const ghost = makeGhostNode();
    appStore.reviveTargetNode = ghost;
    appStore.actionError = '';

    let rejectRevive: (err: Error) => void = () => {};
    const fetchMock = vi.fn((input: RequestInfo | URL) => {
      if (String(input).includes('/api/sessions/revive')) {
        return new Promise<Response>((_resolve, reject) => {
          rejectRevive = reject;
        });
      }
      return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }));
    });
    vi.stubGlobal('fetch', fetchMock);

    mountComponent(ReviveModal, { node: ghost });
    target.querySelector<HTMLButtonElement>('button[type="submit"]')!.click();
    flushSync();
    expect(appStore.reviveSubmitting).toBe(true);

    // Escape, backdrop click, close and cancel buttons are all ignored while submitting
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }));
    target.querySelector<HTMLElement>('.modal-backdrop')!.click();
    target.querySelector<HTMLButtonElement>('.close-btn')!.click();
    appStore.closeReviveModal();
    flushSync();
    expect(appStore.reviveTargetNode?.node_key).toBe(ghost.node_key);
    expect(target.querySelector<HTMLButtonElement>('.close-btn')!.disabled).toBe(true);

    rejectRevive(new Error('tmux new-session failed'));
    await flushPromises();
    await flushPromises();

    // Still open, error visible inside the modal, and closable again
    expect(appStore.reviveSubmitting).toBe(false);
    expect(appStore.reviveTargetNode?.node_key).toBe(ghost.node_key);
    expect(target.querySelector('.modal-card')?.textContent).toContain('tmux new-session failed');
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }));
    flushSync();
    expect(appStore.reviveTargetNode).toBeNull();
  });

  it('R2-L-25: reports a revive failure globally when the modal no longer shows that node', async () => {
    const ghost = makeGhostNode();
    appStore.reviveTargetNode = null;
    appStore.actionError = '';
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ error: 'boom' }), { status: 500 })),
    );

    await expect(
      appStore.submitRevive({
        node: ghost,
        agentType: 'agy',
        profileId: 'agy4',
        launchMode: 'direct',
        command: 'agy4 --resume x',
      }),
    ).rejects.toThrow();
    expect(appStore.actionError).toContain('复活终端失败');
    expect(appStore.reviveSubmitting).toBe(false);
  });

  it('shows warning notice when local conversations/<cid>.db is not found on disk', () => {
    const ghost = makeGhostNode({
      profile_id: 'agy',
      profile_color: '#1565C0',
      profile_detected: false,
    });
    appStore.preferences = {
      ...appStore.preferences,
      default_profile: 'agy4',
    };

    mountComponent(ReviveModal, { node: ghost });

    expect(target.querySelector('.detect-banner.detected')).toBeNull();
    expect(target.querySelector('.detect-banner.warn')?.textContent).toContain('未在本地账号目录检测到');
    const cmdInput = target.querySelector<HTMLInputElement>('#revive-command')!;
    expect(cmdInput.value).toBe('agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4');
  });
});
