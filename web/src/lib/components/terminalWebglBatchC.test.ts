import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import {
  FakeResizeObserver,
  FakeWebSocket,
  terminalRecords,
} from '../testing/terminalPaneHarness';
import { WEBGL_MAX_REBUILDS, releaseWebglContexts, webglRebuildDelayMs } from '../utils/terminalWebgl';

const webgl = vi.hoisted(() => ({
  instances: [] as Array<{
    lossCb: (() => void) | null;
    disposed: boolean;
    canvas: HTMLCanvasElement | null;
  }>,
  events: [] as string[],
}));

vi.mock('@xterm/xterm', async () => (await import('../testing/terminalPaneHarness')).xtermModule);
vi.mock('@xterm/addon-fit', async () => (await import('../testing/terminalPaneHarness')).fitAddonModule);
vi.mock(
  '@xterm/addon-unicode11',
  async () => (await import('../testing/terminalPaneHarness')).unicode11AddonModule,
);
vi.mock(
  '@xterm/addon-clipboard',
  async () => (await import('../testing/terminalPaneHarness')).clipboardAddonModule,
);
vi.mock(
  '../utils/terminalImeGuard',
  async () => (await import('../testing/terminalPaneHarness')).imeGuardModule,
);
vi.mock('@xterm/addon-webgl', () => ({
  WebglAddon: class {
    lossCb: (() => void) | null = null;
    disposed = false;
    canvas: HTMLCanvasElement | null = null;
    constructor() {
      webgl.instances.push(this);
    }
    activate(t: { record: { element: HTMLElement | null } }): void {
      // Like the real addon: a WebGL2 canvas inside the terminal's element.
      const canvas = document.createElement('canvas');
      const gl = {
        isContextLost: () => false,
        getExtension: (name: string) =>
          name === 'WEBGL_lose_context' ? { loseContext: () => webgl.events.push('loseContext') } : null,
      };
      (canvas as unknown as { getContext: (id: string) => unknown }).getContext = (id: string) =>
        id === 'webgl2' ? gl : null;
      t.record.element?.appendChild(canvas);
      this.canvas = canvas;
    }
    onContextLoss(cb: () => void): void {
      this.lossCb = cb;
    }
    dispose(): void {
      this.disposed = true;
      webgl.events.push('dispose');
      this.canvas?.remove();
    }
  },
}));

import TerminalPane from './TerminalPane.svelte';

describe('Round 3 Batch C: R3-L-19 WebGL context lifecycle and R3-M-04 created_at on the PTY socket', () => {
  let host: HTMLDivElement;
  let mounted: Array<Record<string, unknown>> = [];

  beforeEach(() => {
    mounted = [];
    terminalRecords.length = 0;
    FakeWebSocket.instances = [];
    webgl.instances.length = 0;
    webgl.events.length = 0;
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.selectedTmuxSessionID = '$1';
    appStore.selectedNodeKey = 'tmux:$1:100';
    appStore.selectedTmuxCreatedAt = 0;
  });

  afterEach(() => {
    for (const inst of mounted.splice(0).reverse()) unmount(inst);
    host.remove();
    appStore.wsStatus = 'disconnected';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNodeKey = '';
    appStore.selectedTmuxCreatedAt = 0;
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function mountPane(props: { tmuxSessionId: string; tmuxCreatedAt?: number }): Record<string, unknown> {
    const pane = mount(TerminalPane, { target: host, props });
    mounted.push(pane);
    flushSync();
    return pane;
  }

  it('R3-L-19: unmounting releases the WebGL context before disposing the addon', () => {
    const pane = mountPane({ tmuxSessionId: '$1' });
    expect(webgl.instances).toHaveLength(1);
    unmount(pane);
    mounted.splice(mounted.indexOf(pane), 1);
    expect(webgl.events).toEqual(['loseContext', 'dispose']);
  });

  it('R3-L-19: a lost context is rebuilt after a delay, a bounded number of times', async () => {
    vi.useFakeTimers();
    mountPane({ tmuxSessionId: '$1' });
    for (let attempt = 0; attempt < WEBGL_MAX_REBUILDS; attempt += 1) {
      const current = webgl.instances[webgl.instances.length - 1];
      current.lossCb?.();
      expect(current.disposed).toBe(true);
      await vi.advanceTimersByTimeAsync(webglRebuildDelayMs(attempt) - 1);
      expect(webgl.instances).toHaveLength(attempt + 1);
      await vi.advanceTimersByTimeAsync(1);
      expect(webgl.instances).toHaveLength(attempt + 2);
    }
    // Out of attempts: stays on the DOM renderer.
    webgl.instances[webgl.instances.length - 1].lossCb?.();
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(webgl.instances).toHaveLength(WEBGL_MAX_REBUILDS + 1);
  });

  it('R3-L-19: no rebuild after the pane is gone', async () => {
    vi.useFakeTimers();
    const pane = mountPane({ tmuxSessionId: '$1' });
    webgl.instances[0].lossCb?.();
    unmount(pane);
    mounted.splice(mounted.indexOf(pane), 1);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(webgl.instances).toHaveLength(1);
  });

  it('releaseWebglContexts ignores 2D canvases and already-lost contexts', () => {
    const root = document.createElement('div');
    const lose = vi.fn();
    const make = (gl: unknown) => {
      const c = document.createElement('canvas');
      (c as unknown as { getContext: () => unknown }).getContext = () => gl;
      root.appendChild(c);
    };
    make(null);
    make({ isContextLost: () => true, getExtension: () => ({ loseContext: lose }) });
    make({ isContextLost: () => false, getExtension: () => ({ loseContext: lose }) });
    expect(releaseWebglContexts(root)).toBe(1);
    expect(lose).toHaveBeenCalledTimes(1);
    expect(releaseWebglContexts(null)).toBe(0);
  });

  it('R3-M-04: the PTY socket carries the session creation time, adopted once the tree reports it', async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    mountPane({ tmuxSessionId: '$1', tmuxCreatedAt: 100 });
    expect(FakeWebSocket.instances[0].url).toContain('created_at=100');
    for (const inst of mounted.splice(0)) unmount(inst);

    // A session created a moment ago: unknown at first, then learned from the tree.
    FakeWebSocket.instances = [];
    mountPane({ tmuxSessionId: '$1' });
    expect(FakeWebSocket.instances[0].url).not.toContain('created_at');
    appStore.selectedTmuxCreatedAt = 700;
    FakeWebSocket.instances[0].emitOpen();
    FakeWebSocket.instances[0].emitClose();
    await vi.advanceTimersByTimeAsync(1000);
    expect(FakeWebSocket.instances).toHaveLength(2);
    expect(FakeWebSocket.instances[1].url).toContain('created_at=700');

    // Another `$N` selected meanwhile: the pane never adopts that session's time.
    for (const inst of mounted.splice(0)) unmount(inst);
    FakeWebSocket.instances = [];
    appStore.selectedTmuxCreatedAt = 0;
    mountPane({ tmuxSessionId: '$1' });
    appStore.selectedTmuxSessionID = '$2';
    appStore.selectedTmuxCreatedAt = 900;
    FakeWebSocket.instances[0].emitOpen();
    FakeWebSocket.instances[0].emitClose();
    await vi.advanceTimersByTimeAsync(1000);
    expect(FakeWebSocket.instances[1].url).not.toContain('created_at');
  });
});
