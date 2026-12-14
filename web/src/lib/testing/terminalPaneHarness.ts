/**
 * Test doubles for mounting TerminalPane in jsdom: a recording xterm Terminal, no-op addons
 * and a scriptable WebSocket. Test files wire the modules in with
 * `vi.mock('@xterm/xterm', async () => (await import('../testing/terminalPaneHarness')).xtermModule)`.
 */

export interface FakeTerminalRecord {
  /** The fake terminal itself (modes, focus / scroll counters). */
  terminal?: FakeTerminal;
  onDataCb: ((data: string) => void) | null;
  onBinaryCb: ((data: string) => void) | null;
  writes: Array<string | Uint8Array>;
  options: Record<string, unknown>;
  disposed: boolean;
  /** The element the terminal was opened in. */
  element: HTMLElement | null;
}

export const terminalRecords: FakeTerminalRecord[] = [];

class FakeTerminal {
  cols = 120;
  rows = 40;
  options: Record<string, unknown>;
  unicode = { activeVersion: '6' };
  /** DECCKM as the program in the pane set it (R3-M-12 key bar arrows). */
  modes = { applicationCursorKeysMode: false };
  scrolledToBottom = 0;
  focusCalls = 0;
  record: FakeTerminalRecord;

  constructor(opts: Record<string, unknown> = {}) {
    this.options = { ...opts };
    this.record = {
      onDataCb: null,
      onBinaryCb: null,
      writes: [],
      options: this.options,
      disposed: false,
      element: null,
      terminal: this,
    };
    terminalRecords.push(this.record);
  }

  loadAddon(addon: { activate?: (t: unknown) => void }): void {
    addon?.activate?.(this);
  }
  open(element?: HTMLElement): void {
    this.record.element = element ?? null;
  }
  focus(): void {
    this.focusCalls += 1;
  }
  scrollToBottom(): void {
    this.scrolledToBottom += 1;
  }
  paste(text: string): void {
    this.record.onDataCb?.(text);
  }
  write(data: string | Uint8Array): void {
    this.record.writes.push(data);
  }
  hasSelection(): boolean {
    return false;
  }
  getSelection(): string {
    return '';
  }
  clearSelection(): void {}
  attachCustomKeyEventHandler(): void {}
  onData(cb: (data: string) => void): void {
    this.record.onDataCb = cb;
  }
  onBinary(cb: (data: string) => void): void {
    this.record.onBinaryCb = cb;
  }
  dispose(): void {
    this.record.disposed = true;
  }
}

export const xtermModule = { Terminal: FakeTerminal };
export const fitAddonModule = {
  FitAddon: class {
    fit(): void {}
  },
};
export const unicode11AddonModule = { Unicode11Addon: class {} };
export const clipboardAddonModule = { ClipboardAddon: class {} };
export const imeGuardModule = {
  attachTerminalImeGuard: () => ({
    isComposing: () => false,
    invalidatePosition: () => {},
    dispose: () => {},
  }),
};

export class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances: FakeWebSocket[] = [];

  readyState = FakeWebSocket.CONNECTING;
  binaryType = 'blob';
  onopen: (() => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onerror: (() => void) | null = null;
  onclose: (() => void) | null = null;
  sent: Array<string | Uint8Array> = [];
  closeCalls = 0;

  constructor(public url: string) {
    FakeWebSocket.instances.push(this);
  }

  send(data: string | Uint8Array): void {
    this.sent.push(data);
  }

  /** Text control frames sent so far, parsed. */
  controlFrames(): Array<{ type?: string }> {
    return this.sent
      .filter((d): d is string => typeof d === 'string')
      .map((d) => JSON.parse(d) as { type?: string });
  }

  close(): void {
    this.closeCalls += 1;
    this.readyState = FakeWebSocket.CLOSED;
  }

  emitOpen(): void {
    this.readyState = FakeWebSocket.OPEN;
    this.onopen?.();
  }

  emitMessage(data: unknown): void {
    this.onmessage?.({ data } as MessageEvent);
  }

  emitClose(): void {
    this.readyState = FakeWebSocket.CLOSED;
    this.onclose?.();
  }
}

export class FakeResizeObserver {
  observe(): void {}
  disconnect(): void {}
}
