/**
 * Plain-textarea Markdown editing helpers for notes (no editor dependency). Each helper
 * returns the replacement to apply (`start`..`end` replaced by `text`) and the selection
 * afterwards, or null when the key should keep its default behaviour. Applying the edit
 * through `insertText` keeps the browser's undo stack.
 */

export interface TextEdit {
  start: number;
  end: number;
  text: string;
  selStart: number;
  selEnd: number;
}

const INDENT = '  ';
const LIST_PREFIX_RE = /^(\s*)(?:([-*+])|(\d{1,9})([.)]))(\s+)(\[[ xX]\]\s+)?/;
const QUOTE_PREFIX_RE = /^(\s*(?:>\s?)+)/;

function lineStartAt(value: string, pos: number): number {
  return value.lastIndexOf('\n', pos - 1) + 1;
}

function lineEndAt(value: string, pos: number): number {
  const nl = value.indexOf('\n', pos);
  return nl === -1 ? value.length : nl;
}

/**
 * Tab / Shift+Tab. Without a multi-line selection Tab inserts two spaces at the caret;
 * otherwise every selected line is indented (or outdented) by two spaces.
 */
export function indentEdit(value: string, selStart: number, selEnd: number, outdent: boolean): TextEdit {
  const multiLine = value.slice(selStart, selEnd).includes('\n');
  if (!outdent && !multiLine) {
    return {
      start: selStart,
      end: selEnd,
      text: INDENT,
      selStart: selStart + INDENT.length,
      selEnd: selStart + INDENT.length,
    };
  }
  const start = lineStartAt(value, selStart);
  // A selection ending right after a newline does not include the next line.
  const lastPos = selEnd > selStart && value[selEnd - 1] === '\n' ? selEnd - 1 : selEnd;
  const end = lineEndAt(value, lastPos);
  const lines = value.slice(start, end).split('\n');
  let firstDelta = 0;
  let totalDelta = 0;
  const out = lines.map((line, i) => {
    if (outdent) {
      const remove = line.startsWith(INDENT) ? 2 : line.startsWith(' ') || line.startsWith('\t') ? 1 : 0;
      if (i === 0) firstDelta = -remove;
      totalDelta -= remove;
      return line.slice(remove);
    }
    if (i === 0) firstDelta = INDENT.length;
    totalDelta += INDENT.length;
    return INDENT + line;
  });
  const text = out.join('\n');
  // A selection starting at the line start keeps covering the whole (re-indented) line.
  const newSelStart = selStart === start ? start : Math.max(start, selStart + firstDelta);
  const newSelEnd = multiLine ? selEnd + totalDelta : Math.max(start, selEnd + firstDelta);
  return { start, end, text, selStart: newSelStart, selEnd: Math.max(newSelStart, newSelEnd) };
}

/**
 * Enter inside a list item or a blockquote continues it (`- `, `3. ` → `4. `, `- [x] ` →
 * `- [ ] `, `> `). Enter on an empty item ends the list (removes the marker). Returns
 * null when the caret is not in such a line or a range is selected.
 */
export function continueListEdit(value: string, selStart: number, selEnd: number): TextEdit | null {
  if (selStart !== selEnd) return null;
  const start = lineStartAt(value, selStart);
  const end = lineEndAt(value, selStart);
  const line = value.slice(start, end);
  const beforeCaret = value.slice(start, selStart);

  const list = LIST_PREFIX_RE.exec(line);
  if (list && beforeCaret.length >= list[0].length) {
    const [prefix, indent, bullet, num, delim, gap, task] = list;
    if (line.slice(prefix.length).trim() === '') {
      // Empty item: end the list.
      return { start, end, text: '', selStart: start, selEnd: start };
    }
    const marker = bullet ?? `${Number(num) + 1}${delim}`;
    const insert = `\n${indent}${marker}${gap}${task ? '[ ] ' : ''}`;
    return {
      start: selStart,
      end: selStart,
      text: insert,
      selStart: selStart + insert.length,
      selEnd: selStart + insert.length,
    };
  }

  const quote = QUOTE_PREFIX_RE.exec(line);
  if (quote && beforeCaret.length >= quote[0].length) {
    if (line.slice(quote[0].length).trim() === '') {
      return { start, end, text: '', selStart: start, selEnd: start };
    }
    const insert = `\n${quote[1]}`;
    return {
      start: selStart,
      end: selStart,
      text: insert,
      selStart: selStart + insert.length,
      selEnd: selStart + insert.length,
    };
  }
  return null;
}

/**
 * Applies an edit to a textarea: through `insertText` (undoable) when the browser supports
 * it, else `setRangeText`. Returns the textarea's new value.
 */
export function applyTextEdit(ta: HTMLTextAreaElement, edit: TextEdit): string {
  ta.focus();
  // Nothing to replace (Shift+Tab on an empty line): `delete` on a collapsed caret would act
  // as Backspace and join the line with the one above.
  if (edit.start === edit.end && edit.text === '') return ta.value;
  ta.setSelectionRange(edit.start, edit.end);
  let inserted = false;
  try {
    if (typeof document !== 'undefined' && typeof document.execCommand === 'function') {
      inserted = edit.text === ''
        ? document.execCommand('delete', false)
        : document.execCommand('insertText', false, edit.text);
    }
  } catch {
    inserted = false;
  }
  if (!inserted || ta.value.slice(edit.start, edit.start + edit.text.length) !== edit.text) {
    if (!inserted) ta.setRangeText(edit.text, edit.start, edit.end, 'end');
  }
  ta.setSelectionRange(edit.selStart, edit.selEnd);
  return ta.value;
}
