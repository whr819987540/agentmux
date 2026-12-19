import { describe, expect, it } from 'vitest';
import { countTaskItems, findTaskMarkers, setTaskChecked } from './noteTasks';
import { parseTranscriptMarkdown } from './transcriptMarkdown';

function toggle(src: string, index: number, checked: boolean): string | null {
  return setTaskChecked(src, index, checked, countTaskItems(parseTranscriptMarkdown(src)));
}

describe('noteTasks', () => {
  it('numbers task items in source order, matching the renderer', () => {
    const src = [
      '# Plan',
      '',
      '- [ ] first',
      '- [x] second',
      '  - [ ] nested',
      '- plain item',
      '',
      '1. [X] ordered',
      '',
      '> - [ ] quoted',
    ].join('\n');
    const blocks = parseTranscriptMarkdown(src);
    expect(countTaskItems(blocks)).toBe(5);
    const markers = findTaskMarkers(src);
    expect(markers.map((m) => m.checked)).toEqual([false, true, false, true, false]);
    for (const m of markers) expect(src[m.offset]).toMatch(/[ xX]/);

    const list = blocks.find((b) => b.type === 'list');
    expect(list && list.type === 'list' && list.items.map((i) => i.taskIndex)).toEqual([0, 1, undefined]);
  });

  it('toggles exactly the clicked item', () => {
    const src = '- [ ] a\n- [x] b\n  - [ ] c\n';
    expect(toggle(src, 0, true)).toBe('- [x] a\n- [x] b\n  - [ ] c\n');
    expect(toggle(src, 1, false)).toBe('- [ ] a\n- [ ] b\n  - [ ] c\n');
    expect(toggle(src, 2, true)).toBe('- [ ] a\n- [x] b\n  - [x] c\n');
    expect(toggle(src, 3, true)).toBeNull();
  });

  it('skips task-looking lines inside fenced code blocks', () => {
    const src = '```md\n- [ ] not a task\n```\n\n- [ ] real\n\n~~~\n- [x] nope\n~~~\n';
    expect(findTaskMarkers(src)).toHaveLength(1);
    expect(toggle(src, 0, true)).toBe('```md\n- [ ] not a task\n```\n\n- [x] real\n\n~~~\n- [x] nope\n~~~\n');
  });

  it('keeps CRLF sources intact', () => {
    const src = '- [ ] a\r\n- [ ] b\r\n';
    expect(toggle(src, 1, true)).toBe('- [ ] a\r\n- [x] b\r\n');
  });

  it('refuses to toggle when source scan and AST disagree', () => {
    // An indented code block holds a task-looking line the renderer does not treat as a task.
    const src = 'para\n\n    - [ ] code\n\n- [ ] real\n';
    expect(setTaskChecked(src, 0, true, 1)).toBeNull();
  });

  it('ignores brackets without text after them (not tasks for marked)', () => {
    const src = '- [ ]\n- [x] done\n';
    expect(countTaskItems(parseTranscriptMarkdown(src))).toBe(1);
    expect(toggle(src, 0, false)).toBe('- [ ]\n- [ ] done\n');
  });
});
