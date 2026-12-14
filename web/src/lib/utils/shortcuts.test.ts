import { describe, expect, it, vi } from 'vitest';
import {
  DEFAULT_SHORTCUTS,
  areShortcutsDefault,
  captureShortcutFromEvent,
  findAppConflicts,
  findMatchingShortcutAction,
  formatHeldModifiers,
  formatShortcutLabel,
  formatShortcutParts,
  getReservedShortcutWarning,
  handleGlobalShortcut,
  handleTerminalShortcut,
  isEditableFormTarget,
  matchesShortcut,
  mergeShortcuts,
  normalizeShortcut,
  parseShortcut,
} from './shortcuts';

describe('shortcuts engine', () => {
  it('parses, normalizes, and formats canonical shortcuts', () => {
    expect(normalizeShortcut('ctrl+=')).toBe('Ctrl++');
    expect(normalizeShortcut('ctrl+shift+=')).toBe('Ctrl++');
    expect(normalizeShortcut('Ctrl++')).toBe('Ctrl++');
    expect(normalizeShortcut('ctrl+-')).toBe('Ctrl+-');
    expect(normalizeShortcut('ctrl+shift+-')).toBe('Ctrl+Shift+-');
    expect(normalizeShortcut('ctrl+b')).toBe('Ctrl+B');
    expect(normalizeShortcut('alt+left')).toBe('Alt+ArrowLeft');
    expect(normalizeShortcut('Alt+ArrowRight')).toBe('Alt+ArrowRight');
    expect(normalizeShortcut('alt+down')).toBe('Alt+ArrowDown');
    expect(normalizeShortcut('shift+ctrl+u')).toBe('Ctrl+Shift+U');
    expect(normalizeShortcut('f2')).toBe('F2');

    // Reject unmodified non-function keys
    expect(parseShortcut('b')).toBeNull();
    expect(parseShortcut('Shift+B')).toBeNull();
    expect(parseShortcut('Escape')).toBeNull();

    expect(formatShortcutParts('Ctrl++')).toEqual(['Ctrl', '+']);
    expect(formatShortcutLabel('Ctrl++')).toBe('Ctrl++');
    expect(formatShortcutParts('Alt+ArrowLeft')).toEqual(['Alt', '←']);
    expect(formatShortcutLabel('Alt+ArrowLeft')).toBe('Alt+←');
    expect(formatShortcutLabel('Alt+ArrowRight')).toBe('Alt+→');
    expect(formatShortcutLabel('Alt+ArrowDown')).toBe('Alt+↓');
    expect(formatShortcutLabel('')).toBe('未绑定');
  });

  it('merges partial server shortcuts with defaults while preserving explicit unbinds', () => {
    const merged = mergeShortcuts({
      toggle_sidebar: 'ctrl+shift+b',
      new_project_terminal: '',
      unknown_key: 'Ctrl+K',
    });

    expect(merged.toggle_sidebar).toBe('Ctrl+Shift+B');
    expect(merged.new_project_terminal).toBe('');
    expect(merged.font_zoom_in).toBe('Ctrl++');
    expect(merged.nav_back).toBe('Alt+ArrowLeft');
    expect(areShortcutsDefault(DEFAULT_SHORTCUTS)).toBe(true);
    expect(areShortcutsDefault(merged)).toBe(false);
  });

  it('matches Ctrl++ / Ctrl+- across main keyboard, numpad, and IME fallbacks while protecting Ctrl+_', () => {
    // Ctrl++ matches =, Shift+=, NumpadAdd, and IME Process on Equal
    expect(
      matchesShortcut(
        { key: '=', code: 'Equal', ctrlKey: true, shiftKey: false, altKey: false, metaKey: false },
        'Ctrl++',
      ),
    ).toBe(true);
    expect(
      matchesShortcut(
        { key: '+', code: 'Equal', ctrlKey: true, shiftKey: true, altKey: false, metaKey: false },
        'Ctrl++',
      ),
    ).toBe(true);
    expect(
      matchesShortcut(
        { key: 'Add', code: 'NumpadAdd', ctrlKey: true, shiftKey: false, altKey: false, metaKey: false },
        'Ctrl++',
      ),
    ).toBe(true);
    expect(
      matchesShortcut(
        {
          key: 'Process',
          code: 'Equal',
          ctrlKey: true,
          shiftKey: false,
          altKey: false,
          metaKey: false,
          isComposing: false,
        },
        'Ctrl++',
      ),
    ).toBe(true);
    expect(
      matchesShortcut(
        {
          key: 'Process',
          code: 'Equal',
          ctrlKey: true,
          shiftKey: false,
          altKey: false,
          metaKey: false,
          isComposing: true,
        },
        'Ctrl++',
      ),
    ).toBe(false);

    // Ctrl+- matches Minus & NumpadSubtract, preserves Ctrl+Shift+- (Ctrl+_)
    expect(
      matchesShortcut(
        { key: '-', code: 'Minus', ctrlKey: true, shiftKey: false, altKey: false, metaKey: false },
        'Ctrl+-',
      ),
    ).toBe(true);
    expect(
      matchesShortcut(
        {
          key: 'Subtract',
          code: 'NumpadSubtract',
          ctrlKey: true,
          shiftKey: false,
          altKey: false,
          metaKey: false,
        },
        'Ctrl+-',
      ),
    ).toBe(true);
    expect(
      matchesShortcut(
        { key: '_', code: 'Minus', ctrlKey: true, shiftKey: true, altKey: false, metaKey: false },
        'Ctrl+-',
      ),
    ).toBe(false);
    expect(
      matchesShortcut(
        { key: '_', code: 'Minus', ctrlKey: true, shiftKey: true, altKey: false, metaKey: false },
        'Ctrl+Shift+-',
      ),
    ).toBe(true);
  });

  it('matches navigation, sidebar toggle, and quick-create defaults', () => {
    expect(
      findMatchingShortcutAction(
        { key: 'b', code: 'KeyB', ctrlKey: true, shiftKey: false, altKey: false, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('toggle_sidebar');
    expect(
      findMatchingShortcutAction(
        { key: 'p', code: 'KeyP', ctrlKey: true, shiftKey: false, altKey: false, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('toggle_project_tags');
    expect(
      findMatchingShortcutAction(
        {
          key: 'Process',
          code: 'KeyP',
          ctrlKey: true,
          shiftKey: false,
          altKey: false,
          metaKey: false,
          isComposing: false,
        },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('toggle_project_tags');
    expect(
      findMatchingShortcutAction(
        { key: 'P', code: 'KeyP', ctrlKey: true, shiftKey: true, altKey: false, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBeNull();
    expect(
      findMatchingShortcutAction(
        { key: 'ArrowLeft', ctrlKey: false, shiftKey: false, altKey: true, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('nav_back');
    expect(
      findMatchingShortcutAction(
        { key: 'ArrowRight', ctrlKey: false, shiftKey: false, altKey: true, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('nav_forward');
    // Shift tells list navigation apart from history navigation on the same arrows.
    expect(
      findMatchingShortcutAction(
        { key: 'ArrowLeft', ctrlKey: false, shiftKey: true, altKey: true, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('nav_list_prev');
    expect(
      findMatchingShortcutAction(
        { key: 'ArrowRight', ctrlKey: false, shiftKey: true, altKey: true, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('nav_list_next');
    expect(
      findMatchingShortcutAction(
        { key: 'ArrowDown', ctrlKey: false, shiftKey: false, altKey: true, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('new_project_terminal');
    expect(
      findMatchingShortcutAction(
        { key: 'n', ctrlKey: false, shiftKey: false, altKey: true, metaKey: false },
        DEFAULT_SHORTCUTS,
      ),
    ).toBe('jump_urgent');
  });

  it('captures new shortcuts cleanly during recording and rejects invalid bare keys', () => {
    expect(
      captureShortcutFromEvent({
        key: 'Control',
        ctrlKey: true,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toEqual({ kind: 'modifier-only' });

    expect(
      captureShortcutFromEvent({
        key: 'Escape',
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toEqual({ kind: 'cancelled' });

    expect(
      captureShortcutFromEvent({
        key: 'a',
        code: 'KeyA',
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }).kind,
    ).toBe('invalid');

    expect(
      captureShortcutFromEvent({
        key: '!',
        code: 'Digit1',
        ctrlKey: true,
        shiftKey: true,
        altKey: false,
        metaKey: false,
      }),
    ).toEqual({ kind: 'captured', shortcut: 'Ctrl+Shift+1' });

    expect(
      captureShortcutFromEvent({
        key: 'F6',
        code: 'F6',
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        metaKey: false,
      }),
    ).toEqual({ kind: 'captured', shortcut: 'F6' });

    expect(
      formatHeldModifiers({
        key: 'Shift',
        ctrlKey: true,
        shiftKey: true,
        altKey: false,
        metaKey: false,
      }),
    ).toBe('Ctrl + Shift + ...');
  });

  it('detects both in-app duplicate conflicts and terminal/browser soft warnings', () => {
    expect(findAppConflicts(DEFAULT_SHORTCUTS).size).toBe(0);

    const conflicting = {
      ...DEFAULT_SHORTCUTS,
      toggle_sidebar: 'Alt+ArrowLeft',
      font_zoom_in: 'ctrl+=',
      font_zoom_out: 'Ctrl+Shift+=',
    };
    const conflicts = findAppConflicts(conflicting);
    expect(conflicts.get('toggle_sidebar')).toEqual(['nav_back']);
    expect(conflicts.get('nav_back')).toEqual(['toggle_sidebar']);
    expect(conflicts.get('font_zoom_in')).toEqual(['font_zoom_out']);
    expect(conflicts.get('font_zoom_out')).toEqual(['font_zoom_in']);

    // Unbound actions never conflict with each other
    const unbound = {
      ...DEFAULT_SHORTCUTS,
      nav_back: '',
      nav_forward: '',
    };
    expect(findAppConflicts(unbound).size).toBe(0);

    // Reserved terminal/browser soft warnings
    expect(getReservedShortcutWarning('Ctrl+B')?.severity).toBe('info');
    expect(getReservedShortcutWarning('Ctrl+P')?.severity).toBe('info');
    expect(getReservedShortcutWarning('Ctrl+C')?.severity).toBe('warning');
    expect(getReservedShortcutWarning('Ctrl+W')?.severity).toBe('warning');
    expect(getReservedShortcutWarning('Alt+ArrowLeft')).toBeNull();
    expect(getReservedShortcutWarning('')).toBeNull();
  });

  it('deduplicates shortcut dispatch between TerminalPane and window listener and ignores editable inputs', () => {
    const onToggleSidebar = vi.fn();
    const onBack = vi.fn();
    const handlers = {
      toggle_sidebar: onToggleSidebar,
      nav_back: onBack,
    };

    // Inside terminal + bubbling to window: fires strictly once
    const evTerm = new KeyboardEvent('keydown', {
      key: 'b',
      code: 'KeyB',
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    });
    evTerm.stopPropagation = () => {};
    expect(handleTerminalShortcut(evTerm, DEFAULT_SHORTCUTS, handlers)).toBe(true);
    expect(handleGlobalShortcut(evTerm, DEFAULT_SHORTCUTS, handlers)).toBeNull();
    expect(onToggleSidebar).toHaveBeenCalledTimes(1);
    expect(evTerm.defaultPrevented).toBe(true);

    // Keyup inside terminal returns true (suppressed from xterm) without invoking handler again
    const evKeyUp = new KeyboardEvent('keyup', {
      key: 'b',
      code: 'KeyB',
      ctrlKey: true,
      bubbles: true,
      cancelable: true,
    });
    expect(handleTerminalShortcut(evKeyUp, DEFAULT_SHORTCUTS, handlers)).toBe(true);
    expect(onToggleSidebar).toHaveBeenCalledTimes(1);

    // Regular form input ignores global navigation shortcut, xterm helper textarea does NOT count as form input
    const inputEl = document.createElement('input');
    const xtermTextarea = document.createElement('textarea');
    xtermTextarea.classList.add('xterm-helper-textarea');
    expect(isEditableFormTarget(inputEl)).toBe(true);
    expect(isEditableFormTarget(xtermTextarea)).toBe(false);

    const evInInput = {
      key: 'ArrowLeft',
      code: 'ArrowLeft',
      ctrlKey: false,
      shiftKey: false,
      altKey: true,
      metaKey: false,
      target: inputEl,
      preventDefault: vi.fn(),
    };
    expect(handleGlobalShortcut(evInInput, DEFAULT_SHORTCUTS, handlers)).toBeNull();
    expect(onBack).not.toHaveBeenCalled();

    const evOutside = {
      key: 'ArrowLeft',
      code: 'ArrowLeft',
      ctrlKey: false,
      shiftKey: false,
      altKey: true,
      metaKey: false,
      target: document.createElement('div'),
      preventDefault: vi.fn(),
    };
    expect(handleGlobalShortcut(evOutside, DEFAULT_SHORTCUTS, handlers)).toBe('nav_back');
    expect(onBack).toHaveBeenCalledTimes(1);
    expect(evOutside.preventDefault).toHaveBeenCalledTimes(1);

    // Held-down key repeat on Ctrl+P prevents browser print & xterm forwarding without flickering toggle
    const onToggleProjectTags = vi.fn();
    const projectHandlers = { toggle_project_tags: onToggleProjectTags };
    const evRepeatTerm = new KeyboardEvent('keydown', {
      key: 'p',
      code: 'KeyP',
      ctrlKey: true,
      repeat: true,
      bubbles: true,
      cancelable: true,
    });
    expect(handleTerminalShortcut(evRepeatTerm, DEFAULT_SHORTCUTS, projectHandlers)).toBe(true);
    expect(evRepeatTerm.defaultPrevented).toBe(true);
    expect(onToggleProjectTags).not.toHaveBeenCalled();

    const evRepeatGlobal = {
      key: 'p',
      code: 'KeyP',
      ctrlKey: true,
      shiftKey: false,
      altKey: false,
      metaKey: false,
      repeat: true,
      target: document.createElement('div'),
      preventDefault: vi.fn(),
    };
    expect(handleGlobalShortcut(evRepeatGlobal, DEFAULT_SHORTCUTS, projectHandlers)).toBeNull();
    expect(evRepeatGlobal.preventDefault).toHaveBeenCalledTimes(1);
    expect(onToggleProjectTags).not.toHaveBeenCalled();

    const evFreshCtrlP = {
      key: 'p',
      code: 'KeyP',
      ctrlKey: true,
      shiftKey: false,
      altKey: false,
      metaKey: false,
      repeat: false,
      target: document.createElement('div'),
      preventDefault: vi.fn(),
    };
    expect(handleGlobalShortcut(evFreshCtrlP, DEFAULT_SHORTCUTS, projectHandlers)).toBe(
      'toggle_project_tags',
    );
    expect(evFreshCtrlP.preventDefault).toHaveBeenCalledTimes(1);
    expect(onToggleProjectTags).toHaveBeenCalledTimes(1);
  });
});
