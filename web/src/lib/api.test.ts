import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  LEGACY_TOKEN_STORAGE_KEY,
  buildEventsUrl,
  buildWsUrl,
  checkSession,
  clearLegacyStoredToken,
  createSession,
  deleteSession,
  fetchTree,
  listDirectories,
  readLegacyStoredToken,
  setUnauthorizedHandler,
  takeDesktopToken,
  triggerUnauthorized,
  uploadFile,
} from './api';
import { installFakeXhr } from './testing/fakeXhr';

function createStorageMock(): Storage {
  const map = new Map<string, string>();
  return {
    get length() {
      return map.size;
    },
    clear: () => map.clear(),
    getItem: (k: string) => (map.has(k) ? (map.get(k) as string) : null),
    key: (i: number) => Array.from(map.keys())[i] ?? null,
    removeItem: (k: string) => {
      map.delete(k);
    },
    setItem: (k: string, v: string) => {
      map.set(k, String(v));
    },
  };
}

describe('api URL builders and auth handling', () => {
  afterEach(() => {
    setUnauthorizedHandler(null);
    delete (window as unknown as Record<string, unknown>).__agentmuxTakeDesktopToken;
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('R2-M-02: builds token-free WebSocket URLs under a proxy subpath and on direct localhost', () => {
    expect(buildWsUrl('$117', 120, 40, 'https://av.whrpc/term/')).toBe(
      'wss://av.whrpc/term/ws/pty/%24117?cols=120&rows=40',
    );
    expect(buildWsUrl('$117', 80, 24, 'http://127.0.0.1:22180/')).toBe(
      'ws://127.0.0.1:22180/ws/pty/%24117?cols=80&rows=24',
    );
    // A `?token=` / `#focus=` on the page URL never leaks into the socket URL.
    const leaked = buildWsUrl('$1', 2, 2, 'https://agentmux.whrpc/?token=secret#focus=x');
    expect(leaked).toBe('wss://agentmux.whrpc/ws/pty/%241?cols=10&rows=5');
    expect(leaked).not.toContain('token');
  });

  it('R2-M-02: builds token-free SSE events URLs under a subpath and at the root', () => {
    expect(buildEventsUrl('https://av.whrpc/term/')).toBe('https://av.whrpc/term/api/events');
    expect(buildEventsUrl('http://127.0.0.1:22180/')).toBe('http://127.0.0.1:22180/api/events');
    expect(buildEventsUrl('https://agentmux.whrpc/?token=secret')).toBe(
      'https://agentmux.whrpc/api/events',
    );
  });

  it('R2-M-02: API requests rely on the session cookie and never send a token; 401 invokes the unauthorized handler', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '' }), {
        status: 200,
      }),
    );
    vi.stubGlobal('fetch', fetchMock);

    await fetchTree(true);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('./api/tree?refresh=1');
    expect((init.headers as Headers).has('Authorization')).toBe(false);
    expect(init.credentials).toBe('same-origin');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '', include_exited_children: true }), {
        status: 200,
      }),
    );
    await fetchTree(false, true);
    expect((fetchMock.mock.calls[1] as [string, RequestInit])[0]).toBe('./api/tree?include_exited_children=1');

    fetchMock.mockResolvedValueOnce(
      new Response(JSON.stringify({ roots: [], collapsed: [], unread_count: 0, projects: [], synced_at: '', include_exited_children: true }), {
        status: 200,
      }),
    );
    await fetchTree(true, true);
    expect((fetchMock.mock.calls[2] as [string, RequestInit])[0]).toBe('./api/tree?refresh=1&include_exited_children=1');

    const onUnauth = vi.fn();
    setUnauthorizedHandler(onUnauth);
    fetchMock.mockResolvedValueOnce(new Response('unauthorized', { status: 401 }));

    await expect(fetchTree()).rejects.toBeInstanceOf(ApiError);
    expect(onUnauth).toHaveBeenCalledTimes(1);
  });

  it('R2-M-02: createSession exchanges the token once via Bearer and distinguishes 401 from transient errors', async () => {
    const onUnauth = vi.fn();
    setUnauthorizedHandler(onUnauth);
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ authenticated: true }), { status: 200 }))
      .mockResolvedValueOnce(new Response('unauthorized', { status: 401 }))
      .mockRejectedValueOnce(new Error('network offline'));
    vi.stubGlobal('fetch', fetchMock);

    await expect(createSession('  tok-good  ')).resolves.toBe(true);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('./api/auth/session');
    expect(init.method).toBe('POST');
    expect((init.headers as Headers).get('Authorization')).toBe('Bearer tok-good');

    await expect(createSession('tok-bad')).resolves.toBe(false);
    await expect(createSession('tok-good')).rejects.toThrow('network offline');
    // A rejected login is not a lost session: the unauthorized handler stays quiet.
    expect(onUnauth).not.toHaveBeenCalled();
    // Blank tokens are never sent.
    await expect(createSession('   ')).resolves.toBe(false);
    expect(fetchMock).toHaveBeenCalledTimes(3);
  });

  it('exposes triggerUnauthorized and distinguishes 401 vs transient errors in checkSession / deleteSession', async () => {
    const onUnauth = vi.fn();
    setUnauthorizedHandler(onUnauth);

    triggerUnauthorized();
    expect(onUnauth).toHaveBeenCalledTimes(1);

    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ authenticated: true }), { status: 200 }))
      .mockResolvedValueOnce(new Response('unauthorized', { status: 401 }))
      .mockRejectedValueOnce(new Error('network offline'))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    vi.stubGlobal('fetch', fetchMock);

    await expect(checkSession()).resolves.toBe(true);
    const [url, init] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe('./api/auth/check');
    expect((init.headers as Headers).has('Authorization')).toBe(false);
    // 401 returns false without automatically firing unauthorizedHandler (skipUnauthorizedHook)
    await expect(checkSession()).resolves.toBe(false);
    expect(onUnauth).toHaveBeenCalledTimes(1);
    // Transient network errors propagate so callers (like SSE error probe) do not misclassify as 401
    await expect(checkSession()).rejects.toThrow('network offline');

    await expect(deleteSession()).resolves.toBeUndefined();
    const [logoutUrl, logoutInit] = fetchMock.mock.calls[3] as [string, RequestInit];
    expect(logoutUrl).toBe('./api/auth/session');
    expect(logoutInit.method).toBe('DELETE');
  });

  it('R2-M-02: reads and clears a legacy localStorage token but never writes one', async () => {
    const storage = createStorageMock();
    const setItem = vi.spyOn(storage, 'setItem');
    vi.stubGlobal('localStorage', storage);

    expect(readLegacyStoredToken()).toBe('');
    storage.setItem(LEGACY_TOKEN_STORAGE_KEY, '  legacy-tok ');
    setItem.mockClear();
    expect(readLegacyStoredToken()).toBe('legacy-tok');
    // Reading alone keeps it until the caller has a definitive outcome.
    expect(storage.getItem(LEGACY_TOKEN_STORAGE_KEY)).toBe('  legacy-tok ');

    clearLegacyStoredToken();
    expect(storage.getItem(LEGACY_TOKEN_STORAGE_KEY)).toBeNull();

    // Logging in does not persist anything either.
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(
        async () => new Response(JSON.stringify({ authenticated: true }), { status: 200 }),
      ),
    );
    await createSession('tok');
    await checkSession();
    expect(setItem).not.toHaveBeenCalled();
    expect(storage.length).toBe(0);

    // Storage failures are swallowed.
    vi.stubGlobal('localStorage', {
      getItem: () => {
        throw new Error('denied');
      },
      removeItem: () => {
        throw new Error('denied');
      },
    });
    expect(readLegacyStoredToken()).toBe('');
    expect(() => clearLegacyStoredToken()).not.toThrow();
  });

  it('R2-M-02: takes the desktop hand-over token through the one-shot hook only', () => {
    expect(takeDesktopToken()).toBe('');

    let tok = ' desk-tok ';
    const take = vi.fn(() => {
      const t = tok;
      tok = '';
      return t;
    });
    (window as unknown as Record<string, unknown>).__agentmuxTakeDesktopToken = take;
    expect(takeDesktopToken()).toBe('desk-tok');
    expect(takeDesktopToken()).toBe('');
    expect(take).toHaveBeenCalledTimes(2);

    (window as unknown as Record<string, unknown>).__agentmuxTakeDesktopToken = () => {
      throw new Error('boom');
    };
    expect(takeDesktopToken()).toBe('');
    (window as unknown as Record<string, unknown>).__agentmuxTakeDesktopToken = () => 42;
    expect(takeDesktopToken()).toBe('');
    (window as unknown as Record<string, unknown>).__agentmuxTakeDesktopToken = 'not-a-function';
    expect(takeDesktopToken()).toBe('');
  });

  it('uploads any file as multipart FormData with progress and resolves the server path', async () => {
    const Xhr = installFakeXhr((xhr) => {
      xhr.progress(50, 200);
      xhr.progress(200, 200);
      xhr.reply(200, { path: '/srv/uploads/clip-1-report.pdf', name: 'report.pdf', size: 4 });
    });
    const progress: Array<[number, number]> = [];

    const file = new File(['%PDF'], 'report.pdf', { type: 'application/pdf' });
    const uploaded = await uploadFile(file, 'report.pdf', (loaded, total) => progress.push([loaded, total]));

    expect(uploaded).toEqual({ path: '/srv/uploads/clip-1-report.pdf', name: 'report.pdf', size: 4 });
    const xhr = Xhr.instances[0];
    expect(xhr.method).toBe('POST');
    expect(xhr.url).toBe('./api/uploads/file');
    expect(xhr.withCredentials).toBe(true);
    expect(xhr.file?.name).toBe('report.pdf');
    expect(progress).toEqual([
      [50, 200],
      [200, 200],
    ]);
  });

  it('rejects uploads with the server error, routes 401 to the unauthorized hook, and reports network errors', async () => {
    installFakeXhr((xhr) =>
      xhr.reply(413, { error: 'file exceeds the upload limit of 100 MB' }),
    );
    const blob = new Blob(['x']);
    const tooBig = await uploadFile(blob, 'big.bin').catch((e: unknown) => e);
    expect(tooBig).toBeInstanceOf(ApiError);
    expect((tooBig as ApiError).status).toBe(413);
    expect((tooBig as ApiError).message).toBe('file exceeds the upload limit of 100 MB');

    const onUnauthorized = vi.fn();
    setUnauthorizedHandler(onUnauthorized);
    installFakeXhr((xhr) => xhr.reply(401, 'Unauthorized'));
    const unauthorized = await uploadFile(blob, 'a.bin').catch((e: unknown) => e);
    expect((unauthorized as ApiError).status).toBe(401);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);

    installFakeXhr((xhr) => xhr.fail());
    await expect(uploadFile(blob, 'a.bin')).rejects.toThrow('网络错误');

    installFakeXhr((xhr) => xhr.reply(200, 'not json'));
    await expect(uploadFile(blob, 'a.bin')).rejects.toThrow('上传响应无效');
  });

  it('queries server directory browser endpoint with optional path and show_hidden', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          path: '/home/u/projects',
          display_path: '~/projects',
          parent: '/home/u',
          home: '/home/u',
          exists: true,
          entries: [],
          shortcuts: [],
        }),
        { status: 200 },
      ),
    );
    vi.stubGlobal('fetch', fetchMock);

    await listDirectories('~/projects', true);
    expect(fetchMock.mock.calls[0][0]).toBe('./api/fs/dirs?path=%7E%2Fprojects&show_hidden=1');
  });
});
