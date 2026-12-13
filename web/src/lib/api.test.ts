import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  buildEventsUrl,
  buildWsUrl,
  checkAuth,
  fetchTree,
  listDirectories,
  setStoredToken,
  setUnauthorizedHandler,
  triggerUnauthorized,
  uploadClipboardImage,
} from './api';

describe('api URL builders and auth handling', () => {
  beforeEach(() => {
    setStoredToken('secret-tok');
  });

  afterEach(() => {
    setUnauthorizedHandler(null);
    vi.restoreAllMocks();
  });

  it('builds relative WebSocket URL under Caddy /term/ subpath and direct localhost', () => {
    expect(
      buildWsUrl('$117', 'abc', 120, 40, 'https://av.whrpc/term/'),
    ).toBe('wss://av.whrpc/term/ws/pty/%24117?token=abc&cols=120&rows=40');

    expect(
      buildWsUrl('$117', 'abc', 80, 24, 'http://127.0.0.1:22180/'),
    ).toBe('ws://127.0.0.1:22180/ws/pty/%24117?token=abc&cols=80&rows=24');
  });

  it('builds relative SSE events URL under subpath and root', () => {
    expect(buildEventsUrl('tok1', 'https://av.whrpc/term/')).toBe(
      'https://av.whrpc/term/api/events?token=tok1',
    );
    expect(buildEventsUrl('tok1', 'http://127.0.0.1:22180/')).toBe(
      'http://127.0.0.1:22180/api/events?token=tok1',
    );
  });

  it('sends Bearer token on fetchTree and invokes unauthorized handler on 401', async () => {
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
    expect((init.headers as Headers).get('Authorization')).toBe('Bearer secret-tok');

    const onUnauth = vi.fn();
    setUnauthorizedHandler(onUnauth);
    fetchMock.mockResolvedValueOnce(new Response('unauthorized', { status: 401 }));

    await expect(fetchTree()).rejects.toBeInstanceOf(ApiError);
    expect(onUnauth).toHaveBeenCalledTimes(1);
  });

  it('uploads clipboard image via multipart FormData', async () => {
    const fetchMock = vi.fn().mockResolvedValueOnce(
      new Response(JSON.stringify({ path: '/home/u/.local/share/agentmux/uploads/clip-1.png' }), {
        status: 200,
      }),
    );
    vi.stubGlobal('fetch', fetchMock);

    const blob = new Blob(['fake-png'], { type: 'image/png' });
    const uploaded = await uploadClipboardImage(blob, 'shot.png');
    expect(uploaded).toBe('/home/u/.local/share/agentmux/uploads/clip-1.png');
    expect(fetchMock.mock.calls[0][0]).toBe('./api/uploads/image');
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

  it('exposes triggerUnauthorized and distinguishes 401 vs transient errors in checkAuth', async () => {
    const onUnauth = vi.fn();
    setUnauthorizedHandler(onUnauth);

    triggerUnauthorized();
    expect(onUnauth).toHaveBeenCalledTimes(1);

    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ authenticated: true }), { status: 200 }))
      .mockResolvedValueOnce(new Response('unauthorized', { status: 401 }))
      .mockRejectedValueOnce(new Error('network offline'));
    vi.stubGlobal('fetch', fetchMock);

    await expect(checkAuth('tok-good')).resolves.toBe(true);
    // 401 returns false without automatically firing unauthorizedHandler (skipUnauthorizedHook)
    await expect(checkAuth('tok-bad')).resolves.toBe(false);
    expect(onUnauth).toHaveBeenCalledTimes(1);
    // Transient network errors propagate so callers (like SSE error probe) do not misclassify as 401
    await expect(checkAuth('tok-good')).rejects.toThrow('network offline');
  });
});
