import type { Preferences, Profile, ReviveRequest, TreeNode } from '../types';

export interface ReviveInitialSelection {
  agentType: 'agy' | 'claude';
  profileId: string;
  matchedFromDisk: boolean;
  defaultCommand: string;
}

export interface ReviveFormValues {
  node: TreeNode;
  agentType: 'agy' | 'claude';
  profileId: string;
  launchMode: 'direct' | 'shell';
  command: string;
  name?: string;
  workspaceId?: string;
}

const SAFE_SHELL_ARG_RE = /^[A-Za-z0-9._:/@-]+$/;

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
    if (!prof.id || prof.id === 'claude' || seen.has(prof.id)) continue;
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
    nodeProfId &&
    nodeProfId !== 'claude' &&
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

  const validAgyIds = new Set(agyProfiles.filter((p) => p.id && p.id !== 'claude').map((p) => p.id));
  const isKnownAgy = (id?: string): id is string => {
    const trimmed = (id ?? '').trim();
    if (!trimmed || trimmed === 'claude') return false;
    return validAgyIds.size === 0 || validAgyIds.has(trimmed);
  };

  const nodeProfId = (node.profile_id ?? '').trim();
  let profileId = '';
  let matchedFromDisk = false;

  if (node.profile_detected === true && nodeProfId && nodeProfId !== 'claude') {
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
