import type {
  ClearPendingResponse,
  CreateWorkspaceRequest,
  DeriveRequest,
  DeriveResponse,
  FocusRequest,
  FocusResponse,
  FsDirsResponse,
  HealthResponse,
  JumpNextResponse,
  MarkUnreadResponse,
  Preferences,
  PreferencesResponse,
  RemoveWorkspaceMembersRequest,
  ReviveRequest,
  ReviveResponse,
  SetSessionProjectResponse,
  TreeResponse,
  UpdateStatus,
  UpdateWorkspaceRequest,
  Workspace,
  WorkspaceMember,
  WorkspacesResponse,
} from './types';

export const TOKEN_STORAGE_KEY = 'agentmux_token';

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
let memoryToken = '';

export function setUnauthorizedHandler(handler: (() => void) | null): void {
  unauthorizedHandler = handler;
}

export function triggerUnauthorized(): void {
  if (unauthorizedHandler) {
    unauthorizedHandler();
  }
}

export function getStoredToken(): string {
  try {
    if (typeof localStorage !== 'undefined' && typeof localStorage.getItem === 'function') {
      const val = localStorage.getItem(TOKEN_STORAGE_KEY);
      if (val !== null) {
        memoryToken = val;
        return val;
      }
    }
  } catch {
    // ignore storage errors
  }
  return memoryToken;
}

export function setStoredToken(token: string): void {
  memoryToken = token;
  try {
    if (typeof localStorage !== 'undefined') {
      if (token && typeof localStorage.setItem === 'function') {
        localStorage.setItem(TOKEN_STORAGE_KEY, token);
      } else if (!token && typeof localStorage.removeItem === 'function') {
        localStorage.removeItem(TOKEN_STORAGE_KEY);
      }
    }
  } catch {
    // ignore storage errors
  }
}

export function clearStoredToken(): void {
  setStoredToken('');
}

export function buildWsUrl(
  tmuxSessionId: string,
  token: string,
  cols: number,
  rows: number,
  baseHref: string = typeof window !== 'undefined' ? window.location.href : 'http://127.0.0.1:22180/',
): string {
  const url = new URL('./ws/pty/' + encodeURIComponent(tmuxSessionId), baseHref);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  url.searchParams.set('token', token);
  url.searchParams.set('cols', String(Math.max(10, Math.floor(cols))));
  url.searchParams.set('rows', String(Math.max(5, Math.floor(rows))));
  return url.toString();
}

export function buildEventsUrl(
  token: string,
  baseHref: string = typeof window !== 'undefined' ? window.location.href : 'http://127.0.0.1:22180/',
): string {
  const url = new URL('./api/events', baseHref);
  url.searchParams.set('token', token);
  return url.toString();
}

async function request<T>(
  path: string,
  init: RequestInit = {},
  options: { tokenOverride?: string; skipUnauthorizedHook?: boolean } = {},
): Promise<T> {
  const token = options.tokenOverride ?? getStoredToken();
  const headers = new Headers(init.headers ?? {});
  if (token) {
    headers.set('Authorization', `Bearer ${token}`);
  }
  if (init.body && typeof init.body === 'string' && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }

  const res = await fetch(path, {
    ...init,
    headers,
  });

  if (res.status === 401) {
    if (!options.skipUnauthorizedHook) {
      triggerUnauthorized();
    }
    throw new ApiError(401, 'Unauthorized');
  }

  if (!res.ok) {
    const text = await res.text().catch(() => '');
    let msg = text || `HTTP ${res.status}`;
    try {
      const parsed = JSON.parse(text) as { error?: string; message?: string };
      if (parsed.error) msg = parsed.error;
      else if (parsed.message) msg = parsed.message;
    } catch {
      // keep raw text
    }
    throw new ApiError(res.status, msg, text);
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

export async function checkAuth(tokenOverride?: string): Promise<boolean> {
  try {
    const res = await request<{ authenticated: boolean }>(
      './api/auth/check',
      { method: 'GET' },
      { tokenOverride, skipUnauthorizedHook: true },
    );
    return Boolean(res?.authenticated);
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      return false;
    }
    throw err;
  }
}

export function fetchTree(refresh = false): Promise<TreeResponse> {
  const url = refresh ? './api/tree?refresh=1' : './api/tree';
  return request<TreeResponse>(url, { method: 'GET' });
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

export function markUnreadSession(tmuxId: string, nodeKey = ''): Promise<MarkUnreadResponse> {
  return request<MarkUnreadResponse>(`./api/sessions/${encodeURIComponent(tmuxId)}/mark-unread`, {
    method: 'POST',
    body: JSON.stringify(nodeKey ? { node_key: nodeKey } : {}),
  });
}

export function killSession(tmuxId: string): Promise<void> {
  return request<void>(`./api/sessions/${encodeURIComponent(tmuxId)}`, {
    method: 'DELETE',
  });
}

export function setContinuation(childKey: string, previousSessionId: string): Promise<void> {
  return request<void>(`./api/continuations/${encodeURIComponent(childKey)}`, {
    method: 'PUT',
    body: JSON.stringify({ previous_session_id: previousSessionId }),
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

export async function uploadClipboardImage(blob: Blob, filename = 'clipboard.png'): Promise<string> {
  const form = new FormData();
  form.append('file', blob, filename);
  const res = await request<{ path: string }>('./api/uploads/image', {
    method: 'POST',
    body: form,
  });
  return res.path;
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
