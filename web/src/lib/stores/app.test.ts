import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { setUnauthorizedHandler } from '../api';
import type { Profile, TreeNode, TreeResponse, UpdateStatus, Workspace } from '../types';
import {
  AppStore,
  DEFAULT_FONT_SIZE,
  DEFAULT_PREFERENCES,
  DEFAULT_PROFILES,
  MAX_FONT_SIZE,
  MIN_FONT_SIZE,
  UNMATCHED_STATE_REFRESH_DEBOUNCE_MS,
  applyStateChangedToTree,
  buildAgentsViewSessionUrl,
  buildDerivePayload,
  buildQuickProjectDeriveValues,
  buildWorkspaceMemberForTree,
  buildWorkspaceMembersForTree,
  chooseDefaultProfile,
  clampFontSize,
  clearDoneOnNodeInTree,
  clearPendingOnNodeInTree,
  collectTreeRemovalPayload,
  countWorkspaceUnread,
  filterAgyProfiles,
  filterRootsByWorkspace,
  filterTreeNodes,
  findNavHistoryTarget,
  formatByteSize,
  interpolateContextPrompt,
  isAgyProfile,
  isNodePending,
  markUnreadOnNodeInTree,
  pickNextUrgentNode,
  pushTerminalHistory,
  resolveSelectedNode,
  shouldShowUpdateBanner,
  stateEventMatchesNode,
  stateEventMatchesSelection,
} from './app.svelte';
import {
  HIDDEN_PROJECT_TAGS_STORAGE_KEY,
  LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY,
} from '../utils/projectTagScope';

function makeNode(overrides: Partial<TreeNode>): TreeNode {
  return {
    node_key: 'tmux:$1:100',
    kind: 'live',
    agent_type: 'agy',
    profile_id: 'agy',
    profile_color: '#1565C0',
    title: 'session',
    project: 'agentmux',
    project_color: '#1565C0',
    cwd: '/tmp/work',
    state: 'idle',
    unread_done: false,
    children: [],
    ...overrides,
  };
}

describe('tree filtering, projection, priority jump, and derive payload', () => {
  it('preserves full skeleton ancestors when filtering by type and project', () => {
    const grandChildAgy = makeNode({
      node_key: 'av:antigravity-cli:child-1',
      kind: 'live',
      agent_type: 'agy',
      project: 'alpha',
      tmux_session_id: '$10',
      title: 'agy-alpha',
    });
    const ghostParent = makeNode({
      node_key: 'av:antigravity-cli:parent-ghost',
      kind: 'ghost',
      agent_type: 'agy',
      project: 'alpha',
      state: 'ghost',
      children: [grandChildAgy],
    });
    const ghostRoot = makeNode({
      node_key: 'av:antigravity-cli:root-ghost',
      kind: 'ghost',
      agent_type: 'agy',
      project: '',
      state: 'ghost',
      children: [ghostParent],
    });
    const claudeOther = makeNode({
      node_key: 'tmux:$11:100',
      kind: 'live',
      agent_type: 'claude',
      project: 'beta',
      tmux_session_id: '$11',
      title: 'claude-beta',
    });
    const shellAlpha = makeNode({
      node_key: 'tmux:$12:100',
      kind: 'live',
      agent_type: 'shell',
      project: 'alpha',
      tmux_session_id: '$12',
      title: 'zsh-alpha',
    });

    const roots = [ghostRoot, claudeOther, shellAlpha];

    const onlyAgy = filterTreeNodes(roots, 'agy', '');
    expect(onlyAgy).toHaveLength(1);
    expect(onlyAgy[0].node_key).toBe('av:antigravity-cli:root-ghost');
    expect(onlyAgy[0].children[0].children[0].node_key).toBe('av:antigravity-cli:child-1');

    const onlyClaude = filterTreeNodes(roots, 'claude', '');
    expect(onlyClaude.map((n) => n.node_key)).toEqual(['tmux:$11:100']);

    const onlyAlpha = filterTreeNodes(roots, 'all', 'alpha');
    expect(onlyAlpha.map((n) => n.node_key)).toEqual([
      'av:antigravity-cli:root-ghost',
      'tmux:$12:100',
    ]);
  });

  it('keeps entire mixed-type trees under type filter when whole-tree exemption is enabled (default) and filters per-node when disabled', () => {
    const claudeChild = makeNode({
      node_key: 'av:claude-code:autodl-16',
      kind: 'live',
      agent_type: 'claude',
      profile_id: 'claude',
      project: 'alpha',
      tmux_session_id: '$16',
      tmux_session_name: 'autodl-tmp-16',
      title: 'autodl-tmp-16',
    });
    const agySibling = makeNode({
      node_key: 'av:antigravity-cli:child-agy',
      kind: 'live',
      agent_type: 'agy',
      profile_id: 'agy',
      project: 'alpha',
      tmux_session_id: '$15',
      title: 'agy-child',
    });
    const agyLiveParent = makeNode({
      node_key: 'av:antigravity-cli:parent-live',
      kind: 'live',
      agent_type: 'agy',
      profile_id: 'agy',
      project: 'alpha',
      tmux_session_id: '$14',
      title: 'agy-parent',
      children: [agySibling, claudeChild],
    });
    const claudeUnderGhostAgy = makeNode({
      node_key: 'av:claude-code:under-ghost',
      kind: 'live',
      agent_type: 'claude',
      profile_id: 'claude',
      project: 'alpha',
      tmux_session_id: '$17',
      title: 'claude-under-ghost-agy',
    });
    const agyGhostParent = makeNode({
      node_key: 'av:antigravity-cli:parent-ghost',
      kind: 'ghost',
      agent_type: 'agy',
      profile_id: 'agy',
      project: '',
      state: 'ghost',
      children: [claudeUnderGhostAgy],
    });
    const standaloneClaude = makeNode({
      node_key: 'av:claude-code:solo',
      kind: 'live',
      agent_type: 'claude',
      profile_id: 'claude',
      project: 'alpha',
      tmux_session_id: '$18',
      title: 'solo-claude',
    });
    const deadGhostAgy = makeNode({
      node_key: 'av:antigravity-cli:dead-ghost',
      kind: 'ghost',
      agent_type: 'agy',
      profile_id: 'agy',
      project: 'alpha',
      state: 'ghost',
      children: [],
    });
    const crossProjAgyChild = makeNode({
      node_key: 'av:antigravity-cli:beta-child',
      kind: 'live',
      agent_type: 'agy',
      profile_id: 'agy',
      project: 'beta',
      tmux_session_id: '$19',
      title: 'beta-agy',
    });
    const crossProjClaudeRoot = makeNode({
      node_key: 'av:claude-code:alpha-root',
      kind: 'live',
      agent_type: 'claude',
      profile_id: 'claude',
      project: 'alpha',
      tmux_session_id: '$20',
      title: 'alpha-claude',
      children: [crossProjAgyChild],
    });

    const roots = [agyLiveParent, agyGhostParent, standaloneClaude, deadGhostAgy, crossProjClaudeRoot];

    // Default (wholeTreeTypeFilter = true): AGY filter keeps every active tree containing any AGY node intact
    const exemptAgy = filterTreeNodes(roots, 'agy', '');
    expect(exemptAgy.map((n) => n.node_key)).toEqual([
      agyLiveParent.node_key,
      agyGhostParent.node_key,
      crossProjClaudeRoot.node_key,
    ]);
    // Claude child inside AGY tree is exempted and stays intact
    expect(exemptAgy[0].children.map((n) => n.node_key)).toEqual([
      agySibling.node_key,
      claudeChild.node_key,
    ]);
    expect(exemptAgy[1].children.map((n) => n.node_key)).toEqual([claudeUnderGhostAgy.node_key]);
    expect(exemptAgy[2].children.map((n) => n.node_key)).toEqual([crossProjAgyChild.node_key]);

    // Claude filter also keeps entire mixed trees intact (including AGY siblings/children)
    const exemptClaude = filterTreeNodes(roots, 'claude', '');
    expect(exemptClaude.map((n) => n.node_key)).toEqual([
      agyLiveParent.node_key,
      agyGhostParent.node_key,
      standaloneClaude.node_key,
      crossProjClaudeRoot.node_key,
    ]);
    expect(exemptClaude[0].children.map((n) => n.node_key)).toEqual([
      agySibling.node_key,
      claudeChild.node_key,
    ]);

    // Shell filter excludes all trees with no shell/other node
    expect(filterTreeNodes(roots, 'other', '')).toEqual([]);

    // Combined with projectFilter='alpha': crossProjClaudeRoot loses its beta AGY child first,
    // so the surviving alpha-only Claude tree has no AGY node and is excluded from AGY+alpha.
    const exemptAgyAlpha = filterTreeNodes(roots, 'agy', 'alpha', true);
    expect(exemptAgyAlpha.map((n) => n.node_key)).toEqual([
      agyLiveParent.node_key,
      agyGhostParent.node_key,
    ]);
    expect(exemptAgyAlpha[0].children.map((n) => n.node_key)).toEqual([
      agySibling.node_key,
      claudeChild.node_key,
    ]);

    // Disabled (wholeTreeTypeFilter = false): strict per-node filtering drops non-matching children/siblings
    const strictAgy = filterTreeNodes(roots, 'agy', '', false);
    expect(strictAgy.map((n) => n.node_key)).toEqual([
      agyLiveParent.node_key,
      crossProjClaudeRoot.node_key,
    ]);
    expect(strictAgy[0].children.map((n) => n.node_key)).toEqual([agySibling.node_key]);

    const strictClaude = filterTreeNodes(roots, 'claude', '', false);
    expect(strictClaude.map((n) => n.node_key)).toEqual([
      agyLiveParent.node_key,
      agyGhostParent.node_key,
      standaloneClaude.node_key,
      crossProjClaudeRoot.node_key,
    ]);
    expect(strictClaude[0].children.map((n) => n.node_key)).toEqual([claudeChild.node_key]);
    expect(strictClaude[3].children).toEqual([]);
  });

  it('AppStore respects type_filter_whole_tree preference and preserves AGY filter when jumping to an exempted Claude child', async () => {
    const store = new AppStore();
    const claudeChild = makeNode({
      node_key: 'av:claude-code:autodl-16',
      av_session_id: 'claude-code:autodl-16',
      tmux_session_id: '$16',
      agent_type: 'claude',
      profile_id: 'claude',
      project: 'alpha',
      title: 'autodl-tmp-16',
      state: 'waiting_input',
    });
    const agyRoot = makeNode({
      node_key: 'av:antigravity-cli:root-1',
      av_session_id: 'antigravity-cli:root-1',
      tmux_session_id: '$10',
      agent_type: 'agy',
      profile_id: 'agy',
      project: 'alpha',
      title: 'agy-root',
      state: 'idle',
      children: [claudeChild],
    });
    const soloClaude = makeNode({
      node_key: 'av:claude-code:solo-1',
      av_session_id: 'claude-code:solo-1',
      tmux_session_id: '$20',
      agent_type: 'claude',
      profile_id: 'claude',
      project: 'alpha',
      title: 'solo-claude',
      state: 'idle',
    });
    store.tree = {
      roots: [agyRoot, soloClaude],
      collapsed: [],
      unread_count: 1,
      projects: ['alpha'],
      synced_at: '',
    };
    store.typeFilter = 'agy';

    // Default preference is true: AGY filter shows agyRoot + claudeChild, hides soloClaude
    expect(store.preferences.type_filter_whole_tree).toBe(true);
    expect(store.filteredRoots.map((n) => n.node_key)).toEqual([agyRoot.node_key]);
    expect(store.filteredRoots[0].children.map((n) => n.node_key)).toEqual([claudeChild.node_key]);

    // Focusing/jumping to claudeChild keeps typeFilter='agy' because it is already visible
    const fetchMock = vi
      .fn()
      .mockResolvedValue(new Response(JSON.stringify({ unread_count: 0, state: 'waiting_input' }), { status: 200 }));
    vi.stubGlobal('fetch', fetchMock);
    await store.focusNodeByKey(claudeChild.node_key, claudeChild.tmux_session_id);
    expect(store.selectedNodeKey).toBe(claudeChild.node_key);
    expect(store.typeFilter).toBe('agy');

    // Turning off the preference switches back to strict filtering, and focusing claudeChild resets to 'all'
    store.preferences = { ...store.preferences, type_filter_whole_tree: false };
    expect(store.filteredRoots[0].children).toEqual([]);
    await store.focusNodeByKey(claudeChild.node_key, claudeChild.tmux_session_id);
    expect(store.typeFilter).toBe('all');
  });

  it('clears done -> idle on focus and updates unread count', () => {
    const n1 = makeNode({
      node_key: 'av:antigravity-cli:c1',
      tmux_session_id: '$1',
      state: 'done',
      unread_done: true,
    });
    const n2 = makeNode({
      node_key: 'av:antigravity-cli:c2',
      tmux_session_id: '$2',
      state: 'waiting_input',
      unread_done: false,
    });
    const tree: TreeResponse = {
      roots: [n1, n2],
      collapsed: [],
      unread_count: 2,
      projects: ['agentmux'],
      synced_at: '',
    };

    const cleared = clearDoneOnNodeInTree(tree, n1.node_key, '$1');
    expect(cleared.roots[0].state).toBe('idle');
    expect(cleared.roots[0].unread_done).toBe(false);
    expect(cleared.unread_count).toBe(1);
  });

  it('prioritizes waiting_input over done in jumpToNext and cycles through all pending nodes', () => {
    const doneNode = makeNode({
      node_key: 'n-done',
      tmux_session_id: '$1',
      state: 'done',
      unread_done: true,
    });
    const wait1 = makeNode({
      node_key: 'n-wait-1',
      tmux_session_id: '$2',
      state: 'waiting_input',
    });
    const wait2 = makeNode({
      node_key: 'n-wait-2',
      tmux_session_id: '$3',
      state: 'waiting_input',
    });

    expect(pickNextUrgentNode([doneNode, wait1, wait2], '', '')?.node_key).toBe('n-wait-1');
    expect(pickNextUrgentNode([doneNode, wait1, wait2], 'n-done', '$1')?.node_key).toBe('n-wait-1');
    expect(pickNextUrgentNode([doneNode, wait1, wait2], 'n-wait-1', '$2')?.node_key).toBe('n-wait-2');
    expect(pickNextUrgentNode([doneNode, wait1, wait2], 'n-wait-2', '$3')?.node_key).toBe('n-done');
    expect(pickNextUrgentNode([doneNode, wait1], 'n-wait-1', '$2')?.node_key).toBe('n-done');
    expect(pickNextUrgentNode([doneNode], '', '')?.node_key).toBe('n-done');
  });

  it('clears waiting_input and done via clearPendingOnNodeInTree and ignores ghost nodes in applyStateChangedToTree', () => {
    const waitNode = makeNode({
      node_key: 'av:antigravity-cli:c1',
      av_session_id: 'antigravity-cli:c1',
      tmux_session_id: '$10',
      state: 'waiting_input',
      state_detail: 'Proceed?',
    });
    const ghostAncestor = makeNode({
      node_key: 'av:antigravity-cli:c1',
      av_session_id: 'antigravity-cli:c1',
      kind: 'ghost',
      state: 'ghost',
      tmux_session_id: undefined,
      children: [
        makeNode({
          node_key: 'tmux:$11:100',
          tmux_session_id: '$11',
          state: 'idle',
        }),
      ],
    });
    expect(isNodePending(waitNode)).toBe(true);
    expect(isNodePending(ghostAncestor)).toBe(false);

    const tree: TreeResponse = {
      roots: [waitNode],
      collapsed: [],
      unread_count: 1,
      projects: ['agentmux'],
      synced_at: '',
    };
    const cleared = clearPendingOnNodeInTree(tree, waitNode.node_key, '$10');
    expect(cleared.roots[0].state).toBe('idle');
    expect(cleared.roots[0].state_detail).toBe('');
    expect(cleared.roots[0].unread_done).toBe(false);
    expect(cleared.unread_count).toBe(0);

    const ghostTree: TreeResponse = {
      roots: [ghostAncestor],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    const patched = applyStateChangedToTree(ghostTree, {
      node_key: 'av:antigravity-cli:c1',
      av_session_id: 'antigravity-cli:c1',
      state: 'waiting_input',
      detail: 'should not hit ghost',
      unread_done: false,
      unread_count: 0,
      should_notify: false,
      timestamp: '2026-12-12T17:00:00Z',
    });
    expect(patched.matched).toBe(false);
    expect(patched.tree.roots[0].state).toBe('ghost');
  });

  it('keeps PTY selection stable when node_key upgrades from tmux:... to av:...', () => {
    const upgradedNode = makeNode({
      node_key: 'av:antigravity-cli:uuid-999',
      av_session_id: 'antigravity-cli:uuid-999',
      tmux_session_id: '$117',
    });
    const tree: TreeResponse = {
      roots: [upgradedNode],
      collapsed: [],
      unread_count: 0,
      projects: [],
      synced_at: '',
    };

    const resolved = resolveSelectedNode(tree, '$117', 'tmux:$117:1700000');
    expect(resolved?.node_key).toBe('av:antigravity-cli:uuid-999');
    expect(resolved?.tmux_session_id).toBe('$117');
  });

  it('constructs derive payload with parent context interpolation and profile strategy', () => {
    const parent = makeNode({
      node_key: 'av:antigravity-cli:1234-abcd',
      av_session_id: 'antigravity-cli:1234-abcd',
      raw_cid: '1234-abcd',
      profile_id: 'agy3',
      cwd: '/home/whr/repo',
      project: 'demo',
    });

    expect(chooseDefaultProfile(parent, DEFAULT_PREFERENCES, DEFAULT_PROFILES)).toBe('agy3');
    expect(
      chooseDefaultProfile(
        parent,
        { ...DEFAULT_PREFERENCES, profile_strategy: 'fixed', default_profile: 'agy2' },
        DEFAULT_PROFILES,
      ),
    ).toBe('agy2');

    const prompt = interpolateContextPrompt(
      '前序会话 ID: {{parent_cid}}，继续：',
      parent,
    );
    expect(prompt).toBe('前序会话 ID: 1234-abcd，继续：');

    const payload = buildDerivePayload({
      parent,
      project: 'demo',
      cwd: '/home/whr/repo',
      agentType: 'agy',
      profileId: 'agy3',
      launchMode: 'direct',
      name: '',
      injectContext: true,
      contextPrompt: prompt,
      initialTask: '修复测试',
    });
    expect(payload).toEqual({
      parent_node_key: 'av:antigravity-cli:1234-abcd',
      parent_av_session_id: 'antigravity-cli:1234-abcd',
      project: 'demo',
      cwd: '/home/whr/repo',
      agent_type: 'agy',
      profile_id: 'agy3',
      launch_mode: 'direct',
      name: undefined,
      inject_context: true,
      context_prompt: '前序会话 ID: 1234-abcd，继续：',
      initial_task: '修复测试',
    });
  });

  it('applies SSE state_changed events to matching tree node', () => {
    const node = makeNode({
      node_key: 'av:antigravity-cli:c1',
      tmux_session_id: '$5',
      state: 'working',
    });
    const tree: TreeResponse = {
      roots: [node],
      collapsed: [],
      unread_count: 0,
      projects: [],
      synced_at: '',
    };

    const res = applyStateChangedToTree(tree, {
      node_key: 'av:antigravity-cli:c1',
      tmux_session_id: '$5',
      state: 'waiting_input',
      detail: 'Allow bash?',
      unread_done: false,
      unread_count: 1,
      should_notify: true,
      timestamp: '2026-12-11T18:00:00Z',
    });

    expect(res.matched).toBe(true);
    expect(res.tree.roots[0].state).toBe('waiting_input');
    expect(res.tree.roots[0].state_detail).toBe('Allow bash?');
    expect(res.tree.unread_count).toBe(1);
  });
});

describe('AppStore integration with mocked fetch', () => {
  beforeEach(() => {
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('preserves selectedTmuxSessionID when refreshTree upgrades node_key; the initial auto-select keeps done unread (R3-M-08)', async () => {
    const store = new AppStore();
    const initialTree: TreeResponse = {
      roots: [
        makeNode({
          node_key: 'tmux:$117:1700',
          tmux_session_id: '$117',
          state: 'done',
          unread_done: true,
        }),
      ],
      collapsed: [],
      unread_count: 1,
      projects: ['agentmux'],
      synced_at: '',
    };

    const upgradedTree: TreeResponse = {
      roots: [
        makeNode({
          node_key: 'av:antigravity-cli:cid-117',
          av_session_id: 'antigravity-cli:cid-117',
          tmux_session_id: '$117',
          state: 'idle',
          unread_done: false,
        }),
      ],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    const fetchMock = vi
      .fn()
      // refreshTree #1
      .mockResolvedValueOnce(new Response(JSON.stringify(initialTree), { status: 200 }))
      // refreshTree #2 (upgraded node_key)
      .mockResolvedValueOnce(new Response(JSON.stringify(upgradedTree), { status: 200 }));

    vi.stubGlobal('fetch', fetchMock);

    await store.refreshTree();
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('$117');
    // R3-M-08: picking a session on load is not looking at it: no focus POST, still unread.
    expect(store.tree.unread_count).toBe(1);
    expect(store.tree.roots[0].state).toBe('done');
    expect(fetchMock).toHaveBeenCalledTimes(1);

    await store.refreshTree();
    expect(store.selectedTmuxSessionID).toBe('$117');
    expect(store.selectedNodeKey).toBe('av:antigravity-cli:cid-117');
  });

  it('surfaces ApiError via actionError and toastMessage on failed node actions', async () => {
    const store = new AppStore();
    const liveNode = makeNode({
      node_key: 'av:antigravity-cli:c1',
      av_session_id: 'antigravity-cli:c1',
      tmux_session_id: '$9',
    });
    const ghostNode = makeNode({
      node_key: 'av:antigravity-cli:g1',
      kind: 'ghost',
      av_session_id: 'antigravity-cli:g1',
      raw_cid: 'g1',
      tmux_session_id: undefined,
    });

    const fetchMock = vi.fn().mockImplementation(async () =>
      new Response(JSON.stringify({ error: 'backend failed' }), { status: 500 }),
    );
    vi.stubGlobal('fetch', fetchMock);

    expect(await store.collapseNode(liveNode)).toBe(false);
    expect(store.actionError).toContain('backend failed');
    expect(store.toastMessage).toContain('backend failed');

    expect(await store.restoreNode(liveNode)).toBe(false);
    expect(store.actionError).toContain('恢复终端失败');

    expect(await store.unparentNode(liveNode)).toBe(false);
    expect(store.actionError).toContain('解除父子关系失败');

    expect(await store.killNode(liveNode)).toBe(false);
    expect(store.actionError).toContain('销毁终端失败');

    expect(await store.reviveGhostNode(ghostNode)).toBeNull();
    expect(store.actionError).toContain('复活终端失败');
  });

  it('ignores out-of-order stale refreshTree responses and clears selection when exited session vanishes', async () => {
    const store = new AppStore();
    const withThree: TreeResponse = {
      roots: [
        makeNode({ node_key: 'tmux:$1:100', tmux_session_id: '$1', title: 'agentmux-1', agent_type: 'shell' }),
        makeNode({ node_key: 'tmux:$3:300', tmux_session_id: '$3', title: 'agentmux-3', agent_type: 'shell' }),
      ],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    const withoutThree: TreeResponse = {
      roots: [
        makeNode({ node_key: 'tmux:$1:100', tmux_session_id: '$1', title: 'agentmux-1', agent_type: 'shell' }),
      ],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    let resolveFirst!: (res: Response) => void;
    let resolveSecond!: (res: Response) => void;
    const p1 = new Promise<Response>((r) => {
      resolveFirst = r;
    });
    const p2 = new Promise<Response>((r) => {
      resolveSecond = r;
    });

    const fetchMock = vi
      .fn()
      // Initial load
      .mockResolvedValueOnce(new Response(JSON.stringify(withThree), { status: 200 }))
      // Focus POST for auto-selected $1
      .mockResolvedValueOnce(new Response(JSON.stringify({ unread_count: 0, state: 'shell' }), { status: 200 }))
      // Focus POST for selecting $3
      .mockResolvedValueOnce(new Response(JSON.stringify({ unread_count: 0, state: 'shell' }), { status: 200 }))
      // Overlapping refresh #1 (stale) and #2 (fresh without $3)
      .mockReturnValueOnce(p1)
      .mockReturnValueOnce(p2);

    vi.stubGlobal('fetch', fetchMock);

    await store.refreshTree();
    await store.selectNode(withThree.roots[1]);
    expect(store.selectedTmuxSessionID).toBe('$3');

    const r1 = store.refreshTree(false);
    const r2 = store.refreshTree(false);
    expect(store.loadingTree).toBe(true);

    // Newer refresh resolves first without $3; older refresh resolves later with stale $3.
    resolveSecond(new Response(JSON.stringify(withoutThree), { status: 200 }));
    await r2;
    expect(store.loadingTree).toBe(true);
    expect(store.tree.roots.map((n) => n.tmux_session_id)).toEqual(['$1']);
    expect(store.selectedTmuxSessionID).toBe('');

    resolveFirst(new Response(JSON.stringify(withThree), { status: 200 }));
    await r1;
    expect(store.loadingTree).toBe(false);
    // Stale response must NOT bring $3 back!
    expect(store.tree.roots.map((n) => n.tmux_session_id)).toEqual(['$1']);
  });

  it('clamps font size and debounces rapid adjustFontSize persistence requests', async () => {
    vi.useFakeTimers();
    try {
      expect(clampFontSize(5)).toBe(MIN_FONT_SIZE);
      expect(clampFontSize(40)).toBe(MAX_FONT_SIZE);
      expect(clampFontSize(Number.NaN)).toBe(DEFAULT_FONT_SIZE);

      const store = new AppStore();
      const fetchMock = vi.fn().mockImplementation(async (_url: string, init?: RequestInit) => {
        const body = init?.body ? JSON.parse(String(init.body)) : {};
        return new Response(
          JSON.stringify({ ...DEFAULT_PREFERENCES, ...body }),
          { status: 200 },
        );
      });
      vi.stubGlobal('fetch', fetchMock);

      expect(store.adjustFontSize(1, true)).toBe(15);
      expect(store.adjustFontSize(1, true)).toBe(16);
      expect(store.adjustFontSize(1, true)).toBe(17);
      expect(store.preferences.font_size).toBe(17);
      expect(store.toastMessage).toBe('终端字号: 17px');
      // Not persisted yet while rapid zooming continues
      expect(fetchMock).toHaveBeenCalledTimes(0);

      await vi.advanceTimersByTimeAsync(300);
      expect(fetchMock).toHaveBeenCalledTimes(1);
      const [, init] = fetchMock.mock.calls[0] as [string, RequestInit];
      expect(JSON.parse(String(init.body))).toEqual({ font_size: 17 });

      // Reaching max bound shows limit feedback without extra PUT
      store.preferences = { ...store.preferences, font_size: MAX_FONT_SIZE };
      expect(store.adjustFontSize(1, true)).toBe(MAX_FONT_SIZE);
      expect(store.toastMessage).toBe(`终端字号已达最大 (${MAX_FONT_SIZE}px)`);
      await vi.advanceTimersByTimeAsync(300);
      expect(fetchMock).toHaveBeenCalledTimes(1);

      // Manual savePreferences cancels any pending debounced font-size PUT
      store.adjustFontSize(-1, false);
      expect(store.preferences.font_size).toBe(MAX_FONT_SIZE - 1);
      await store.savePreferences({ ...store.preferences, font_size: 18 });
      expect(fetchMock).toHaveBeenCalledTimes(2);
      await vi.advanceTimersByTimeAsync(300);
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(store.preferences.font_size).toBe(18);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe('cross-project workspaces with whole-tree inclusion and hierarchy preservation', () => {
  const leafC = makeNode({
    node_key: 'av:antigravity-cli:leaf-c',
    av_session_id: 'antigravity-cli:leaf-c',
    tmux_session_id: '$31',
    project: 'web-ui',
    title: 'frontend-fix',
    state: 'waiting_input',
  });
  const childB = makeNode({
    node_key: 'av:antigravity-cli:child-b',
    av_session_id: 'antigravity-cli:child-b',
    tmux_session_id: '$30',
    project: 'api-server',
    title: 'api-contract',
    children: [leafC],
  });
  const siblingD = makeNode({
    node_key: 'av:antigravity-cli:sibling-d',
    av_session_id: 'antigravity-cli:sibling-d',
    tmux_session_id: '$32',
    project: 'api-server',
    title: 'api-tests',
  });
  const rootTree1 = makeNode({
    node_key: 'av:antigravity-cli:root-a',
    kind: 'ghost',
    state: 'ghost',
    av_session_id: 'antigravity-cli:root-a',
    project: 'api-server',
    title: 'auth-epic',
    children: [childB, siblingD],
  });

  const rootTree2 = makeNode({
    node_key: 'tmux:$40:1700000040',
    tmux_session_id: '$40',
    tmux_created_at: 1700000040,
    project: 'infra-ops',
    title: 'deploy-shell',
    agent_type: 'shell',
    state: 'idle',
  });

  const rootTree3 = makeNode({
    node_key: 'av:antigravity-cli:unrelated',
    av_session_id: 'antigravity-cli:unrelated',
    tmux_session_id: '$50',
    project: 'other-proj',
    title: 'unrelated-task',
  });

  const roots = [rootTree1, rootTree2, rootTree3];

  it('pulls in the entire session tree with full hierarchy when any interior or leaf node is in the workspace', () => {
    const ws: Workspace = {
      id: 'ws_1',
      name: 'Release Sprint',
      color: '#6e8efb',
      description: '',
      sort_order: 0,
      created_at: '',
      updated_at: '',
      members: [
        // Only leafC from tree1 and rootTree2 from infra-ops are listed
        { member_key: 'av:antigravity-cli:leaf-c', av_session_id: 'antigravity-cli:leaf-c' },
        { member_key: 'tmux:$40:1700000040', tmux_session_id: '$40', tmux_created_at: 1700000040 },
      ],
    };

    const included = filterRootsByWorkspace(roots, ws);
    expect(included.map((n) => n.node_key)).toEqual([
      'av:antigravity-cli:root-a',
      'tmux:$40:1700000040',
    ]);
    // Hierarchy of rootTree1 (root -> [childB -> [leafC], siblingD]) is preserved verbatim
    expect(included[0].children.map((c) => c.node_key)).toEqual([
      'av:antigravity-cli:child-b',
      'av:antigravity-cli:sibling-d',
    ]);
    expect(included[0].children[0].children.map((c) => c.node_key)).toEqual([
      'av:antigravity-cli:leaf-c',
    ]);
    expect(countWorkspaceUnread(roots, ws)).toBe(1);
  });

  it('anchors workspace additions on the containing root and collects all tree keys for clean removal', () => {
    const memberFromLeaf = buildWorkspaceMemberForTree(roots, leafC);
    expect(memberFromLeaf.member_key).toBe('av:antigravity-cli:root-a');
    expect(memberFromLeaf.av_session_id).toBe('antigravity-cli:root-a');

    const removal = collectTreeRemovalPayload(roots, childB);
    expect(removal.av_session_ids).toEqual(
      expect.arrayContaining([
        'antigravity-cli:root-a',
        'antigravity-cli:child-b',
        'antigravity-cli:leaf-c',
        'antigravity-cli:sibling-d',
      ]),
    );
    expect(removal.tmux_session_ids).toEqual(expect.arrayContaining(['$30', '$31', '$32']));
  });

  it('records every node of the tree so the children stay in the workspace after the root is killed', () => {
    const members = buildWorkspaceMembersForTree(roots, leafC);
    expect(members.map((m) => m.member_key)).toEqual([
      'av:antigravity-cli:root-a',
      'av:antigravity-cli:child-b',
      'av:antigravity-cli:leaf-c',
      'av:antigravity-cli:sibling-d',
    ]);
    expect(members[1]).toMatchObject({ av_session_id: 'antigravity-cli:child-b', tmux_session_id: '$30' });

    // The root is killed and its ghost cannot be rebuilt: the children become top-level trees.
    const ws: Workspace = {
      id: 'ws_2',
      name: 'Auth',
      color: '#6e8efb',
      description: '',
      sort_order: 0,
      created_at: '',
      updated_at: '',
      members,
    };
    const split = [childB, siblingD, rootTree2, rootTree3];
    expect(filterRootsByWorkspace(split, ws).map((n) => n.node_key)).toEqual([
      'av:antigravity-cli:child-b',
      'av:antigravity-cli:sibling-d',
    ]);
    // A root anchor alone (the old behaviour) loses the whole tree.
    expect(filterRootsByWorkspace(split, { ...ws, members: [members[0]] })).toEqual([]);
  });

  it('includes workspace_id in derive payload when creating a root inside an active workspace', () => {
    const payload = buildDerivePayload({
      parent: null,
      project: 'web-ui',
      cwd: '/tmp/web',
      agentType: 'agy',
      profileId: 'agy',
      launchMode: 'direct',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
      workspaceId: 'ws_1',
    });
    expect(payload.workspace_id).toBe('ws_1');
  });
});

describe('auto-update prompt helpers', () => {
  const baseStatus: UpdateStatus = {
    current_version: 'v0.1.2',
    latest_version: 'v0.1.3',
    update_available: true,
    state: 'available',
    can_self_update: true,
  };

  it('shows update prompt banner only when update is available and neither skipped nor dismissed', () => {
    expect(shouldShowUpdateBanner(baseStatus, '', false)).toBe(true);
    expect(shouldShowUpdateBanner(baseStatus, '', true)).toBe(false);
    expect(shouldShowUpdateBanner(baseStatus, 'v0.1.3', false)).toBe(false);
    expect(shouldShowUpdateBanner({ ...baseStatus, skipped_version: 'v0.1.3' }, '', false)).toBe(false);
    expect(shouldShowUpdateBanner(baseStatus, 'v0.1.2', false)).toBe(true);
    expect(shouldShowUpdateBanner({ ...baseStatus, update_available: false }, '', false)).toBe(false);
    expect(shouldShowUpdateBanner({ ...baseStatus, state: 'downloading' }, '', false)).toBe(false);
    expect(shouldShowUpdateBanner({ ...baseStatus, state: 'restarting' }, '', false)).toBe(false);
    expect(shouldShowUpdateBanner(null, '', false)).toBe(false);
  });

  it('formats byte sizes cleanly', () => {
    expect(formatByteSize(0)).toBe('0 B');
    expect(formatByteSize(512)).toBe('512 B');
    expect(formatByteSize(2048)).toBe('2.0 KB');
    expect(formatByteSize(5 * 1024 * 1024)).toBe('5.00 MB');
  });
});

describe('live terminal navigation history and same-project quick terminal creation', () => {
  beforeEach(() => {
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('tracks live terminal navigation history, branches cleanly, skips closed sessions, and ignores ghosts', async () => {
    const store = new AppStore();
    const nodeA = makeNode({
      node_key: 'tmux:$1:100',
      tmux_session_id: '$1',
      title: 'alpha-1',
      project: 'alpha',
    });
    const nodeB = makeNode({
      node_key: 'tmux:$2:200',
      tmux_session_id: '$2',
      title: 'beta-1',
      project: 'beta',
    });
    const nodeC = makeNode({
      node_key: 'tmux:$3:300',
      tmux_session_id: '$3',
      title: 'gamma-1',
      project: 'gamma',
    });
    const ghostG = makeNode({
      node_key: 'av:antigravity-cli:ghost-1',
      kind: 'ghost',
      state: 'ghost',
      tmux_session_id: undefined,
      title: 'old-ghost',
    });

    const tree3: TreeResponse = {
      roots: [nodeA, nodeB, nodeC, ghostG],
      collapsed: [],
      unread_count: 0,
      projects: ['alpha', 'beta', 'gamma'],
      synced_at: '',
    };

    const fetchMock = vi.fn().mockImplementation(async () =>
      new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
    );
    vi.stubGlobal('fetch', fetchMock);

    store.tree = tree3;
    await store.selectNode(nodeA);
    await store.selectNode(nodeB);
    await store.selectNode(nodeC);

    expect(store.navHistory.map((e) => e.tmuxSessionId)).toEqual(['$1', '$2', '$3']);
    expect(store.navHistoryIndex).toBe(2);
    expect(store.canNavigateBack).toBe(true);
    expect(store.canNavigateForward).toBe(false);

    // Selecting a ghost does not add a ghost entry; Alt+Left jumps back to the last live terminal C
    await store.selectNode(ghostG);
    expect(store.navHistory.map((e) => e.tmuxSessionId)).toEqual(['$1', '$2', '$3']);
    expect(await store.navigateBack()).toBe(true);
    expect(store.selectedTmuxSessionID).toBe('$3');
    expect(store.navHistoryIndex).toBe(2);

    // Navigate back C -> B -> A and forward A -> B
    expect(await store.navigateBack()).toBe(true);
    expect(store.selectedTmuxSessionID).toBe('$2');
    expect(store.canNavigateBack).toBe(true);
    expect(store.canNavigateForward).toBe(true);

    expect(await store.navigateBack()).toBe(true);
    expect(store.selectedTmuxSessionID).toBe('$1');
    expect(store.canNavigateBack).toBe(false);
    expect(store.canNavigateForward).toBe(true);

    expect(await store.navigateForward()).toBe(true);
    expect(store.selectedTmuxSessionID).toBe('$2');

    // If B is killed while history is [A, B, C] and we're on C, navigating back skips dead B and lands on A
    await store.navigateForward();
    expect(store.selectedTmuxSessionID).toBe('$3');
    store.tree = {
      ...tree3,
      roots: [nodeA, nodeC],
    };
    expect(await store.navigateBack()).toBe(true);
    expect(store.selectedTmuxSessionID).toBe('$1');
    expect(store.navHistoryIndex).toBe(0);

    // Selecting a new terminal while at index 0 truncates forward history
    const nodeD = makeNode({
      node_key: 'tmux:$4:400',
      tmux_session_id: '$4',
      title: 'delta-1',
    });
    store.tree = { ...tree3, roots: [nodeA, nodeC, nodeD] };
    await store.selectNode(nodeD);
    expect(store.navHistory.map((e) => e.tmuxSessionId)).toEqual(['$1', '$4']);
    expect(store.canNavigateForward).toBe(false);
  });

  it('builds pure history helpers without duplicates', () => {
    const step1 = pushTerminalHistory([], -1, {
      tmuxSessionId: '$1',
      nodeKey: 'tmux:$1:100',
      title: 's1',
      project: 'p1',
    });
    const step2 = pushTerminalHistory(step1.history, step1.index, {
      tmuxSessionId: '$1',
      nodeKey: 'av:antigravity-cli:c1',
      title: 'renamed',
      project: 'p1',
    });
    expect(step2.history).toHaveLength(1);
    expect(step2.history[0].nodeKey).toBe('av:antigravity-cli:c1');
    expect(step2.history[0].title).toBe('renamed');

    const tree: TreeResponse = {
      roots: [makeNode({ node_key: 'av:antigravity-cli:c1', tmux_session_id: '$1' })],
      collapsed: [],
      unread_count: 0,
      projects: [],
      synced_at: '',
    };
    expect(findNavHistoryTarget(tree, step2.history, 0, -1, '$1', 'av:antigravity-cli:c1')).toBeNull();
  });

  it('creates a new independent root terminal in the current terminal project and records history', async () => {
    const store = new AppStore();
    store.preferences = {
      ...DEFAULT_PREFERENCES,
      launch_mode: 'shell',
    };
    store.workspaces = [
      {
        id: 'ws_demo',
        name: 'Demo WS',
        color: '#6e8efb',
        description: '',
        sort_order: 0,
        members: [],
        created_at: '',
        updated_at: '',
      },
    ];
    store.activeWorkspaceId = 'ws_demo';

    const currentNode = makeNode({
      node_key: 'av:antigravity-cli:parent-1',
      av_session_id: 'antigravity-cli:parent-1',
      tmux_session_id: '$10',
      project: 'agentmux',
      cwd: '/home/whr/projects/agentmux',
      agent_type: 'agy',
      profile_id: 'agy3',
      title: 'agentmux-1',
    });

    const newNode = makeNode({
      node_key: 'tmux:$11:1700000111',
      tmux_session_id: '$11',
      project: 'agentmux',
      cwd: '/home/whr/projects/agentmux',
      agent_type: 'agy',
      profile_id: 'agy3',
      title: 'agentmux-2',
    });

    const values = buildQuickProjectDeriveValues(
      currentNode,
      store.activeWorkspace,
      '',
      [],
      store.preferences,
      DEFAULT_PROFILES,
    );
    expect(values).toEqual({
      parent: null,
      project: 'agentmux',
      cwd: '/home/whr/projects/agentmux',
      agentType: 'agy',
      profileId: 'agy3',
      launchMode: 'shell',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
      workspaceId: 'ws_demo',
    });

    // Claude and shell inheritance checks
    const claudeValues = buildQuickProjectDeriveValues(
      makeNode({ agent_type: 'claude', profile_id: 'claude', project: 'p', cwd: '/p' }),
      null,
      '',
      [],
      DEFAULT_PREFERENCES,
      DEFAULT_PROFILES,
    );
    expect(claudeValues?.agentType).toBe('claude');
    expect(claudeValues?.profileId).toBe('claude');

    const shellValues = buildQuickProjectDeriveValues(
      makeNode({ agent_type: 'shell', profile_id: '', project: 'p', cwd: '/p' }),
      null,
      '',
      [],
      DEFAULT_PREFERENCES,
      DEFAULT_PROFILES,
    );
    expect(shellValues?.agentType).toBe('shell');
    expect(shellValues?.profileId).toBe('');

    const fetchMock = vi
      .fn()
      // selectNode focus POST
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
      )
      // deriveSession POST
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            node_key: 'tmux:$11:1700000111',
            tmux_session_id: '$11',
            tmux_session_name: 'agentmux-2',
          }),
          { status: 200 },
        ),
      )
      // refreshTree GET
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            roots: [currentNode, newNode],
            collapsed: [],
            unread_count: 0,
            projects: ['agentmux'],
            synced_at: '',
          }),
          { status: 200 },
        ),
      )
      // loadWorkspaces GET
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ workspaces: store.workspaces }), { status: 200 }),
      )
      // submitDerive -> M-12 focus POST for newly created $11
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
      )
      // navigateBack focus POST for $10
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
      );
    vi.stubGlobal('fetch', fetchMock);

    store.tree = {
      roots: [currentNode],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    await store.selectNode(currentNode);

    const created = await store.quickCreateTerminalInCurrentProject();
    expect(created?.tmux_session_id).toBe('$11');
    expect(store.selectedTmuxSessionID).toBe('$11');
    expect(store.toastMessage).toContain('agentmux-2');

    // Verify M-12 focus POST was sent for the newly created $11 session
    const newFocusCall = fetchMock.mock.calls[4] as [string, RequestInit];
    expect(newFocusCall[0]).toBe('./api/focus');
    expect(JSON.parse(String(newFocusCall[1].body))).toEqual({
      client_id: store.clientId,
      node_key: 'tmux:$11:1700000111',
      tmux_session_id: '$11',
    });

    // Verify derive POST payload had no parent and included workspace_id
    const deriveCall = fetchMock.mock.calls[1] as [string, RequestInit];
    const sentPayload = JSON.parse(String(deriveCall[1].body));
    expect(sentPayload.parent_node_key).toBeUndefined();
    expect(sentPayload.parent_av_session_id).toBeUndefined();
    expect(sentPayload.inject_context).toBe(false);
    expect(sentPayload.project).toBe('agentmux');
    expect(sentPayload.cwd).toBe('/home/whr/projects/agentmux');
    expect(sentPayload.workspace_id).toBe('ws_demo');

    // Pressing Alt+Left immediately returns to $10
    expect(await store.navigateBack()).toBe(true);
    expect(store.selectedTmuxSessionID).toBe('$10');
  });

  it('toggles sidebar state via executeShortcutAction', () => {
    const store = new AppStore();
    expect(store.sidebarCollapsed).toBe(false);
    store.executeShortcutAction('toggle_sidebar');
    expect(store.sidebarCollapsed).toBe(true);
    store.executeShortcutAction('toggle_sidebar');
    expect(store.sidebarCollapsed).toBe(false);
  });
});

describe('window focus lifecycle and desktop active session sync', () => {
  beforeEach(() => {
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('clears server focus on window blur and re-claims + clears done on window focus', async () => {
    const store = new AppStore();
    const invokeMock = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal('window', {
      __TAURI__: { core: { invoke: invokeMock } },
    });

    const node = makeNode({
      node_key: 'av:antigravity-cli:c1',
      av_session_id: 'antigravity-cli:c1',
      tmux_session_id: '$10',
      state: 'working',
    });
    store.tree = {
      roots: [node],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    const fetchMock = vi
      .fn()
      // selectNode -> POST /api/focus
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'working' }), { status: 200 }),
      )
      // blur -> POST /api/focus { clear: true }
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: '' }), { status: 200 }),
      )
      // refocus -> POST /api/focus
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
      );
    vi.stubGlobal('fetch', fetchMock);

    await store.selectNode(node);
    expect(invokeMock).toHaveBeenCalledWith('set_active_session', {
      nodeKey: 'av:antigravity-cli:c1',
      tmuxSessionId: '$10',
      avSessionId: 'antigravity-cli:c1',
    });
    expect(fetchMock).toHaveBeenCalledTimes(1);

    // Window loses focus -> clears server focus
    await store.handleWindowFocusChange(false);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    const [, blurInit] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(JSON.parse(String(blurInit.body))).toEqual({
      client_id: store.clientId,
      clear: true,
    });

    // While unfocused, session becomes done via SSE
    store.tree = {
      ...store.tree,
      roots: [{ ...node, state: 'done', unread_done: true }],
      unread_count: 1,
    };

    // Window regains focus -> re-claims server focus and clears done -> idle
    await store.handleWindowFocusChange(true);
    expect(fetchMock).toHaveBeenCalledTimes(3);
    const [, focusInit] = fetchMock.mock.calls[2] as [string, RequestInit];
    expect(JSON.parse(String(focusInit.body))).toEqual({
      client_id: store.clientId,
      node_key: 'av:antigravity-cli:c1',
      tmux_session_id: '$10',
    });
    expect(store.tree.roots[0].state).toBe('idle');
    expect(store.tree.unread_count).toBe(0);
  });

  it('does not claim server focus when selecting a node while window is unfocused', async () => {
    const store = new AppStore();
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ unread_count: 1, state: '' }), { status: 200 }),
    );
    vi.stubGlobal('fetch', fetchMock);

    await store.handleWindowFocusChange(false);
    fetchMock.mockClear();

    const node = makeNode({
      node_key: 'av:antigravity-cli:c2',
      tmux_session_id: '$20',
      state: 'done',
      unread_done: true,
    });
    store.tree = {
      roots: [node],
      collapsed: [],
      unread_count: 1,
      projects: ['agentmux'],
      synced_at: '',
    };

    await store.selectNode(node);
    expect(fetchMock).not.toHaveBeenCalled();
    expect(store.selectedNodeKey).toBe('av:antigravity-cli:c2');
    expect(store.tree.roots[0].state).toBe('done');
  });
});

describe('per-workspace sidebar project tag toggle and Ctrl+P shortcut', () => {
  let storageMap: Map<string, string>;

  beforeEach(() => {
    storageMap = new Map<string, string>();
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storageMap.get(key) ?? null,
      setItem: (key: string, value: string) => {
        storageMap.set(key, String(value));
      },
      removeItem: (key: string) => {
        storageMap.delete(key);
      },
    });
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function ws(id: string, name: string): Workspace {
    return {
      id,
      name,
      color: '#6e8efb',
      description: '',
      sort_order: 0,
      members: [],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    };
  }

  it('remembers the project tag toggle per workspace in localStorage, without calling the preferences API', () => {
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);

    const store = new AppStore();
    store.workspaces = [ws('ws-1', 'Alpha'), ws('ws-2', 'Beta')];
    expect(store.showProjectTags).toBe(true);
    expect(store.shortcuts.toggle_project_tags).toBe('Ctrl+Shift+L');
    expect(store.getShortcutLabel('toggle_project_tags')).toBe('Ctrl+Shift+L');

    store.selectWorkspace('ws-1');
    expect(store.toggleProjectTags(true)).toBe(false);
    expect(store.showProjectTags).toBe(false);
    expect(store.toastMessage).toContain('工作区「Alpha」已隐藏终端末尾项目名');

    // Other scopes keep their own choice
    store.selectWorkspace('ws-2');
    expect(store.showProjectTags).toBe(true);
    store.selectAllScope('');
    expect(store.showProjectTags).toBe(true);
    store.selectWorkspace('ws-1');
    expect(store.showProjectTags).toBe(false);

    expect(JSON.parse(storageMap.get(HIDDEN_PROJECT_TAGS_STORAGE_KEY)!)).toEqual(['ws-1']);
    expect(fetchMock).not.toHaveBeenCalled();

    // A freshly initialized store hydrates the per-workspace choice from localStorage
    const rehydrated = new AppStore();
    rehydrated.workspaces = [ws('ws-1', 'Alpha'), ws('ws-2', 'Beta')];
    rehydrated.selectWorkspace('ws-1');
    expect(rehydrated.showProjectTags).toBe(false);

    // Shortcut execution toggles only the active workspace back on
    rehydrated.executeShortcutAction('toggle_project_tags');
    expect(rehydrated.showProjectTags).toBe(true);
    expect(rehydrated.toastMessage).toContain('工作区「Alpha」已显示终端末尾项目名');
    rehydrated.selectAllScope('');
    rehydrated.executeShortcutAction('toggle_project_tags');
    expect(rehydrated.toastMessage).toContain('「全部」视图已隐藏终端末尾项目名');
    expect(JSON.parse(storageMap.get(HIDDEN_PROJECT_TAGS_STORAGE_KEY)!)).toEqual(['__all__']);
  });

  it('migrates the former global hide switch to every workspace and drops deleted workspaces', async () => {
    storageMap.set(LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY, '0');
    const fetchMock = vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      if (String(url).includes('/api/workspaces') && init?.method === 'DELETE') {
        return new Response(null, { status: 204 });
      }
      return new Response(
        JSON.stringify({ workspaces: [ws('ws-1', 'Alpha'), ws('ws-2', 'Beta')] }),
        { status: 200 },
      );
    });
    vi.stubGlobal('fetch', fetchMock);

    const store = new AppStore();
    // Before workspaces load, the "全部" scope already honors the former global switch
    expect(store.showProjectTags).toBe(false);

    await store.loadWorkspaces();
    expect(store.hiddenProjectTagScopes).toEqual(['__all__', 'ws-1', 'ws-2']);
    expect(storageMap.has(LEGACY_SHOW_PROJECT_TAGS_STORAGE_KEY)).toBe(false);

    store.selectWorkspace('ws-2');
    expect(store.showProjectTags).toBe(false);
    store.toggleProjectTags();
    expect(store.showProjectTags).toBe(true);
    store.selectWorkspace('ws-1');
    expect(store.showProjectTags).toBe(false);

    // Migration runs once: reloading keeps ws-2's own choice
    const rehydrated = new AppStore();
    await rehydrated.loadWorkspaces();
    rehydrated.selectWorkspace('ws-2');
    expect(rehydrated.showProjectTags).toBe(true);

    expect(await rehydrated.removeWorkspace('ws-1')).toBe(true);
    expect(rehydrated.hiddenProjectTagScopes).toEqual(['__all__']);
    expect(JSON.parse(storageMap.get(HIDDEN_PROJECT_TAGS_STORAGE_KEY)!)).toEqual(['__all__']);
  });
});

describe('jumpToNextUrgent cross-workspace cycling and manual clearPendingNode', () => {
  beforeEach(() => {
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('escapes active workspace to jump to global pending sessions and clears waiting_input manually', async () => {
    const store = new AppStore();
    const inWsWait = makeNode({
      node_key: 'av:antigravity-cli:ws-wait',
      av_session_id: 'antigravity-cli:ws-wait',
      tmux_session_id: '$151',
      project: 'agentmux',
      title: 'ws-wait-session',
      state: 'waiting_input',
      state_detail: 'Confirm?',
    });
    const outsideDone = makeNode({
      node_key: 'av:antigravity-cli:outside-done',
      av_session_id: 'antigravity-cli:outside-done',
      tmux_session_id: '$160',
      project: 'chat',
      title: 'outside-chat',
      state: 'done',
      unread_done: true,
    });
    store.workspaces = [
      {
        id: 'ws_1',
        name: 'agentmux',
        color: '#6e8efb',
        description: '',
        sort_order: 0,
        created_at: '',
        updated_at: '',
        members: [
          {
            member_key: 'av:antigravity-cli:ws-wait',
            av_session_id: 'antigravity-cli:ws-wait',
            tmux_session_id: '$151',
          },
        ],
      },
    ];
    store.activeWorkspaceId = 'ws_1';
    store.tree = {
      roots: [inWsWait, outsideDone],
      collapsed: [],
      unread_count: 2,
      projects: ['agentmux', 'chat'],
      synced_at: '',
    };

    const fetchMock = vi
      .fn()
      // 1st jump -> select inWsWait -> POST /api/focus
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 2, state: 'waiting_input' }), { status: 200 }),
      )
      // 2nd jump -> escapes ws_1 to outsideDone -> POST /api/focus (clears done)
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 1, state: 'idle' }), { status: 200 }),
      )
      // manual clearPendingNode on inWsWait -> POST /api/sessions/$151/clear-pending
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({ ok: true, cleared: true, state: 'idle', unread_count: 0 }),
          { status: 200 },
        ),
      );
    vi.stubGlobal('fetch', fetchMock);

    // 1st click jumps to waiting_input inside active workspace
    await store.jumpToNextUrgent();
    expect(store.selectedTmuxSessionID).toBe('$151');
    expect(store.activeWorkspaceId).toBe('ws_1');

    // 2nd click sees $151 is the only pending node in ws_1 and already selected -> escapes to $160
    await store.jumpToNextUrgent();
    expect(store.selectedTmuxSessionID).toBe('$160');
    expect(store.activeWorkspaceId).toBe('');
    expect(store.tree.unread_count).toBe(1);

    // Manual clearPendingNode clears waiting_input on $151 to idle
    const ok = await store.clearPendingNode(inWsWait);
    expect(ok).toBe(true);
    expect(store.tree.roots[0].state).toBe('idle');
    expect(store.tree.roots[0].state_detail).toBe('');
    expect(store.tree.unread_count).toBe(0);
    expect(store.toastMessage).toContain('已清除');
  });
});

describe('server self-update restart polling and modal close lifecycle', () => {
  beforeEach(() => {
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('keeps restart health polling alive across SSE reconnects and reloads once new version is up', async () => {
    vi.useFakeTimers();

    class FakeEventSource {
      static instances: FakeEventSource[] = [];
      onopen: (() => void) | null = null;
      onerror: (() => void) | null = null;
      closed = false;
      listeners = new Map<string, Array<(ev: MessageEvent) => void>>();

      constructor(public url: string) {
        FakeEventSource.instances.push(this);
      }

      addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
        const list = this.listeners.get(type) ?? [];
        list.push(cb);
        this.listeners.set(type, list);
      }

      emit(type: string, data: unknown): void {
        const list = this.listeners.get(type) ?? [];
        for (const cb of list) {
          cb({ data: JSON.stringify(data) } as MessageEvent);
        }
      }

      close(): void {
        this.closed = true;
      }
    }

    const reloadMock = vi.fn();
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', {
      location: {
        href: 'https://av.whrpc/term/',
        reload: reloadMock,
      },
    });

    let healthCalls = 0;
    const fetchMock = vi.fn().mockImplementation(async (input: string) => {
      if (String(input).includes('/api/health')) {
        healthCalls += 1;
        // First two health polls fail while systemd RestartSec=3 restarts the server
        if (healthCalls <= 2) {
          throw new Error('ECONNREFUSED');
        }
        return new Response(JSON.stringify({ status: 'ok', version: 'v0.2.7' }), { status: 200 });
      }
      if (String(input).includes('/api/auth/check')) {
        // Server is down while restarting; once back up it confirms authenticated.
        if (healthCalls <= 2) {
          throw new Error('ECONNREFUSED');
        }
        return new Response(JSON.stringify({ authenticated: true }), { status: 200 });
      }
      return new Response(JSON.stringify({}), { status: 200 });
    });
    vi.stubGlobal('fetch', fetchMock);

    const store = new AppStore();
    store.connectSSE();
    expect(FakeEventSource.instances).toHaveLength(1);

    // Server broadcasts restarting right before shutting down
    FakeEventSource.instances[0].emit('update_status', {
      current_version: 'v0.2.6',
      latest_version: 'v0.2.7',
      update_available: true,
      state: 'restarting',
      can_self_update: true,
    } satisfies UpdateStatus);

    expect(store.updateModalOpen).toBe(true);
    expect(store.restartingAfterUpdate).toBe(true);
    // R3-M-10: closing while restarting only collapses the dialog to the top-bar pill; the
    // restart wait (and the reload at the end) carries on.
    store.closeUpdateModal();
    expect(store.updateModalOpen).toBe(false);
    expect(store.updateModalCollapsed).toBe(true);
    expect(store.updateInProgress).toBe(true);

    // 350ms later, server shuts down -> SSE drops and schedules reconnect in 3000ms
    await vi.advanceTimersByTimeAsync(350);
    FakeEventSource.instances[0].onerror?.();

    // Advance past 3000ms SSE reconnect (at t=3350ms); connectSSE() runs but must NOT kill restart polling
    await vi.advanceTimersByTimeAsync(3100);
    expect(FakeEventSource.instances).toHaveLength(2);
    expect(healthCalls).toBe(2);
    expect(reloadMock).not.toHaveBeenCalled();

    // At t=3600ms, the 3rd health poll succeeds with v0.2.7 -> unlocks state and reloads
    await vi.advanceTimersByTimeAsync(500);
    expect(healthCalls).toBe(3);
    expect(reloadMock).toHaveBeenCalledTimes(1);
    expect(store.restartingAfterUpdate).toBe(false);
    expect(store.applyingUpdate).toBe(false);

    // Even if a WebView didn't unload immediately, clicking 关闭 must close the modal
    store.closeUpdateModal();
    expect(store.updateModalOpen).toBe(false);
    store.disconnectSSE();
  });

  it('clears restartingAfterUpdate on post-restart up_to_date or error events and ignores stale installing polls', () => {
    vi.useFakeTimers();

    const reloadMock = vi.fn();
    vi.stubGlobal('window', {
      location: {
        href: 'https://av.whrpc/term/',
        reload: reloadMock,
      },
    });
    vi.stubGlobal(
      'fetch',
      vi.fn().mockRejectedValue(new Error('offline')),
    );

    const store = new AppStore();
    store.handleUpdateStatusEvent({
      current_version: 'v0.2.6',
      latest_version: 'v0.2.7',
      update_available: true,
      state: 'restarting',
      can_self_update: true,
    });
    expect(store.restartingAfterUpdate).toBe(true);
    expect(store.updateModalOpen).toBe(true);

    // Stale in-flight installing response from the old binary must not overwrite restarting state
    store.handleUpdateStatusEvent({
      current_version: 'v0.2.6',
      latest_version: 'v0.2.7',
      update_available: true,
      state: 'installing',
      can_self_update: true,
    });
    expect(store.updateStatus?.state).toBe('restarting');
    expect(store.restartingAfterUpdate).toBe(true);

    // Post-restart up_to_date status from the upgraded server clears restart state and lets user close
    store.handleUpdateStatusEvent({
      current_version: 'v0.2.7',
      latest_version: 'v0.2.7',
      update_available: false,
      state: 'up_to_date',
      can_self_update: true,
    });
    expect(store.restartingAfterUpdate).toBe(false);
    expect(store.applyingUpdate).toBe(false);
    expect(reloadMock).toHaveBeenCalledTimes(1);

    store.closeUpdateModal();
    expect(store.updateModalOpen).toBe(false);

    // Error during/after restart also clears restartingAfterUpdate so modal can be closed
    store.handleUpdateStatusEvent({
      current_version: 'v0.2.6',
      latest_version: 'v0.2.7',
      update_available: true,
      state: 'restarting',
      can_self_update: true,
    });
    store.handleUpdateStatusEvent({
      current_version: 'v0.2.6',
      latest_version: 'v0.2.7',
      update_available: true,
      state: 'error',
      last_error: 'checksum mismatch',
      can_self_update: true,
    });
    expect(store.restartingAfterUpdate).toBe(false);
    expect(store.applyingUpdate).toBe(false);
    expect(store.updateActionError).toBe('checksum mismatch');
    store.closeUpdateModal();
    expect(store.updateModalOpen).toBe(false);
    store.disconnectSSE();
  });

  it('unlocks update modal with an error message if server restart health polling times out', async () => {
    vi.useFakeTimers();

    vi.stubGlobal(
      'fetch',
      vi.fn().mockRejectedValue(new Error('offline')),
    );

    const store = new AppStore();
    store.handleUpdateStatusEvent({
      current_version: 'v0.2.6',
      latest_version: 'v0.2.7',
      update_available: true,
      state: 'restarting',
      can_self_update: true,
    });
    expect(store.restartingAfterUpdate).toBe(true);

    await vi.advanceTimersByTimeAsync(61_000);
    expect(store.restartingAfterUpdate).toBe(false);
    expect(store.applyingUpdate).toBe(false);
    expect(store.updateActionError).toContain('超时');

    store.closeUpdateModal();
    expect(store.updateModalOpen).toBe(false);
    store.disconnectSSE();
  });
});

describe('buildAgentsViewSessionUrl & openInAgentsView', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('builds canonical AgentsView session URLs for provider-prefixed and bare IDs', () => {
    expect(
      buildAgentsViewSessionUrl(
        'https://av.whrpc/',
        'antigravity-cli:cf1d4e9e-5d73-490a-afb3-5caa8f54edba',
      ),
    ).toBe('https://av.whrpc/sessions/antigravity-cli/cf1d4e9e-5d73-490a-afb3-5caa8f54edba');

    expect(buildAgentsViewSessionUrl('https://av.whrpc', 'provider:part:detail')).toBe(
      'https://av.whrpc/sessions/provider/part%3Adetail',
    );

    expect(buildAgentsViewSessionUrl('https://av.whrpc', 'plain-uuid-123')).toBe(
      'https://av.whrpc/sessions/plain-uuid-123',
    );

    expect(buildAgentsViewSessionUrl('', 'antigravity-cli:abc')).toBe(
      'https://av.whrpc/sessions/antigravity-cli/abc',
    );

    expect(buildAgentsViewSessionUrl('https://av.whrpc', '')).toBe('');
    expect(buildAgentsViewSessionUrl('https://av.whrpc', undefined)).toBe('');
  });

  it('opens AgentsView via window.open in a standard web browser', () => {
    const openMock = vi.fn();
    vi.stubGlobal('window', { open: openMock });

    const store = new AppStore();
    store.agentsviewPublicUrl = 'https://av.whrpc';
    store.openInAgentsView(
      makeNode({
        node_key: 'av:antigravity-cli:sess-1',
        av_session_id: 'antigravity-cli:sess-1',
      }),
    );

    expect(openMock).toHaveBeenCalledTimes(1);
    expect(openMock).toHaveBeenCalledWith(
      'https://av.whrpc/sessions/antigravity-cli/sess-1',
      '_blank',
      'noopener,noreferrer',
    );
  });

  it('opens AgentsView via Tauri open_external_url command without double-opening window.open', async () => {
    const openMock = vi.fn();
    const invokeMock = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal('window', {
      open: openMock,
      __TAURI__: { core: { invoke: invokeMock } },
    });

    const store = new AppStore();
    store.agentsviewPublicUrl = 'https://av.whrpc';
    store.openInAgentsView(
      makeNode({
        node_key: 'av:antigravity-cli:sess-2',
        av_session_id: 'antigravity-cli:sess-2',
      }),
    );

    await Promise.resolve();
    expect(invokeMock).toHaveBeenCalledTimes(1);
    expect(invokeMock).toHaveBeenCalledWith('open_external_url', {
      url: 'https://av.whrpc/sessions/antigravity-cli/sess-2',
    });
    expect(openMock).not.toHaveBeenCalled();
  });

  it('falls back to window.open if an older Tauri desktop client lacks open_external_url', async () => {
    const openMock = vi.fn();
    const invokeMock = vi
      .fn()
      .mockRejectedValue(new Error('Command open_external_url not found'));
    vi.stubGlobal('window', {
      open: openMock,
      __TAURI__: { core: { invoke: invokeMock } },
    });

    const store = new AppStore();
    store.agentsviewPublicUrl = 'https://av.whrpc';
    store.openInAgentsView(
      makeNode({
        node_key: 'av:antigravity-cli:sess-3',
        av_session_id: 'antigravity-cli:sess-3',
      }),
    );

    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(openMock).toHaveBeenCalledTimes(1);
    expect(openMock).toHaveBeenCalledWith(
      'https://av.whrpc/sessions/antigravity-cli/sess-3',
      '_blank',
      'noopener,noreferrer',
    );
  });

  it('surfaces an error toast instead of silently failing when Tauri browser launch fails', async () => {
    const openMock = vi.fn();
    const invokeMock = vi
      .fn()
      .mockRejectedValue(new Error('打开系统默认浏览器失败 (ShellExecuteW 返回 5)'));
    vi.stubGlobal('window', {
      open: openMock,
      __TAURI__: { core: { invoke: invokeMock } },
    });

    const store = new AppStore();
    store.agentsviewPublicUrl = 'https://av.whrpc';
    store.openInAgentsView(
      makeNode({
        node_key: 'av:antigravity-cli:sess-4',
        av_session_id: 'antigravity-cli:sess-4',
      }),
    );

    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(openMock).not.toHaveBeenCalled();
    expect(store.actionError).toContain('打开外部链接失败');
    expect(store.toastMessage).toContain('ShellExecuteW');
  });
});

describe('Batch 4: H-06 matching, M-01 unmatched SSE, M-10 SSE/auth, M-12 focus sync, M-14 profiles, L-09 update toasts', () => {
  class MockEventSource {
    static instances: MockEventSource[] = [];
    onopen: (() => void) | null = null;
    onerror: (() => void) | null = null;
    closed = false;
    listeners = new Map<string, Array<(ev: MessageEvent) => void>>();

    constructor(public url: string) {
      MockEventSource.instances.push(this);
    }

    addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
      const list = this.listeners.get(type) ?? [];
      list.push(cb);
      this.listeners.set(type, list);
    }

    emit(type: string, data: unknown): void {
      const list = this.listeners.get(type) ?? [];
      for (const cb of list) {
        cb({ data: JSON.stringify(data) } as MessageEvent);
      }
    }

    close(): void {
      this.closed = true;
    }
  }

  beforeEach(() => {
    MockEventSource.instances = [];
    setUnauthorizedHandler(null);
  });

  afterEach(() => {
    setUnauthorizedHandler(null);
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('H-06: never falls through to av_session_id or node_key when both tmux_session_id values are non-empty and unequal', () => {
    const primary = makeNode({
      node_key: 'av:antigravity-cli:shared-av',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$1',
      state: 'working',
    });
    const duplicate = makeNode({
      node_key: 'tmux:$2:200',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$2',
      state: 'idle',
    });

    // Event for $2 carrying the same av_session_id AND even same node_key must NOT match $1
    expect(
      stateEventMatchesNode(primary, {
        node_key: 'av:antigravity-cli:shared-av',
        av_session_id: 'antigravity-cli:shared-av',
        tmux_session_id: '$2',
      }),
    ).toBe(false);
    expect(
      stateEventMatchesNode(duplicate, {
        node_key: 'av:antigravity-cli:shared-av',
        av_session_id: 'antigravity-cli:shared-av',
        tmux_session_id: '$2',
      }),
    ).toBe(true);

    // Fallback to av_session_id / node_key is allowed ONLY when at least one tmux_session_id is empty
    expect(
      stateEventMatchesNode(primary, {
        node_key: 'av:antigravity-cli:shared-av',
        av_session_id: 'antigravity-cli:shared-av',
        tmux_session_id: '',
      }),
    ).toBe(true);

    const tree: TreeResponse = {
      roots: [primary, duplicate],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    // Event for $2 updates ONLY $2 and leaves $1 untouched
    const patched = applyStateChangedToTree(tree, {
      node_key: 'av:antigravity-cli:shared-av',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$2',
      state: 'waiting_input',
      detail: 'Approve?',
      unread_done: false,
      unread_count: 1,
      should_notify: true,
      timestamp: '2026-12-13T00:00:00Z',
    });
    expect(patched.matched).toBe(true);
    expect(patched.tree.roots[0].state).toBe('working');
    expect(patched.tree.roots[1].state).toBe('waiting_input');

    // Event for an unknown $99 with the same av_session_id and node_key must NOT match either node
    const unmatched = applyStateChangedToTree(tree, {
      node_key: 'av:antigravity-cli:shared-av',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$99',
      state: 'done',
      unread_done: true,
      unread_count: 1,
      should_notify: true,
      timestamp: '2026-12-13T00:00:00Z',
    });
    expect(unmatched.matched).toBe(false);
    // M-01: unmatched returns exact original tree reference
    expect(unmatched.tree).toBe(tree);
    expect(unmatched.tree.roots).toBe(tree.roots);
    expect(unmatched.tree.collapsed).toBe(tree.collapsed);

    // Selection matching (isEventForSelectedNode / stateEventMatchesSelection)
    expect(
      stateEventMatchesSelection(primary, '$1', primary.node_key, {
        node_key: primary.node_key,
        av_session_id: primary.av_session_id,
        tmux_session_id: '$2',
      }),
    ).toBe(false);
    expect(
      stateEventMatchesSelection(null, '$1', primary.node_key, {
        node_key: primary.node_key,
        av_session_id: primary.av_session_id,
        tmux_session_id: '$2',
      }),
    ).toBe(false);
    expect(
      stateEventMatchesSelection(primary, '$1', primary.node_key, {
        node_key: 'tmux:$1:100',
        av_session_id: 'other',
        tmux_session_id: '$1',
      }),
    ).toBe(true);
    expect(
      stateEventMatchesSelection(primary, '$1', primary.node_key, {
        node_key: primary.node_key,
        av_session_id: primary.av_session_id,
        tmux_session_id: '',
      }),
    ).toBe(true);

    // Ghost selection must NEVER match a live/collapsed state_changed event via av_session_id or node_key
    const ghostSameAv = makeNode({
      node_key: 'av:antigravity-cli:shared-av',
      kind: 'ghost',
      state: 'ghost',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: undefined,
    });
    expect(
      stateEventMatchesSelection(ghostSameAv, '', ghostSameAv.node_key, {
        node_key: 'av:antigravity-cli:shared-av',
        av_session_id: 'antigravity-cli:shared-av',
        tmux_session_id: '$2',
      }),
    ).toBe(false);

    // clearPendingOnNodeInTree & clearDoneOnNodeInTree also enforce tmux mismatch guard
    const donePrimary = makeNode({
      node_key: 'av:antigravity-cli:shared-av',
      tmux_session_id: '$1',
      state: 'done',
      unread_done: true,
    });
    const treeWithDone: TreeResponse = {
      roots: [donePrimary],
      collapsed: [],
      unread_count: 1,
      projects: [],
      synced_at: '',
    };
    const notClearedPending = clearPendingOnNodeInTree(
      treeWithDone,
      'av:antigravity-cli:shared-av',
      '$2',
    );
    expect(notClearedPending.roots[0].state).toBe('done');
    const notClearedDone = clearDoneOnNodeInTree(
      treeWithDone,
      'av:antigravity-cli:shared-av',
      '$2',
    );
    expect(notClearedDone.roots[0].state).toBe('done');
  });

  it('H-06: web notification is NOT suppressed when another tmux session shares av_session_id with selected node', async () => {
    const notifications: Array<{ title: string; opts?: NotificationOptions }> = [];
    class FakeNotification {
      static permission = 'granted';
      onclick: (() => void) | null = null;
      constructor(title: string, opts?: NotificationOptions) {
        notifications.push({ title, opts });
      }
      close(): void {}
    }
    vi.stubGlobal('Notification', FakeNotification);
    vi.stubGlobal('EventSource', MockEventSource);
    vi.stubGlobal('window', {
      location: { href: 'http://127.0.0.1:22180/' },
      focus: vi.fn(),
    });
    // R3-L-10: system notifications are for a page in the background.
    vi.stubGlobal('document', { hidden: true });

    const store = new AppStore();
    const selected = makeNode({
      node_key: 'av:antigravity-cli:shared-av',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$1',
      state: 'working',
    });
    const sibling = makeNode({
      node_key: 'tmux:$2:200',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$2',
      state: 'working',
    });
    store.tree = {
      roots: [selected, sibling],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    store.selectedNodeKey = selected.node_key;
    store.selectedTmuxSessionID = '$1';

    store.connectSSE();
    MockEventSource.instances[0].emit('state_changed', {
      node_key: 'av:antigravity-cli:shared-av',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$2',
      title: 'sibling-session',
      state: 'waiting_input',
      detail: 'Need approval',
      unread_done: false,
      unread_count: 1,
      should_notify: true,
      timestamp: '2026-12-13T00:00:00Z',
    });

    expect(notifications).toHaveLength(1);
    expect(notifications[0].title).toContain('sibling-session');

    // Selecting a ghost node sharing av_session_id must also NOT suppress notifications for a live tmux session
    const ghostSelected = makeNode({
      node_key: 'av:antigravity-cli:shared-av',
      kind: 'ghost',
      state: 'ghost',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: undefined,
    });
    store.tree = {
      roots: [ghostSelected],
      collapsed: [sibling],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    store.selectedNodeKey = ghostSelected.node_key;
    store.selectedTmuxSessionID = '';

    MockEventSource.instances[0].emit('state_changed', {
      node_key: 'av:antigravity-cli:shared-av',
      av_session_id: 'antigravity-cli:shared-av',
      tmux_session_id: '$2',
      title: 'collapsed-live-session',
      state: 'done',
      detail: 'Finished turn',
      unread_done: true,
      unread_count: 1,
      should_notify: true,
      timestamp: '2026-12-13T00:00:01Z',
    });

    expect(notifications).toHaveLength(2);
    expect(notifications[1].title).toContain('collapsed-live-session');
    store.disconnectSSE();
  });

  it('M-01: ignores unmatched empty-tmux state_changed without mutating tree or refetching, and coalesces unmatched live-tmux bursts', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', MockEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });

    const existingNode = makeNode({
      node_key: 'tmux:$1:100',
      tmux_session_id: '$1',
      state: 'idle',
    });
    const initialTree: TreeResponse = {
      roots: [existingNode],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '2026-12-13T00:00:00Z',
    };
    const refreshedTree: TreeResponse = {
      roots: [
        existingNode,
        makeNode({ node_key: 'tmux:$9:900', tmux_session_id: '$9', state: 'working' }),
      ],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '2026-12-13T00:00:01Z',
    };

    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify(refreshedTree), { status: 200 }),
    );
    vi.stubGlobal('fetch', fetchMock);

    const store = new AppStore();
    store.tree = initialTree;
    const treeRefBefore = store.tree;
    store.connectSSE();
    const es = MockEventSource.instances[0];

    // 1. Unmatched external non-tmux Hook event (empty tmux_session_id)
    es.emit('state_changed', {
      node_key: 'av:antigravity-cli:external-orphan',
      av_session_id: 'antigravity-cli:external-orphan',
      tmux_session_id: '',
      state: 'working',
      unread_done: false,
      unread_count: 0,
      should_notify: false,
      timestamp: '2026-12-13T00:00:00Z',
    });

    expect(store.tree).toBe(treeRefBefore);
    await vi.advanceTimersByTimeAsync(1000);
    expect(fetchMock).not.toHaveBeenCalled();

    // 2. Burst of unmatched events WITH non-empty tmux_session_id -> coalesced to ONE refreshTree(false)
    for (let i = 0; i < 5; i += 1) {
      es.emit('state_changed', {
        node_key: `tmux:$9:900`,
        tmux_session_id: '$9',
        state: 'working',
        unread_done: false,
        unread_count: 0,
        should_notify: false,
        timestamp: '2026-12-13T00:00:01Z',
      });
    }
    // Tree reference still preserved before debounced refresh completes
    expect(store.tree).toBe(treeRefBefore);
    expect(fetchMock).not.toHaveBeenCalled();

    await vi.advanceTimersByTimeAsync(UNMATCHED_STATE_REFRESH_DEBOUNCE_MS + 10);
    const treeFetches = fetchMock.mock.calls.filter(([u]) => String(u).includes('/api/tree'));
    expect(treeFetches).toHaveLength(1);
    expect(treeFetches[0][0]).toBe('./api/tree');
    expect(store.tree.roots).toHaveLength(2);

    // 3. disconnectSSE() cancels a pending unmatchedStateRefreshTimer before it fires
    fetchMock.mockClear();
    es.emit('state_changed', {
      node_key: 'tmux:$99:9900',
      tmux_session_id: '$99',
      state: 'working',
      unread_done: false,
      unread_count: 0,
      should_notify: false,
      timestamp: '2026-12-13T00:00:02Z',
    });
    store.disconnectSSE();
    await vi.advanceTimersByTimeAsync(UNMATCHED_STATE_REFRESH_DEBOUNCE_MS + 1000);
    expect(fetchMock.mock.calls.filter(([u]) => String(u).includes('/api/tree'))).toHaveLength(0);
  });

  it('M-10: SSE onerror probes checkAuth, locks UI & stops reconnecting on 401, reconnects on transient errors, and cancels stale probes on disconnect', async () => {
    vi.useFakeTimers();
    vi.stubGlobal('EventSource', MockEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' } });

    const onUnauthorized = vi.fn();
    setUnauthorizedHandler(onUnauthorized);

    // Case 1: 401 Unauthorized -> locks store, invokes unauthorized handler, stops reconnecting
    const fetch401 = vi.fn().mockResolvedValue(new Response('unauthorized', { status: 401 }));
    vi.stubGlobal('fetch', fetch401);

    const store1 = new AppStore();
    expect(store1.authAuthenticated).toBe(true);
    expect(store1.hasBlockingModalOpen).toBe(false);

    store1.connectSSE();
    expect(MockEventSource.instances).toHaveLength(1);
    // R2-M-02: the stream is authenticated by the session cookie; no token in the URL.
    expect(MockEventSource.instances[0].url).toBe('http://127.0.0.1:22180/api/events');
    MockEventSource.instances[0].onerror?.();
    await vi.advanceTimersByTimeAsync(30_000);

    expect(fetch401).toHaveBeenCalledTimes(1);
    expect(fetch401.mock.calls[0][0]).toBe('./api/auth/check');
    // The probe checks the cookie session; it has no token to send.
    expect(((fetch401.mock.calls[0][1] as RequestInit).headers as Headers).has('Authorization')).toBe(false);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
    expect(store1.authAuthenticated).toBe(false);
    expect(store1.authLocked).toBe(true);
    expect(store1.hasBlockingModalOpen).toBe(true);
    // Must NEVER schedule another EventSource while locked
    expect(MockEventSource.instances).toHaveLength(1);

    // Re-authenticating bumps authGeneration and unlocks hasBlockingModalOpen
    const prevGen = store1.authGeneration;
    store1.setAuthState({ checking: false, authenticated: true });
    expect(store1.authAuthenticated).toBe(true);
    expect(store1.authLocked).toBe(false);
    expect(store1.hasBlockingModalOpen).toBe(false);
    expect(store1.authGeneration).toBe(prevGen + 1);

    // Case 2: Transient network outage -> does NOT lock UI and reconnects after 3s
    MockEventSource.instances = [];
    onUnauthorized.mockClear();
    const fetchOffline = vi.fn().mockRejectedValue(new Error('ECONNREFUSED'));
    vi.stubGlobal('fetch', fetchOffline);

    const store2 = new AppStore();
    store2.connectSSE();
    expect(MockEventSource.instances).toHaveLength(1);
    MockEventSource.instances[0].onerror?.();
    await vi.advanceTimersByTimeAsync(3100);

    expect(onUnauthorized).not.toHaveBeenCalled();
    expect(store2.authAuthenticated).toBe(true);
    expect(MockEventSource.instances).toHaveLength(2);
    store2.disconnectSSE();

    // Case 3: disconnectSSE() while checkAuth probe is in-flight cancels stale probe result
    MockEventSource.instances = [];
    onUnauthorized.mockClear();
    let resolveProbe!: (res: Response) => void;
    const pendingProbe = new Promise<Response>((r) => {
      resolveProbe = r;
    });
    vi.stubGlobal('fetch', vi.fn().mockReturnValue(pendingProbe));

    const store3 = new AppStore();
    store3.connectSSE();
    MockEventSource.instances[0].onerror?.();
    store3.disconnectSSE();

    resolveProbe(new Response('unauthorized', { status: 401 }));
    await vi.advanceTimersByTimeAsync(5000);
    expect(onUnauthorized).not.toHaveBeenCalled();
    expect(MockEventSource.instances).toHaveLength(1);
  });

  it('M-12: syncs server & desktop focus after submitDerive and reviveGhostNode, and clears both on collapseNode, killNode, and ghost downgrade', async () => {
    const invokeMock = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal('window', {
      __TAURI__: { core: { invoke: invokeMock } },
    });

    const nodeA = makeNode({
      node_key: 'av:antigravity-cli:a',
      av_session_id: 'antigravity-cli:a',
      tmux_session_id: '$1',
      title: 'node-a',
      state: 'working',
    });
    const nodeDerived = makeNode({
      node_key: 'tmux:$2:200',
      tmux_session_id: '$2',
      title: 'derived-b',
      state: 'idle',
    });
    const ghostNode = makeNode({
      node_key: 'av:antigravity-cli:g1',
      kind: 'ghost',
      state: 'ghost',
      av_session_id: 'antigravity-cli:g1',
      raw_cid: 'g1',
      tmux_session_id: undefined,
      title: 'ghost-1',
    });
    const revivedNode = makeNode({
      node_key: 'av:antigravity-cli:g1',
      kind: 'live',
      state: 'idle',
      av_session_id: 'antigravity-cli:g1',
      raw_cid: 'g1',
      tmux_session_id: '$3',
      title: 'ghost-1',
    });

    const focusPosts: Array<Record<string, unknown>> = [];
    let nextTree: TreeResponse = {
      roots: [nodeA, nodeDerived],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    const fetchMock = vi.fn().mockImplementation(async (input: string, init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/api/sessions/derive')) {
        return new Response(
          JSON.stringify({
            node_key: 'tmux:$2:200',
            tmux_session_id: '$2',
            tmux_session_name: 'derived-b',
          }),
          { status: 200 },
        );
      }
      if (url.includes('/api/sessions/revive')) {
        return new Response(
          JSON.stringify({
            node_key: 'av:antigravity-cli:g1',
            tmux_session_id: '$3',
            tmux_session_name: 'revived-g1',
          }),
          { status: 200 },
        );
      }
      if (url.includes('/api/tree')) {
        return new Response(JSON.stringify(nextTree), { status: 200 });
      }
      if (url.includes('/api/focus')) {
        focusPosts.push(JSON.parse(String(init?.body ?? '{}')));
        return new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 });
      }
      return new Response(null, { status: 204 });
    });
    vi.stubGlobal('fetch', fetchMock);

    const store = new AppStore();
    store.tree = {
      roots: [nodeA, ghostNode],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    // 1. submitDerive -> switches selection to $2, updates desktop active session & posts /api/focus
    await store.submitDerive({
      parent: nodeA,
      project: 'agentmux',
      cwd: '/tmp/work',
      agentType: 'agy',
      profileId: 'agy',
      launchMode: 'direct',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
    });
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('$2');
    expect(focusPosts.at(-1)).toEqual({
      client_id: store.clientId,
      node_key: 'tmux:$2:200',
      tmux_session_id: '$2',
    });
    expect(invokeMock).toHaveBeenLastCalledWith('set_active_session', {
      nodeKey: 'tmux:$2:200',
      tmuxSessionId: '$2',
      avSessionId: '',
    });

    // 2. collapseNode on currently selected $2 -> clears desktop active session & posts clear focus
    nextTree = {
      roots: [nodeA, ghostNode],
      collapsed: [nodeDerived],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    invokeMock.mockClear();
    focusPosts.length = 0;
    expect(await store.collapseNode(nodeDerived)).toBe(true);
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('');
    expect(invokeMock).toHaveBeenCalledWith('set_active_session', {
      nodeKey: '',
      tmuxSessionId: '',
      avSessionId: '',
    });
    expect(focusPosts).toContainEqual({
      client_id: store.clientId,
      clear: true,
    });

    // 3. reviveGhostNode -> switches selection to $3, updates desktop active session & posts /api/focus
    nextTree = {
      roots: [nodeA, revivedNode],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    invokeMock.mockClear();
    focusPosts.length = 0;
    const revived = await store.reviveGhostNode(ghostNode);
    await Promise.resolve();
    expect(revived?.tmux_session_id).toBe('$3');
    expect(store.selectedTmuxSessionID).toBe('$3');
    expect(focusPosts.at(-1)).toEqual({
      client_id: store.clientId,
      node_key: 'av:antigravity-cli:g1',
      tmux_session_id: '$3',
    });
    expect(invokeMock).toHaveBeenLastCalledWith('set_active_session', {
      nodeKey: 'av:antigravity-cli:g1',
      tmuxSessionId: '$3',
      avSessionId: 'antigravity-cli:g1',
    });

    // 4. killNode on currently selected $3 -> clears desktop active session & posts clear focus
    nextTree = {
      roots: [nodeA],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    invokeMock.mockClear();
    focusPosts.length = 0;
    expect(await store.killNode(revivedNode)).toBe(true);
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('');
    expect(invokeMock).toHaveBeenCalledWith('set_active_session', {
      nodeKey: '',
      tmuxSessionId: '',
      avSessionId: '',
    });
    expect(focusPosts).toContainEqual({
      client_id: store.clientId,
      clear: true,
    });

    // 5. collapseNode & killNode on NON-selected nodes must NOT clear selectedTmuxSessionID, desktop active session, or server focus
    const nonSelectedB = makeNode({
      node_key: 'tmux:$20:2000',
      tmux_session_id: '$20',
      title: 'other-b',
      state: 'idle',
    });
    const nonSelectedC = makeNode({
      node_key: 'tmux:$21:2100',
      tmux_session_id: '$21',
      title: 'other-c',
      state: 'idle',
    });
    store.tree = {
      roots: [nodeA, nonSelectedB, nonSelectedC],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    await store.selectNode(nodeA);
    expect(store.selectedTmuxSessionID).toBe('$1');

    nextTree = {
      roots: [nodeA, nonSelectedC],
      collapsed: [nonSelectedB],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    invokeMock.mockClear();
    focusPosts.length = 0;
    expect(await store.collapseNode(nonSelectedB)).toBe(true);
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('$1');
    expect(focusPosts).toHaveLength(0);
    expect(invokeMock).not.toHaveBeenCalledWith('set_active_session', {
      nodeKey: '',
      tmuxSessionId: '',
      avSessionId: '',
    });

    nextTree = {
      roots: [nodeA],
      collapsed: [nonSelectedB],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    invokeMock.mockClear();
    focusPosts.length = 0;
    expect(await store.killNode(nonSelectedC)).toBe(true);
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('$1');
    expect(focusPosts).toHaveLength(0);
    expect(invokeMock).not.toHaveBeenCalledWith('set_active_session', {
      nodeKey: '',
      tmuxSessionId: '',
      avSessionId: '',
    });

    // 6. applyTreeSnapshot: selected live node $1 downgrades to ghost ancestor -> clears live selection & focus
    invokeMock.mockClear();
    focusPosts.length = 0;
    nextTree = {
      roots: [
        makeNode({
          ...nodeA,
          kind: 'ghost',
          state: 'ghost',
          tmux_session_id: undefined,
        }),
      ],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };
    await store.refreshTree(false);
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('');
    expect(invokeMock).toHaveBeenCalledWith('set_active_session', {
      nodeKey: '',
      tmuxSessionId: '',
      avSessionId: '',
    });
    expect(focusPosts).toContainEqual({
      client_id: store.clientId,
      clear: true,
    });
  });

  it('M-14: filters AGY profiles cleanly, prevents claude default profile, and normalizes derive payload profile_id', () => {
    const mixedProfiles: Profile[] = [
      { id: 'agy', label: 'agy', color: '#4f86f7', agent_type: 'agy' },
      { id: 'agy2', label: 'agy2', color: '#e67e22', agent_type: 'agy' },
      { id: 'claude', label: 'claude', color: '#d97757', agent_type: 'claude' },
      { id: 'legacy-claude', label: 'legacy', color: '#888', agent_type: 'claude' },
      { id: 'claude', label: 'claude-no-type', color: '#d97757' },
      { id: 'agy3', label: 'agy3-no-type', color: '#a774e8' },
    ];

    expect(isAgyProfile(mixedProfiles[0])).toBe(true);
    expect(isAgyProfile(mixedProfiles[2])).toBe(false);
    expect(isAgyProfile(mixedProfiles[3])).toBe(false);
    expect(isAgyProfile(mixedProfiles[4])).toBe(false);
    expect(isAgyProfile(mixedProfiles[5])).toBe(true);

    const agyOnly = filterAgyProfiles(mixedProfiles);
    expect(agyOnly.map((p) => p.id)).toEqual(['agy', 'agy2', 'agy3']);

    const store = new AppStore();
    store.profiles = mixedProfiles;
    expect(store.agyProfiles.map((p) => p.id)).toEqual(['agy', 'agy2', 'agy3']);

    // chooseDefaultProfile must NEVER return 'claude'
    const claudeParent = makeNode({ agent_type: 'claude', profile_id: 'claude' });
    expect(
      chooseDefaultProfile(
        claudeParent,
        { ...DEFAULT_PREFERENCES, profile_strategy: 'inherit', default_profile: 'claude' },
        mixedProfiles,
      ),
    ).toBe('agy');
    expect(
      chooseDefaultProfile(
        claudeParent,
        { ...DEFAULT_PREFERENCES, profile_strategy: 'inherit', default_profile: 'claude' },
        [],
      ),
    ).toBe('agy');

    // buildDerivePayload normalizes profile_id by agent_type
    const claudePayload = buildDerivePayload({
      parent: null,
      project: 'demo',
      cwd: '/tmp',
      agentType: 'claude',
      profileId: 'agy2',
      launchMode: 'direct',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
    });
    expect(claudePayload.agent_type).toBe('claude');
    expect(claudePayload.profile_id).toBe('claude');

    const shellPayload = buildDerivePayload({
      parent: null,
      project: 'demo',
      cwd: '/tmp',
      agentType: 'shell',
      profileId: 'agy2',
      launchMode: 'shell',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
    });
    expect(shellPayload.agent_type).toBe('shell');
    expect(shellPayload.profile_id).toBe('');

    const agyWithClaudeStale = buildDerivePayload({
      parent: null,
      project: 'demo',
      cwd: '/tmp',
      agentType: 'agy',
      profileId: 'claude',
      launchMode: 'direct',
      name: '',
      injectContext: false,
      contextPrompt: '',
      initialTask: '',
    });
    expect(agyWithClaudeStale.agent_type).toBe('agy');
    expect(agyWithClaudeStale.profile_id).toBe('agy');
  });

  it('L-09: checkForUpdates never toasts up-to-date on error, checking, or busy states', async () => {
    const responses: UpdateStatus[] = [
      {
        current_version: 'v0.2.8',
        latest_version: 'v0.2.9',
        update_available: true,
        state: 'error',
        last_error: 'GitHub rate limit exceeded',
        can_self_update: true,
      },
      {
        current_version: 'v0.2.8',
        update_available: false,
        state: 'checking',
        can_self_update: true,
      },
      {
        current_version: 'v0.2.8',
        update_available: false,
        state: 'downloading',
        can_self_update: true,
      },
      {
        current_version: 'v0.2.8',
        latest_version: 'v0.2.8',
        update_available: false,
        state: 'up_to_date',
        can_self_update: true,
      },
      {
        current_version: 'v0.2.8',
        latest_version: 'v0.2.9',
        update_available: true,
        state: 'available',
        can_self_update: true,
      },
    ];

    let idx = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async () => {
        const body = responses[idx++] ?? responses[responses.length - 1];
        return new Response(JSON.stringify(body), { status: 200 });
      }),
    );

    const store = new AppStore();

    // 1. error -> toasts failure, does NOT toast up-to-date or open modal
    await store.checkForUpdates(false);
    expect(store.toastMessage).toBe('检查更新失败: GitHub rate limit exceeded');
    expect(store.updateModalOpen).toBe(false);

    // 2. checking -> toasts in-progress, NEVER up-to-date
    store.toastMessage = '';
    await store.checkForUpdates(false);
    expect(store.toastMessage).toBe('正在检查更新，请稍候...');

    // 3. busy (downloading without update_available) -> NEVER falsely toasts up-to-date
    store.toastMessage = '';
    await store.checkForUpdates(false);
    expect(store.toastMessage).not.toContain('已是最新版本');
    store.disconnectSSE();

    // 4. up_to_date -> toasts current version
    store.toastMessage = '';
    await store.checkForUpdates(false);
    expect(store.toastMessage).toBe('当前已是最新版本 (v0.2.8)');

    // 5. available -> opens update modal
    store.toastMessage = '';
    await store.checkForUpdates(false);
    expect(store.updateModalOpen).toBe(true);
    expect(store.toastMessage).not.toContain('已是最新版本');
  });
});

describe('markUnreadNode, markUnreadOnNodeInTree, and jump-to-unread workflow', () => {
  beforeEach(() => {
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('marks idle/shell/working nodes unread via markUnreadOnNodeInTree, respects tmux guard, and restores shell/working on clear', () => {
    const idleAgy = makeNode({
      node_key: 'av:antigravity-cli:u1',
      av_session_id: 'antigravity-cli:u1',
      tmux_session_id: '$31',
      agent_type: 'agy',
      state: 'idle',
    });
    const shellNode = makeNode({
      node_key: 'tmux:$32:100',
      tmux_session_id: '$32',
      agent_type: 'shell',
      profile_id: '',
      state: 'shell',
    });
    const workingNode = makeNode({
      node_key: 'av:antigravity-cli:u3',
      av_session_id: 'antigravity-cli:u3',
      tmux_session_id: '$33',
      agent_type: 'agy',
      state: 'working',
      state_detail: 'running tests',
    });
    const ghostNode = makeNode({
      node_key: 'av:antigravity-cli:ghost',
      kind: 'ghost',
      tmux_session_id: undefined,
      state: 'ghost',
    });

    const initial: TreeResponse = {
      roots: [idleAgy, shellNode, workingNode, ghostNode],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    // Mark shell terminal unread -> state=done, unread_done=true, unread_count=1
    const afterShell = markUnreadOnNodeInTree(initial, shellNode.node_key, '$32');
    expect(afterShell.roots[1].state).toBe('done');
    expect(afterShell.roots[1].unread_done).toBe(true);
    expect(afterShell.unread_count).toBe(1);

    // Mark working terminal unread -> preserves state=working, sets unread_done=true, unread_count=2
    const afterWorking = markUnreadOnNodeInTree(afterShell, workingNode.node_key, '$33');
    expect(afterWorking.roots[2].state).toBe('working');
    expect(afterWorking.roots[2].unread_done).toBe(true);
    expect(afterWorking.unread_count).toBe(2);

    // Tmux mismatch guard: passing $999 with idleAgy's node_key must NOT mutate $31
    const mismatch = markUnreadOnNodeInTree(afterWorking, idleAgy.node_key, '$999');
    expect(mismatch.roots[0].state).toBe('idle');
    expect(mismatch.roots[0].unread_done).toBe(false);
    expect(mismatch.unread_count).toBe(2);

    // Ghost node cannot be marked unread
    const ghostAttempt = markUnreadOnNodeInTree(afterWorking, ghostNode.node_key, '');
    expect(ghostAttempt.roots[3].state).toBe('ghost');
    expect(ghostAttempt.unread_count).toBe(2);

    // clearDoneOnNodeInTree restores shell back to 'shell' (not 'idle') and working stays 'working'
    const clearedShell = clearDoneOnNodeInTree(afterWorking, shellNode.node_key, '$32');
    expect(clearedShell.roots[1].state).toBe('shell');
    expect(clearedShell.roots[1].unread_done).toBe(false);
    expect(clearedShell.unread_count).toBe(1);

    const clearedWorking = clearPendingOnNodeInTree(clearedShell, workingNode.node_key, '$33');
    expect(clearedWorking.roots[2].state).toBe('working');
    expect(clearedWorking.roots[2].state_detail).toBe('running tests');
    expect(clearedWorking.roots[2].unread_done).toBe(false);
    expect(clearedWorking.unread_count).toBe(0);
  });

  it('marks another terminal unread (+1 pending) and jumps to it via jumpToNextUrgent across filters/workspaces', async () => {
    const store = new AppStore();
    const activeNode = makeNode({
      node_key: 'av:antigravity-cli:active-a',
      av_session_id: 'antigravity-cli:active-a',
      tmux_session_id: '$41',
      project: 'agentmux',
      title: 'Active Agent',
      state: 'idle',
    });
    const targetShell = makeNode({
      node_key: 'tmux:$42:100',
      tmux_session_id: '$42',
      agent_type: 'shell',
      profile_id: '',
      project: 'infra',
      title: 'Deploy Shell',
      state: 'shell',
    });
    store.workspaces = [
      {
        id: 'ws_a',
        name: 'Workspace A',
        color: '#6e8efb',
        description: '',
        sort_order: 0,
        created_at: '',
        updated_at: '',
        members: [
          {
            member_key: activeNode.node_key,
            av_session_id: activeNode.av_session_id,
            tmux_session_id: '$41',
          },
        ],
      },
    ];
    store.activeWorkspaceId = 'ws_a';
    store.typeFilter = 'agy';
    store.selectedNodeKey = activeNode.node_key;
    store.selectedTmuxSessionID = '$41';
    store.tree = {
      roots: [activeNode, targetShell],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux', 'infra'],
      synced_at: '',
    };

    const fetchMock = vi
      .fn()
      // 1. POST /api/sessions/$42/mark-unread
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ok: true,
            marked: true,
            state: 'done',
            unread_done: true,
            unread_count: 1,
          }),
          { status: 200 },
        ),
      )
      // 2. jumpToNextUrgent -> selectNode($42) -> POST /api/focus
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'shell' }), { status: 200 }),
      );
    vi.stubGlobal('fetch', fetchMock);

    const ok = await store.markUnreadNode(targetShell);
    expect(ok).toBe(true);
    expect(store.tree.unread_count).toBe(1);
    expect(store.tree.roots[1].state).toBe('done');
    expect(store.tree.roots[1].unread_done).toBe(true);
    expect(store.toastMessage).toContain('设为未读');

    const [markUrl, markInit] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(markUrl).toBe('./api/sessions/%2442/mark-unread');
    expect(markInit.method).toBe('POST');

    // Clicking "待处理" (jumpToNextUrgent) escapes workspace/type filter and jumps to $42
    await store.jumpToNextUrgent();
    expect(store.selectedTmuxSessionID).toBe('$42');
    expect(store.selectedNodeKey).toBe('tmux:$42:100');
    expect(store.activeWorkspaceId).toBe('');
    expect(store.typeFilter).toBe('all');
    expect(store.tree.unread_count).toBe(0);
    expect(store.tree.roots[1].state).toBe('shell');
    expect(store.tree.roots[1].unread_done).toBe(false);
  });

  it('preserves manual unread on currently selected terminal across window refocus until switching and jumping back', async () => {
    const store = new AppStore();
    const nodeA = makeNode({
      node_key: 'av:antigravity-cli:sel-a',
      av_session_id: 'antigravity-cli:sel-a',
      tmux_session_id: '$51',
      title: 'Term A',
      state: 'idle',
    });
    const nodeB = makeNode({
      node_key: 'av:antigravity-cli:sel-b',
      av_session_id: 'antigravity-cli:sel-b',
      tmux_session_id: '$52',
      title: 'Term B',
      state: 'idle',
    });
    store.tree = {
      roots: [nodeA, nodeB],
      collapsed: [],
      unread_count: 0,
      projects: ['agentmux'],
      synced_at: '',
    };

    const fetchMock = vi
      .fn()
      // 1. selectNode(A) -> POST /api/focus
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
      )
      // 2. markUnreadNode(A) -> POST /api/sessions/$51/mark-unread
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            ok: true,
            marked: true,
            state: 'done',
            unread_done: true,
            unread_count: 1,
          }),
          { status: 200 },
        ),
      )
      // 3. handleWindowFocusChange(false) -> POST /api/focus { clear: true }
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 1, state: '' }), { status: 200 }),
      )
      // 4. selectNode(B) -> POST /api/focus (for B; A remains unread)
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 1, state: 'idle' }), { status: 200 }),
      )
      // 5. jumpToNextUrgent() -> selectNode(A) -> POST /api/focus (clears A unread)
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 }),
      );
    vi.stubGlobal('fetch', fetchMock);

    await store.selectNode(nodeA);
    expect(fetchMock).toHaveBeenCalledTimes(1);

    // Mark currently selected Term A as unread
    const marked = await store.markUnreadNode(nodeA);
    expect(marked).toBe(true);
    expect(store.tree.unread_count).toBe(1);
    expect(store.tree.roots[0].state).toBe('done');
    expect(store.tree.roots[0].unread_done).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(2);

    // Window blurs and regains focus -> must NOT clear manual unread on Term A!
    await store.handleWindowFocusChange(false);
    expect(fetchMock).toHaveBeenCalledTimes(3);
    await store.handleWindowFocusChange(true);
    expect(fetchMock).toHaveBeenCalledTimes(3); // no POST /api/focus sent for guarded A
    expect(store.tree.unread_count).toBe(1);
    expect(store.tree.roots[0].state).toBe('done');
    expect(store.tree.roots[0].unread_done).toBe(true);

    // Switch to Term B -> Term A remains unread
    await store.selectNode(nodeB);
    expect(store.selectedTmuxSessionID).toBe('$52');
    expect(store.tree.unread_count).toBe(1);
    expect(store.tree.roots[0].unread_done).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(4);

    // Click "待处理" -> jumps back to Term A and marks it read
    await store.jumpToNextUrgent();
    expect(store.selectedTmuxSessionID).toBe('$51');
    expect(store.tree.unread_count).toBe(0);
    expect(store.tree.roots[0].state).toBe('idle');
    expect(store.tree.roots[0].unread_done).toBe(false);
    expect(fetchMock).toHaveBeenCalledTimes(5);
  });

  it('opens ReviveModal, blocks global shortcuts, and submits chosen profile/command/mode cleanly', async () => {
    const ghost = makeNode({
      node_key: 'av:antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
      kind: 'ghost',
      agent_type: 'agy',
      profile_id: 'agy4',
      profile_color: '#00838F',
      profile_detected: true,
      av_session_id: 'antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
      raw_cid: 'da5e2417-9a71-403e-9b0b-95fffd087fd4',
      tmux_session_id: '',
      tmux_session_name: '',
      state: 'ghost',
      cwd: '/tmp/autodl-tmp',
      project: 'autodl-tmp',
    });
    const revivedLive = makeNode({
      node_key: 'av:antigravity-cli:da5e2417-9a71-403e-9b0b-95fffd087fd4',
      kind: 'live',
      agent_type: 'agy',
      profile_id: 'agy4',
      profile_color: '#00838F',
      av_session_id: ghost.av_session_id,
      raw_cid: ghost.raw_cid,
      tmux_session_id: '$77',
      tmux_session_name: 'autodl-tmp-revive',
      state: 'idle',
      cwd: '/tmp/autodl-tmp',
      project: 'autodl-tmp',
    });

    const revivePosts: Record<string, unknown>[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes('/api/sessions/revive')) {
        revivePosts.push(JSON.parse(String(init?.body ?? '{}')));
        return new Response(
          JSON.stringify({
            node_key: revivedLive.node_key,
            tmux_session_id: '$77',
            tmux_session_name: 'autodl-tmp-revive',
          }),
          { status: 200 },
        );
      }
      if (url.includes('/api/workspaces')) {
        return new Response(JSON.stringify({ workspaces: [] }), { status: 200 });
      }
      if (url.includes('/api/tree')) {
        return new Response(
          JSON.stringify({
            roots: [revivedLive],
            collapsed: [],
            unread_count: 0,
            projects: ['autodl-tmp'],
            synced_at: '',
          }),
          { status: 200 },
        );
      }
      if (url.includes('/api/focus')) {
        return new Response(JSON.stringify({ unread_count: 0, state: 'idle' }), { status: 200 });
      }
      return new Response(null, { status: 204 });
    });
    vi.stubGlobal('fetch', fetchMock);

    const store = new AppStore();
    store.tree = {
      roots: [ghost],
      collapsed: [],
      unread_count: 0,
      projects: ['autodl-tmp'],
      synced_at: '',
    };

    // Missing CID shows toast and does not open modal
    const noCidGhost = makeNode({ kind: 'ghost', av_session_id: '', raw_cid: '' });
    store.openReviveModal(noCidGhost);
    expect(store.reviveTargetNode).toBeNull();
    expect(store.hasBlockingModalOpen).toBe(false);

    // Valid ghost opens ReviveModal and blocks global shortcuts
    store.openReviveModal(ghost);
    expect(store.reviveTargetNode?.node_key).toBe(ghost.node_key);
    expect(store.hasBlockingModalOpen).toBe(true);

    // Submit custom command in shell mode -> closes modal, sends command & launch_mode, selects $77
    const res = await store.submitRevive({
      node: ghost,
      agentType: 'agy',
      profileId: 'agy4',
      launchMode: 'shell',
      command: 'AGY4_PROXY_PROFILE=none agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4',
      name: 'autodl-tmp-revive',
      workspaceId: 'ws-99',
    });

    expect(res.tmux_session_id).toBe('$77');
    expect(store.reviveTargetNode).toBeNull();
    expect(store.hasBlockingModalOpen).toBe(false);
    expect(store.selectedTmuxSessionID).toBe('$77');
    expect(revivePosts).toEqual([
      {
        av_session_id: ghost.av_session_id,
        raw_cid: ghost.raw_cid,
        agent_type: 'agy',
        profile_id: 'agy4',
        launch_mode: 'shell',
        command: 'AGY4_PROXY_PROFILE=none agy4 --resume da5e2417-9a71-403e-9b0b-95fffd087fd4',
        cwd: '/tmp/autodl-tmp',
        project: 'autodl-tmp',
        name: 'autodl-tmp-revive',
        workspace_id: 'ws-99',
      },
    ]);
  });
});

describe('Round 2 Batch 4: R2-L-21 update polling and R2-L-23 focus targets', () => {
  const DOWNLOADING: UpdateStatus = {
    current_version: 'v0.2.6',
    latest_version: 'v0.2.7',
    update_available: true,
    state: 'downloading',
    can_self_update: true,
  };

  function json(body: unknown, status = 200): Response {
    return new Response(JSON.stringify(body), { status });
  }

  beforeEach(() => {
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function stubReload(): ReturnType<typeof vi.fn> {
    const reloadMock = vi.fn();
    vi.stubGlobal('window', { location: { href: 'https://av.whrpc/term/', reload: reloadMock } });
    return reloadMock;
  }

  it('R2-L-21: a single failed status poll during download neither enters restart-wait nor reloads', async () => {
    vi.useFakeTimers();
    const reloadMock = stubReload();
    let statusCalls = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        if (url.includes('/api/update/status')) {
          statusCalls += 1;
          if (statusCalls === 1) throw new Error('network blip');
          return json(DOWNLOADING);
        }
        if (url.includes('/api/health')) return json({ status: 'ok', version: 'v0.2.6' });
        return json({});
      }),
    );

    const store = new AppStore();
    store.handleUpdateStatusEvent(DOWNLOADING);
    expect(store.applyingUpdate).toBe(true);

    await vi.advanceTimersByTimeAsync(1000);
    expect(statusCalls).toBe(1);
    expect(store.restartingAfterUpdate).toBe(false);

    await vi.advanceTimersByTimeAsync(20_000);
    expect(store.restartingAfterUpdate).toBe(false);
    expect(store.applyingUpdate).toBe(true);
    expect(reloadMock).not.toHaveBeenCalled();
    store.disconnectSSE();
  });

  it('R2-L-21: consecutive failures infer a restart, but a still-downloading server resumes progress polling instead of a forced reload', async () => {
    vi.useFakeTimers();
    const reloadMock = stubReload();
    let statusCalls = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        if (url.includes('/api/update/status')) {
          statusCalls += 1;
          if (statusCalls <= 3) throw new Error('blip');
          return json(DOWNLOADING);
        }
        if (url.includes('/api/health')) return json({ status: 'ok', version: 'v0.2.6' });
        return json({});
      }),
    );

    const store = new AppStore();
    store.handleUpdateStatusEvent(DOWNLOADING);

    await vi.advanceTimersByTimeAsync(2000);
    expect(store.restartingAfterUpdate).toBe(false);
    await vi.advanceTimersByTimeAsync(1000);
    expect(statusCalls).toBe(3);
    expect(store.restartingAfterUpdate).toBe(true);

    // First health poll: old version, never offline -> asks for status -> downloading
    await vi.advanceTimersByTimeAsync(1300);
    expect(store.restartingAfterUpdate).toBe(false);
    expect(store.applyingUpdate).toBe(true);

    // Well past the 12 s force-reload window: still no reload, progress polling continues
    const callsBefore = statusCalls;
    await vi.advanceTimersByTimeAsync(15_000);
    expect(statusCalls).toBeGreaterThan(callsBefore);
    expect(reloadMock).not.toHaveBeenCalled();
    store.disconnectSSE();
  });

  it('R2-L-21: a downloading status arriving during an inferred restart-wait falls back to progress polling', async () => {
    vi.useFakeTimers();
    const reloadMock = stubReload();
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('offline')));

    const store = new AppStore();
    store.handleUpdateStatusEvent(DOWNLOADING);
    await vi.advanceTimersByTimeAsync(3000);
    expect(store.restartingAfterUpdate).toBe(true);

    // e.g. delivered via a reconnected SSE stream
    store.handleUpdateStatusEvent({ ...DOWNLOADING });
    expect(store.restartingAfterUpdate).toBe(false);
    expect(store.applyingUpdate).toBe(true);
    expect(store.updateStatus?.state).toBe('downloading');
    expect(reloadMock).not.toHaveBeenCalled();
    store.disconnectSSE();
  });

  it('R2-L-21: reloads once the server is back on the new version, after an inferred restart or between two polls', async () => {
    vi.useFakeTimers();
    const reloadMock = stubReload();
    let healthCalls = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        const url = String(input);
        if (url.includes('/api/health')) {
          healthCalls += 1;
          if (healthCalls === 1) throw new Error('ECONNREFUSED');
          return json({ status: 'ok', version: 'v0.2.7' });
        }
        throw new Error('ECONNREFUSED');
      }),
    );

    const store = new AppStore();
    store.handleUpdateStatusEvent(DOWNLOADING);
    await vi.advanceTimersByTimeAsync(3000);
    expect(store.restartingAfterUpdate).toBe(true);
    await vi.advanceTimersByTimeAsync(2500);
    expect(reloadMock).toHaveBeenCalledTimes(1);
    store.disconnectSSE();

    // Fast restart: the next successful poll already reports the new binary
    const reload2 = stubReload();
    let statusCalls = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => {
        if (String(input).includes('/api/update/status')) {
          statusCalls += 1;
          if (statusCalls === 1) throw new Error('ECONNREFUSED');
          return json({
            current_version: 'v0.2.7',
            latest_version: 'v0.2.7',
            update_available: false,
            state: 'idle',
            can_self_update: true,
          });
        }
        return json({});
      }),
    );
    const store2 = new AppStore();
    store2.handleUpdateStatusEvent(DOWNLOADING);
    await vi.advanceTimersByTimeAsync(2000);
    expect(store2.restartingAfterUpdate).toBe(false);
    expect(reload2).toHaveBeenCalledTimes(1);
    store2.disconnectSSE();
  });

  function tree(roots: TreeNode[]): TreeResponse {
    return { roots, collapsed: [], unread_count: 0, projects: [], synced_at: '' };
  }

  it('R2-L-23: focusNodeByKey finds a node whose tmux node_key was upgraded to av:, using the tmux fallback', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => json({})));
    const store = new AppStore();
    const upgraded = makeNode({
      node_key: 'av:antigravity-cli:c42',
      av_session_id: 'antigravity-cli:c42',
      tmux_session_id: '$42',
      tmux_created_at: 4200,
    });
    store.tree = tree([upgraded]);

    await store.focusNodeByKey('tmux:$42:4200');
    expect(store.selectedNodeKey).toBe('av:antigravity-cli:c42');

    store.selectedNodeKey = '';
    store.selectedTmuxSessionID = '';
    await store.focusNodeByKey('av:antigravity-cli:stale', '$42');
    expect(store.selectedTmuxSessionID).toBe('$42');
    expect(store.pendingFocusTarget).toBeNull();
  });

  it('R2-L-23: a pending focus target expires, so a later session reusing the tmux id is not auto-selected', async () => {
    vi.useFakeTimers();
    const other = makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1', tmux_created_at: 1 });
    const reused = makeNode({ node_key: 'tmux:$5:999', tmux_session_id: '$5', tmux_created_at: 999 });
    let nextTree = tree([other]);
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) => (String(input).includes('/api/tree') ? json(nextTree) : json({}))),
    );
    const store = new AppStore();
    store.tree = tree([other]);
    store.selectedNodeKey = other.node_key;
    store.selectedTmuxSessionID = '$1';

    // Target not in the tree: parked as pending with a TTL
    await store.focusNodeByKey('av:antigravity-cli:gone', '$5');
    expect(store.pendingFocusTarget?.tmuxSessionId).toBe('$5');
    expect(store.selectedTmuxSessionID).toBe('$1');

    // Long after the TTL a new session reuses $5: it must not steal the selection
    await vi.advanceTimersByTimeAsync(60_000);
    nextTree = tree([other, reused]);
    await store.refreshTree();
    expect(store.pendingFocusTarget).toBeNull();
    expect(store.selectedTmuxSessionID).toBe('$1');

    // Within the TTL the pending target is still honoured
    nextTree = tree([other]);
    await store.focusNodeByKey('tmux:$7:700');
    expect(store.pendingFocusTarget?.nodeKey).toBe('tmux:$7:700');
    nextTree = tree([other, makeNode({ node_key: 'av:antigravity-cli:c7', tmux_session_id: '$7', tmux_created_at: 700 })]);
    await vi.advanceTimersByTimeAsync(5_000);
    await store.refreshTree();
    expect(store.pendingFocusTarget).toBeNull();
    expect(store.selectedTmuxSessionID).toBe('$7');
    store.disconnectSSE();
  });

  it('R2-L-23: clicking a web notification passes the tmux session as fallback', async () => {
    const created: Array<{ onclick: (() => void) | null }> = [];
    class FakeNotification {
      static permission = 'granted';
      onclick: (() => void) | null = null;
      constructor() {
        created.push(this);
      }
      close(): void {}
    }
    class FakeEventSource {
      static instances: FakeEventSource[] = [];
      onopen: (() => void) | null = null;
      onerror: (() => void) | null = null;
      listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
      constructor(public url: string) {
        FakeEventSource.instances.push(this);
      }
      addEventListener(type: string, cb: (ev: MessageEvent) => void): void {
        this.listeners.set(type, [...(this.listeners.get(type) ?? []), cb]);
      }
      emit(type: string, data: unknown): void {
        for (const cb of this.listeners.get(type) ?? []) cb({ data: JSON.stringify(data) } as MessageEvent);
      }
      close(): void {}
    }
    vi.stubGlobal('Notification', FakeNotification);
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal('window', { location: { href: 'http://127.0.0.1:22180/' }, focus: vi.fn() });
    // R3-L-10: system notifications are for a page in the background.
    vi.stubGlobal('document', { hidden: true });
    vi.stubGlobal('fetch', vi.fn(async () => json({})));

    const store = new AppStore();
    const focusSpy = vi.spyOn(store, 'focusNodeByKey');
    store.tree = tree([
      makeNode({ node_key: 'tmux:$1:1', tmux_session_id: '$1' }),
      makeNode({ node_key: 'av:antigravity-cli:c2', tmux_session_id: '$2', tmux_created_at: 200 }),
    ]);
    store.connectSSE();
    FakeEventSource.instances[0].emit('state_changed', {
      node_key: 'tmux:$2:200',
      tmux_session_id: '$2',
      title: 'bg',
      state: 'waiting_input',
      should_notify: true,
      unread_done: false,
      unread_count: 1,
      timestamp: '2026-12-13T00:00:00Z',
    });
    expect(created).toHaveLength(1);
    created[0].onclick?.();
    expect(focusSpy).toHaveBeenCalledWith('tmux:$2:200', '$2');
    await Promise.resolve();
    expect(store.selectedTmuxSessionID).toBe('$2');
    store.disconnectSSE();
  });
});
