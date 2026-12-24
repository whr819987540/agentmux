use crate::config::DesktopConfig;
use crate::sse::{attention_of, SnapshotEvent, StateChangedEvent};
use serde::{Deserialize, Serialize};
use std::collections::{HashMap, VecDeque};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

const MAX_DEDUP_ENTRIES: usize = 512;

/// A repeated notification for the same session and state is dropped for this long unless
/// the session went through another state in between (R3-M-15).
pub const NOTIFY_DEDUP_WINDOW: Duration = Duration::from_secs(10 * 60);

/// Toasts that arrive within this window are merged into one summary toast (R3-M-15).
pub const TOAST_BURST_WINDOW: Duration = Duration::from_millis(1200);

/// Toast `Group` shared by every AgentMux notification (R3-M-15).
pub const TOAST_GROUP: &str = "agentmux";
/// Tag of the merged burst / offline summary toast.
pub const TOAST_TAG_SUMMARY: &str = "summary";
/// Tag of the "notifications disconnected" alert (R3-H-04).
pub const TOAST_TAG_CHANNEL: &str = "channel";

/// Stable toast `Tag` for a session (R3-M-15). WinRT caps tags at 64 characters and node
/// keys can be longer, so the key is hashed. A new toast with the same tag and group
/// replaces the previous one in the Action Center instead of piling up.
pub fn toast_tag_for_node(node_key: &str) -> String {
    format!("n-{}", &crate::update::sha256_hex(node_key.trim().as_bytes())[..16])
}

/// Whether a session in `state` no longer needs its toast (R3-M-15): anything but
/// `waiting_input` / `done` / an unread completion means the user (or the agent) moved on
/// (the server turns `done` into `idle` when a client focuses the session).
pub fn should_retract_toast(state: &str, unread_done: bool) -> bool {
    !matches!(state, "waiting_input" | "done") && !unread_done
}

/// What clicking a toast does.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ToastClick {
    /// Bring up the workbench.
    Main,
    /// Bring up the workbench and select this session.
    Node(String),
    /// Open the settings window (channel alerts, R3-H-04).
    Settings,
}

impl ToastClick {
    pub fn for_node(node_key: &str) -> Self {
        if node_key.trim().is_empty() {
            ToastClick::Main
        } else {
            ToastClick::Node(node_key.to_string())
        }
    }

    /// `launch` attribute of the toast XML (informational: clicks are handled in-process).
    pub fn launch_arg(&self) -> &str {
        match self {
            ToastClick::Main => "agentmux:main",
            ToastClick::Node(key) => key,
            ToastClick::Settings => "agentmux:settings",
        }
    }
}

/// Presentation options of a toast (R3-M-14 / R3-M-15).
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct ToastXmlOptions {
    /// `duration="long"` (~25 s on screen): used for `waiting_input`, which blocks an agent.
    pub long_duration: bool,
    /// `<audio silent="true"/>`: used for informational toasts (done, summaries).
    pub silent: bool,
}

/// Returns `true` if `ch` is permitted by the W3C XML 1.0 `Char` production:
/// `#x9 | #xA | #xD | [#x20-#xD7FF] | [#xE000-#xFFFD] | [#x10000-#x10FFFF]`.
///
/// WinRT's `XmlDocument::LoadXml` strictly rejects characters outside this set
/// (such as NUL, BEL `0x07`, ESC `0x1B`, VT/FF, `0xFFFE`, `0xFFFF`), which would
/// otherwise cause Toast notifications containing raw terminal output to be dropped.
pub fn is_valid_xml_1_0_char(ch: char) -> bool {
    let cp = ch as u32;
    matches!(
        cp,
        0x09 | 0x0A | 0x0D | 0x20..=0xD7FF | 0xE000..=0xFFFD | 0x10000..=0x10FFFF
    )
}

/// Strips XML 1.0 illegal control characters and non-characters from notification text.
pub fn sanitize_notification_text(raw: &str) -> String {
    raw.chars().filter(|&ch| is_valid_xml_1_0_char(ch)).collect()
}

/// Escapes XML special characters while filtering out all XML 1.0 illegal characters.
pub fn xml_escape(raw: &str) -> String {
    let mut out = String::with_capacity(raw.len());
    for ch in raw.chars() {
        if !is_valid_xml_1_0_char(ch) {
            continue;
        }
        match ch {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&apos;"),
            _ => out.push(ch),
        }
    }
    out
}

/// Builds a WinRT ToastGeneric XML payload with all fields sanitized and XML-escaped.
pub fn build_toast_xml(launch_arg: &str, title: &str, body: &str) -> String {
    build_toast_xml_with(launch_arg, title, body, ToastXmlOptions::default())
}

/// [`build_toast_xml`] with duration / audio options (R3-M-14, R3-M-15).
pub fn build_toast_xml_with(
    launch_arg: &str,
    title: &str,
    body: &str,
    options: ToastXmlOptions,
) -> String {
    let duration = if options.long_duration {
        " duration=\"long\""
    } else {
        ""
    };
    let audio = if options.silent {
        "<audio silent=\"true\"/>"
    } else {
        ""
    };
    format!(
        "<toast activationType=\"foreground\" launch=\"{}\"{duration}><visual><binding template=\"ToastGeneric\"><text>{}</text><text>{}</text></binding></visual>{audio}</toast>",
        xml_escape(launch_arg),
        xml_escape(title),
        xml_escape(body)
    )
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ActiveSession {
    #[serde(default)]
    pub node_key: String,
    #[serde(default)]
    pub tmux_session_id: String,
    #[serde(default)]
    pub av_session_id: String,
}

impl ActiveSession {
    pub fn is_empty(&self) -> bool {
        self.node_key.trim().is_empty()
            && self.tmux_session_id.trim().is_empty()
            && self.av_session_id.trim().is_empty()
    }

    pub fn matches_event(&self, event: &StateChangedEvent) -> bool {
        let tmux_a = self.tmux_session_id.trim();
        let tmux_b = event.tmux_session_id.trim();
        if !tmux_a.is_empty() && !tmux_b.is_empty() {
            return tmux_a == tmux_b;
        }
        let av_a = self.av_session_id.trim();
        let av_b = event.av_session_id.trim();
        if !av_a.is_empty() && !av_b.is_empty() && av_a == av_b {
            return true;
        }
        let key_a = self.node_key.trim();
        let key_b = event.node_key.trim();
        if !key_a.is_empty() && !key_b.is_empty() && key_a == key_b {
            return true;
        }
        false
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct NotificationStatusSnapshot {
    pub sse_state: String,
    pub sse_url: String,
    pub sse_error: Option<String>,
    pub events_received: u64,
    pub toasts_sent: u64,
    pub last_event_summary: Option<String>,
    pub last_toast_summary: Option<String>,
    pub last_toast_error: Option<String>,
    pub windows_setting: String,
    pub aumid: String,
    /// New `remote_url` suggested after the server redirected the SSE request or the main
    /// window to another origin (R3-H-02). The settings page offers to switch to it.
    pub suggested_remote_url: Option<String>,
    /// Problem loading the workbench in the `"main"` window (e.g. a redirect away from the
    /// configured origin, R3-H-02).
    pub main_window_error: Option<String>,
    /// Notification channel state for the Web UI and the tray (R3-H-04), one of
    /// `unconfigured | connecting | connected | reconnecting | auth_failed | tls_error |
    /// redirected | error` (see `ChannelState`).
    pub channel_state: String,
    /// Human-readable reason for a non-connected `channel_state`.
    pub channel_detail: Option<String>,
    /// `true` while the desktop considers notifications down long or persistently enough to
    /// warn the user (tray "通知已断开", one toast per outage, Web banner).
    pub channel_alert: bool,
    /// Sessions waiting for the user according to the server (`unread_count`, R3-M-14).
    pub unread_count: Option<u64>,
    /// Toasts are paused from the tray for this many more seconds (R3-M-15).
    pub muted_for_secs: Option<u64>,
    /// Last attempt to suspend the hidden workbench (Windows only, R3-M-27); `None` before
    /// the first one.
    pub webview_suspend: Option<WebviewSuspendStatus>,
}

/// How suspending the hidden webview went. WebView2 may refuse, and the workbench then keeps
/// its memory in the tray without any other sign.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct WebviewSuspendStatus {
    pub ok: bool,
    /// Why it failed.
    pub detail: Option<String>,
    pub at_unix_ms: u64,
}

impl WebviewSuspendStatus {
    pub fn new(result: Result<(), String>, at: SystemTime) -> Self {
        Self {
            ok: result.is_ok(),
            detail: result.err(),
            at_unix_ms: at
                .duration_since(UNIX_EPOCH)
                .map_or(0, |d| d.as_millis() as u64),
        }
    }
}

impl Default for NotificationStatusSnapshot {
    fn default() -> Self {
        Self {
            sse_state: "idle".to_string(),
            sse_url: String::new(),
            sse_error: None,
            events_received: 0,
            toasts_sent: 0,
            last_event_summary: None,
            last_toast_summary: None,
            last_toast_error: None,
            windows_setting: "unknown".to_string(),
            aumid: String::new(),
            suggested_remote_url: None,
            main_window_error: None,
            channel_state: "connecting".to_string(),
            channel_detail: None,
            channel_alert: false,
            unread_count: None,
            muted_for_secs: None,
            webview_suspend: None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NotificationAction {
    pub node_key: String,
    pub title: String,
    pub body: String,
    /// `waiting_input`, `done`, or `summary` for a merged toast.
    pub state: String,
    pub flash_taskbar: bool,
    pub show_toast: bool,
    /// Toast tag (see [`toast_tag_for_node`]); toasts with the same tag replace each other.
    pub tag: String,
    pub click: ToastClick,
    pub options: ToastXmlOptions,
}

impl NotificationAction {
    /// Toast presentation for a session notification in `state`.
    pub fn options_for_state(state: &str) -> ToastXmlOptions {
        ToastXmlOptions {
            long_duration: state == "waiting_input",
            silent: state != "waiting_input",
        }
    }
}

/// Joins display names for a summary body, keeping it short.
fn join_names(names: &[String], max: usize) -> String {
    let mut out = names.iter().take(max).cloned().collect::<Vec<_>>().join("、");
    if names.len() > max {
        out.push_str(&format!(" 等 {} 个", names.len()));
    }
    out
}

fn display_name_of_title(title: &str) -> String {
    title
        .strip_prefix("等待确认 · ")
        .or_else(|| title.strip_prefix("任务完成 · "))
        .unwrap_or(title)
        .to_string()
}

/// Merges the toasts collected during one [`TOAST_BURST_WINDOW`] (R3-M-15): repeated
/// toasts of one session keep only the latest; two or more sessions become a single summary
/// toast that opens the first waiting session. Summaries (offline catch-up, alerts) are
/// never merged with each other.
pub fn coalesce_burst(actions: Vec<NotificationAction>) -> Vec<NotificationAction> {
    let mut passthrough = Vec::new();
    let mut per_node: Vec<NotificationAction> = Vec::new();
    for action in actions {
        if action.state != "waiting_input" && action.state != "done" {
            passthrough.push(action);
            continue;
        }
        if let Some(existing) = per_node.iter_mut().find(|a| a.node_key == action.node_key) {
            *existing = action;
        } else {
            per_node.push(action);
        }
    }
    if per_node.len() <= 1 {
        per_node.extend(passthrough);
        return per_node;
    }

    let waiting: Vec<&NotificationAction> =
        per_node.iter().filter(|a| a.state == "waiting_input").collect();
    let done: Vec<&NotificationAction> = per_node.iter().filter(|a| a.state == "done").collect();
    let names = |list: &[&NotificationAction]| -> Vec<String> {
        list.iter().map(|a| display_name_of_title(&a.title)).collect()
    };
    let mut parts = Vec::new();
    if !waiting.is_empty() {
        parts.push(format!("等待确认：{}", join_names(&names(&waiting), 3)));
    }
    if !done.is_empty() {
        parts.push(format!("已完成：{}", join_names(&names(&done), 3)));
    }
    let first = waiting.first().or(done.first()).copied().expect("non-empty");
    let summary = NotificationAction {
        node_key: first.node_key.clone(),
        title: format!("{} 个会话需要处理", per_node.len()),
        body: parts.join("\n"),
        state: "summary".to_string(),
        flash_taskbar: per_node.iter().any(|a| a.flash_taskbar),
        show_toast: true,
        tag: TOAST_TAG_SUMMARY.to_string(),
        click: ToastClick::for_node(&first.node_key),
        options: ToastXmlOptions {
            long_duration: !waiting.is_empty(),
            silent: waiting.is_empty(),
        },
    };
    let mut out = vec![summary];
    out.extend(passthrough);
    out
}

#[derive(Debug, Default)]
pub struct NotificationRouter {
    /// Last notified state per node and when (R3-M-15).
    last_notified: HashMap<String, (String, Instant)>,
    notified_order: VecDeque<String>,
}

impl NotificationRouter {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn evaluate(
        &mut self,
        event: &StateChangedEvent,
        config: &DesktopConfig,
        window_focused_and_active: bool,
        active_session: Option<&ActiveSession>,
    ) -> Option<NotificationAction> {
        self.evaluate_at(
            event,
            config,
            window_focused_and_active,
            active_session,
            Instant::now(),
        )
    }

    /// Records that `node_key` was already announced in `state` by other means (an offline
    /// summary toast, R3-M-05), so a re-announcement right after does not toast again.
    pub fn mark_notified(&mut self, node_key: &str, state: &str, now: Instant) {
        let node = node_key.trim();
        if !node.is_empty() {
            self.record_notified(node.to_string(), state.to_string(), now);
        }
    }

    /// Forgets the dedup entry of a node whose state moved on, so the next time it waits or
    /// finishes it notifies again (R3-M-15).
    fn observe(&mut self, event: &StateChangedEvent) {
        let key = event.node_key.trim();
        if let Some((state, _)) = self.last_notified.get(key) {
            if state != &event.state {
                self.last_notified.remove(key);
            }
        }
    }

    /// [`Self::observe`] for everything missed while disconnected (R4-desktop-01): forgets the
    /// sessions that no longer need what they were announced for, or no longer exist. Compares
    /// what the user has to do, not the state names: a finished session is reported as `done`
    /// first and as `idle` with `unread_done` later, which is still the same announcement.
    pub fn sync_snapshot(&mut self, snap: &SnapshotEvent) {
        self.last_notified.retain(|node, (state, _)| {
            snap.states.get(node).is_some_and(|now| {
                attention_of(&now.state, now.unread_done) == attention_of(state, false)
            })
        });
        let live = &self.last_notified;
        self.notified_order.retain(|node| live.contains_key(node));
    }

    pub fn evaluate_at(
        &mut self,
        event: &StateChangedEvent,
        config: &DesktopConfig,
        window_focused_and_active: bool,
        active_session: Option<&ActiveSession>,
        now: Instant,
    ) -> Option<NotificationAction> {
        self.observe(event);
        if !event.should_notify || event.tmux_session_id.trim().is_empty() {
            return None;
        }

        let state_enabled = match event.state.as_str() {
            "waiting_input" => config.notify_on_waiting,
            "done" => config.notify_on_done,
            _ => false,
        };
        if !state_enabled {
            return None;
        }

        // Suppress only when the desktop window is focused in the foreground AND the user
        // is already viewing this exact session. When the window is in the background,
        // minimized, or hidden to tray — or when another session completes while the
        // window is focused — deliver the Windows Toast notification.
        let viewing_this_session = window_focused_and_active
            && active_session.is_some_and(|active| active.matches_event(event));
        if viewing_this_session {
            return None;
        }

        // R3-M-15: the key used to include the event timestamp, which differs for every
        // event, so nothing was ever deduplicated. Now a session notifies once per state
        // episode (a different state in between re-arms it) and at most once per window.
        let node = event.node_key.trim().to_string();
        if let Some((state, at)) = self.last_notified.get(&node) {
            if state == &event.state && now.saturating_duration_since(*at) < NOTIFY_DEDUP_WINDOW {
                return None;
            }
        }
        self.record_notified(node, event.state.clone(), now);

        let clean_title = sanitize_notification_text(&event.title);
        let clean_project = sanitize_notification_text(&event.project);
        let clean_node_key = sanitize_notification_text(&event.node_key);
        let clean_detail = sanitize_notification_text(&event.detail);

        let title_trimmed = clean_title.trim();
        let project_trimmed = clean_project.trim();
        let display_name = if !title_trimmed.is_empty() {
            title_trimmed
        } else if !project_trimmed.is_empty() {
            project_trimmed
        } else {
            clean_node_key.trim()
        };

        let (title, fallback_body) = match event.state.as_str() {
            "waiting_input" => (
                format!("等待确认 · {display_name}"),
                "需要人工确认或审批".to_string(),
            ),
            "done" => (
                format!("任务完成 · {display_name}"),
                "本轮执行已完成".to_string(),
            ),
            _ => return None,
        };

        let detail = clean_detail.trim();
        let body = if !detail.is_empty() {
            if !project_trimmed.is_empty() && title_trimmed != project_trimmed {
                format!("[{project_trimmed}] {detail}")
            } else {
                detail.to_string()
            }
        } else if !project_trimmed.is_empty() && title_trimmed != project_trimmed {
            format!("[{project_trimmed}] {fallback_body}")
        } else {
            fallback_body
        };

        Some(NotificationAction {
            node_key: event.node_key.clone(),
            title,
            body,
            state: event.state.clone(),
            flash_taskbar: config.flash_taskbar && !window_focused_and_active,
            show_toast: true,
            tag: toast_tag_for_node(&event.node_key),
            click: ToastClick::for_node(&event.node_key),
            options: NotificationAction::options_for_state(&event.state),
        })
    }

    fn record_notified(&mut self, node: String, state: String, now: Instant) {
        if self.last_notified.insert(node.clone(), (state, now)).is_none() {
            self.notified_order.push_back(node);
        }
        while self.last_notified.len() > MAX_DEDUP_ENTRIES {
            match self.notified_order.pop_front() {
                Some(evicted) => {
                    self.last_notified.remove(&evicted);
                }
                None => break,
            }
        }
        // Drop order entries whose node was already forgotten by `observe`.
        if self.notified_order.len() > MAX_DEDUP_ENTRIES * 2 {
            let live = &self.last_notified;
            self.notified_order.retain(|k| live.contains_key(k));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample_event(state: &str, ts: &str) -> StateChangedEvent {
        StateChangedEvent {
            node_key: "av:antigravity-cli:abc".to_string(),
            tmux_session_id: "$12".to_string(),
            av_session_id: "antigravity-cli:abc".to_string(),
            title: "Refactor SSE parser".to_string(),
            project: "agentmux".to_string(),
            profile_id: "agy".to_string(),
            state: state.to_string(),
            detail: "Allow running cargo test?".to_string(),
            unread_done: state == "done",
            unread_count: 1,
            should_notify: true,
            timestamp: ts.to_string(),
        }
    }

    fn active_same() -> ActiveSession {
        ActiveSession {
            node_key: "av:antigravity-cli:abc".to_string(),
            tmux_session_id: "$12".to_string(),
            av_session_id: "antigravity-cli:abc".to_string(),
        }
    }

    fn active_other() -> ActiveSession {
        ActiveSession {
            node_key: "av:antigravity-cli:other".to_string(),
            tmux_session_id: "$99".to_string(),
            av_session_id: "antigravity-cli:other".to_string(),
        }
    }

    #[test]
    fn suppresses_only_when_window_is_focused_on_same_session() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let ev = sample_event("waiting_input", "2026-12-11T10:00:00Z");
        let same = active_same();

        // Focused on the exact same session -> suppressed.
        assert!(router.evaluate(&ev, &cfg, true, Some(&same)).is_none());

        // Window loses focus (background / minimized / tray) -> fires even for same session!
        let action = router.evaluate(&ev, &cfg, false, Some(&same)).unwrap();
        assert!(action.show_toast);
        assert!(action.flash_taskbar);
        assert_eq!(action.title, "等待确认 · Refactor SSE parser");
        assert_eq!(action.body, "[agentmux] Allow running cargo test?");
    }

    #[test]
    fn notifies_when_window_is_focused_but_viewing_different_session() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let done_ev = sample_event("done", "2026-12-11T10:00:10Z");
        let other = active_other();

        let action = router.evaluate(&done_ev, &cfg, true, Some(&other)).unwrap();
        assert!(action.show_toast);
        assert!(!action.flash_taskbar);
        assert_eq!(action.title, "任务完成 · Refactor SSE parser");
    }

    #[test]
    fn notifies_when_window_is_focused_with_no_active_session() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let done_ev = sample_event("done", "2026-12-11T10:00:20Z");

        let action = router.evaluate(&done_ev, &cfg, true, None).unwrap();
        assert!(action.show_toast);
        assert!(!action.flash_taskbar);
    }

    #[test]
    fn active_session_matches_by_tmux_av_or_node_key() {
        let ev = sample_event("done", "2026-12-11T10:00:00Z");
        assert!(ActiveSession {
            tmux_session_id: "$12".to_string(),
            ..Default::default()
        }
        .matches_event(&ev));
        assert!(ActiveSession {
            av_session_id: "antigravity-cli:abc".to_string(),
            ..Default::default()
        }
        .matches_event(&ev));
        assert!(ActiveSession {
            node_key: "av:antigravity-cli:abc".to_string(),
            ..Default::default()
        }
        .matches_event(&ev));
        assert!(!active_other().matches_event(&ev));
    }

    #[test]
    fn deduplicates_repeated_state_even_when_timestamps_differ() {
        // R3-M-15: the dedup key used to contain the per-event timestamp, so a session
        // re-announcing the same waiting state toasted every time.
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let t0 = Instant::now();
        let ev = sample_event("waiting_input", "2026-12-11T10:00:00Z");
        assert!(router.evaluate_at(&ev, &cfg, false, None, t0).is_some());
        assert!(router.evaluate_at(&ev, &cfg, false, None, t0).is_none());

        let later = sample_event("waiting_input", "2026-12-11T10:00:05Z");
        assert!(router
            .evaluate_at(&later, &cfg, false, None, t0 + Duration::from_secs(5))
            .is_none());

        // ...but notifies again once the dedup window passed.
        assert!(router
            .evaluate_at(&later, &cfg, false, None, t0 + NOTIFY_DEDUP_WINDOW)
            .is_some());
    }

    #[test]
    fn a_different_state_in_between_re_arms_the_session() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let t0 = Instant::now();
        assert!(router
            .evaluate_at(&sample_event("waiting_input", "a"), &cfg, false, None, t0)
            .is_some());
        // The user approved: working (not notified, but observed).
        let mut working = sample_event("working", "b");
        working.should_notify = false;
        assert!(router.evaluate_at(&working, &cfg, false, None, t0).is_none());
        // A second approval request a few seconds later is a new episode.
        assert!(router
            .evaluate_at(&sample_event("waiting_input", "c"), &cfg, false, None, t0 + Duration::from_secs(3))
            .is_some());
        // waiting -> done is a state change too.
        assert!(router
            .evaluate_at(&sample_event("done", "d"), &cfg, false, None, t0 + Duration::from_secs(4))
            .is_some());
    }

    #[test]
    fn summarised_sessions_are_not_announced_again_right_away() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let t0 = Instant::now();
        router.mark_notified("av:antigravity-cli:abc", "waiting_input", t0);
        assert!(router
            .evaluate_at(&sample_event("waiting_input", "x"), &cfg, false, None, t0)
            .is_none());
    }

    /// Snapshot with the session of [`sample_event`] in `state`.
    fn snapshot_with(state: &str, unread_done: bool) -> SnapshotEvent {
        let session = crate::sse::SnapshotSessionState {
            node_key: "av:antigravity-cli:abc".to_string(),
            tmux_session_id: "$12".to_string(),
            state: state.to_string(),
            detail: String::new(),
            unread_done,
            updated_at: String::new(),
        };
        SnapshotEvent {
            states: [(session.node_key.clone(), session)].into(),
            unread_count: None,
        }
    }

    /// Announces the session in `state`, reconnects with `snap`, and tells whether the same
    /// state is announced again a few seconds later.
    fn announced_again_after(state: &str, snap: &SnapshotEvent) -> bool {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let t0 = Instant::now();
        let ev = sample_event(state, "a");
        assert!(router.evaluate_at(&ev, &cfg, false, None, t0).is_some());
        router.sync_snapshot(snap);
        router
            .evaluate_at(&ev, &cfg, false, None, t0 + Duration::from_secs(5))
            .is_some()
    }

    #[test]
    fn a_state_change_missed_while_disconnected_re_arms_the_session() {
        // R4-desktop-01: `working` was only in the snapshot, so the dedup entry of the first
        // announcement survived and swallowed the next one for 10 minutes.
        for state in ["waiting_input", "done"] {
            assert!(announced_again_after(state, &snapshot_with("working", false)), "{state}");
            assert!(announced_again_after(state, &snapshot_with("idle", false)), "{state}");
            assert!(announced_again_after(state, &SnapshotEvent::default()), "{state}: gone");
        }
        assert!(announced_again_after("done", &snapshot_with("waiting_input", false)));
        assert!(announced_again_after("waiting_input", &snapshot_with("done", true)));
    }

    #[test]
    fn a_reconnect_without_a_change_does_not_announce_again() {
        assert!(!announced_again_after("waiting_input", &snapshot_with("waiting_input", false)));
        // The server keeps a finished session as `done` or as `idle` + `unread_done`.
        assert!(!announced_again_after("done", &snapshot_with("done", true)));
        assert!(!announced_again_after("done", &snapshot_with("idle", true)));
    }

    #[test]
    fn a_session_summarised_after_a_reconnect_stays_summarised_on_the_next_one() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let t0 = Instant::now();
        let waiting = snapshot_with("waiting_input", false);
        // Same order as the client: sync first, then record what the summary announced.
        router.sync_snapshot(&waiting);
        router.mark_notified("av:antigravity-cli:abc", "waiting_input", t0);
        router.sync_snapshot(&waiting);
        let ev = sample_event("waiting_input", "x");
        assert!(router.evaluate_at(&ev, &cfg, false, None, t0).is_none());
    }

    #[test]
    fn actions_carry_stable_tag_click_target_and_presentation() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let waiting = router
            .evaluate(&sample_event("waiting_input", "x"), &cfg, false, None)
            .unwrap();
        assert_eq!(waiting.tag, toast_tag_for_node("av:antigravity-cli:abc"));
        assert_eq!(waiting.click, ToastClick::Node("av:antigravity-cli:abc".to_string()));
        assert!(waiting.options.long_duration && !waiting.options.silent);
        let done = router
            .evaluate(&sample_event("done", "y"), &cfg, false, None)
            .unwrap();
        assert_eq!(done.tag, waiting.tag, "same session -> same tag (replaces)");
        assert!(!done.options.long_duration && done.options.silent);
    }

    #[test]
    fn toast_tags_fit_winrt_limits_and_differ_per_session() {
        let long_key = format!("av:antigravity-cli:{}", "x".repeat(200));
        let tag = toast_tag_for_node(&long_key);
        assert!(tag.len() <= 64);
        assert_eq!(tag, toast_tag_for_node(&format!(" {long_key} ")));
        assert_ne!(tag, toast_tag_for_node("tmux:$1:1"));
        assert!(should_retract_toast("working", false));
        assert!(should_retract_toast("idle", false));
        assert!(!should_retract_toast("idle", true), "unread completion still pending");
        assert!(!should_retract_toast("waiting_input", false));
        assert!(!should_retract_toast("done", false));
    }

    fn action(node: &str, state: &str, title: &str) -> NotificationAction {
        NotificationAction {
            node_key: node.to_string(),
            title: title.to_string(),
            body: "b".to_string(),
            state: state.to_string(),
            flash_taskbar: false,
            show_toast: true,
            tag: toast_tag_for_node(node),
            click: ToastClick::for_node(node),
            options: NotificationAction::options_for_state(state),
        }
    }

    #[test]
    fn burst_of_several_sessions_becomes_one_summary() {
        let single = coalesce_burst(vec![
            action("a", "waiting_input", "等待确认 · A"),
            action("a", "done", "任务完成 · A"),
        ]);
        assert_eq!(single.len(), 1, "same session keeps only the latest");
        assert_eq!(single[0].state, "done");

        let merged = coalesce_burst(vec![
            action("a", "done", "任务完成 · A"),
            action("b", "waiting_input", "等待确认 · B"),
            action("c", "waiting_input", "等待确认 · C"),
        ]);
        assert_eq!(merged.len(), 1);
        let summary = &merged[0];
        assert_eq!(summary.title, "3 个会话需要处理");
        assert_eq!(summary.body, "等待确认：B、C\n已完成：A");
        assert_eq!(summary.tag, TOAST_TAG_SUMMARY);
        assert_eq!(summary.click, ToastClick::Node("b".to_string()), "opens the first waiting one");
        assert!(summary.options.long_duration);

        let many: Vec<_> = (0..6)
            .map(|i| action(&format!("n{i}"), "done", &format!("任务完成 · S{i}")))
            .collect();
        let merged = coalesce_burst(many);
        assert_eq!(merged[0].body, "已完成：S0、S1、S2 等 6 个");
        assert!(merged[0].options.silent);

        let mut alert = action("", "summary", "AgentMux 通知已断开");
        alert.tag = TOAST_TAG_CHANNEL.to_string();
        let kept = coalesce_burst(vec![alert.clone(), action("a", "done", "任务完成 · A")]);
        assert_eq!(kept.len(), 2, "alerts and summaries pass through");
    }

    #[test]
    fn toast_xml_options_render_duration_and_audio() {
        let plain = build_toast_xml("k", "t", "b");
        assert!(!plain.contains("duration") && !plain.contains("<audio"));
        let xml = build_toast_xml_with(
            "k",
            "t",
            "b",
            ToastXmlOptions { long_duration: true, silent: true },
        );
        assert!(xml.starts_with("<toast activationType=\"foreground\" launch=\"k\" duration=\"long\">"));
        assert!(xml.ends_with("<audio silent=\"true\"/></toast>"));
    }

    #[test]
    fn respects_notify_on_done_and_flash_taskbar_flags() {
        let mut router = NotificationRouter::new();
        let mut cfg = DesktopConfig {
            notify_on_done: false,
            flash_taskbar: false,
            ..Default::default()
        };
        let done_ev = sample_event("done", "2026-12-11T10:01:00Z");
        assert!(router.evaluate(&done_ev, &cfg, false, None).is_none());

        cfg.notify_on_done = true;
        let action = router.evaluate(&done_ev, &cfg, false, None).unwrap();
        assert_eq!(action.title, "任务完成 · Refactor SSE parser");
        assert!(!action.flash_taskbar);
        assert!(action.show_toast);
    }

    #[test]
    fn ignores_non_notifiable_states_or_should_notify_false() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();

        let working = sample_event("working", "2026-12-11T10:02:00Z");
        assert!(router.evaluate(&working, &cfg, false, None).is_none());

        let mut suppressed = sample_event("waiting_input", "2026-12-11T10:03:00Z");
        suppressed.should_notify = false;
        assert!(router.evaluate(&suppressed, &cfg, false, None).is_none());

        let mut non_tmux = sample_event("done", "2026-12-11T10:04:00Z");
        non_tmux.tmux_session_id.clear();
        assert!(router.evaluate(&non_tmux, &cfg, false, None).is_none());
    }

    #[test]
    fn dedup_cache_stays_bounded() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        for i in 0..(MAX_DEDUP_ENTRIES + 50) {
            let mut ev = sample_event("waiting_input", "2026-12-11T10:00:00Z");
            ev.node_key = format!("tmux:${i}:1");
            assert!(router.evaluate(&ev, &cfg, false, None).is_some());
        }
        assert_eq!(router.notified_order.len(), MAX_DEDUP_ENTRIES);
        assert_eq!(router.last_notified.len(), MAX_DEDUP_ENTRIES);
    }

    #[test]
    fn xml_1_0_validator_filters_illegal_control_chars_and_noncharacters() {
        for cp in 0x00u32..=0x1F {
            let ch = char::from_u32(cp).unwrap();
            let expected = matches!(cp, 0x09 | 0x0A | 0x0D);
            assert_eq!(
                is_valid_xml_1_0_char(ch),
                expected,
                "unexpected XML 1.0 validity for U+{cp:04X}"
            );
        }
        assert!(is_valid_xml_1_0_char(' '));
        assert!(is_valid_xml_1_0_char('中'));
        assert!(is_valid_xml_1_0_char('🚀'));
        assert!(is_valid_xml_1_0_char('\u{FFFD}'));
        assert!(!is_valid_xml_1_0_char('\u{FFFE}'));
        assert!(!is_valid_xml_1_0_char('\u{FFFF}'));
    }

    #[test]
    fn xml_escape_and_build_toast_xml_strip_control_chars_and_escape_markup() {
        let dirty = "\x00Hello\x07 <world> & \"friends\" '\x1b[31m'\x0b\x0c\t\n\r中文🚀\u{FFFE}\u{FFFF}";
        let escaped = xml_escape(dirty);
        assert_eq!(
            escaped,
            "Hello &lt;world&gt; &amp; &quot;friends&quot; &apos;[31m&apos;\t\n\r中文🚀"
        );
        assert!(escaped.chars().all(is_valid_xml_1_0_char));

        let xml = build_toast_xml("av:1\x00&\"2", "标题\x07<tag>", "详情\x1b[0m\x08");
        assert!(xml.chars().all(is_valid_xml_1_0_char));
        assert!(xml.contains("launch=\"av:1&amp;&quot;2\""));
        assert!(xml.contains("<text>标题&lt;tag&gt;</text>"));
        assert!(xml.contains("<text>详情[0m</text>"));
    }

    #[test]
    fn router_sanitizes_control_chars_and_falls_back_when_fields_become_empty() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();

        let mut ev = sample_event("waiting_input", "2026-12-11T10:10:00Z");
        ev.title = "\x00\x07\x1b".to_string();
        ev.project = "agent\x08mux\u{FFFF}".to_string();
        ev.detail = "\x0b\x0c\x1f".to_string();

        let action = router.evaluate(&ev, &cfg, false, None).unwrap();
        assert_eq!(action.title, "等待确认 · agentmux");
        assert_eq!(action.body, "[agentmux] 需要人工确认或审批");
        assert!(action.title.chars().all(is_valid_xml_1_0_char));
        assert!(action.body.chars().all(is_valid_xml_1_0_char));

        let mut ev2 = sample_event("done", "2026-12-11T10:11:00Z");
        ev2.title = "Build\x07 OK".to_string();
        ev2.detail = "Exit\x00 code 0\x1b[0m".to_string();
        let action2 = router.evaluate(&ev2, &cfg, false, None).unwrap();
        assert_eq!(action2.title, "任务完成 · Build OK");
        assert_eq!(action2.body, "[agentmux] Exit code 0[0m");
    }

    #[test]
    fn matches_event_rejects_different_tmux_with_same_av_and_does_not_suppress_toast() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();

        // Active session is tmux $12; event comes from duplicate tmux $13 sharing the same av_session_id.
        let active = ActiveSession {
            node_key: "av:antigravity-cli:abc".to_string(),
            tmux_session_id: "$12".to_string(),
            av_session_id: "antigravity-cli:abc".to_string(),
        };
        let mut ev = sample_event("waiting_input", "2026-12-11T10:20:00Z");
        ev.node_key = "tmux:$13:1700000000".to_string();
        ev.tmux_session_id = "$13".to_string();
        ev.av_session_id = "antigravity-cli:abc".to_string();

        assert!(!active.matches_event(&ev));

        // Even while the desktop window is focused on $12, notification for $13 MUST NOT be suppressed.
        let action = router.evaluate(&ev, &cfg, true, Some(&active)).unwrap();
        assert!(action.show_toast);
        assert!(!action.flash_taskbar);
        assert_eq!(action.node_key, "tmux:$13:1700000000");
    }

    #[test]
    fn matches_event_rejects_different_tmux_even_with_same_node_key_and_av() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();

        let active = ActiveSession {
            node_key: "av:antigravity-cli:abc".to_string(),
            tmux_session_id: "$12".to_string(),
            av_session_id: "antigravity-cli:abc".to_string(),
        };
        let mut ev = sample_event("done", "2026-12-11T10:21:00Z");
        ev.node_key = "av:antigravity-cli:abc".to_string();
        ev.tmux_session_id = "$14".to_string();
        ev.av_session_id = "antigravity-cli:abc".to_string();

        assert!(!active.matches_event(&ev));
        let action = router.evaluate(&ev, &cfg, true, Some(&active)).unwrap();
        assert!(action.show_toast);
    }

    #[test]
    fn matches_event_accepts_equal_non_empty_tmux_regardless_of_other_fields() {
        let active = ActiveSession {
            node_key: "tmux:$12:1700000000".to_string(),
            tmux_session_id: " $12 ".to_string(),
            av_session_id: "antigravity-cli:old".to_string(),
        };
        let mut ev = sample_event("done", "2026-12-11T10:22:00Z");
        ev.node_key = "av:antigravity-cli:new".to_string();
        ev.tmux_session_id = "$12".to_string();
        ev.av_session_id = "antigravity-cli:new".to_string();

        assert!(active.matches_event(&ev));
    }

    #[test]
    fn matches_event_falls_back_to_av_or_node_key_only_when_tmux_empty() {
        // Case 1: self.tmux_session_id is empty (or whitespace) while event has tmux_session_id.
        let ev_with_tmux = sample_event("done", "2026-12-11T10:23:00Z");
        assert!(ActiveSession {
            node_key: "other".to_string(),
            tmux_session_id: "   ".to_string(),
            av_session_id: "antigravity-cli:abc".to_string(),
        }
        .matches_event(&ev_with_tmux));
        assert!(ActiveSession {
            node_key: "av:antigravity-cli:abc".to_string(),
            tmux_session_id: String::new(),
            av_session_id: "antigravity-cli:other".to_string(),
        }
        .matches_event(&ev_with_tmux));
        assert!(!ActiveSession {
            node_key: "av:antigravity-cli:other".to_string(),
            tmux_session_id: String::new(),
            av_session_id: "antigravity-cli:other".to_string(),
        }
        .matches_event(&ev_with_tmux));

        // Case 2: event.tmux_session_id is empty (or whitespace) while self has tmux_session_id.
        let mut ev_no_tmux = sample_event("done", "2026-12-11T10:24:00Z");
        ev_no_tmux.tmux_session_id = "  ".to_string();
        assert!(ActiveSession {
            node_key: "other".to_string(),
            tmux_session_id: "$12".to_string(),
            av_session_id: "antigravity-cli:abc".to_string(),
        }
        .matches_event(&ev_no_tmux));
        assert!(ActiveSession {
            node_key: "av:antigravity-cli:abc".to_string(),
            tmux_session_id: "$12".to_string(),
            av_session_id: "antigravity-cli:other".to_string(),
        }
        .matches_event(&ev_no_tmux));
        assert!(!ActiveSession {
            node_key: "av:antigravity-cli:other".to_string(),
            tmux_session_id: "$12".to_string(),
            av_session_id: "antigravity-cli:other".to_string(),
        }
        .matches_event(&ev_no_tmux));

        // Case 3: both tmux_session_id are empty; different av_session_id and node_key -> false.
        assert!(!ActiveSession {
            node_key: "av:antigravity-cli:other".to_string(),
            tmux_session_id: String::new(),
            av_session_id: "antigravity-cli:other".to_string(),
        }
        .matches_event(&ev_no_tmux));
        assert!(!ActiveSession::default().matches_event(&ev_no_tmux));
    }

    #[test]
    fn webview_suspend_status_keeps_the_reason_and_time() {
        let at = UNIX_EPOCH + Duration::from_millis(1_798_000_000_123);
        let ok = WebviewSuspendStatus::new(Ok(()), at);
        assert_eq!((ok.ok, ok.detail, ok.at_unix_ms), (true, None, 1_798_000_000_123));
        let refused = WebviewSuspendStatus::new(Err("refused".to_string()), at);
        assert_eq!((refused.ok, refused.detail.as_deref()), (false, Some("refused")));

        let mut status = NotificationStatusSnapshot::default();
        assert_eq!(status.webview_suspend, None);
        status.webview_suspend = Some(refused);
        let json = serde_json::to_value(&status).unwrap();
        assert_eq!(json["webview_suspend"]["ok"], false);
        assert_eq!(json["webview_suspend"]["at_unix_ms"], 1_798_000_000_123u64);
    }
}
