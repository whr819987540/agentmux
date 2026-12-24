import type { NoteAnchor, NoteMeta, OrphanNote, TreeNode, TreeResponse } from '../types';

/**
 * Markdown notes hang under session tree nodes, but the tree from the server never
 * contains them: the web UI merges them in here.
 *
 * A note's anchor holds the session's AgentsView ID and / or its tmux identity (node keys
 * change from `tmux:<sid>:<created>` to `av:<id>` once AgentsView knows the session). A
 * note whose session is not in the tree (exited and pruned, or collapsed) is an orphan:
 * the sidebar lists it separately.
 */

export interface ResolvedNotes {
  /** Parent node key -> its notes, oldest first. */
  byParentKey: Map<string, NoteMeta[]>;
  orphans: OrphanNote[];
}

function walk(nodes: TreeNode[] | undefined, visit: (n: TreeNode) => void): void {
  if (!nodes) return;
  for (const n of nodes) {
    visit(n);
    walk(n.children, visit);
  }
}

function tmuxKey(sid: string, created: number): string {
  return `${sid}\u0000${created}`;
}

function compareNotes(a: NoteMeta, b: NoteMeta): number {
  if (a.created_at !== b.created_at) return a.created_at < b.created_at ? -1 : 1;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** Finds, for every note, the tree node it hangs under. */
export function resolveNoteAnchors(tree: TreeResponse | null | undefined, notes: NoteMeta[]): ResolvedNotes {
  const byParentKey = new Map<string, NoteMeta[]>();
  const orphans: OrphanNote[] = [];
  if (!notes || notes.length === 0) return { byParentKey, orphans };

  const primaryByAV = new Map<string, TreeNode>();
  const anyByAV = new Map<string, TreeNode>();
  const byTmux = new Map<string, TreeNode>();
  const byTmuxID = new Map<string, TreeNode>();
  walk(tree?.roots, (n) => {
    const av = n.av_session_id ?? '';
    if (av) {
      if (n.node_key === `av:${av}`) primaryByAV.set(av, n);
      if (!anyByAV.has(av)) anyByAV.set(av, n);
    }
    if (n.kind === 'live' && n.tmux_session_id) {
      byTmux.set(tmuxKey(n.tmux_session_id, n.tmux_created_at ?? 0), n);
      if (!byTmuxID.has(n.tmux_session_id)) byTmuxID.set(n.tmux_session_id, n);
    }
  });

  const collapsedAV = new Set<string>();
  const collapsedTmux = new Set<string>();
  for (const c of tree?.collapsed ?? []) {
    if (c.av_session_id) collapsedAV.add(c.av_session_id);
    if (c.tmux_session_id) {
      collapsedTmux.add(tmuxKey(c.tmux_session_id, c.tmux_created_at ?? 0));
      collapsedTmux.add(tmuxKey(c.tmux_session_id, 0));
    }
  }

  for (const note of [...notes].sort(compareNotes)) {
    const a: NoteAnchor = note.anchor ?? {};
    const av = (a.av_session_id ?? '').trim();
    const sid = (a.tmux_session_id ?? '').trim();
    const created = a.tmux_created_at ?? 0;
    let parent: TreeNode | undefined;
    if (av) parent = primaryByAV.get(av) ?? anyByAV.get(av);
    if (!parent && sid) {
      parent = created ? byTmux.get(tmuxKey(sid, created)) : byTmuxID.get(sid);
    }
    if (parent) {
      const list = byParentKey.get(parent.node_key);
      if (list) list.push(note);
      else byParentKey.set(parent.node_key, [note]);
      continue;
    }
    const collapsed =
      (av !== '' && collapsedAV.has(av)) || (sid !== '' && collapsedTmux.has(tmuxKey(sid, created)));
    orphans.push({ note, reason: collapsed ? 'collapsed' : 'exited' });
  }
  return { byParentKey, orphans };
}

/** The anchor that attaches a new note to `node`. */
export function anchorFromNode(node: TreeNode): NoteAnchor {
  const anchor: NoteAnchor = { title: node.title || node.tmux_session_name || '' };
  if (node.av_session_id) anchor.av_session_id = node.av_session_id;
  if (node.kind === 'live' && node.tmux_session_id) {
    anchor.tmux_session_id = node.tmux_session_id;
    if (node.tmux_created_at) anchor.tmux_created_at = node.tmux_created_at;
  }
  return anchor;
}

/** Whether a note can be attached to `node` (it names a session). */
export function canAnchorToNode(node: TreeNode | null | undefined): node is TreeNode {
  if (!node) return false;
  return Boolean(node.av_session_id || (node.kind === 'live' && node.tmux_session_id));
}

/** R4F-18: what the draft mark of a note says. */
export const NOTE_DRAFT_HINT = '这篇笔记有未保存的修改，暂存在本浏览器，打开笔记即可恢复';

/** A note's title for display: its title, else its first line, else a placeholder. */
export function noteDisplayTitle(note: Pick<NoteMeta, 'title'>, content = ''): string {
  const t = (note.title ?? '').trim();
  if (t) return t;
  const first = content
    .split('\n')
    .map((l) => l.replace(/^#+\s*/, '').trim())
    .find((l) => l !== '');
  return first ? first.slice(0, 80) : '未命名笔记';
}

/** A file name for exporting a note as Markdown. */
export function noteExportFileName(title: string): string {
  const base = (title || '未命名笔记')
    .replace(/[\\/:*?"<>|\u0000-\u001f]+/g, ' ')
    .replace(/\s+/g, ' ')
    .trim()
    .slice(0, 80);
  return `${base || 'note'}.md`;
}

/** Whether any note title under `nodeKey` matches every token of the query. */
export function notesMatchQuery(notes: NoteMeta[] | undefined, tokens: string[]): boolean {
  if (!notes || notes.length === 0 || tokens.length === 0) return false;
  return notes.some((n) => {
    const t = (n.title || '未命名笔记').toLowerCase();
    return tokens.every((tok) => t.includes(tok));
  });
}
