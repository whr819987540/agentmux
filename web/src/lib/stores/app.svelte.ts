import {
  buildEventsUrl,
  collapseSession,
  deleteContinuation,
  deriveSession,
  fetchPreferences,
  fetchTree,
  getJumpNext,
  getStoredToken,
  killSession,
  postFocus,
  renameSession,
  restoreSession,
  reviveSession,
  setContinuation,
  updatePreferences,
} from '../api';
import type {
  AgentTypeFilter,
  DeriveRequest,
  DeriveResponse,
  Preferences,
  Profile,
  ProjectInfo,
  ReviveRequest,
  ReviveResponse,
  SseSnapshotEvent,
  SseStateChangedEvent,
  TreeNode,
  TreeResponse,
  WsConnectionStatus,
} from '../types';

export const DEFAULT_PREFERENCES: Preferences = {
  launch_mode: 'direct',
  profile_strategy: 'inherit',
  default_profile: 'agy',
  inject_parent_context: true,
  context_prompt_template: '前序会话 ID: {{parent_cid}}，请结合该会话上下文继续后续任务：',
  theme: 'dark',
  font_size: 14,
  notify_on_waiting: true,
  notify_on_done: true,
};

export const DEFAULT_PROFILES: Profile[] = [
  { id: 'agy', label: 'agy', color: '#1565C0' },
  { id: 'agy2', label: 'agy2', color: '#E65100' },
  { id: 'agy3', label: 'agy3', color: '#8E24AA' },
  { id: 'agy4', label: 'agy4', color: '#00838F' },
];

export function matchesNodeFilter(
  node: TreeNode,
  typeFilter: AgentTypeFilter,
  projectFilter: string,
): boolean {
  if (typeFilter === 'agy' && node.agent_type !== 'agy') return false;
  if (typeFilter === 'claude' && node.agent_type !== 'claude') return false;
  if (typeFilter === 'other' && (node.agent_type === 'agy' || node.agent_type === 'claude')) {
    return false;
  }
  if (projectFilter && node.project !== projectFilter) return false;
  return true;
}

/**
 * Filters the active projection tree while preserving full skeleton ancestor chains
 * above every matching live node.
 */
export function filterTreeNodes(
  nodes: TreeNode[],
  typeFilter: AgentTypeFilter,
  projectFilter: string,
): TreeNode[] {
  if (typeFilter === 'all' && !projectFilter) {
    return nodes;
  }
  const out: TreeNode[] = [];
  for (const node of nodes) {
    const filteredChildren = filterTreeNodes(node.children ?? [], typeFilter, projectFilter);
    const selfLiveMatch = node.kind === 'live' && matchesNodeFilter(node, typeFilter, projectFilter);
    if (selfLiveMatch || filteredChildren.length > 0) {
      out.push({
        ...node,
        children: filteredChildren,
      });
    }
  }
  return out;
}

export function flattenTree(nodes: TreeNode[]): TreeNode[] {
  const result: TreeNode[] = [];
  const walk = (list: TreeNode[]) => {
    for (const node of list) {
      result.push(node);
      if (node.children?.length) {
        walk(node.children);
      }
    }
  };
  walk(nodes);
  return result;
}

export function findNodeInTree(
  nodes: TreeNode[],
  predicate: (node: TreeNode) => boolean,
): TreeNode | null {
  for (const node of nodes) {
    if (predicate(node)) return node;
    if (node.children?.length) {
      const found = findNodeInTree(node.children, predicate);
      if (found) return found;
    }
  }
  return null;
}

export function findNodePath(
  nodes: TreeNode[],
  predicate: (node: TreeNode) => boolean,
): TreeNode[] {
  for (const node of nodes) {
    if (predicate(node)) {
      return [node];
    }
    if (node.children?.length) {
      const sub = findNodePath(node.children, predicate);
      if (sub.length > 0) {
        return [node, ...sub];
      }
    }
  }
  return [];
}

export function countUnreadNodes(nodes: TreeNode[]): number {
  let count = 0;
  for (const node of flattenTree(nodes)) {
    if (node.kind === 'live' && (node.state === 'waiting_input' || node.unread_done || node.state === 'done')) {
      count += 1;
    }
  }
  return count;
}

/**
 * Selects the highest-priority pending live node (`waiting_input` > `done`),
 * cycling past `currentNodeKey` / `currentTmuxSessionID` if multiple share priority.
 */
export function pickNextUrgentNode(
  roots: TreeNode[],
  currentNodeKey: string,
  currentTmuxSessionID = '',
): TreeNode | null {
  const flat = flattenTree(roots).filter((n) => n.kind === 'live');
  const waiting = flat.filter((n) => n.state === 'waiting_input');
  const done = flat.filter((n) => n.state === 'done' || n.unread_done);
  const candidates = waiting.length > 0 ? waiting : done;
  if (candidates.length === 0) return null;

  const currentIdx = candidates.findIndex(
    (n) =>
      (currentTmuxSessionID && n.tmux_session_id === currentTmuxSessionID) ||
      (currentNodeKey && n.node_key === currentNodeKey),
  );
  if (currentIdx === -1 || candidates.length === 1) {
    return candidates[0];
  }
  return candidates[(currentIdx + 1) % candidates.length];
}

/**
 * Resolves the active node across tree updates while keeping PTY identity stable
 * when a node's `node_key` upgrades from `tmux:...` to `av:...`.
 */
export function resolveSelectedNode(
  tree: TreeResponse,
  selectedTmuxSessionID: string,
  selectedNodeKey: string,
): TreeNode | null {
  if (selectedTmuxSessionID) {
    const byTmux = findNodeInTree(
      tree.roots,
      (n) => n.kind === 'live' && n.tmux_session_id === selectedTmuxSessionID,
    );
    if (byTmux) return byTmux;
  }
  if (selectedNodeKey) {
    const byKey = findNodeInTree(tree.roots, (n) => n.node_key === selectedNodeKey);
    if (byKey) return byKey;
  }
  return null;
}

export function resolveParentCID(parent: TreeNode | null): string {
  if (!parent) return '';
  if (parent.raw_cid) return parent.raw_cid;
  if (parent.av_session_id) {
    const idx = parent.av_session_id.indexOf(':');
    return idx >= 0 ? parent.av_session_id.slice(idx + 1) : parent.av_session_id;
  }
  return '';
}

export function interpolateContextPrompt(template: string, parent: TreeNode | null): string {
  const cid = resolveParentCID(parent);
  return template.replace(/\{\{\s*parent_cid\s*\}\}/g, cid);
}

export function chooseDefaultProfile(
  parent: TreeNode | null,
  prefs: Preferences,
  availableProfiles: Profile[],
): string {
  const validIds = new Set(availableProfiles.map((p) => p.id));
  if (prefs.profile_strategy === 'inherit' && parent?.profile_id) {
    if (validIds.size === 0 || validIds.has(parent.profile_id)) {
      return parent.profile_id;
    }
  }
  if (prefs.default_profile && (validIds.size === 0 || validIds.has(prefs.default_profile))) {
    return prefs.default_profile;
  }
  return availableProfiles[0]?.id ?? 'agy';
}

export interface DeriveFormValues {
  parent: TreeNode | null;
  project: string;
  cwd: string;
  agentType: string;
  profileId: string;
  launchMode: 'direct' | 'shell';
  name: string;
  injectContext: boolean;
  contextPrompt: string;
  initialTask: string;
}

export function buildDerivePayload(values: DeriveFormValues): DeriveRequest {
  const parentAvId = values.parent?.av_session_id || undefined;
  const parentNodeKey = values.parent?.node_key || undefined;
  const trimmedName = values.name.trim();
  const trimmedTask = values.initialTask.trim();
  const trimmedContext = values.contextPrompt.trim();

  return {
    parent_node_key: parentNodeKey,
    parent_av_session_id: parentAvId,
    project: values.project.trim(),
    cwd: values.cwd.trim(),
    agent_type: values.agentType || 'agy',
    profile_id: values.profileId || 'agy',
    launch_mode: values.launchMode,
    name: trimmedName || undefined,
    inject_context: values.injectContext && Boolean(parentAvId),
    context_prompt: values.injectContext && trimmedContext ? trimmedContext : undefined,
    initial_task: trimmedTask || undefined,
  };
}

export function applyStateChangedToTree(
  tree: TreeResponse,
  evt: SseStateChangedEvent,
): { tree: TreeResponse; matched: boolean } {
  let matched = false;
  const patchList = (nodes: TreeNode[]): TreeNode[] =>
    nodes.map((node) => {
      const isMatch =
        (evt.node_key && node.node_key === evt.node_key) ||
        (evt.tmux_session_id && node.tmux_session_id === evt.tmux_session_id) ||
        (evt.av_session_id && node.av_session_id === evt.av_session_id);

      const children = node.children?.length ? patchList(node.children) : [];
      if (isMatch) {
        matched = true;
        return {
          ...node,
          state: evt.state,
          state_detail: evt.detail ?? node.state_detail,
          unread_done: evt.unread_done,
          children,
        };
      }
      return children !== node.children ? { ...node, children } : node;
    });

  const roots = patchList(tree.roots);
  const collapsed = patchList(tree.collapsed);
  return {
    matched,
    tree: {
      ...tree,
      roots,
      collapsed,
      unread_count: typeof evt.unread_count === 'number' ? evt.unread_count : countUnreadNodes(roots),
    },
  };
}

export function clearDoneOnNodeInTree(
  tree: TreeResponse,
  nodeKey: string,
  tmuxSessionID: string,
): TreeResponse {
  const clearList = (nodes: TreeNode[]): TreeNode[] =>
    nodes.map((node) => {
      const isMatch =
        (tmuxSessionID && node.tmux_session_id === tmuxSessionID) ||
        (nodeKey && node.node_key === nodeKey);
      const children = node.children?.length ? clearList(node.children) : [];
      if (isMatch && (node.state === 'done' || node.unread_done)) {
        return {
          ...node,
          state: node.state === 'done' ? 'idle' : node.state,
          unread_done: false,
          children,
        };
      }
      return children !== node.children ? { ...node, children } : node;
    });

  const roots = clearList(tree.roots);
  return {
    ...tree,
    roots,
    unread_count: countUnreadNodes(roots),
  };
}

function createClientId(): string {
  try {
    const existing = sessionStorage.getItem('agentmux_client_id');
    if (existing) return existing;
    const id =
      typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
        ? crypto.randomUUID()
        : `web-${Math.random().toString(36).slice(2, 10)}`;
    sessionStorage.setItem('agentmux_client_id', id);
    return id;
  } catch {
    return `web-${Math.random().toString(36).slice(2, 10)}`;
  }
}

export class AppStore {
  tree = $state<TreeResponse>({
    roots: [],
    collapsed: [],
    unread_count: 0,
    projects: [],
    synced_at: '',
  });
  preferences = $state<Preferences>({ ...DEFAULT_PREFERENCES });
  profiles = $state<Profile[]>([...DEFAULT_PROFILES]);
  configuredProjects = $state<ProjectInfo[]>([]);
  agentsviewPublicUrl = $state<string>('https://av.whrpc');

  typeFilter = $state<AgentTypeFilter>('all');
  projectFilter = $state<string>('');
  selectedNodeKey = $state<string>('');
  selectedTmuxSessionID = $state<string>('');
  wsStatus = $state<WsConnectionStatus>('disconnected');
  sseConnected = $state<boolean>(false);
  loadingTree = $state<boolean>(false);
  actionError = $state<string>('');
  toastMessage = $state<string>('');

  // Modal state
  deriveModalOpen = $state<boolean>(false);
  deriveParentNode = $state<TreeNode | null>(null);
  settingsModalOpen = $state<boolean>(false);
  reparentTargetNode = $state<TreeNode | null>(null);
  renameTargetNode = $state<TreeNode | null>(null);

  // Pending focus target from URL (?focus= / #focus=) or Tauri notification click
  pendingFocusTarget = $state<string>('');

  readonly clientId = createClientId();
  private eventSource: EventSource | null = null;
  private sseReconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private toastTimer: ReturnType<typeof setTimeout> | null = null;
  private hasAutoSelectedInitial = false;

  filteredRoots = $derived.by(() =>
    filterTreeNodes(this.tree.roots, this.typeFilter, this.projectFilter),
  );

  filteredCollapsed = $derived.by(() => {
    if (this.typeFilter === 'all' && !this.projectFilter) return this.tree.collapsed;
    return this.tree.collapsed.filter((n) =>
      matchesNodeFilter(n, this.typeFilter, this.projectFilter),
    );
  });

  selectedNode = $derived.by(() =>
    resolveSelectedNode(this.tree, this.selectedTmuxSessionID, this.selectedNodeKey),
  );

  breadcrumbs = $derived.by(() => {
    if (!this.selectedTmuxSessionID && !this.selectedNodeKey) return [] as TreeNode[];
    return findNodePath(
      this.tree.roots,
      (n) =>
        (this.selectedTmuxSessionID &&
          n.kind === 'live' &&
          n.tmux_session_id === this.selectedTmuxSessionID) ||
        (Boolean(this.selectedNodeKey) && n.node_key === this.selectedNodeKey),
    );
  });

  allProjects = $derived.by(() => {
    const names = new Set<string>();
    for (const p of this.configuredProjects) {
      if (p.name) names.add(p.name);
    }
    for (const p of this.tree.projects ?? []) {
      if (p) names.add(p);
    }
    for (const n of flattenTree(this.tree.roots)) {
      if (n.project) names.add(n.project);
    }
    for (const n of this.tree.collapsed ?? []) {
      if (n.project) names.add(n.project);
    }
    return Array.from(names).sort((a, b) => a.localeCompare(b));
  });

  showToast(msg: string, durationMs = 3500): void {
    this.toastMessage = msg;
    if (this.toastTimer) clearTimeout(this.toastTimer);
    this.toastTimer = setTimeout(() => {
      this.toastMessage = '';
    }, durationMs);
  }

  applyThemeToDocument(): void {
    if (typeof document === 'undefined') return;
    document.documentElement.dataset.theme = this.preferences.theme || 'dark';
  }

  async bootstrap(): Promise<void> {
    await Promise.all([this.loadPreferences(), this.refreshTree(false)]);
    this.connectSSE();
  }

  async loadPreferences(): Promise<void> {
    try {
      const res = await fetchPreferences();
      if (res.preferences) {
        this.preferences = { ...DEFAULT_PREFERENCES, ...res.preferences };
      }
      if (res.profiles?.length) {
        this.profiles = res.profiles;
      }
      if (res.projects) {
        this.configuredProjects = res.projects.map((p) =>
          typeof p === 'string' ? { name: p } : p,
        );
      }
      if (res.agentsview_public_url) {
        this.agentsviewPublicUrl = res.agentsview_public_url.replace(/\/+$/, '');
      }
      this.applyThemeToDocument();
    } catch (err) {
      this.actionError = err instanceof Error ? err.message : '加载设置失败';
    }
  }

  async refreshTree(forceRefresh = false): Promise<void> {
    this.loadingTree = true;
    try {
      const nextTree = await fetchTree(forceRefresh);
      this.applyTreeSnapshot(nextTree);
      this.actionError = '';
    } catch (err) {
      this.actionError = err instanceof Error ? err.message : '加载会话树失败';
    } finally {
      this.loadingTree = false;
    }
  }

  private applyTreeSnapshot(nextTree: TreeResponse): void {
    this.tree = nextTree;

    if (this.pendingFocusTarget) {
      const target = this.pendingFocusTarget;
      const found = findNodeInTree(
        nextTree.roots,
        (n) => n.node_key === target || n.tmux_session_id === target || n.av_session_id === target,
      );
      if (found) {
        this.pendingFocusTarget = '';
        void this.selectNode(found);
        return;
      }
    }

    const resolved = resolveSelectedNode(
      nextTree,
      this.selectedTmuxSessionID,
      this.selectedNodeKey,
    );
    if (resolved) {
      // Transparently update node_key (e.g. tmux:... -> av:...) without disturbing tmuxSessionID
      this.selectedNodeKey = resolved.node_key;
      if (resolved.kind === 'live' && resolved.tmux_session_id) {
        this.selectedTmuxSessionID = resolved.tmux_session_id;
      }
      this.hasAutoSelectedInitial = true;
      return;
    }

    // Selected node disappeared (e.g. killed/collapsed)
    if (this.selectedNodeKey || this.selectedTmuxSessionID) {
      this.selectedNodeKey = '';
      this.selectedTmuxSessionID = '';
    }

    if (!this.hasAutoSelectedInitial) {
      const firstLive = findNodeInTree(nextTree.roots, (n) => n.kind === 'live');
      if (firstLive) {
        this.hasAutoSelectedInitial = true;
        void this.selectNode(firstLive);
      }
    }
  }

  async selectNode(node: TreeNode): Promise<void> {
    this.selectedNodeKey = node.node_key;
    this.selectedTmuxSessionID = node.kind === 'live' ? (node.tmux_session_id ?? '') : '';
    this.hasAutoSelectedInitial = true;

    if (node.kind === 'live') {
      const wasDone = node.state === 'done' || node.unread_done;
      if (wasDone) {
        this.tree = clearDoneOnNodeInTree(
          this.tree,
          node.node_key,
          node.tmux_session_id ?? '',
        );
      }
      try {
        const res = await postFocus({
          client_id: this.clientId,
          node_key: node.node_key,
          tmux_session_id: node.tmux_session_id,
        });
        if (typeof res?.unread_count === 'number') {
          this.tree = { ...this.tree, unread_count: res.unread_count };
        }
      } catch {
        // non-fatal if focus report transiently fails
      }
    }
  }

  async focusNodeByKey(targetKey: string): Promise<void> {
    if (!targetKey) return;
    const found = findNodeInTree(
      this.tree.roots,
      (n) =>
        n.node_key === targetKey ||
        n.tmux_session_id === targetKey ||
        n.av_session_id === targetKey,
    );
    if (found) {
      await this.selectNode(found);
      return;
    }
    this.pendingFocusTarget = targetKey;
    await this.refreshTree(true);
  }

  async jumpToNextUrgent(): Promise<void> {
    const localTarget = pickNextUrgentNode(
      this.tree.roots,
      this.selectedNodeKey,
      this.selectedTmuxSessionID,
    );
    if (localTarget) {
      await this.selectNode(localTarget);
      return;
    }

    try {
      const remote = await getJumpNext();
      if (remote?.node_key || remote?.tmux_session_id) {
        await this.focusNodeByKey(remote.node_key || remote.tmux_session_id || '');
      } else {
        this.showToast('当前没有待处理的会话');
      }
    } catch {
      this.showToast('当前没有待处理的会话');
    }
  }

  connectSSE(): void {
    this.disconnectSSE();
    const token = getStoredToken();
    if (!token || typeof EventSource === 'undefined') return;

    const es = new EventSource(buildEventsUrl(token));
    this.eventSource = es;

    es.onopen = () => {
      this.sseConnected = true;
    };

    es.addEventListener('snapshot', (ev: MessageEvent) => {
      this.sseConnected = true;
      try {
        const payload = JSON.parse(ev.data) as SseSnapshotEvent;
        if (payload.tree) {
          this.applyTreeSnapshot(payload.tree);
        }
      } catch {
        // ignore malformed event
      }
    });

    es.addEventListener('state_changed', (ev: MessageEvent) => {
      try {
        const payload = JSON.parse(ev.data) as SseStateChangedEvent;
        const { tree, matched } = applyStateChangedToTree(this.tree, payload);
        this.tree = tree;
        if (!matched) {
          void this.refreshTree(false);
        }
        this.maybeNotifyWeb(payload);
      } catch {
        // ignore malformed event
      }
    });

    es.addEventListener('tree_updated', () => {
      void this.refreshTree(false);
    });

    es.addEventListener('heartbeat', () => {
      this.sseConnected = true;
    });

    es.onerror = () => {
      this.sseConnected = false;
      es.close();
      if (this.eventSource === es) {
        this.eventSource = null;
        if (this.sseReconnectTimer) clearTimeout(this.sseReconnectTimer);
        this.sseReconnectTimer = setTimeout(() => {
          this.connectSSE();
        }, 3000);
      }
    };
  }

  disconnectSSE(): void {
    if (this.sseReconnectTimer) {
      clearTimeout(this.sseReconnectTimer);
      this.sseReconnectTimer = null;
    }
    if (this.eventSource) {
      this.eventSource.close();
      this.eventSource = null;
    }
    this.sseConnected = false;
  }

  private maybeNotifyWeb(evt: SseStateChangedEvent): void {
    if (typeof window === 'undefined' || typeof document === 'undefined') return;
    if ((window as unknown as Record<string, unknown>).__TAURI_INTERNALS__) return;
    if (!document.hidden || !evt.should_notify) return;

    if (evt.state === 'waiting_input' && !this.preferences.notify_on_waiting) return;
    if (evt.state === 'done' && !this.preferences.notify_on_done) return;
    if (evt.state !== 'waiting_input' && evt.state !== 'done') return;

    if (typeof Notification === 'undefined' || Notification.permission !== 'granted') return;

    const label = evt.state === 'waiting_input' ? '等待输入/审批' : '本轮已完成';
    const title = `AgentMux · ${evt.title || evt.tmux_session_id || '会话'} (${label})`;
    const body = evt.detail || `${evt.project ? `[${evt.project}] ` : ''}${evt.profile_id || ''}`;
    const notification = new Notification(title, {
      body: body.trim() || undefined,
      tag: evt.node_key || evt.tmux_session_id,
    });
    notification.onclick = () => {
      window.focus();
      void this.focusNodeByKey(evt.node_key || evt.tmux_session_id || '');
      notification.close();
    };
  }

  openDeriveModal(parent: TreeNode | null): void {
    this.deriveParentNode = parent;
    this.deriveModalOpen = true;
  }

  closeDeriveModal(): void {
    this.deriveModalOpen = false;
    this.deriveParentNode = null;
  }

  async submitDerive(values: DeriveFormValues): Promise<DeriveResponse> {
    const payload = buildDerivePayload(values);
    const res = await deriveSession(payload);
    this.closeDeriveModal();
    this.selectedTmuxSessionID = res.tmux_session_id;
    this.selectedNodeKey = res.node_key;
    this.hasAutoSelectedInitial = true;
    await this.refreshTree(true);
    this.showToast(`已创建会话 ${res.tmux_session_name}`);
    return res;
  }

  private reportActionError(prefix: string, err: unknown): string {
    const detail = err instanceof Error ? err.message : String(err || '');
    const msg = detail ? `${prefix}: ${detail}` : prefix;
    this.actionError = msg;
    this.showToast(msg);
    return msg;
  }

  async reviveGhostNode(node: TreeNode): Promise<ReviveResponse | null> {
    if (!node.av_session_id || !node.raw_cid) {
      this.showToast('缺少会话 CID，无法复活');
      return null;
    }
    try {
      const res = await reviveSession({
        av_session_id: node.av_session_id,
        raw_cid: node.raw_cid,
        profile_id: node.profile_id || this.preferences.default_profile || 'agy',
        cwd: node.cwd,
        project: node.project,
      });
      this.actionError = '';
      this.selectedTmuxSessionID = res.tmux_session_id;
      this.selectedNodeKey = res.node_key;
      await this.refreshTree(true);
      this.showToast(`已复活终端 ${res.tmux_session_name}`);
      return res;
    } catch (err) {
      this.reportActionError('复活终端失败', err);
      return null;
    }
  }

  async collapseNode(node: TreeNode): Promise<boolean> {
    if (!node.tmux_session_id) return false;
    try {
      await collapseSession(node.tmux_session_id);
      this.actionError = '';
      if (this.selectedTmuxSessionID === node.tmux_session_id) {
        this.selectedTmuxSessionID = '';
        this.selectedNodeKey = '';
      }
      await this.refreshTree(true);
      this.showToast(`已收起 ${node.title || node.tmux_session_name}`);
      return true;
    } catch (err) {
      this.reportActionError('收起终端失败', err);
      return false;
    }
  }

  async restoreNode(node: TreeNode): Promise<boolean> {
    if (!node.tmux_session_id) return false;
    try {
      await restoreSession(node.tmux_session_id);
      this.actionError = '';
      await this.refreshTree(true);
      await this.focusNodeByKey(node.tmux_session_id);
      this.showToast(`已恢复 ${node.title || node.tmux_session_name}`);
      return true;
    } catch (err) {
      this.reportActionError('恢复终端失败', err);
      return false;
    }
  }

  async killNode(node: TreeNode): Promise<boolean> {
    if (!node.tmux_session_id) return false;
    try {
      await killSession(node.tmux_session_id);
      this.actionError = '';
      if (this.selectedTmuxSessionID === node.tmux_session_id) {
        this.selectedTmuxSessionID = '';
        this.selectedNodeKey = '';
      }
      await this.refreshTree(true);
      this.showToast(`已销毁终端 ${node.tmux_session_name || node.title}`);
      return true;
    } catch (err) {
      this.reportActionError('销毁终端失败', err);
      return false;
    }
  }

  async renameNode(node: TreeNode, newName: string, full = false): Promise<void> {
    if (!node.tmux_session_id) return;
    await renameSession(node.tmux_session_id, newName, full);
    this.renameTargetNode = null;
    await this.refreshTree(true);
    this.showToast('会话已重命名');
  }

  async reparentNode(child: TreeNode, previousSessionId: string): Promise<void> {
    const childKey = child.av_session_id || child.node_key;
    await setContinuation(childKey, previousSessionId);
    this.reparentTargetNode = null;
    await this.refreshTree(true);
    this.showToast('已更新父子关系');
  }

  async unparentNode(node: TreeNode): Promise<boolean> {
    const key = node.av_session_id || node.node_key;
    try {
      await deleteContinuation(key);
      this.actionError = '';
      await this.refreshTree(true);
      this.showToast('已解除父子关系');
      return true;
    } catch (err) {
      this.reportActionError('解除父子关系失败', err);
      return false;
    }
  }

  async savePreferences(partial: Partial<Preferences>): Promise<void> {
    const updated = await updatePreferences(partial);
    this.preferences = { ...this.preferences, ...updated };
    this.applyThemeToDocument();
  }

  async toggleTheme(): Promise<void> {
    const next = this.preferences.theme === 'dark' ? 'light' : 'dark';
    this.preferences = { ...this.preferences, theme: next };
    this.applyThemeToDocument();
    try {
      await updatePreferences({ theme: next });
    } catch {
      // keep optimistic UI theme
    }
  }

  async adjustFontSize(delta: number): Promise<void> {
    const next = Math.min(24, Math.max(10, (this.preferences.font_size || 14) + delta));
    if (next === this.preferences.font_size) return;
    this.preferences = { ...this.preferences, font_size: next };
    try {
      await updatePreferences({ font_size: next });
    } catch {
      // keep optimistic font size
    }
  }

  openInAgentsView(node: TreeNode | null): void {
    if (!node?.av_session_id) return;
    const base = (this.agentsviewPublicUrl || 'https://av.whrpc').replace(/\/+$/, '');
    const url = `${base}/sessions/${encodeURIComponent(node.av_session_id)}`;
    window.open(url, '_blank', 'noopener,noreferrer');
  }
}

export const appStore = new AppStore();
