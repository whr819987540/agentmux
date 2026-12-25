export type NodeKind = 'live' | 'ghost';

export type NodeState =
  | 'working'
  | 'waiting_input'
  | 'done'
  | 'idle'
  | 'shell'
  | 'other'
  | 'ghost';

export type AgentTypeFilter = 'all' | 'agy' | 'claude' | 'codex' | 'other';

export interface TreeNode {
  node_key: string;
  kind: NodeKind;
  agent_type: string;
  profile_id: string;
  profile_color: string;
  profile_detected?: boolean;
  title: string;
  project: string;
  project_color: string;
  cwd: string;
  av_session_id?: string;
  raw_cid?: string;
  tmux_session_id?: string;
  tmux_session_name?: string;
  agent_pane_id?: string;
  tmux_created_at?: number;
  tmux_attached?: boolean;
  collapsed?: boolean;
  parent_node_key?: string;
  pending_sync?: boolean;
  pending_status?: 'pending' | 'failed' | '';
  /** Why a failed relation did not sync, and what fixes it. */
  pending_reason?: string;
  /** The directory to add in AgentsView, when its absence is the cause. */
  pending_dir?: string;
  state: NodeState;
  state_detail?: string;
  unread_done: boolean;
  /** Manually highlighted by the user to mark background work when automatic working detection is quiet. */
  highlighted?: boolean;
  started_at?: string;
  ended_at?: string;
  message_count?: number;
  /** The user arranged this node among its siblings by hand. */
  manual_order?: boolean;
  /** Roots only, from 1: place among all top-level trees, exited workspace trees included. */
  order_index?: number;
  children: TreeNode[];
}

export type InactiveWorkspaceTreeStatus = 'pending' | 'retained';

export interface InactiveWorkspaceTree {
  workspace_id: string;
  tree_key: string;
  status: InactiveWorkspaceTreeStatus;
  root: TreeNode;
}

export interface TreeResponse {
  roots: TreeNode[];
  collapsed: TreeNode[];
  unread_count: number;
  projects: string[];
  synced_at: string;
  /** Sessions lost together with the tmux server that can be restored (R2-F-01). */
  recoverable_sessions?: RecoverableSession[];
  /**
   * R3-M-20: whether AgentsView answered while the tree was built (added by a later server
   * version). Only `false` means the parent / child links may be missing; absent = fine.
   */
  agentsview_ok?: boolean;
  /** R3-M-20: why AgentsView could not be reached, when `agentsview_ok` is false. */
  agentsview_error?: string;
  /** True when the server expanded exited historical descendants from AgentsView as ghost nodes. */
  include_exited_children?: boolean;
  /**
   * Pure-ghost session trees belonging to custom workspaces whose live sessions have all
   * exited (either awaiting user confirmation to keep/remove or explicitly retained).
   */
  inactive_workspace_trees?: InactiveWorkspaceTree[];
}

/** How a restore brings a session back: resume the conversation, start the agent bare, or open a shell. */
export type RestoreKind = 'resume' | 'fresh_agent' | 'shell';

/** A session archived by the server that was lost when the whole tmux server went away. */
export interface RecoverableSession {
  id: number;
  tmux_session_id: string;
  tmux_created_at: number;
  session_name: string;
  project: string;
  cwd: string;
  agent_type: string;
  profile_id: string;
  profile_detected: boolean;
  av_session_id?: string;
  raw_cid?: string;
  hidden: boolean;
  parent_av_session_id?: string;
  /** The original command, for reference only: a restore never runs it again. */
  launch_command?: string;
  launch_source?: string;
  restore_kind: RestoreKind;
  /** The agent command a restore will run (empty for shells). */
  restore_command?: string;
  first_seen_at: string;
  last_seen_at: string;
  lost_at: string;
}

export interface RestoreArchiveRequest {
  ids?: number[];
  all?: boolean;
  /** Account override per archive ID (stringified). */
  profiles?: Record<string, string>;
}

export interface RestoreArchiveResult {
  id: number;
  ok: boolean;
  error?: string;
  restore_kind?: RestoreKind;
  tmux_session_id?: string;
  tmux_session_name?: string;
  node_key?: string;
  /** What could not be moved over to the restored session (it runs; English, for the log). */
  warnings?: string[];
}

export interface RestoreArchiveResponse {
  results: RestoreArchiveResult[];
  restored: number;
  failed: number;
}

export interface DismissArchiveResponse {
  dismissed: number;
}

export type WorkspaceMemberLifecycleState = 'legacy' | 'active' | 'pending' | 'retained';

export interface WorkspaceMember {
  member_key: string;
  av_session_id?: string;
  tmux_session_id?: string;
  tmux_created_at?: number;
  lifecycle_state?: WorkspaceMemberLifecycleState;
  added_at?: string;
}

export interface Workspace {
  id: string;
  name: string;
  color: string;
  description: string;
  default_project?: string;
  default_cwd?: string;
  sort_order: number;
  members: WorkspaceMember[];
  created_at: string;
  updated_at: string;
}

export interface WorkspacesResponse {
  workspaces: Workspace[];
}

export interface CreateWorkspaceRequest {
  name: string;
  color?: string;
  description?: string;
  default_project?: string;
  default_cwd?: string;
  members?: WorkspaceMember[];
}

export interface UpdateWorkspaceRequest {
  name?: string;
  color?: string;
  description?: string;
  default_project?: string;
  default_cwd?: string;
  members?: WorkspaceMember[];
}

export interface RemoveWorkspaceMembersRequest {
  member_keys?: string[];
  av_session_ids?: string[];
  tmux_session_ids?: string[];
}

export interface KeepInactiveWorkspaceTreeRequest {
  member_keys?: string[];
  av_session_ids?: string[];
}

export interface Profile {
  id: string;
  label: string;
  color: string;
  agent_type?: string;
}

export interface ProjectInfo {
  name: string;
  path?: string;
  expanded_path?: string;
  color?: string;
  source?: 'registered' | 'discovered';
}

export interface FsDirEntry {
  name: string;
  path: string;
  display_path: string;
  is_git: boolean;
  project_name?: string;
  project_color?: string;
  registered?: boolean;
}

export interface FsDirShortcut {
  label: string;
  path: string;
  display_path: string;
}

export interface FsDirsResponse {
  path: string;
  display_path: string;
  parent: string;
  home: string;
  exists: boolean;
  truncated?: boolean;
  entries: FsDirEntry[];
  shortcuts: FsDirShortcut[];
}

export type TerminalThemeMode = 'almond' | 'follow' | 'light' | 'dark';

export type SelectedRowStyle = 'solid' | 'card';

export type ShortcutActionId =
  | 'font_zoom_in'
  | 'font_zoom_out'
  | 'toggle_sidebar'
  | 'toggle_project_tags'
  | 'nav_back'
  | 'nav_forward'
  | 'nav_list_prev'
  | 'nav_list_next'
  | 'new_project_terminal'
  | 'jump_urgent'
  | 'quick_switch';

export type ShortcutMap = Record<ShortcutActionId, string>;

export interface Preferences {
  launch_mode: 'direct' | 'shell';
  profile_strategy: 'inherit' | 'fixed';
  default_profile: string;
  inject_parent_context: boolean;
  context_prompt_template: string;
  theme: 'light' | 'dark';
  terminal_theme: TerminalThemeMode;
  /** Sidebar style for the currently active session row ('solid' default | 'card'). */
  selected_row_style: SelectedRowStyle;
  font_size: number;
  notify_on_waiting: boolean;
  notify_on_done: boolean;
  detach_other_clients: boolean;
  auto_check_updates: boolean;
  /** Restore sessions lost with the tmux server once at startup (default off). */
  auto_restore_sessions: boolean;
  /** Keep an entire session tree under a type filter when any node in it matches (default on). */
  type_filter_whole_tree: boolean;
  /** Per-file limit (MiB, 1–4096) for files dropped or pasted into a terminal (default 100). */
  upload_max_mb: number;
  skipped_update_version: string;
  shortcuts: ShortcutMap;
}

export interface PreferencesResponse {
  preferences: Preferences;
  profiles: Profile[];
  projects: Array<ProjectInfo | string>;
  agentsview_public_url?: string;
}

export interface DeriveRequest {
  parent_node_key?: string;
  parent_av_session_id?: string;
  project: string;
  cwd: string;
  agent_type: string;
  profile_id: string;
  launch_mode: 'direct' | 'shell';
  name?: string;
  inject_context: boolean;
  context_prompt?: string;
  initial_task?: string;
  workspace_id?: string;
}

export interface DeriveResponse {
  node_key: string;
  tmux_session_id: string;
  tmux_session_name: string;
  pending_continuation_id?: number;
}

export interface ReviveRequest {
  av_session_id: string;
  raw_cid: string;
  agent_type?: string;
  profile_id: string;
  launch_mode?: 'direct' | 'shell';
  command?: string;
  cwd: string;
  project: string;
  name?: string;
  workspace_id?: string;
}

export interface ReviveResponse {
  tmux_session_id: string;
  tmux_session_name: string;
  node_key: string;
}

export interface FocusRequest {
  client_id: string;
  node_key?: string;
  tmux_session_id?: string;
  clear?: boolean;
}

export interface FocusResponse {
  unread_count: number;
  state: NodeState | string;
}

/** POST /api/sessions/{tmuxID}/sync-continuation: the relation's state afterwards. */
export interface SyncContinuationResponse {
  status: 'synced' | 'pending' | 'failed' | 'cleared';
  error?: string;
}

export interface ClearPendingResponse {
  ok: boolean;
  cleared: boolean;
  state: NodeState | string;
  unread_count: number;
}

export interface MarkUnreadResponse {
  ok: boolean;
  marked: boolean;
  state: NodeState | string;
  unread_done: boolean;
  unread_count: number;
}

export interface SetHighlightResponse {
  ok: boolean;
  changed: boolean;
  highlighted: boolean;
  state: NodeState | string;
  unread_count: number;
}

export interface SetSessionProjectResponse {
  /** The stored @cc_project override; empty means "inferred from cwd". */
  project: string;
  tmux_session_name: string;
  renamed: boolean;
}

/** One agent (Claude / AGY) running in a pane of a tmux session. */
export interface SessionAgent {
  pane_id: string;
  window_id: string;
  /** The pane is the active pane of the active window. */
  active: boolean;
  agent_type: string;
  profile_id?: string;
  av_session_id?: string;
  cwd?: string;
  /** The name AgentsView shows: the user's rename, else the agent's own title. */
  display_name?: string;
  first_message?: string;
  /** Title read from the agent's local files. */
  detected_title?: string;
  /** Only sessions AgentsView has indexed can be renamed. */
  in_agentsview: boolean;
}

export interface SessionAgentsResponse {
  tmux_session_id: string;
  tmux_session_name: string;
  agents: SessionAgent[];
  /** Set when AgentsView could not be read, so names are missing. */
  agentsview_error?: string;
}

/** One part of a transcript message, in the order the agent wrote it. */
export interface TranscriptSegment {
  kind: 'text' | 'thinking' | 'tool';
  /** Message text, thinking text, or what the tool rendering showed below its header. */
  text?: string;
  /** Tool header name ("Bash", "Read", …) and its label, for `kind: 'tool'`. */
  tool?: string;
  label?: string;
  /** The server cut this segment short; AgentsView has the full text. */
  truncated?: boolean;
}

export interface TranscriptMessage {
  ordinal: number;
  role: string;
  timestamp?: string;
  segments: TranscriptSegment[];
}

/** One page of GET /api/transcript, oldest message first. */
export interface TranscriptPage {
  session_id: string;
  messages: TranscriptMessage[];
  /** Older messages exist: read them with `before = next_before`. */
  has_more: boolean;
  next_before: number;
}

/** What a rename from the session menu changes: the tmux name, one agent's name, or both. */
export interface RenamePlan {
  tmux?: { name: string; full: boolean };
  /** An empty name clears the AgentsView rename. */
  agent?: { avSessionId: string; name: string };
}

export interface RenameAgentSessionResponse {
  av_session_id: string;
  display_name: string;
}

export interface JumpNextResponse {
  node_key?: string;
  tmux_session_id?: string;
  state?: NodeState | string;
}

/** One live session's state as carried by the SSE `snapshot` (Go `state.SessionState`). */
export interface SseSnapshotSessionState {
  node_key?: string;
  tmux_session_id?: string;
  av_session_id?: string;
  state?: string;
  detail?: string;
  unread_done?: boolean;
  highlighted?: boolean;
}

export interface SseSnapshotEvent {
  /** Missing when the server could not build the tree in time: then only `states` (R3-M-05). */
  tree?: TreeResponse;
  states?: Record<string, SseSnapshotSessionState>;
  unread_count?: number;
}

export interface SseStateChangedEvent {
  node_key: string;
  tmux_session_id?: string;
  av_session_id?: string;
  title?: string;
  project?: string;
  profile_id?: string;
  state: NodeState;
  detail?: string;
  unread_done: boolean;
  highlighted?: boolean;
  unread_count: number;
  should_notify: boolean;
  timestamp: string;
}

export interface SseTreeUpdatedEvent {
  reason: string;
  timestamp: string;
}

/** The new title of a live session, as its tree node shows it. */
export interface SseSessionTitle {
  node_key: string;
  tmux_session_id: string;
  tmux_created_at: number;
  title: string;
}

/** R4F-25: only titles changed; the tree kept its shape. */
export interface SseTitlesChangedEvent {
  titles: SseSessionTitle[];
  timestamp: string;
}

/** R3-L-13: 'connecting' is the first attempt for a newly selected terminal. */
export type WsConnectionStatus = 'connecting' | 'connected' | 'reconnecting' | 'disconnected';

export type UpdateState =
  | 'idle'
  | 'checking'
  | 'available'
  | 'up_to_date'
  | 'downloading'
  | 'installing'
  | 'restarting'
  | 'error';

export interface UpdateStatus {
  current_version: string;
  latest_version?: string;
  update_available: boolean;
  state: UpdateState;
  release_name?: string;
  release_notes?: string;
  release_url?: string;
  published_at?: string;
  asset_name?: string;
  asset_size?: number;
  can_self_update: boolean;
  self_update_reason?: string;
  download_bytes?: number;
  total_bytes?: number;
  checked_at?: string;
  last_error?: string;
  skipped_version?: string;
}

export interface HealthResponse {
  status: string;
  version?: string;
}

/** The session a Markdown note hangs under (AgentsView ID and / or tmux identity). */
export interface NoteAnchor {
  av_session_id?: string;
  tmux_session_id?: string;
  tmux_created_at?: number;
  /** The session title when the note was attached (shown for orphaned notes). */
  title?: string;
}

/** A note without its content: what GET /api/notes lists. */
export interface NoteMeta {
  id: string;
  title: string;
  anchor: NoteAnchor;
  revision: number;
  /** Content length in bytes. */
  size: number;
  created_at: string;
  updated_at: string;
}

export interface Note extends NoteMeta {
  content: string;
}

export interface NotesResponse {
  notes: NoteMeta[];
}

export interface CreateNoteRequest {
  anchor: NoteAnchor;
  title?: string;
  content?: string;
  client_id?: string;
}

export interface UpdateNoteRequest {
  base_revision: number;
  title?: string;
  content?: string;
  anchor?: NoteAnchor;
  client_id?: string;
}

/** SSE `notes_updated`: reload the note list (and the open note when it moved on). */
export interface SseNotesUpdatedEvent {
  reason: 'created' | 'updated' | 'deleted' | 'reanchored' | 'anchor_backfilled' | string;
  note_id?: string;
  revision?: number;
  client_id?: string;
  timestamp: string;
}

/** Why a note is not shown in the tree. */
export type OrphanNoteReason = 'collapsed' | 'exited';

export interface OrphanNote {
  note: NoteMeta;
  reason: OrphanNoteReason;
}

/** Where a folder lives: both fields empty = root level (between session trees); otherwise inside a session. */
export interface FolderScope {
  av_session_id?: string;
  tmux_session_id?: string;
  tmux_created_at?: number;
}

/** A user-created folder for categorizing session trees or subtrees inside a session. */
export interface SessionFolder {
  id: string;
  name: string;
  color?: string;
  scope: FolderScope;
  parent_folder_id?: string;
  sort_order: number;
  created_workspace_id?: string;
  created_at: string;
  updated_at: string;
}

/** Identifies a session assigned to a folder. */
export interface FolderSessionRef {
  av_session_id?: string;
  tmux_session_id?: string;
  tmux_created_at?: number;
}

export interface SessionFolderItem {
  folder_id: string;
  av_session_id?: string;
  tmux_session_id?: string;
  tmux_created_at?: number;
  updated_at: string;
}

export interface FoldersResponse {
  folders: SessionFolder[];
  items: SessionFolderItem[];
}

export interface CreateFolderRequest {
  name: string;
  color?: string;
  scope?: FolderScope;
  parent_folder_id?: string;
  created_workspace_id?: string;
  client_id?: string;
}

export interface UpdateFolderRequest {
  name?: string;
  color?: string;
  parent_folder_id?: string;
  client_id?: string;
}

export interface ReorderFolderRequest {
  folder_id: string;
  target_id: string;
  placement: 'before' | 'after';
  client_id?: string;
}

export interface SetFolderMembershipRequest {
  folder_id: string;
  av_session_id?: string;
  tmux_session_id?: string;
  tmux_created_at?: number;
  client_id?: string;
}

/** SSE `folders_updated`: reload the folder list and memberships. */
export interface SseFoldersUpdatedEvent {
  reason: string;
  folder_id?: string;
  client_id?: string;
  timestamp: string;
}
