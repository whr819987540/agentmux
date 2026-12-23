import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { AppStore, appStore } from '../stores/app.svelte';
import {
  FakeResizeObserver,
  FakeWebSocket,
  terminalRecords,
} from '../testing/terminalPaneHarness';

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
vi.mock('@xterm/addon-webgl', () => ({
  WebglAddon: class {
    onContextLoss(): void {}
    dispose(): void {}
  },
}));
vi.mock(
  '../utils/terminalImeGuard',
  async () => (await import('../testing/terminalPaneHarness')).imeGuardModule,
);

import TerminalPane from './TerminalPane.svelte';

function pings(ws: FakeWebSocket): number {
  return ws.controlFrames().filter((f) => f.type === 'ping').length;
}

describe('Round 3 Batch C: TerminalPane link liveness (R3-H-03) and reconnect pacing (R3-L-18)', () => {
  let host: HTMLDivElement;
  let mounted: Array<Record<string, unknown>> = [];

  beforeEach(() => {
    mounted = [];
    terminalRecords.length = 0;
    FakeWebSocket.instances = [];
    host = document.createElement('div');
    document.body.appendChild(host);
    vi.stubGlobal('WebSocket', FakeWebSocket);
    vi.stubGlobal('ResizeObserver', FakeResizeObserver);
    appStore.setAuthState({ checking: false, authenticated: true });
    appStore.wsStatus = 'disconnected';
    appStore.selectedTmuxSessionID = '$1';
    appStore.selectedNodeKey = 'tmux:$1:100';
  });

  afterEach(() => {
    for (const inst of mounted.reverse()) unmount(inst);
    host.remove();
    appStore.wsStatus = 'disconnected';
    appStore.selectedTmuxSessionID = '';
    appStore.selectedNodeKey = '';
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  function mountPane(): void {
    mounted.push(mount(TerminalPane, { target: host, props: { tmuxSessionId: '$1' } }));
    flushSync();
  }

  function banner(): HTMLElement | null {
    return host.querySelector('[data-testid="terminal-link-down"]');
  }

  it('R3-H-03: a socket that stops answering pings is declared dead and replaced', async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    mountPane();
    const ws1 = FakeWebSocket.instances[0];
    ws1.emitOpen();

    // A pong (any frame) keeps it alive.
    await vi.advanceTimersByTimeAsync(15_000);
    expect(pings(ws1)).toBe(1);
    ws1.emitMessage(JSON.stringify({ type: 'pong' }));
    await vi.advanceTimersByTimeAsync(15_000);
    await vi.advanceTimersByTimeAsync(15_000);
    expect(FakeWebSocket.instances).toHaveLength(1);

    // Half-open: two pings in a row without anything back.
    await vi.advanceTimersByTimeAsync(15_000);
    flushSync();
    expect(ws1.closeCalls).toBe(1);
    expect(appStore.wsStatus).toBe('reconnecting');
    expect(banner()?.textContent).toContain('输入不会发送');

    await vi.advanceTimersByTimeAsync(1000);
    expect(FakeWebSocket.instances).toHaveLength(2);
    FakeWebSocket.instances[1].emitOpen();
    flushSync();
    expect(appStore.wsStatus).toBe('connected');
    expect(banner()).toBeNull();
  });

  it('R3-H-03: keystrokes while the socket is down show the banner instead of vanishing silently', async () => {
    vi.useFakeTimers();
    mountPane();
    const ws1 = FakeWebSocket.instances[0];
    ws1.emitOpen();
    flushSync();
    expect(banner()).toBeNull();

    ws1.emitClose();
    flushSync();
    expect(banner()).not.toBeNull();
    terminalRecords[0].onDataCb?.('y');
    expect(ws1.sent.filter((d) => typeof d !== 'string')).toHaveLength(0);

    // R3-L-13: before the first open, keys are kept and sent once the socket opens.
    for (const inst of mounted.splice(0)) unmount(inst);
    FakeWebSocket.instances = [];
    terminalRecords.length = 0;
    mountPane();
    flushSync();
    expect(banner()).toBeNull();
    terminalRecords[0].onDataCb?.('1');
    flushSync();
    expect(banner()).toBeNull();
    FakeWebSocket.instances[0].emitOpen();
    flushSync();
    expect(banner()).toBeNull();
    const typed = FakeWebSocket.instances[0].sent.filter((d) => typeof d !== 'string');
    expect(typed.map((d) => new TextDecoder().decode(d as Uint8Array))).toEqual(['1']);
  });

  it('R3-L-13: a terminal being opened says "连接中…" (not 已断开) and keeps early keys', async () => {
    // Before the lazy TerminalPane has even mounted (page load), the top bar says 连接中 too.
    expect(new AppStore().wsStatus).toBe('connecting');
    vi.useFakeTimers();
    mountPane();
    const ws1 = FakeWebSocket.instances[0];
    const connecting = () => host.querySelector('[data-testid="terminal-connecting"]');
    expect(appStore.wsStatus).toBe('connecting');
    expect(connecting()?.textContent).toContain('连接中');

    terminalRecords[0].onDataCb?.('ls');
    terminalRecords[0].onBinaryCb?.('\x01');
    ws1.emitOpen();
    flushSync();
    expect(appStore.wsStatus).toBe('connected');
    const sent = ws1.sent.filter((d) => typeof d !== 'string') as Uint8Array[];
    expect(sent.map((d) => Array.from(d))).toEqual([[0x6c, 0x73], [0x01]]);
    // The resize goes first so the shell sees the keys at the right size.
    expect(ws1.sent.findIndex((d) => typeof d === 'string')).toBeLessThan(
      ws1.sent.findIndex((d) => typeof d !== 'string'),
    );
    // Still blank: the hint stays until the first output (or a short grace period).
    expect(connecting()).not.toBeNull();
    ws1.emitMessage(new Uint8Array([0x24]).buffer);
    flushSync();
    expect(connecting()).toBeNull();
  });

  it('R3-L-13: early keys are capped, and lost (with the banner) if the first attempt fails', async () => {
    vi.useFakeTimers();
    mountPane();
    const ws1 = FakeWebSocket.instances[0];
    terminalRecords[0].onDataCb?.('x'.repeat(5000));
    flushSync();
    expect(banner()).not.toBeNull();

    for (const inst of mounted.splice(0)) unmount(inst);
    FakeWebSocket.instances = [];
    terminalRecords.length = 0;
    mountPane();
    const ws2 = FakeWebSocket.instances[0];
    terminalRecords[0].onDataCb?.('y');
    ws2.emitClose();
    flushSync();
    expect(banner()).not.toBeNull();
    expect(host.querySelector('[data-testid="terminal-connecting"]')).toBeNull();
    // The retry does not replay the stale key.
    await vi.advanceTimersByTimeAsync(1100);
    const ws3 = FakeWebSocket.instances[1];
    ws3.emitOpen();
    expect(ws3.sent.filter((d) => typeof d !== 'string')).toHaveLength(0);
    void ws1;
  });

  it('R3-L-18: reconnects back off exponentially and stop at the 30 s cap', async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    mountPane();
    const expected = [1000, 2000, 4000, 8000, 16_000, 30_000, 30_000];
    for (const delay of expected) {
      const count = FakeWebSocket.instances.length;
      FakeWebSocket.instances[count - 1].emitClose();
      await vi.advanceTimersByTimeAsync(delay - 1);
      expect(FakeWebSocket.instances).toHaveLength(count);
      await vi.advanceTimersByTimeAsync(1);
      expect(FakeWebSocket.instances).toHaveLength(count + 1);
    }
  });

  it('R3-L-18: no retries while offline; `online` reconnects at once', async () => {
    vi.useFakeTimers();
    let online = false;
    // R4-webstore-10: only for a server on another machine.
    vi.stubGlobal('location', new URL('http://mux.example.com/'));
    vi.stubGlobal('navigator', {
      get onLine() {
        return online;
      },
      clipboard: undefined,
    });
    mountPane();
    FakeWebSocket.instances[0].emitOpen();
    FakeWebSocket.instances[0].emitClose();
    flushSync();
    expect(banner()?.textContent).toContain('网络恢复后自动重连');

    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(FakeWebSocket.instances).toHaveLength(1);

    online = true;
    window.dispatchEvent(new Event('online'));
    expect(FakeWebSocket.instances).toHaveLength(2);
  });

  it('R3-H-03: on `online` an open socket must answer a probe ping, or it is replaced', async () => {
    vi.useFakeTimers();
    vi.spyOn(Math, 'random').mockReturnValue(0);
    mountPane();
    const ws1 = FakeWebSocket.instances[0];
    ws1.emitOpen();

    window.dispatchEvent(new Event('online'));
    expect(pings(ws1)).toBe(1);
    ws1.emitMessage(JSON.stringify({ type: 'pong' }));
    await vi.advanceTimersByTimeAsync(5000);
    expect(ws1.closeCalls).toBe(0);

    window.dispatchEvent(new Event('online'));
    await vi.advanceTimersByTimeAsync(5000);
    expect(ws1.closeCalls).toBe(1);
    await vi.advanceTimersByTimeAsync(1000);
    expect(FakeWebSocket.instances).toHaveLength(2);
  });
});
