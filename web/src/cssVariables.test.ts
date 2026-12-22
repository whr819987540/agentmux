import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

const sources: Record<string, string> = {
  ...import.meta.glob<string>(['./**/*.{svelte,ts}', '!./**/*.test.ts'], {
    query: '?raw',
    import: 'default',
    eager: true,
  }),
  // Read from disk (cwd is web/): vitest replaces imported stylesheets with an empty string.
  './app.css': readFileSync('src/app.css', 'utf8'),
};

describe('CSS variables', () => {
  // An undefined var() makes the whole declaration invalid at run time, with no build or type
  // error: a dialog then loses its background and border (the exited-tree prompt once did).
  it('are defined wherever they are used', () => {
    const defined = new Set<string>();
    for (const text of Object.values(sources)) {
      // `--x: …` (stylesheet or style="…"), `style:--x={…}`, `setProperty('--x', …)`
      for (const m of text.matchAll(/(--[\w-]+)\s*:|style:(--[\w-]+)|setProperty\(\s*['"`](--[\w-]+)/g)) {
        defined.add(m[1] ?? m[2] ?? m[3]);
      }
    }
    expect(defined).toContain('--surface-panel'); // app.css was really read

    const missing: string[] = [];
    for (const [file, text] of Object.entries(sources)) {
      for (const m of text.matchAll(/var\(\s*(--[\w-]+)/g)) {
        if (!defined.has(m[1])) missing.push(`${file}: ${m[1]}`);
      }
    }
    expect([...new Set(missing)]).toEqual([]);
  });
});
