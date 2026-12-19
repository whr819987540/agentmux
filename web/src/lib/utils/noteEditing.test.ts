import { describe, expect, it } from 'vitest';
import { continueListEdit, indentEdit, type TextEdit } from './noteEditing';

function apply(value: string, edit: TextEdit | null): { value: string; sel: [number, number] } | null {
  if (!edit) return null;
  return {
    value: value.slice(0, edit.start) + edit.text + value.slice(edit.end),
    sel: [edit.selStart, edit.selEnd],
  };
}

/** `|` marks the caret (or `«` `»` a selection) in test strings. */
function parse(marked: string): { value: string; s: number; e: number } {
  if (marked.includes('«')) {
    const s = marked.indexOf('«');
    const e = marked.indexOf('»') - 1;
    return { value: marked.replace('«', '').replace('»', ''), s, e };
  }
  const s = marked.indexOf('|');
  return { value: marked.replace('|', ''), s, e: s };
}

function show(r: { value: string; sel: [number, number] } | null): string | null {
  if (!r) return null;
  const [s, e] = r.sel;
  if (s === e) return r.value.slice(0, s) + '|' + r.value.slice(s);
  return r.value.slice(0, s) + '«' + r.value.slice(s, e) + '»' + r.value.slice(e);
}

function enter(marked: string): string | null {
  const { value, s, e } = parse(marked);
  return show(apply(value, continueListEdit(value, s, e)));
}

function tab(marked: string, outdent = false): string | null {
  const { value, s, e } = parse(marked);
  return show(apply(value, indentEdit(value, s, e, outdent)));
}

describe('continueListEdit', () => {
  it('continues bullets, numbers, tasks and quotes', () => {
    expect(enter('- a|')).toBe('- a\n- |');
    expect(enter('  * nested|')).toBe('  * nested\n  * |');
    expect(enter('9. nine|')).toBe('9. nine\n10. |');
    expect(enter('1) one|')).toBe('1) one\n2) |');
    expect(enter('- [x] done|')).toBe('- [x] done\n- [ ] |');
    expect(enter('> quote|')).toBe('> quote\n> |');
  });

  it('splits an item at the caret', () => {
    expect(enter('- ab|cd')).toBe('- ab\n- |cd');
  });

  it('ends the list on an empty item', () => {
    expect(enter('- a\n- |')).toBe('- a\n|');
    expect(enter('- [ ] |')).toBe('|');
    expect(enter('> |')).toBe('|');
  });

  it('keeps the default outside lists, inside the marker, and with a selection', () => {
    expect(enter('plain|')).toBeNull();
    expect(enter('-| a')).toBeNull();
    expect(enter('- «a»b')).toBeNull();
  });
});

describe('indentEdit', () => {
  it('inserts two spaces at the caret', () => {
    expect(tab('ab|c')).toBe('ab  |c');
  });

  it('indents and outdents every selected line', () => {
    expect(tab('«- a\n- b»')).toBe('«  - a\n  - b»');
    expect(tab('«  - a\n  - b»', true)).toBe('«- a\n- b»');
    expect(tab('  - a|', true)).toBe('- a|');
    expect(tab('x\n«- a\n»y')).toBe('x\n«  - a\n»y');
    expect(tab('- a«b\n- c»d')).toBe('  - a«b\n  - c»d');
  });
});
