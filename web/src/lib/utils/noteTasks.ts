import type { MdBlock } from './transcriptMarkdown';

/**
 * Writes a checkbox toggled in a rendered note back to its Markdown source.
 *
 * The renderer numbers task list items in source order (`MdListItem.taskIndex`). Here the
 * source is scanned line by line for task markers (`- [ ] text`, `1. [x] text`, also
 * inside blockquotes), skipping fenced code blocks. The Nth marker is the Nth task item.
 * When the scan and the AST disagree on the number of tasks (an exotic construct such as
 * a task-looking line in an indented code block), toggling is refused instead of
 * flipping the wrong line.
 */

export interface TaskMarker {
  /** Offset of the character between the brackets (' ', 'x' or 'X'). */
  offset: number;
  checked: boolean;
}

const TASK_LINE_RE = /^((?:[ \t]*>[ \t]?)*[ \t]*(?:[*+-]|\d{1,9}[.)])[ \t]+)\[([ xX])\][ \t]+\S/;
const FENCE_RE = /^(?:[ \t]*>[ \t]?)*[ ]{0,3}(`{3,}|~{3,})/;

/** Every task marker of `src` in source order, outside fenced code blocks. */
export function findTaskMarkers(src: string): TaskMarker[] {
  const out: TaskMarker[] = [];
  let pos = 0;
  let fenceChar = '';
  let fenceLen = 0;
  while (pos <= src.length) {
    const nl = src.indexOf('\n', pos);
    const end = nl === -1 ? src.length : nl;
    const line = src.slice(pos, end).replace(/\r$/, '');
    const fence = FENCE_RE.exec(line);
    if (fenceChar) {
      if (fence && fence[1][0] === fenceChar && fence[1].length >= fenceLen) {
        const rest = line.slice(line.indexOf(fence[1]) + fence[1].length);
        if (!rest.trim()) fenceChar = '';
      }
    } else if (fence) {
      fenceChar = fence[1][0];
      fenceLen = fence[1].length;
    } else {
      const m = TASK_LINE_RE.exec(line);
      if (m) {
        out.push({ offset: pos + m[1].length + 1, checked: m[2] !== ' ' });
      }
    }
    if (nl === -1) break;
    pos = nl + 1;
  }
  return out;
}

/** Number of task list items in a parsed document. */
export function countTaskItems(blocks: MdBlock[]): number {
  let n = 0;
  const walk = (list: MdBlock[]) => {
    for (const b of list) {
      if (b.type === 'blockquote') walk(b.blocks);
      else if (b.type === 'list') {
        for (const item of b.items) {
          if (item.task) n++;
          walk(item.blocks);
        }
      }
    }
  };
  walk(blocks);
  return n;
}

/**
 * `src` with task `index` set to `checked`, or null when the source and the rendered
 * document disagree (`astTaskCount` differs from the markers found) or the index is out
 * of range.
 */
export function setTaskChecked(
  src: string,
  index: number,
  checked: boolean,
  astTaskCount: number,
): string | null {
  const markers = findTaskMarkers(src);
  if (markers.length !== astTaskCount) return null;
  const marker = markers[index];
  if (!marker) return null;
  if (marker.checked === checked) return src;
  return src.slice(0, marker.offset) + (checked ? 'x' : ' ') + src.slice(marker.offset + 1);
}
