import { describe, expect, it } from 'vitest';
import {
  ALMOND_TERMINAL_THEME,
  DARK_TERMINAL_THEME,
  LIGHT_TERMINAL_THEME,
  resolveTerminalTheme,
} from './terminalTheme';

describe('resolveTerminalTheme', () => {
  it('defaults to the Windows Terminal almond eye-care palette regardless of UI theme', () => {
    expect(resolveTerminalTheme(undefined, 'dark')).toEqual(ALMOND_TERMINAL_THEME);
    expect(resolveTerminalTheme('almond', 'dark')).toEqual(ALMOND_TERMINAL_THEME);
    expect(resolveTerminalTheme('almond', 'light')).toEqual(ALMOND_TERMINAL_THEME);
    expect(ALMOND_TERMINAL_THEME.background).toBe('#faf9de');
    expect(ALMOND_TERMINAL_THEME.green).toBe('#2e7d32');
    expect(ALMOND_TERMINAL_THEME.selectionBackground).toBe('#bfd7ea');
  });

  it('supports follow, dark, and light overrides', () => {
    expect(resolveTerminalTheme('follow', 'dark')).toEqual(DARK_TERMINAL_THEME);
    expect(resolveTerminalTheme('follow', 'light')).toEqual(LIGHT_TERMINAL_THEME);
    expect(resolveTerminalTheme('dark', 'light')).toEqual(DARK_TERMINAL_THEME);
    expect(resolveTerminalTheme('light', 'dark')).toEqual(LIGHT_TERMINAL_THEME);
  });
});
