import { describe, expect, it } from 'vitest';
import type { TreeNode } from '../types';
import { areSiblings, mergeRootsByOrder, rowDropZone } from './siblingOrder';

const n = (node_key: string, extra: Partial<TreeNode> = {}) => ({ node_key, ...extra }) as TreeNode;

describe('siblingOrder', () => {
  it('siblings share a parent, or are both top-level', () => {
    expect(areSiblings(n('a'), n('b', { parent_node_key: '' }))).toBe(true);
    expect(areSiblings(n('a', { parent_node_key: 'p' }), n('b', { parent_node_key: 'p' }))).toBe(true);
    expect(areSiblings(n('a', { parent_node_key: 'p' }), n('b'))).toBe(false);
    expect(areSiblings(n('a'), n('a'))).toBe(false);
  });

  it('splits a row into insert edges and a relation middle, or gives it to the only drop it takes', () => {
    const zones = (reorder: boolean, relate: boolean) =>
      [0, 0.2, 0.45, 0.55, 0.8, 1].map((r) => rowDropZone(r, reorder, relate));
    expect(zones(true, true)).toEqual(['before', 'before', 'on', 'on', 'after', 'after']);
    expect(zones(true, false)).toEqual(['before', 'before', 'before', 'after', 'after', 'after']);
    expect(zones(false, true)).toEqual(Array(6).fill('on'));
    expect(zones(false, false)).toEqual(Array(6).fill(''));
  });

  it('merges exited trees into the place the server gives them', () => {
    const keys = (list: TreeNode[]) => list.map((x) => x.node_key).join(' ');
    const active = [n('a', { order_index: 1 }), n('c', { order_index: 5 })];
    expect(keys(mergeRootsByOrder(active, [n('b', { order_index: 3 })]))).toBe('a b c');
    expect(mergeRootsByOrder(active, [])).toBe(active);
    expect(keys(active)).toBe('a c');
    expect(keys(mergeRootsByOrder([n('a'), n('c')], [n('b')]))).toBe('a c b');
  });
});
