import type {
  ClearPendingResponse,
  CreateFolderRequest,
  CreateNoteRequest,
  CreateWorkspaceRequest,
  DeriveRequest,
  DeriveResponse,
  DismissArchiveResponse,
  FocusRequest,
  FocusResponse,
  FoldersResponse,
  FsDirsResponse,
  HealthResponse,
  JumpNextResponse,
  KeepInactiveWorkspaceTreeRequest,
  MarkUnreadResponse,
  Note,
  NotesResponse,
  Preferences,
  PreferencesResponse,
  RemoveWorkspaceMembersRequest,
  RecoverableSession,
  ReorderFolderRequest,
  RestoreArchiveRequest,
  RestoreArchiveResponse,
  ReviveRequest,
  ReviveResponse,
  SetFolderMembershipRequest,
  SetHighlightResponse,
  SetSessionProjectResponse,
  SessionAgentsResponse,
  SessionFolder,
  RenameAgentSessionResponse,
  TranscriptPage,
  TreeResponse,
  UpdateFolderRequest,
  UpdateNoteRequest,
  UpdateStatus,
  UpdateWorkspaceRequest,
  Workspace,
  WorkspaceMember,
  WorkspacesResponse,
  SyncContinuationResponse,
} from './types';

/**
 * localStorage key under which older web UI builds kept the access token, and which desktop
 * clients up to v0.5.3 still seed on every page load. The current UI never writes it: it reads a
 * leftover value once, exchanges it for the session cookie and removes it (R2-M-02).
 */
export const LEGACY_TOKEN_STORAGE_KEY = 'agentmux_token';

export class ApiError extends Error {
  readonly status: number;
  readonly body: string;

  constructor(status: number, message: string, body = '') {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.body = body;
  }
}

let unauthorizedHandler: (() => void) | null = null;

export function setUnauthorizedHandler(handler: (() => void) | null): void {
  unauthorizedHandler = handler;
}

export function triggerUnauthorized(): void {
  if (unauthorizedHandler) {
    unauthorizedHandler();
  }
}

// R2-M-02: the long-lived access token never stays where page script can read it. It is
// exchanged once (POST /api/auth/session) for an HttpOnly, SameSite=Strict session cookie that
// the browser attaches to every same-origin fetch, EventSource and WebSocket handshake, so no
// request below carries the token, and no URL contains it.

/** Returns a token left in localStorage by an older UI or desktop build, without removing it. */
export function readLegacyStoredToken(): string {
  try {
    if (typeof localStorage !== 'undefined' && typeof localStorage.getItem === 'function') {
      return (localStorage.getItem(LEGACY_TOKEN_STORAGE_KEY) ?? '').trim();
    }
  } catch {
    // ignore storage errors
  }
  return '';
}

export function clearLegacyStoredToken(): void {
  try {
    if (typeof localStorage !== 'undefined' && typeof localStorage.removeItem === 'function') {
      localStorage.removeItem(LEGACY_TOKEN_STORAGE_KEY);
    }
  } catch {
    // ignore storage errors
  }
}

/**
 * Takes the token the desktop client hands over for its configured origin. Its init script
 * defines a one-shot `window.__agentmuxTakeDesktopToken()` that forgets the token after the first
 * call (desktop/crates/agentmux-core/src/config.rs `build_init_script`).
 */
export function takeDesktopToken(): string {
  if (typeof window === 'undefined') return '';
  const take = (window as unknown as { __agentmuxTakeDesktopToken?: unknown })
    .__agentmuxTakeDesktopToken;
  if (typeof take !== 'function') return '';
  try {
    const tok: unknown = take();
    return typeof tok === 'string' ? tok.trim() : '';
  } catch {
    return '';
  }
}

export function buildWsUrl(
  tmuxSessionId: string,
  cols: number,
  rows: number,
  baseHref: string = typeof window !== 'undefined' ? window.location.href : 'http://127.0.0.1:22180/',
  tmuxCreatedAt = 0,
): string {
  const url = new URL('./ws/pty/' + encodeURIComponent(tmuxSessionId), baseHref);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  url.searchParams.set('cols', String(Math.max(10, Math.floor(cols))));
  url.searchParams.set('rows', String(Math.max(5, Math.floor(rows))));
  // R3-M-04: lets the server refuse to attach when `$N` now names another session (a tmux
  // restart renumbers sessions). Older servers ignore the parameter.
  if (Number.isFinite(tmuxCreatedAt) && tmuxCreatedAt > 0) {
    url.searchParams.set('created_at', String(Math.floor(tmuxCreatedAt)));
  }
  return url.toString();
}

export function buildEventsUrl(
  baseHref: string = typeof window !== 'undefined' ? window.location.href : 'http://127.0.0.1:22180/',
): string {
  return new URL('./api/events', baseHref).toString();
}

/** Error text for a failed response: the JSON `error` / `message` field, else the raw body. */
function errorMessageFromBody(status: number, text: string): string {
  let msg = text || `HTTP ${status}`;
  try {
    const parsed = JSON.parse(text) as { error?: string; message?: string };
    if (parsed.error) msg = parsed.error;
    else if (parsed.message) msg = parsed.message;
  } catch {
    // keep raw text
  }
  return msg;
}

/**
 * R3-L-05: the login checks give up after this long instead of hanging on a dead connection
 * (half-open TCP, a proxy that accepted but never answers), so callers can retry.
 */
export const AUTH_REQUEST_TIMEOUT_MS = 10_000;

/**
 * R4-webstore-02: a tree request on a dead connection ends instead of holding back every later
 * refresh. Well above the slowest tree build (AgentsView calls time out after 10 s each).
 */
export const TREE_REQUEST_TIMEOUT_MS = 60_000;
/** A note save without an answer counts as failed: the edits are kept and can be sent again. */
export const NOTE_SAVE_TIMEOUT_MS = 60_000;

/** A request gave up after `timeoutMs` without a response (treated like a network error). */
export class RequestTimeoutError extends Error {
  constructor(timeoutMs: number) {
    super(`连接 AgentMux 服务超时（${Math.round(timeoutMs / 1000)} 秒无响应）`);
    this.name = 'RequestTimeoutError';
  }
}

async function request<T>(
  path: string,
  init: RequestInit = {},
  options: { bearerToken?: string; skipUnauthorizedHook?: boolean; timeoutMs?: number } = {},
): Promise<T> {
  if (options.timeoutMs && options.timeoutMs > 0 && typeof AbortController !== 'undefined') {
    const timeoutMs = options.timeoutMs;
    const controller = new AbortController();
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, timeoutMs);
    try {
      return await request<T>(
        path,
        { ...init, signal: controller.signal },
        { ...options, timeoutMs: 0 },
      );
    } catch (err) {
      if (timedOut) throw new RequestTimeoutError(timeoutMs);
      throw err;
    } finally {
      clearTimeout(timer);
    }
  }
  const headers = new Headers(init.headers ?? {});
  // Only the login exchange sends the token; everything else relies on the session cookie.
  if (options.bearerToken) {
    headers.set('Authorization', `Bearer ${options.bearerToken}`);
  }
  if (init.body && typeof init.body === 'string' && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }

  const res = await fetch(path, {
    ...init,
    headers,
    credentials: 'same-origin',
  });

  if (res.status === 401) {
    if (!options.skipUnauthorizedHook) {
      triggerUnauthorized();
    }
    throw new ApiError(401, 'Unauthorized');
  }

  if (!res.ok) {
    const text = await res.text().catch(() => '');
    throw new ApiError(res.status, errorMessageFromBody(res.status, text), text);
  }

  if (res.status === 204) {
    return undefined as T;
  }

  const text = await res.text();
  if (!text) {
    return undefined as T;
  }
  return JSON.parse(text) as T;
}

/**
 * Exchanges the access token for the HttpOnly session cookie. Resolves true when the server
 * accepted the token, false on 401; other failures (network, 5xx, 403) throw.
 */
export async function createSession(token: string): Promise<boolean> {
  const trimmed = token.trim();
  if (!trimmed) return false;
  try {
    await request<unknown>(
      './api/auth/session',
      { method: 'POST', cache: 'no-store' },
      { bearerToken: trimmed, skipUnauthorizedHook: true, timeoutMs: AUTH_REQUEST_TIMEOUT_MS },
    );
    return true;
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      return false;
    }
    throw err;
  }
}

/**
 * Whether the browser holds a valid session cookie. Resolves false on 401; transient errors
 * throw so callers (like the SSE error probe) do not mistake them for a revoked session.
 */
export async function checkSession(): Promise<boolean> {
  try {
    const res = await request<{ authenticated: boolean }>(
      './api/auth/check',
      { method: 'GET', cache: 'no-store' },
      { skipUnauthorizedHook: true, timeoutMs: AUTH_REQUEST_TIMEOUT_MS },
    );
    return Boolean(res?.authenticated);
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      return false;
    }
    throw err;
  }
}

/** Logs out: the server expires the session cookie. */
export function deleteSession(): Promise<void> {
  return request<void>(
    './api/auth/session',
    { method: 'DELETE', cache: 'no-store' },
    { skipUnauthorizedHook: true },
  );
}

export function fetchTree(refresh = false, includeExitedChildren = false): Promise<TreeResponse> {
  const params = new URLSearchParams();
  if (refresh) params.set('refresh', '1');
  if (includeExitedChildren) params.set('include_exited_children', '1');
  const qs = params.toString();
  const url = qs ? `./api/tree?${qs}` : './api/tree';
  return request<TreeResponse>(url, { method: 'GET' }, { timeoutMs: TREE_REQUEST_TIMEOUT_MS });
}

export function deriveSession(payload: DeriveRequest): Promise<DeriveResponse> {
  return request<DeriveResponse>('./api/sessions/derive', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export function reviveSession(payload: ReviveRequest): Promise<ReviveResponse> {
  return request<ReviveResponse>('./api/sessions/revive', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export function renameSession(tmuxId: string, name: string, full = false): Promise<void> {
  return request<void>(`./api/sessions/${encodeURIComponent(tmuxId)}/rename`, {
    method: 'PATCH',
    body: JSON.stringify({ name, full }),
  });
}

/** Lists the agent sessions running in the panes of a tmux session. */
export function listSessionAgents(tmuxId: string): Promise<SessionAgentsResponse> {
  return request<SessionAgentsResponse>(
    `./api/sessions/${encodeURIComponent(tmuxId)}/agents`,
    {},
    { timeoutMs: 15000 },
  );
}

/**
 * Renames one agent session of a tmux session in AgentsView (its display name).
 * An empty name clears the rename, so AgentsView shows the agent's own title.
 */
export function renameAgentSession(
  tmuxId: string,
  avSessionId: string,
  name: string,
): Promise<RenameAgentSessionResponse> {
  return request<RenameAgentSessionResponse>(
    `./api/sessions/${encodeURIComponent(tmuxId)}/agent-name`,
    {
      method: 'PATCH',
      body: JSON.stringify({ av_session_id: avSessionId, name }),
    },
  );
}

/**
 * Reads one page of an AgentsView session's transcript through AgentMux, oldest message first.
 * Without `before` it is the newest page; pass the previous page's `next_before` for older ones.
 */
export function fetchTranscript(
  avSessionId: string,
  before?: number,
  limit?: number,
): Promise<TranscriptPage> {
  const params = new URLSearchParams({ id: avSessionId });
  if (before !== undefined) params.set('before', String(before));
  if (limit !== undefined) params.set('limit', String(limit));
  return request<TranscriptPage>(`./api/transcript?${params.toString()}`, {}, { timeoutMs: 20000 });
}

export function setSessionProject(
  tmuxId: string,
  project: string,
  renameAutoName = false,
): Promise<SetSessionProjectResponse> {
  return request<SetSessionProjectResponse>(
    `./api/sessions/${encodeURIComponent(tmuxId)}/project`,
    {
      method: 'PATCH',
      body: JSON.stringify({ project, rename_auto_name: renameAutoName }),
    },
  );
}

export function collapseSession(tmuxId: string): Promise<void> {
  return request<void>(`./api/sessions/${encodeURIComponent(tmuxId)}/collapse`, {
    method: 'POST',
  });
}

export function restoreSession(tmuxId: string): Promise<void> {
  return request<void>(`./api/sessions/${encodeURIComponent(tmuxId)}/restore`, {
    method: 'POST',
  });
}

export function clearPendingSession(tmuxId: string, nodeKey = ''): Promise<ClearPendingResponse> {
  return request<ClearPendingResponse>(`./api/sessions/${encodeURIComponent(tmuxId)}/clear-pending`, {
    method: 'POST',
    body: JSON.stringify(nodeKey ? { node_key: nodeKey } : {}),
  });
}

/** Pushes the session's unsynced parent relation to AgentsView now, also after it failed. */
export function syncSessionContinuation(
  tmuxId: string,
  tmuxCreatedAt = 0,
): Promise<SyncContinuationResponse> {
  return request<SyncContinuationResponse>(
    `./api/sessions/${encodeURIComponent(tmuxId)}/sync-continuation`,
    {
      method: 'POST',
      body: JSON.stringify(tmuxCreatedAt ? { tmux_created_at: tmuxCreatedAt } : {}),
    },
  );
}

export function markUnreadSession(tmuxId: string, nodeKey = ''): Promise<MarkUnreadResponse> {
  return request<MarkUnreadResponse>(`./api/sessions/${encodeURIComponent(tmuxId)}/mark-unread`, {
    method: 'POST',
    body: JSON.stringify(nodeKey ? { node_key: nodeKey } : {}),
  });
}

export function setSessionHighlight(
  tmuxId: string,
  highlighted: boolean,
  nodeKey = '',
): Promise<SetHighlightResponse> {
  return request<SetHighlightResponse>(`./api/sessions/${encodeURIComponent(tmuxId)}/highlight`, {
    method: 'POST',
    body: JSON.stringify(nodeKey ? { highlighted, node_key: nodeKey } : { highlighted }),
  });
}

export function killSession(tmuxId: string): Promise<void> {
  return request<void>(`./api/sessions/${encodeURIComponent(tmuxId)}`, {
    method: 'DELETE',
  });
}

/** Sessions lost with the tmux server that can still be restored (R2-F-01). */
export function fetchRecoverableSessions(): Promise<{ sessions: RecoverableSession[] }> {
  return request<{ sessions: RecoverableSession[] }>('./api/session-archive/recoverable', {
    method: 'GET',
  });
}

/** Restores lost sessions (`ids`, or every lost session with `all`). */
export function restoreArchivedSessions(
  payload: RestoreArchiveRequest,
): Promise<RestoreArchiveResponse> {
  return request<RestoreArchiveResponse>('./api/session-archive/restore', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

/** Stops offering lost sessions for restore (`ids`, or all of them with `all`). */
export function dismissArchivedSessions(payload: {
  ids?: number[];
  all?: boolean;
}): Promise<DismissArchiveResponse> {
  return request<DismissArchiveResponse>('./api/session-archive/dismiss', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export function setContinuation(childKey: string, previousSessionId: string): Promise<void> {
  return request<void>(`./api/continuations/${encodeURIComponent(childKey)}`, {
    method: 'PUT',
    body: JSON.stringify({ previous_session_id: previousSessionId }),
  });
}

export type SiblingPlacement = 'before' | 'after';

/** Moves a session directly before / after one of its siblings; the group keeps that order. */
export function reorderSession(
  nodeKey: string,
  targetKey: string,
  placement: SiblingPlacement,
): Promise<void> {
  return request<void>('./api/tree/reorder', {
    method: 'POST',
    body: JSON.stringify({ node_key: nodeKey, target_key: targetKey, placement }),
  });
}

/** Puts a session and its siblings back to the default order (by title). */
export function resetSessionOrder(nodeKey: string): Promise<void> {
  return request<void>('./api/tree/reorder/reset', {
    method: 'POST',
    body: JSON.stringify({ node_key: nodeKey }),
  });
}

export function deleteContinuation(avId: string): Promise<void> {
  return request<void>(`./api/continuations/${encodeURIComponent(avId)}`, {
    method: 'DELETE',
  });
}

export function postFocus(
  payload: FocusRequest,
  options: { keepalive?: boolean } = {},
): Promise<FocusResponse> {
  return request<FocusResponse>('./api/focus', {
    method: 'POST',
    body: JSON.stringify(payload),
    keepalive: options.keepalive,
  });
}

export function getJumpNext(): Promise<JumpNextResponse> {
  return request<JumpNextResponse>('./api/jump-next', { method: 'GET' });
}

export function fetchPreferences(): Promise<PreferencesResponse> {
  return request<PreferencesResponse>('./api/preferences', { method: 'GET' });
}

export function listDirectories(path = '', showHidden = false): Promise<FsDirsResponse> {
  const params = new URLSearchParams();
  if (path.trim()) params.set('path', path.trim());
  if (showHidden) params.set('show_hidden', '1');
  const qs = params.toString();
  return request<FsDirsResponse>(qs ? `./api/fs/dirs?${qs}` : './api/fs/dirs', { method: 'GET' });
}

export function updatePreferences(partial: Partial<Preferences>): Promise<Preferences> {
  return request<Preferences>('./api/preferences', {
    method: 'PUT',
    body: JSON.stringify(partial),
  });
}

export function fetchWorkspaces(): Promise<WorkspacesResponse> {
  return request<WorkspacesResponse>('./api/workspaces', { method: 'GET' });
}

export function createWorkspace(payload: CreateWorkspaceRequest): Promise<Workspace> {
  return request<Workspace>('./api/workspaces', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export function updateWorkspace(id: string, payload: UpdateWorkspaceRequest): Promise<Workspace> {
  return request<Workspace>(`./api/workspaces/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify(payload),
  });
}

export function deleteWorkspace(id: string): Promise<void> {
  return request<void>(`./api/workspaces/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

export function addWorkspaceMembers(id: string, members: WorkspaceMember[]): Promise<Workspace> {
  return request<Workspace>(`./api/workspaces/${encodeURIComponent(id)}/members`, {
    method: 'POST',
    body: JSON.stringify({ members }),
  });
}

export function removeWorkspaceMembers(
  id: string,
  payload: RemoveWorkspaceMembersRequest,
): Promise<Workspace> {
  return request<Workspace>(`./api/workspaces/${encodeURIComponent(id)}/members/remove`, {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export function keepInactiveWorkspaceTree(
  id: string,
  payload: KeepInactiveWorkspaceTreeRequest,
): Promise<Workspace> {
  return request<Workspace>(`./api/workspaces/${encodeURIComponent(id)}/inactive-trees/keep`, {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export interface UploadedFile {
  /** Absolute path of the stored file on the AgentMux server. */
  path: string;
  /** Sanitized original name the server kept (after the `clip-<time>-<random>-` prefix). */
  name: string;
  size: number;
}

/**
 * Uploads one file of any type for a terminal (drag & drop or paste) and resolves with its
 * server-side path. Uses XMLHttpRequest rather than fetch so large files can report upload
 * progress; `onProgress` receives bytes sent and the request total.
 */
export function uploadFile(
  blob: Blob,
  filename: string,
  onProgress?: (loaded: number, total: number) => void,
): Promise<UploadedFile> {
  return new Promise<UploadedFile>((resolve, reject) => {
    const form = new FormData();
    form.append('file', blob, filename);
    const xhr = new XMLHttpRequest();
    xhr.open('POST', './api/uploads/file');
    xhr.withCredentials = true;
    if (onProgress) {
      xhr.upload.onprogress = (ev) => {
        if (ev.lengthComputable) onProgress(ev.loaded, ev.total);
      };
    }
    xhr.onload = () => {
      const text = typeof xhr.responseText === 'string' ? xhr.responseText : '';
      if (xhr.status === 401) {
        triggerUnauthorized();
        reject(new ApiError(401, 'Unauthorized'));
        return;
      }
      if (xhr.status < 200 || xhr.status >= 300) {
        reject(new ApiError(xhr.status, errorMessageFromBody(xhr.status, text), text));
        return;
      }
      try {
        const parsed = JSON.parse(text) as Partial<UploadedFile>;
        if (!parsed.path) throw new Error('missing path');
        resolve({ path: parsed.path, name: parsed.name ?? filename, size: parsed.size ?? blob.size });
      } catch {
        reject(new ApiError(xhr.status, '上传响应无效', text));
      }
    };
    xhr.onerror = () => reject(new Error('网络错误'));
    xhr.onabort = () => reject(new Error('上传已取消'));
    xhr.send(form);
  });
}

export function fetchHealth(): Promise<HealthResponse> {
  return request<HealthResponse>(
    './api/health',
    { method: 'GET', cache: 'no-store' },
    { skipUnauthorizedHook: true },
  );
}

export function fetchUpdateStatus(): Promise<UpdateStatus> {
  return request<UpdateStatus>('./api/update/status', { method: 'GET' });
}

export function checkForUpdates(): Promise<UpdateStatus> {
  return request<UpdateStatus>('./api/update/check', { method: 'POST' });
}

export function applyServerUpdate(version?: string): Promise<UpdateStatus> {
  return request<UpdateStatus>('./api/update/apply', {
    method: 'POST',
    body: JSON.stringify(version ? { version } : {}),
  });
}

export function skipUpdateVersion(version: string): Promise<UpdateStatus> {
  return request<UpdateStatus>('./api/update/skip', {
    method: 'POST',
    body: JSON.stringify({ version }),
  });
}

/** PATCH /api/notes/{id} answered 409: the note moved on; `current` is the stored version. */
export class NoteConflictError extends Error {
  readonly current: Note;

  constructor(current: Note) {
    super('笔记已在其他窗口修改');
    this.name = 'NoteConflictError';
    this.current = current;
  }
}

export function listNotes(): Promise<NotesResponse> {
  return request<NotesResponse>('./api/notes', { method: 'GET', cache: 'no-store' });
}

export function getNote(id: string): Promise<Note> {
  return request<Note>(`./api/notes/${encodeURIComponent(id)}`, { method: 'GET', cache: 'no-store' });
}

export function createNote(payload: CreateNoteRequest): Promise<Note> {
  return request<Note>('./api/notes', { method: 'POST', body: JSON.stringify(payload) });
}

/**
 * Saves a note edited from `base_revision`. Throws NoteConflictError when another client
 * saved in between. `keepalive` lets a save started while the page hides still finish.
 */
export async function updateNote(
  id: string,
  payload: UpdateNoteRequest,
  options: { keepalive?: boolean } = {},
): Promise<Note> {
  try {
    return await request<Note>(
      `./api/notes/${encodeURIComponent(id)}`,
      { method: 'PATCH', body: JSON.stringify(payload), keepalive: options.keepalive },
      { timeoutMs: NOTE_SAVE_TIMEOUT_MS },
    );
  } catch (err) {
    if (err instanceof ApiError && err.status === 409) {
      try {
        const body = JSON.parse(err.body) as { current?: Note };
        if (body?.current) throw new NoteConflictError(body.current);
      } catch (parseErr) {
        if (parseErr instanceof NoteConflictError) throw parseErr;
      }
    }
    throw err;
  }
}

export function deleteNote(id: string, clientId = ''): Promise<void> {
  const qs = clientId ? `?client_id=${encodeURIComponent(clientId)}` : '';
  return request<void>(`./api/notes/${encodeURIComponent(id)}${qs}`, { method: 'DELETE' });
}

export function listFolders(): Promise<FoldersResponse> {
  return request<FoldersResponse>('./api/folders', { method: 'GET', cache: 'no-store' });
}

export function createFolder(payload: CreateFolderRequest): Promise<SessionFolder> {
  return request<SessionFolder>('./api/folders', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export function updateFolder(id: string, payload: UpdateFolderRequest): Promise<SessionFolder> {
  return request<SessionFolder>(`./api/folders/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify(payload),
  });
}

export function deleteFolder(id: string, clientId = ''): Promise<void> {
  const qs = clientId ? `?client_id=${encodeURIComponent(clientId)}` : '';
  return request<void>(`./api/folders/${encodeURIComponent(id)}${qs}`, { method: 'DELETE' });
}

export function reorderFolder(payload: ReorderFolderRequest): Promise<void> {
  return request<void>('./api/folders/reorder', {
    method: 'POST',
    body: JSON.stringify(payload),
  });
}

export function setFolderMembership(payload: SetFolderMembershipRequest): Promise<void> {
  return request<void>('./api/folders/membership', {
    method: 'PUT',
    body: JSON.stringify(payload),
  });
}
