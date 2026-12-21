import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import UpdateModal from '../components/UpdateModal.svelte';
import { installMemoryStorage } from '../testing/memoryStorage';
import type { UpdateStatus } from '../types';
import type { DesktopUpdateSnapshot } from '../utils/modalsTreeHelpers';
import { loadOneClickIntent, saveOneClickIntent } from '../utils/oneClickUpdate';
import { AppStore, appStore } from './app.svelte';

const SERVER_AVAILABLE: UpdateStatus = {
  current_version: 'v0.8.0',
  latest_version: 'v0.8.1',
  update_available: true,
  state: 'available',
  can_self_update: true,
};

const SERVER_CURRENT: UpdateStatus = {
  current_version: 'v0.8.1',
  latest_version: 'v0.8.1',
  update_available: false,
  state: 'up_to_date',
  can_self_update: true,
};

const DESKTOP_AVAILABLE: DesktopUpdateSnapshot = {
  current_version: 'v0.8.0',
  latest_version: 'v0.8.1',
  update_available: true,
  phase: 'available',
  can_auto_install: true,
};

const DESKTOP_CURRENT: DesktopUpdateSnapshot = {
  current_version: 'v0.8.1',
  latest_version: 'v0.8.1',
  update_available: false,
  phase: 'up_to_date',
  can_auto_install: false,
};

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

type Handler = (cmd: string, args?: Record<string, unknown>) => unknown;

function installBridge(handler: Handler): ReturnType<typeof vi.fn> {
  const invoke = vi.fn(async (cmd: string, args?: Record<string, unknown>) => handler(cmd, args));
  (window as unknown as { __TAURI_INTERNALS__?: unknown }).__TAURI_INTERNALS__ = { invoke };
  return invoke;
}

function invokedCommands(invoke: ReturnType<typeof vi.fn>): string[] {
  return invoke.mock.calls.map((call) => String(call[0]));
}

function fetchedPaths(fetchMock: ReturnType<typeof vi.fn>): string[] {
  return fetchMock.mock.calls.map((call) => String(call[0]));
}

function saveIntent(): void {
  saveOneClickIntent({
    serverFrom: 'v0.8.0',
    serverTarget: 'v0.8.1',
    desktopTarget: 'v0.8.1',
    createdAt: Date.now(),
  });
}

describe('one-click update (server + desktop client)', () => {
  const stores: AppStore[] = [];

  function newStore(): AppStore {
    const store = new AppStore();
    store.preferences = { ...store.preferences, auto_check_updates: false };
    stores.push(store);
    return store;
  }

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
  });

  afterEach(() => {
    for (const store of stores.splice(0)) store.disconnectSSE();
    delete (window as unknown as { __TAURI_INTERNALS__?: unknown }).__TAURI_INTERNALS__;
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('starts the server update and desktop pre-download in parallel without quitting early', async () => {
    const fetchMock = vi.fn(async (input: string) => {
      const url = String(input);
      if (url.includes('/api/update/apply')) {
        return json({ ...SERVER_AVAILABLE, state: 'downloading' }, 202);
      }
      if (url.includes('/api/update/status')) return json({ ...SERVER_AVAILABLE, state: 'downloading' });
      return json({});
    });
    vi.stubGlobal('fetch', fetchMock);
    let prepared = false;
    const invoke = installBridge((cmd) => {
      if (cmd === 'prepare_desktop_update') {
        prepared = true;
        return null;
      }
      if (cmd === 'get_update_status') {
        return prepared
          ? { ...DESKTOP_AVAILABLE, phase: 'downloading', downloaded_bytes: 0, total_bytes: 1000 }
          : DESKTOP_AVAILABLE;
      }
      return null;
    });

    const store = newStore();
    store.handleUpdateStatusEvent(SERVER_AVAILABLE);
    store.setDesktopUpdate(DESKTOP_AVAILABLE);
    expect(store.oneClickCoversBoth).toBe(true);
    expect(store.oneClickOffered).toBe(true);

    await store.startOneClickUpdate();

    expect(fetchedPaths(fetchMock).some((p) => p.includes('/api/update/apply'))).toBe(true);
    expect(invokedCommands(invoke)).toContain('prepare_desktop_update');
    expect(store.desktopUpdate?.phase).toBe('downloading');
    expect(loadOneClickIntent()).toMatchObject({
      serverFrom: 'v0.8.0',
      serverTarget: 'v0.8.1',
      desktopTarget: 'v0.8.1',
    });
    expect(store.oneClickDesktopTarget).toBe('v0.8.1');
    expect(store.updateModalOpen).toBe(true);
    expect(store.oneClickBusy).toBe(false);
    // The client must not quit before the server update is done.
    expect(invokedCommands(invoke)).not.toContain('start_desktop_update');
  });

  it('falls back cleanly to serial update on older desktop clients lacking prepare_desktop_update', async () => {
    const fetchMock = vi.fn(async (input: string) => {
      const url = String(input);
      if (url.includes('/api/update/apply')) {
        return json({ ...SERVER_AVAILABLE, state: 'downloading' }, 202);
      }
      if (url.includes('/api/update/status')) return json({ ...SERVER_AVAILABLE, state: 'downloading' });
      return json({});
    });
    vi.stubGlobal('fetch', fetchMock);
    const invoke = installBridge((cmd) => {
      if (cmd === 'prepare_desktop_update') throw 'Command prepare_desktop_update not found';
      return DESKTOP_AVAILABLE;
    });

    const store = newStore();
    store.handleUpdateStatusEvent(SERVER_AVAILABLE);
    store.setDesktopUpdate(DESKTOP_AVAILABLE);
    await store.startOneClickUpdate();

    expect(fetchedPaths(fetchMock).some((p) => p.includes('/api/update/apply'))).toBe(true);
    expect(loadOneClickIntent()).toMatchObject({
      serverTarget: 'v0.8.1',
      desktopTarget: 'v0.8.1',
    });
    expect(store.oneClickDesktopTarget).toBe('v0.8.1');
    expect(invokedCommands(invoke)).not.toContain('start_desktop_update');
  });

  it('after the reload, immediately applies a desktop package already in ready_to_install', async () => {
    saveIntent();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) =>
        String(input).includes('/api/update/status')
          ? json({ ...SERVER_CURRENT, state: 'idle' })
          : json({}),
      ),
    );
    const invoke = installBridge((cmd) =>
      cmd === 'get_update_status'
        ? {
            ...DESKTOP_AVAILABLE,
            phase: 'ready_to_install',
            downloaded_bytes: 1024,
            total_bytes: 1024,
          }
        : null,
    );

    const store = newStore();
    await store.loadUpdateStatus();
    await vi.waitFor(() => expect(invokedCommands(invoke)).toContain('start_desktop_update'));

    const cmds = invokedCommands(invoke);
    expect(cmds).not.toContain('check_for_updates');
    expect(cmds).not.toContain('cancel_prepared_desktop_update');
    expect(loadOneClickIntent()).toBeNull();
    expect(store.toastMessage).toContain('桌面客户端更新包已就绪，正在安装并重启至 v0.8.1');
    expect(store.toastMessage).toContain('服务端已更新至 v0.8.1');
    await vi.waitFor(() => expect(store.oneClickBusy).toBe(false));
  });

  it('after the reload, promotes an in-flight desktop prepare download to apply when verified', async () => {
    saveIntent();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) =>
        String(input).includes('/api/update/status')
          ? json({ ...SERVER_CURRENT, state: 'idle' })
          : json({}),
      ),
    );
    const invoke = installBridge((cmd) =>
      cmd === 'get_update_status'
        ? {
            ...DESKTOP_AVAILABLE,
            phase: 'downloading',
            downloaded_bytes: 512,
            total_bytes: 1024,
          }
        : null,
    );

    const store = newStore();
    await store.loadUpdateStatus();
    await vi.waitFor(() => expect(invokedCommands(invoke)).toContain('start_desktop_update'));

    expect(invokedCommands(invoke)).not.toContain('check_for_updates');
    expect(store.toastMessage).toContain('桌面客户端正在完成下载校验 (v0.8.1)，完成后将自动重启');
    await vi.waitFor(() => expect(store.oneClickBusy).toBe(false));
  });

  it('after the reload, starts the desktop update once the server reports the target version', async () => {
    saveIntent();
    const fetchMock = vi.fn(async (input: string) => {
      if (String(input).includes('/api/update/status')) {
        return json({ ...SERVER_CURRENT, state: 'idle' });
      }
      return json({});
    });
    vi.stubGlobal('fetch', fetchMock);
    const invoke = installBridge((cmd) => (cmd === 'get_update_status' ? DESKTOP_AVAILABLE : null));

    const store = newStore();
    await store.loadUpdateStatus();
    await vi.waitFor(() => expect(invokedCommands(invoke)).toContain('start_desktop_update'));

    const cmds = invokedCommands(invoke);
    expect(cmds.indexOf('open_update_dialog')).toBeLessThan(cmds.indexOf('start_desktop_update'));
    // The client already knew about the update: no second GitHub check.
    expect(cmds).not.toContain('check_for_updates');
    expect(loadOneClickIntent()).toBeNull();
    expect(store.toastMessage).toContain('正在更新桌面客户端至 v0.8.1');
    expect(store.toastMessage).toContain('服务端已更新至 v0.8.1');
    await vi.waitFor(() => expect(store.oneClickBusy).toBe(false));

    // A second load (SSE reconnect, re-auth) does not start it again.
    await store.loadUpdateStatus();
    expect(invokedCommands(invoke).filter((c) => c === 'start_desktop_update')).toHaveLength(1);
  });

  it('a failed server update cancels the queued desktop update', async () => {
    saveIntent();
    vi.stubGlobal('fetch', vi.fn(async () => json({})));
    const invoke = installBridge(() => DESKTOP_AVAILABLE);

    const store = newStore();
    store.oneClickDesktopTarget = 'v0.8.1';
    store.handleUpdateStatusEvent({ ...SERVER_AVAILABLE, state: 'error', last_error: 'checksum mismatch' });

    expect(loadOneClickIntent()).toBeNull();
    expect(store.oneClickDesktopTarget).toBe('');
    expect(store.toastMessage).toBe('服务端更新失败（checksum mismatch），已取消桌面客户端更新');
    expect(invokedCommands(invoke)).toContain('cancel_prepared_desktop_update');
    expect(invokedCommands(invoke)).not.toContain('start_desktop_update');
  });

  it('after a reload on the old server version, drops the intent instead of updating the client alone', async () => {
    saveIntent();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) =>
        String(input).includes('/api/update/status') ? json(SERVER_AVAILABLE) : json({}),
      ),
    );
    const invoke = installBridge(() => DESKTOP_AVAILABLE);

    const store = newStore();
    await store.loadUpdateStatus();

    expect(loadOneClickIntent()).toBeNull();
    expect(store.toastMessage).toContain('服务端未更新到 v0.8.1');
    expect(invokedCommands(invoke)).toContain('cancel_prepared_desktop_update');
    expect(invokedCommands(invoke)).not.toContain('start_desktop_update');
  });

  it('a rejected apply request drops the queued desktop step', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) =>
        String(input).includes('/api/update/apply')
          ? json({ error: 'updater busy' }, 500)
          : json({}),
      ),
    );
    installBridge(() => DESKTOP_AVAILABLE);

    const store = newStore();
    store.handleUpdateStatusEvent(SERVER_AVAILABLE);
    store.setDesktopUpdate(DESKTOP_AVAILABLE);
    await store.startOneClickUpdate();

    expect(loadOneClickIntent()).toBeNull();
    expect(store.oneClickDesktopTarget).toBe('');
    expect(store.applyingUpdate).toBe(false);
  });

  it('with a current server, updates only the desktop client', async () => {
    const fetchMock = vi.fn(async (input: string) =>
      String(input).includes('/api/update/check') ? json(SERVER_CURRENT) : json({}),
    );
    vi.stubGlobal('fetch', fetchMock);
    const invoke = installBridge((cmd) =>
      cmd === 'check_for_updates' || cmd === 'get_update_status' ? DESKTOP_AVAILABLE : null,
    );

    const store = newStore();
    await store.startOneClickUpdate();

    expect(fetchedPaths(fetchMock).some((p) => p.includes('/api/update/apply'))).toBe(false);
    expect(invokedCommands(invoke)).toContain('start_desktop_update');
    expect(loadOneClickIntent()).toBeNull();
    expect(store.desktopUpdate?.latest_version).toBe('v0.8.1');
  });

  it('says so when both sides are already current', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) =>
        String(input).includes('/api/update/check') ? json(SERVER_CURRENT) : json({}),
      ),
    );
    const invoke = installBridge((cmd) => (cmd === 'check_for_updates' ? DESKTOP_CURRENT : null));

    const store = newStore();
    await store.startOneClickUpdate();

    expect(store.toastMessage).toBe('服务端与桌面客户端均已是最新版本');
    expect(invokedCommands(invoke)).not.toContain('start_desktop_update');
    expect(invokedCommands(invoke)).not.toContain('open_update_dialog');
  });

  it('reports a desktop install that fails to start', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: string) =>
        String(input).includes('/api/update/check') ? json(SERVER_CURRENT) : json({}),
      ),
    );
    installBridge((cmd) => {
      if (cmd === 'start_desktop_update') throw '当前程序目录不可写';
      return DESKTOP_AVAILABLE;
    });

    const store = newStore();
    await store.startOneClickUpdate();

    expect(store.toastMessage).toBe('桌面客户端更新失败: 当前程序目录不可写');
    expect(store.oneClickBusy).toBe(false);
  });
});

describe('UpdateModal one-click button', () => {
  let host: HTMLDivElement;
  let instance: Record<string, unknown> | null = null;

  beforeEach(() => {
    installMemoryStorage(vi.stubGlobal);
    host = document.createElement('div');
    document.body.appendChild(host);
    appStore.updateStatus = SERVER_AVAILABLE;
    appStore.applyingUpdate = false;
    appStore.restartingAfterUpdate = false;
    appStore.oneClickBusy = false;
    appStore.oneClickDesktopTarget = '';
  });

  afterEach(() => {
    if (instance) unmount(instance);
    instance = null;
    host.remove();
    appStore.desktopBridge = false;
    appStore.desktopUpdate = null;
    appStore.updateStatus = null;
    vi.unstubAllGlobals();
  });

  function render(): void {
    instance = mount(UpdateModal, { target: host });
    flushSync();
  }

  it('offers one-click plus a server-only update inside the desktop client', () => {
    appStore.setDesktopUpdate(DESKTOP_AVAILABLE);
    render();
    const oneClick = host.querySelector<HTMLButtonElement>('[data-testid="update-one-click"]');
    expect(oneClick?.textContent).toContain('一键更新（服务端 + 客户端）');
    expect(host.textContent).toContain('仅更新服务端');
    expect(host.querySelector('[data-testid="update-desktop-line"]')?.textContent).toContain(
      'v0.8.0',
    );
  });

  it('keeps the plain server update when the client is current or absent', () => {
    appStore.setDesktopUpdate(DESKTOP_CURRENT);
    render();
    expect(host.querySelector('[data-testid="update-one-click"]')).toBeNull();
    expect(host.textContent).toContain('立即更新');
    expect(host.querySelector('[data-testid="update-desktop-line"]')?.textContent).toContain(
      '已是最新',
    );
    unmount(instance!);
    instance = null;

    appStore.desktopBridge = false;
    appStore.desktopUpdate = null;
    render();
    expect(host.querySelector('[data-testid="update-one-click"]')).toBeNull();
    expect(host.querySelector('[data-testid="update-desktop-line"]')).toBeNull();
    expect(host.textContent).toContain('立即更新');
  });

  it('offers the desktop-only update when the server is current', () => {
    appStore.updateStatus = SERVER_CURRENT;
    appStore.setDesktopUpdate(DESKTOP_AVAILABLE);
    render();
    expect(
      host.querySelector('[data-testid="update-desktop-only"]')?.textContent,
    ).toContain('更新桌面客户端 (v0.8.1)');
  });

  it('shows parallel desktop download and ready_to_install progress during one-click update', () => {
    appStore.updateStatus = {
      ...SERVER_AVAILABLE,
      state: 'downloading',
      download_bytes: 500,
      total_bytes: 1000,
    };
    appStore.applyingUpdate = true;
    appStore.oneClickDesktopTarget = 'v0.8.1';
    appStore.setDesktopUpdate({
      ...DESKTOP_AVAILABLE,
      phase: 'downloading',
      downloaded_bytes: 250,
      total_bytes: 1000,
    });
    render();
    expect(host.querySelector('[data-testid="update-desktop-queued"]')?.textContent).toContain(
      '正在并行下载桌面客户端',
    );
    expect(host.querySelector('[data-testid="update-desktop-queued"]')?.textContent).toContain('25%');
    expect(host.querySelector('[data-testid="update-desktop-progress"]')).not.toBeNull();

    appStore.setDesktopUpdate({
      ...DESKTOP_AVAILABLE,
      phase: 'ready_to_install',
      downloaded_bytes: 1000,
      total_bytes: 1000,
    });
    flushSync();
    expect(host.querySelector('[data-testid="update-desktop-queued"]')?.textContent).toContain(
      '已下载并校验完成，等待服务端重启后自动安装',
    );
    expect(host.querySelector('[data-testid="update-desktop-line"]')?.textContent).toContain(
      '已下载就绪',
    );
  });

  it('shows manual update instructions when update check fails', () => {
    appStore.updateStatus = {
      current_version: 'v1.0.1',
      update_available: false,
      state: 'error',
      can_self_update: true,
      last_error: 'GitHub API rate limit exceeded; please retry later',
    };
    render();
    const guide = host.querySelector('[data-testid="update-manual-guide"]');
    expect(guide).not.toBeNull();
    expect(guide?.textContent).toContain('手动更新方法');
    expect(guide?.textContent).toContain('chmod +x ~/.local/bin/agentmux');
    expect(guide?.textContent).toContain('systemctl --user restart agentmux');
    expect(guide?.querySelector('a')?.getAttribute('href')).toBe(
      'https://github.com/whr819987540/agentmux/releases/latest',
    );
  });

  it('keeps a recheck button available when update_available has can_self_update=false', () => {
    appStore.updateStatus = {
      ...SERVER_AVAILABLE,
      can_self_update: false,
      self_update_reason: 'release v0.8.1 does not include a linux/amd64 archive',
    };
    render();
    const recheck = host.querySelector<HTMLButtonElement>('[data-testid="update-recheck"]');
    expect(recheck).not.toBeNull();
    expect(recheck?.textContent).toContain('重新检查');
    expect(host.textContent).toContain('前往下载');
  });
});
