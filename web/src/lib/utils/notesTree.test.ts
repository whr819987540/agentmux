import { describe, expect, it } from 'vitest';
import type { NoteMeta, TreeNode, TreeResponse } from '../types';
import {
  anchorFromNode,
  canAnchorToNode,
  noteDisplayTitle,
  noteExportFileName,
  notesMatchQuery,
  resolveNoteAnchors,
} from './notesTree';

function node(partial: Partial<TreeNode> & { node_key: string }): TreeNode {
  return {
    kind: 'live',
    agent_type: 'claude',
    profile_id: 'claude',
    profile_color: '',
    title: partial.node_key,
    project: '',
    project_color: '',
    cwd: '',
    state: 'idle',
    unread_done: false,
    children: [],
    ...partial,
  };
}

function note(id: string, anchor: NoteMeta['anchor'], created = '2026-01-01T00:00:00.000Z'): NoteMeta {
  return { id, title: id, anchor, revision: 1, size: 0, created_at: created, updated_at: created };
}

function tree(roots: TreeNode[], collapsed: TreeNode[] = []): TreeResponse {
  return { roots, collapsed, unread_count: 0, projects: [], synced_at: '' };
}

describe('resolveNoteAnchors', () => {
  const child = node({
    node_key: 'av:claude:child',
    av_session_id: 'claude:child',
    tmux_session_id: '$2',
    tmux_created_at: 200,
  });
  const fresh = node({ node_key: 'tmux:$3:300', tmux_session_id: '$3', tmux_created_at: 300 });
  const ghost = node({
    node_key: 'av:claude:root',
    kind: 'ghost',
    state: 'ghost',
    av_session_id: 'claude:root',
    children: [child, fresh],
  });
  const hidden = node({ node_key: 'av:claude:hidden', av_session_id: 'claude:hidden', tmux_session_id: '$9', tmux_created_at: 900 });
  const t = tree([ghost], [hidden]);

  it('attaches by AV ID, by tmux identity, and to ghost nodes', () => {
    const r = resolveNoteAnchors(t, [
      note('n1', { av_session_id: 'claude:child' }),
      note('n2', { tmux_session_id: '$3', tmux_created_at: 300 }),
      note('n3', { av_session_id: 'claude:root' }),
    ]);
    expect(r.byParentKey.get('av:claude:child')?.map((n) => n.id)).toEqual(['n1']);
    expect(r.byParentKey.get('tmux:$3:300')?.map((n) => n.id)).toEqual(['n2']);
    expect(r.byParentKey.get('av:claude:root')?.map((n) => n.id)).toEqual(['n3']);
    expect(r.orphans).toEqual([]);
  });

  it('keeps a tmux-anchored note attached after the node key upgrades to av:', () => {
    const r = resolveNoteAnchors(t, [note('n', { tmux_session_id: '$2', tmux_created_at: 200 })]);
    expect(r.byParentKey.get('av:claude:child')?.map((n) => n.id)).toEqual(['n']);
  });

  it('falls back to the tmux identity when the AV node is missing', () => {
    const r = resolveNoteAnchors(t, [
      note('n', { av_session_id: 'claude:unknown', tmux_session_id: '$3', tmux_created_at: 300 }),
    ]);
    expect(r.byParentKey.get('tmux:$3:300')?.map((n) => n.id)).toEqual(['n']);
  });

  it('does not match another tmux generation', () => {
    const r = resolveNoteAnchors(t, [note('n', { tmux_session_id: '$3', tmux_created_at: 1 })]);
    expect(r.byParentKey.size).toBe(0);
    expect(r.orphans).toEqual([{ note: expect.objectContaining({ id: 'n' }), reason: 'exited' }]);
  });

  it('reports collapsed and exited orphans', () => {
    const r = resolveNoteAnchors(t, [
      note('a', { av_session_id: 'claude:hidden' }),
      note('b', { tmux_session_id: '$9', tmux_created_at: 900 }),
      note('c', { av_session_id: 'claude:gone' }),
    ]);
    expect(r.orphans.map((o) => [o.note.id, o.reason])).toEqual([
      ['a', 'collapsed'],
      ['b', 'collapsed'],
      ['c', 'exited'],
    ]);
  });

  it('prefers the primary av: node over duplicates and sorts by creation', () => {
    const dup = node({ node_key: 'tmux:$5:5', av_session_id: 'claude:x', tmux_session_id: '$5', tmux_created_at: 5 });
    const primary = node({ node_key: 'av:claude:x', av_session_id: 'claude:x', tmux_session_id: '$4', tmux_created_at: 4 });
    const r = resolveNoteAnchors(tree([dup, primary]), [
      note('late', { av_session_id: 'claude:x' }, '2026-02-01T00:00:00.000Z'),
      note('early', { av_session_id: 'claude:x' }, '2026-01-01T00:00:00.000Z'),
    ]);
    expect(r.byParentKey.get('av:claude:x')?.map((n) => n.id)).toEqual(['early', 'late']);
  });

  it('handles an empty tree and no notes', () => {
    expect(resolveNoteAnchors(null, []).orphans).toEqual([]);
    expect(resolveNoteAnchors(null, [note('n', { av_session_id: 'a' })]).orphans).toHaveLength(1);
  });
});

describe('note helpers', () => {
  it('builds anchors from live and ghost nodes', () => {
    expect(
      anchorFromNode(node({ node_key: 'av:a', av_session_id: 'a', tmux_session_id: '$1', tmux_created_at: 10, title: 'T' })),
    ).toEqual({ title: 'T', av_session_id: 'a', tmux_session_id: '$1', tmux_created_at: 10 });
    expect(
      anchorFromNode(node({ node_key: 'av:g', kind: 'ghost', av_session_id: 'g', tmux_session_id: '$1', title: 'G' })),
    ).toEqual({ title: 'G', av_session_id: 'g' });
    expect(canAnchorToNode(node({ node_key: 'x', kind: 'ghost' }))).toBe(false);
    expect(canAnchorToNode(node({ node_key: 'tmux:$1:1', tmux_session_id: '$1' }))).toBe(true);
  });

  it('derives display titles and export names', () => {
    expect(noteDisplayTitle({ title: '  x ' })).toBe('x');
    expect(noteDisplayTitle({ title: '' }, '\n# 任务计划\nbody')).toBe('任务计划');
    expect(noteDisplayTitle({ title: '' }, '')).toBe('未命名笔记');
    expect(noteExportFileName('a/b: c?')).toBe('a b c.md');
    expect(noteExportFileName('')).toBe('未命名笔记.md');
  });

  it('matches note titles against query tokens', () => {
    const notes = [note('设计 Review', { av_session_id: 'a' })];
    expect(notesMatchQuery(notes, ['设计', 'review'])).toBe(true);
    expect(notesMatchQuery(notes, ['other'])).toBe(false);
    expect(notesMatchQuery(undefined, ['x'])).toBe(false);
  });
});
