/**
 * R3-M-12: the keys a phone's soft keyboard does not have, but an Agent's prompts need
 * (approve / pick with ↑ ↓ Enter, back out with Esc, complete with Tab, interrupt with Ctrl+C).
 * TerminalPane sends them on the same path as typed input.
 */

export type KeyBarKey = 'esc' | 'tab' | 'up' | 'down' | 'ctrl-c' | 'enter';

export interface KeyBarButton {
  id: KeyBarKey;
  label: string;
  /** What a screen reader / tooltip says. */
  title: string;
}

export const KEY_BAR_BUTTONS: readonly KeyBarButton[] = [
  { id: 'esc', label: 'Esc', title: '发送 Esc' },
  { id: 'tab', label: 'Tab', title: '发送 Tab' },
  { id: 'up', label: '↑', title: '发送 ↑（上方向键）' },
  { id: 'down', label: '↓', title: '发送 ↓（下方向键）' },
  { id: 'ctrl-c', label: '^C', title: '发送 Ctrl+C（中断）' },
  { id: 'enter', label: '⏎', title: '发送 Enter' },
];

/**
 * The bytes xterm.js itself would send for the key. The arrows follow the application cursor
 * keys mode (DECCKM) the program in the pane switched on, as a real arrow key does.
 */
export function keyBarSequence(id: KeyBarKey, applicationCursorKeys = false): string {
  switch (id) {
    case 'esc':
      return '\x1b';
    case 'tab':
      return '\t';
    case 'up':
      return applicationCursorKeys ? '\x1bOA' : '\x1b[A';
    case 'down':
      return applicationCursorKeys ? '\x1bOB' : '\x1b[B';
    case 'ctrl-c':
      return '\x03';
    case 'enter':
      return '\r';
  }
}
