import type { ITheme } from '@xterm/xterm';
import type { TerminalThemeMode } from '../types';

export const TERMINAL_FONT_FAMILY =
  "'Cascadia Mono', 'Cascadia Code', 'Consolas', 'JetBrains Mono', 'Fira Code', 'Sarasa Mono SC', 'Microsoft YaHei', ui-monospace, SFMono-Regular, Menlo, monospace";

/**
 * Warm almond-cream eye-care theme matching the user's Windows Terminal + tmux palette:
 * - Background #FAF9DE (warm almond paper)
 * - Selection #BFD7EA (soft sky blue, synced with ccpick)
 * - Material 800 high-contrast ANSI accents (tmux status bar green #2E7D32)
 */
export const ALMOND_TERMINAL_THEME: ITheme = {
  background: '#faf9de',
  foreground: '#1e1e1e',
  cursor: '#1e1e1e',
  cursorAccent: '#faf9de',
  selectionBackground: '#bfd7ea',
  selectionInactiveBackground: '#d5e5f2',
  black: '#1e1e1e',
  red: '#c62828',
  green: '#2e7d32',
  yellow: '#a65e00',
  blue: '#1565c0',
  magenta: '#7b1fa2',
  cyan: '#00838f',
  white: '#e6e4ce',
  brightBlack: '#666b73',
  brightRed: '#d32f2f',
  brightGreen: '#388e3c',
  brightYellow: '#b86e00',
  brightBlue: '#1976d2',
  brightMagenta: '#8e24aa',
  brightCyan: '#0097a7',
  brightWhite: '#ffffff',
};

export const DARK_TERMINAL_THEME: ITheme = {
  background: '#121316',
  foreground: '#eceef2',
  cursor: '#6e8efb',
  cursorAccent: '#121316',
  selectionBackground: 'rgba(110, 142, 251, 0.3)',
  black: '#3a3f4b',
  red: '#f06565',
  green: '#34d399',
  yellow: '#f5b841',
  blue: '#6e8efb',
  magenta: '#c084fc',
  cyan: '#38bdf8',
  white: '#cbd1dc',
  brightBlack: '#666d7e',
  brightRed: '#ff8787',
  brightGreen: '#6ee7b7',
  brightYellow: '#fcd34d',
  brightBlue: '#93afff',
  brightMagenta: '#d8b4fe',
  brightCyan: '#7dd3fc',
  brightWhite: '#f8fafc',
};

export const LIGHT_TERMINAL_THEME: ITheme = {
  background: '#fafaf9',
  foreground: '#18191d',
  cursor: '#4361ee',
  cursorAccent: '#fafaf9',
  selectionBackground: 'rgba(67, 97, 238, 0.2)',
  black: '#252830',
  red: '#dc2626',
  green: '#059669',
  yellow: '#b45309',
  blue: '#4361ee',
  magenta: '#7c3aed',
  cyan: '#0284c7',
  white: '#6b7280',
  brightBlack: '#525763',
  brightRed: '#ef4444',
  brightGreen: '#10b981',
  brightYellow: '#d97706',
  brightBlue: '#5b76f7',
  brightMagenta: '#8b5cf6',
  brightCyan: '#0ea5e9',
  brightWhite: '#9ca3af',
};

export function resolveTerminalTheme(
  terminalTheme: TerminalThemeMode | string | undefined,
  uiTheme: 'light' | 'dark' | undefined,
): ITheme {
  switch (terminalTheme) {
    case 'dark':
      return DARK_TERMINAL_THEME;
    case 'light':
      return LIGHT_TERMINAL_THEME;
    case 'follow':
      return uiTheme === 'light' ? LIGHT_TERMINAL_THEME : DARK_TERMINAL_THEME;
    case 'almond':
    default:
      return ALMOND_TERMINAL_THEME;
  }
}
