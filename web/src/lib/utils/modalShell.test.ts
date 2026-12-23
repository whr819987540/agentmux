import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { appStore } from '../stores/app.svelte';
import { modalShell, topModalShell, type ModalShellOptions } from './modalShell';

/** A backdrop with a dialog card, as every modal renders it. */
function buildDialog(inner = '<input id="name" /><button id="ok">保存</button>'): {
  backdrop: HTMLDivElement;
  card: HTMLDivElement;
} {
  const backdrop = document.createElement('div');
  backdrop.className = 'modal-backdrop';
  const card = document.createElement('div');
  card.setAttribute('role', 'dialog');
  card.tabIndex = -1;
  card.innerHTML = inner;
  // The real cards stop click propagation; the shell only acts on clicks on the backdrop itself.
  card.addEventListener('click', (e) => e.stopPropagation());
  backdrop.appendChild(card);
  document.body.appendChild(backdrop);
  return { backdrop, card };
}

const flushMicrotasks = () => new Promise<void>((resolve) => queueMicrotask(resolve));

function key(k: string, init: KeyboardEventInit = {}): KeyboardEvent {
  const ev = new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init });
  window.dispatchEvent(ev);
  return ev;
}

function clickBackdrop(backdrop: HTMLElement, pressOn: HTMLElement = backdrop): void {
  pressOn.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }));
  backdrop.dispatchEvent(new MouseEvent('click', { bubbles: true }));
}

describe('R3-M-10 / R3-L-12: modal shell', () => {
  const shells: Array<{ destroy(): void }> = [];

  function open(backdrop: HTMLElement, opts: Partial<ModalShellOptions> = {}) {
    const onClose = vi.fn();
    const shell = modalShell(backdrop, { onClose, ...opts });
    shells.push(shell);
    return { onClose, shell };
  }

  beforeEach(() => {
    appStore.setAuthState({ checking: false, authenticated: true });
  });

  afterEach(() => {
    while (shells.length) shells.pop()!.destroy();
    document.body.innerHTML = '';
    appStore.setAuthState({ checking: false, authenticated: false });
  });

  it('Esc closes, except while an IME candidate list is open or the dialog must stay open', () => {
    const { backdrop } = buildDialog();
    let busy = false;
    const { onClose } = open(backdrop, { canClose: () => !busy });

    key('Escape', { isComposing: true });
    key('Escape', { keyCode: 229 } as KeyboardEventInit);
    expect(onClose).not.toHaveBeenCalled();

    busy = true;
    const swallowed = key('Escape');
    expect(swallowed.defaultPrevented).toBe(true);
    expect(onClose).not.toHaveBeenCalled();

    busy = false;
    key('Escape');
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('leaves Esc to the dialog when asked, and ignores keys while signed out', () => {
    const { backdrop } = buildDialog();
    let recording = true;
    const { onClose } = open(backdrop, { escape: () => !recording });
    key('Escape');
    expect(onClose).not.toHaveBeenCalled();
    recording = false;
    appStore.setAuthState({ checking: false, authenticated: false });
    key('Escape');
    expect(onClose).not.toHaveBeenCalled();
    appStore.setAuthState({ checking: false, authenticated: true });
    key('Escape');
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('a backdrop click closes a pristine dialog, but not one with typed input or a drag out of it', () => {
    const { backdrop, card } = buildDialog();
    const onBackdropRefused = vi.fn();
    const { onClose } = open(backdrop, { onBackdropRefused });

    // A text selection dragged from the dialog onto the backdrop is not a click outside.
    clickBackdrop(backdrop, card.querySelector('input')!);
    expect(onClose).not.toHaveBeenCalled();

    card.querySelector('input')!.dispatchEvent(new Event('input', { bubbles: true }));
    clickBackdrop(backdrop);
    expect(onClose).not.toHaveBeenCalled();
    expect(onBackdropRefused).toHaveBeenCalledTimes(1);
    // Esc is deliberate: it still closes.
    key('Escape');
    expect(onClose).toHaveBeenCalledTimes(1);

    const second = buildDialog();
    const other = open(second.backdrop);
    clickBackdrop(second.backdrop);
    expect(other.onClose).toHaveBeenCalledTimes(1);
  });

  it('a custom dirty check also blocks the backdrop', () => {
    const { backdrop } = buildDialog();
    let dirty = true;
    const { onClose } = open(backdrop, { dirty: () => dirty });
    clickBackdrop(backdrop);
    expect(onClose).not.toHaveBeenCalled();
    dirty = false;
    clickBackdrop(backdrop);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('focuses the first field, keeps Tab inside, and gives focus back when it closes', async () => {
    const opener = document.createElement('button');
    document.body.appendChild(opener);
    opener.focus();
    const { backdrop, card } = buildDialog('<button id="x">×</button><input id="name" /><button id="ok">保存</button>');
    const { shell } = open(backdrop);
    await flushMicrotasks();
    expect(document.activeElement?.id).toBe('name');

    (card.querySelector('#ok') as HTMLElement).focus();
    const tab = key('Tab');
    expect(tab.defaultPrevented).toBe(true);
    expect(document.activeElement?.id).toBe('x');
    const back = key('Tab', { shiftKey: true });
    expect(back.defaultPrevented).toBe(true);
    expect(document.activeElement?.id).toBe('ok');

    shell.destroy();
    shells.pop();
    expect(document.activeElement).toBe(opener);
  });

  it('never starts on a slider or a checkbox (arrow keys / Space would change it)', async () => {
    const { backdrop } = buildDialog(
      '<button id="x">×</button><input id="size" type="range" /><input type="checkbox" /><input id="name" type="text" />',
    );
    open(backdrop);
    await flushMicrotasks();
    expect(document.activeElement?.id).toBe('name');

    while (shells.length) shells.pop()!.destroy();
    document.body.innerHTML = '';
    const only = buildDialog('<button id="x">×</button><input id="size" type="range" />');
    open(only.backdrop);
    await flushMicrotasks();
    expect(document.activeElement?.id).toBe('x');
  });

  it('[data-autofocus] wins; with the opener gone, focus returns to the terminal', async () => {
    const terminalInput = document.createElement('textarea');
    terminalInput.className = 'xterm-helper-textarea';
    document.body.appendChild(terminalInput);
    const opener = document.createElement('button');
    document.body.appendChild(opener);
    opener.focus();
    const { backdrop } = buildDialog('<button id="cancel" data-autofocus>取消</button><button>确认</button>');
    const { shell } = open(backdrop);
    await flushMicrotasks();
    expect(document.activeElement?.id).toBe('cancel');

    opener.remove();
    shell.destroy();
    shells.pop();
    expect(document.activeElement).toBe(terminalInput);
  });

  describe('R4-webui-06: a dialog that opens on its own', () => {
    /** A stand-in for xterm: it consumes every key it gets. */
    function typeInTerminal(): { terminal: HTMLTextAreaElement; got: string[] } {
      const terminal = document.createElement('textarea');
      terminal.className = 'xterm-helper-textarea';
      const got: string[] = [];
      terminal.addEventListener('keydown', (ev) => {
        got.push(ev.key);
        ev.preventDefault();
        ev.stopPropagation();
      });
      document.body.appendChild(terminal);
      terminal.focus();
      return { terminal, got };
    }

    function press(k: string, init: KeyboardEventInit = {}): void {
      document.activeElement!.dispatchEvent(
        new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init }),
      );
    }

    function buildPrompt() {
      const dialog = buildDialog('<button id="x">×</button><button id="ok">保留</button>');
      dialog.card.setAttribute('data-autofocus', '');
      return dialog;
    }

    it('leaves the terminal its focus and keys; Tab moves into the dialog, onto the card', async () => {
      const { terminal, got } = typeInTerminal();
      const { backdrop, card } = buildPrompt();
      const { onClose } = open(backdrop, { unsolicited: true });
      await flushMicrotasks();
      expect(document.activeElement).toBe(terminal);
      for (const k of ['a', ' ', 'Enter']) press(k);
      expect(got).toEqual(['a', ' ', 'Enter']);
      expect(onClose).not.toHaveBeenCalled();

      press('Tab');
      expect(document.activeElement).toBe(card);
      expect(got).toHaveLength(3);
      // Inside, the usual trap applies: Shift+Tab from the card does not leave the dialog.
      press('Tab', { shiftKey: true });
      expect(document.activeElement?.id).toBe('ok');
      press('Tab');
      expect(document.activeElement?.id).toBe('x');
    });

    it('Esc closes it without reaching the terminal, except during an IME composition', async () => {
      const { terminal, got } = typeInTerminal();
      const { backdrop } = buildPrompt();
      let busy = true;
      const { onClose, shell } = open(backdrop, { unsolicited: true, canClose: () => !busy });
      await flushMicrotasks();
      press('Escape', { isComposing: true });
      expect(got).toEqual(['Escape']);
      press('Escape');
      expect(onClose).not.toHaveBeenCalled();
      busy = false;
      press('Escape');
      expect(onClose).toHaveBeenCalledTimes(1);
      expect(got).toHaveLength(1);
      shell.destroy();
      shells.pop();
      expect(document.activeElement).toBe(terminal);
      press('Escape');
      expect(got).toHaveLength(2);
    });

    it('takes the focus when nobody is typing; other dialogs always do', async () => {
      const row = document.createElement('button');
      document.body.appendChild(row);
      row.focus();
      const prompt = buildPrompt();
      const { shell } = open(prompt.backdrop, { unsolicited: true });
      await flushMicrotasks();
      expect(document.activeElement).toBe(prompt.card);
      shell.destroy();
      shells.pop();

      const { got } = typeInTerminal();
      const { backdrop } = buildDialog();
      open(backdrop);
      await flushMicrotasks();
      expect(document.activeElement?.id).toBe('name');
      expect(got).toEqual([]);
    });
  });

  it('only the topmost dialog handles Esc', () => {
    const lower = buildDialog();
    const upper = buildDialog();
    const a = open(lower.backdrop);
    const b = open(upper.backdrop);
    expect(topModalShell()).toBe(upper.backdrop);
    key('Escape');
    expect(b.onClose).toHaveBeenCalledTimes(1);
    expect(a.onClose).not.toHaveBeenCalled();
    b.shell.destroy();
    shells.splice(shells.indexOf(b.shell), 1);
    key('Escape');
    expect(a.onClose).toHaveBeenCalledTimes(1);
  });
});
