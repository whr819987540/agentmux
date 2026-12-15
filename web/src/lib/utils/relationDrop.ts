import type { TreeNode } from '../types';
import { canReparentNode, collectExcludedReparentSets } from './modalsTreeHelpers';

/**
 * Drag one tree node onto another, then choose how the two should relate.
 * All checks run against the full (unfiltered) tree, since rows rendered under an
 * active filter are copies with pruned children.
 */

export const NODE_DRAG_MIME = 'application/x-agentmux-node';

export type RelationDropActionId =
  | 'source_under_target'
  | 'target_under_source'
  | 'source_beside_target';

export interface RelationDropOption {
  id: RelationDropActionId;
  title: string;
  description: string;
  enabled: boolean;
  reason: string;
  /** Node whose parent changes. */
  childNode: TreeNode;
  /** New parent's AV session ID; '' means detach to the root level. */
  parentAvId: string;
}

export function relationNodeName(node: TreeNode): string {
  return node.title || node.tmux_session_name || node.av_session_id || node.node_key;
}

export function findTreeNodeByKey(roots: TreeNode[], key: string): TreeNode | null {
  if (!key) return null;
  const stack = [...roots];
  while (stack.length > 0) {
    const node = stack.pop() as TreeNode;
    if (node.node_key === key) return node;
    if (node.children?.length) stack.push(...node.children);
  }
  return null;
}

/** A node can be dragged if it can take a parent, or can serve as one. */
export function isRelationDragSource(node: TreeNode | null | undefined): boolean {
  if (!node) return false;
  return canReparentNode(node) || Boolean(node.av_session_id);
}

function quote(name: string): string {
  const trimmed = name.length > 28 ? `${name.slice(0, 27)}…` : name;
  return `「${trimmed}」`;
}

function nonReparentableReason(node: TreeNode): string {
  return `${quote(relationNodeName(node))}是普通终端（非 AGY / Claude / Codex 会话），不能设置父会话`;
}

/** Why `parent` cannot become the parent of `child`, or '' when it can. */
function parentBlockReason(roots: TreeNode[], child: TreeNode, parent: TreeNode): string {
  if (!canReparentNode(child)) return nonReparentableReason(child);
  if (!parent.av_session_id) {
    return `${quote(relationNodeName(parent))}还没有 AgentsView 会话 ID，不能作为父节点`;
  }
  const excluded = collectExcludedReparentSets(roots, child);
  if (excluded.nodeKeys.has(parent.node_key) || excluded.avIds.has(parent.av_session_id)) {
    return `${quote(relationNodeName(parent))}是${quote(relationNodeName(child))}自身或其子孙会话，会形成环`;
  }
  if (child.parent_node_key && child.parent_node_key === parent.node_key) {
    return `${quote(relationNodeName(child))}已经是${quote(relationNodeName(parent))}的子会话`;
  }
  return '';
}

export function computeRelationDropOptions(
  roots: TreeNode[],
  sourceNode: TreeNode,
  targetNode: TreeNode,
): RelationDropOption[] {
  const source = findTreeNodeByKey(roots, sourceNode.node_key) ?? sourceNode;
  const target = findTreeNodeByKey(roots, targetNode.node_key) ?? targetNode;
  const a = quote(relationNodeName(source));
  const b = quote(relationNodeName(target));

  const sameSession =
    source.node_key === target.node_key ||
    (Boolean(source.av_session_id) && source.av_session_id === target.av_session_id);
  const sameReason = sameSession ? '拖拽的是同一个会话' : '';

  const underReason = sameReason || parentBlockReason(roots, source, target);
  const reverseReason = sameReason || parentBlockReason(roots, target, source);

  let besideReason = sameReason;
  let besideParentAv = '';
  let besideDescription = '';
  if (!besideReason) {
    const targetParentKey = target.parent_node_key ?? '';
    if (!targetParentKey) {
      besideDescription = `解除${a}的父子关系，与${b}同为根节点`;
      if (!canReparentNode(source)) {
        besideReason = nonReparentableReason(source);
      } else if (!source.parent_node_key && !source.pending_sync) {
        besideReason = `${a}与${b}已经同为根节点`;
      }
    } else {
      const parent = findTreeNodeByKey(roots, targetParentKey);
      const parentName = parent ? quote(relationNodeName(parent)) : '其父节点';
      besideDescription = `将${a}设为${parentName}的子会话，与${b}同级`;
      if (!parent || !parent.av_session_id) {
        besideReason = `${b}的父节点没有 AgentsView 会话 ID`;
      } else if (source.parent_node_key === targetParentKey) {
        besideReason = `${a}已经与${b}同级`;
      } else {
        besideReason = parentBlockReason(roots, source, parent);
        besideParentAv = parent.av_session_id;
      }
    }
  }

  return [
    {
      id: 'source_under_target',
      title: `设为 ${b} 的子会话`,
      description: `${a}挂到${b}下面`,
      enabled: !underReason,
      reason: underReason,
      childNode: source,
      parentAvId: target.av_session_id ?? '',
    },
    {
      id: 'target_under_source',
      title: `将 ${b} 设为子会话`,
      description: `反过来，把${b}挂到${a}下面`,
      enabled: !reverseReason,
      reason: reverseReason,
      childNode: target,
      parentAvId: source.av_session_id ?? '',
    },
    {
      id: 'source_beside_target',
      title: `移到 ${b} 同级`,
      description: besideDescription || `${a}与${b}同级`,
      enabled: !besideReason,
      reason: besideReason,
      childNode: source,
      parentAvId: besideParentAv,
    },
  ];
}

export function canDropRelation(roots: TreeNode[], source: TreeNode, target: TreeNode): boolean {
  return computeRelationDropOptions(roots, source, target).some((opt) => opt.enabled);
}
