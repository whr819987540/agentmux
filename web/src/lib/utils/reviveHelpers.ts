import type { Preferences, Profile, ReviveRequest, TreeNode } from '../types';

export type ReviveAgentType = 'agy' | 'claude' | 'codex';

export interface ReviveInitialSelection {
  agentType: ReviveAgentType;
  profileId: string;
  matchedFromDisk: boolean;
  defaultCommand: string;
}

export interface ReviveFormValues {
  node: TreeNode;
  agentType: ReviveAgentType;
  profileId: string;
  launchMode: 'direct' | 'shell';
  command: string;
  name?: string;
  workspaceId?: string;
}

const SAFE_SHELL_ARG_RE = /^[A-Za-z0-9._:/@-]+$/;
// AgentsView stores Codex revert pages as <thread_uuid>_<rollout_uuid>; `codex resume` takes <thread_uuid>.
const CODEX_REVERT_PAGE_ID_RE =
  /^([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export function shellQuoteArg(value: string): string {
  if (!value) return "''";
  if (SAFE_SHELL_ARG_RE.test(value)) {
    return value;
  }
  return `'${value.replace(/'/g, "'\"'\"'")}'`;
}

export function normalizeReviveCid(agentType: string, rawCidOrAvId: string): string {
  let cid = (rawCidOrAvId ?? '').trim();
  if (cid.startsWith('av:')) {
    cid = cid.slice(3).trim();
  }
  if (agentType === 'claude') {
    if (cid.startsWith('claude-code:')) {
      cid = cid.slice('claude-code:'.length).trim();
    }
    return cid;
  }
  if (agentType === 'codex') {
    if (cid.startsWith('codex:')) {
      cid = cid.slice('codex:'.length).trim();
    }
    const revertMatch = CODEX_REVERT_PAGE_ID_RE.exec(cid);
    return revertMatch ? revertMatch[1] : cid;
  }
  if (cid.startsWith('antigravity-cli:')) {
    cid = cid.slice('antigravity-cli:'.length).trim();
  }
  return cid;
}

export function extractNodeReviveCid(
  node: Pick<TreeNode, 'raw_cid' | 'av_session_id'>,
  agentType: string,
): string {
  const fromRaw = normalizeReviveCid(agentType, node.raw_cid ?? '');
  if (fromRaw) return fromRaw;
  return normalizeReviveCid(agentType, node.av_session_id ?? '');
}

export function buildDefaultReviveCommand(
  agentType: string,
  profileId: string,
  rawCid: string,
): string {
  const cid = normalizeReviveCid(agentType, rawCid);
  if (!cid) return '';
  if (agentType === 'codex') {
    return `codex resume ${shellQuoteArg(cid)}`;
  }
  const bin = agentType === 'claude' ? 'claude' : (profileId ?? '').trim() || 'agy';
  return `${bin} --resume ${shellQuoteArg(cid)}`;
}

export function buildReviveProfileOptions(
  node: Pick<TreeNode, 'agent_type' | 'profile_id' | 'profile_color' | 'profile_detected'>,
  agyProfiles: Profile[],
): Profile[] {
  const options: Profile[] = [];
  const seen = new Set<string>();

  for (const prof of agyProfiles) {
    if (!prof.id || prof.id === 'claude' || prof.id === 'codex' || seen.has(prof.id)) continue;
    seen.add(prof.id);
    options.push({
      ...prof,
      agent_type: 'agy',
    });
  }

  if (options.length === 0) {
    seen.add('agy');
    options.push({
      id: 'agy',
      label: 'agy',
      color: '#1565C0',
      agent_type: 'agy',
    });
  }

  const nodeProfId = (node.profile_id ?? '').trim();
  if (
    node.agent_type !== 'claude' &&
    node.agent_type !== 'codex' &&
    nodeProfId &&
    nodeProfId !== 'claude' &&
    nodeProfId !== 'codex' &&
    !seen.has(nodeProfId)
  ) {
    seen.add(nodeProfId);
    options.push({
      id: nodeProfId,
      label: nodeProfId,
      color: node.profile_color || '#748094',
      agent_type: 'agy',
    });
  }

  options.push({
    id: 'claude',
    label: 'claude',
    color: '#D97706',
    agent_type: 'claude',
  });

  options.push({
    id: 'codex',
    label: 'codex',
    color: '#10B981',
    agent_type: 'codex',
  });

  return options;
}

export function resolveInitialReviveSelection(
  node: Pick<
    TreeNode,
    'agent_type' | 'profile_id' | 'profile_detected' | 'raw_cid' | 'av_session_id'
  >,
  prefs: Pick<Preferences, 'default_profile'>,
  agyProfiles: Profile[],
): ReviveInitialSelection {
  if (node.agent_type === 'claude') {
    const cid = extractNodeReviveCid(node, 'claude');
    return {
      agentType: 'claude',
      profileId: 'claude',
      matchedFromDisk: Boolean(node.profile_detected),
      defaultCommand: buildDefaultReviveCommand('claude', 'claude', cid),
    };
  }

  if (node.agent_type === 'codex') {
    const cid = extractNodeReviveCid(node, 'codex');
    return {
      agentType: 'codex',
      profileId: 'codex',
      matchedFromDisk: Boolean(node.profile_detected),
      defaultCommand: buildDefaultReviveCommand('codex', 'codex', cid),
    };
  }

  const validAgyIds = new Set(
    agyProfiles.filter((p) => p.id && p.id !== 'claude' && p.id !== 'codex').map((p) => p.id),
  );
  const isKnownAgy = (id?: string): id is string => {
    const trimmed = (id ?? '').trim();
    if (!trimmed || trimmed === 'claude' || trimmed === 'codex') return false;
    return validAgyIds.size === 0 || validAgyIds.has(trimmed);
  };

  const nodeProfId = (node.profile_id ?? '').trim();
  let profileId = '';
  let matchedFromDisk = false;

  if (node.profile_detected === true && nodeProfId && nodeProfId !== 'claude' && nodeProfId !== 'codex') {
    profileId = nodeProfId;
    matchedFromDisk = true;
  } else if (node.profile_detected === false) {
    if (isKnownAgy(prefs.default_profile)) {
      profileId = prefs.default_profile.trim();
    } else if (isKnownAgy(nodeProfId)) {
      profileId = nodeProfId;
    } else {
      profileId = agyProfiles[0]?.id || 'agy';
    }
  } else {
    // Legacy server or test fixture without profile_detected field
    if (isKnownAgy(nodeProfId)) {
      profileId = nodeProfId;
    } else if (isKnownAgy(prefs.default_profile)) {
      profileId = prefs.default_profile.trim();
    } else {
      profileId = agyProfiles[0]?.id || 'agy';
    }
  }

  const cid = extractNodeReviveCid(node, 'agy');
  return {
    agentType: 'agy',
    profileId,
    matchedFromDisk,
    defaultCommand: buildDefaultReviveCommand('agy', profileId, cid),
  };
}

export function buildRevivePayload(values: ReviveFormValues): ReviveRequest {
  const rawCid = extractNodeReviveCid(values.node, values.agentType);
  const defaultCmd = buildDefaultReviveCommand(values.agentType, values.profileId, rawCid);
  const trimmedCmd = values.command.trim();
  const isCustomCommand = trimmedCmd !== '' && trimmedCmd !== defaultCmd;

  const req: ReviveRequest = {
    av_session_id: values.node.av_session_id || '',
    raw_cid: rawCid,
    agent_type: values.agentType,
    profile_id: values.profileId,
    launch_mode: values.launchMode,
    cwd: values.node.cwd || '',
    project: values.node.project || '',
  };

  if (isCustomCommand) {
    req.command = trimmedCmd;
  }

  const trimmedName = (values.name ?? '').trim();
  if (trimmedName) {
    req.name = trimmedName;
  }

  const trimmedWs = (values.workspaceId ?? '').trim();
  if (trimmedWs) {
    req.workspace_id = trimmedWs;
  }

  return req;
}
