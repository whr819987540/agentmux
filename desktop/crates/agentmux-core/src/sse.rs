use crate::config::DesktopConfig;
use crate::notify::{
    toast_tag_for_node, NotificationAction, ToastClick, ToastXmlOptions, TOAST_TAG_SUMMARY,
};
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use std::time::{Duration, Instant};

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SseFrame {
    pub event: String,
    pub data: String,
    pub id: Option<String>,
    pub retry_ms: Option<u64>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StateChangedEvent {
    pub node_key: String,
    #[serde(default)]
    pub tmux_session_id: String,
    #[serde(default)]
    pub av_session_id: String,
    #[serde(default)]
    pub title: String,
    #[serde(default)]
    pub project: String,
    #[serde(default)]
    pub profile_id: String,
    pub state: String,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub unread_done: bool,
    #[serde(default)]
    pub unread_count: usize,
    #[serde(default)]
    pub should_notify: bool,
    #[serde(default)]
    pub timestamp: String,
}

pub fn parse_state_changed(frame: &SseFrame) -> Result<Option<StateChangedEvent>, serde_json::Error> {
    if frame.event != "state_changed" {
        return Ok(None);
    }
    let event: StateChangedEvent = serde_json::from_str(&frame.data)?;
    Ok(Some(event))
}

/// One entry of the `states` map of the server's `snapshot` frame
/// (`internal/state.SessionState`). Only the fields the desktop needs.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct SnapshotSessionState {
    #[serde(default)]
    pub node_key: String,
    #[serde(default)]
    pub tmux_session_id: String,
    #[serde(default)]
    pub state: String,
    #[serde(default)]
    pub detail: String,
    #[serde(default)]
    pub unread_done: bool,
    /// When the server last changed the session (see [`ReplayFilter`]).
    #[serde(default)]
    pub updated_at: String,
}

/// The `snapshot` frame the server sends first on every SSE connection. The (large) `tree`
/// is skipped: only the authoritative per-session states and the pending count are used.
#[derive(Debug, Clone, Default, PartialEq, Eq, Deserialize)]
pub struct SnapshotEvent {
    #[serde(default)]
    pub states: HashMap<String, SnapshotSessionState>,
    #[serde(default)]
    pub unread_count: Option<u64>,
}

/// Parses a `snapshot` frame (R3-M-05). `Ok(None)` for other frames.
pub fn parse_snapshot(frame: &SseFrame) -> Result<Option<SnapshotEvent>, serde_json::Error> {
    if frame.event != "snapshot" {
        return Ok(None);
    }
    let mut snap: SnapshotEvent = serde_json::from_str(&frame.data)?;
    for (key, st) in snap.states.iter_mut() {
        if st.node_key.trim().is_empty() {
            st.node_key = key.clone();
        }
    }
    Ok(Some(snap))
}

/// What a session needs from the user, as far as offline catch-up is concerned.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Attention {
    None,
    Waiting,
    Done,
}

pub(crate) fn attention_of(state: &str, unread_done: bool) -> Attention {
    match state {
        "waiting_input" => Attention::Waiting,
        "done" => Attention::Done,
        _ if unread_done => Attention::Done,
        _ => Attention::None,
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
struct KnownSession {
    tmux_session_id: String,
    attention: Attention,
}

/// A session that needs attention in an offline summary.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SummaryEntry {
    pub node_key: String,
    pub name: String,
}

/// Sessions that started waiting or finished while the desktop was not connected (R3-M-05).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct OfflineSummary {
    pub waiting: Vec<SummaryEntry>,
    pub done: Vec<SummaryEntry>,
    /// First snapshot since the process started (or the server changed): `waiting` lists
    /// every session currently waiting, `done` is empty.
    pub startup: bool,
}

impl OfflineSummary {
    pub fn is_empty(&self) -> bool {
        self.waiting.is_empty() && self.done.is_empty()
    }

    /// One summary toast honoring the waiting/done toggles, or `None`.
    pub fn to_action(&self, config: &DesktopConfig) -> Option<NotificationAction> {
        let waiting: &[SummaryEntry] = if config.notify_on_waiting {
            &self.waiting
        } else {
            &[]
        };
        let done: &[SummaryEntry] = if config.notify_on_done {
            &self.done
        } else {
            &[]
        };
        let total = waiting.len() + done.len();
        if total == 0 {
            return None;
        }
        let first = waiting.first().or(done.first())?;
        let names = |list: &[SummaryEntry]| {
            let mut out = list
                .iter()
                .take(3)
                .map(|e| e.name.clone())
                .collect::<Vec<_>>()
                .join("、");
            if list.len() > 3 {
                out.push_str(&format!(" 等 {} 个", list.len()));
            }
            out
        };
        let mut lines = Vec::new();
        if !waiting.is_empty() {
            lines.push(format!("等待确认：{}", names(waiting)));
        }
        if !done.is_empty() {
            lines.push(format!("已完成：{}", names(done)));
        }
        let title = if self.startup {
            format!("{total} 个会话正在等待确认")
        } else {
            format!("离线期间 {total} 个会话待处理")
        };
        Some(NotificationAction {
            node_key: first.node_key.clone(),
            title,
            body: lines.join("\n"),
            state: "summary".to_string(),
            flash_taskbar: config.flash_taskbar,
            show_toast: true,
            tag: TOAST_TAG_SUMMARY.to_string(),
            click: ToastClick::for_node(&first.node_key),
            options: ToastXmlOptions {
                long_duration: !waiting.is_empty(),
                silent: waiting.is_empty(),
            },
        })
    }
}

/// Result of reconciling a `snapshot` with what the desktop knew before.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SnapshotReconcile {
    pub summary: OfflineSummary,
    /// Sessions that no longer need attention: their toasts can be retracted (R3-M-15).
    pub resolved_tags: Vec<String>,
}

/// Last known attention state of every session (R3-M-05). Before, the desktop ignored the
/// `snapshot` frame entirely, so a session that started waiting during a disconnect, sleep
/// or server restart (its `state_changed` was never received, R2-L-16) never notified.
#[derive(Debug, Default)]
pub struct SessionTracker {
    known: HashMap<String, KnownSession>,
    names: HashMap<String, String>,
    has_baseline: bool,
}

const MAX_TRACKED_NAMES: usize = 2048;

impl SessionTracker {
    pub fn new() -> Self {
        Self::default()
    }

    /// The connection now points at another server/config: start over (the next snapshot
    /// is treated like the first one after start-up).
    pub fn reset(&mut self) {
        *self = Self::default();
    }

    /// Records a `state_changed` event (also remembers the session title for summaries).
    pub fn observe_state_changed(&mut self, ev: &StateChangedEvent) {
        let key = ev.node_key.trim().to_string();
        if key.is_empty() {
            return;
        }
        let title = ev.title.trim();
        let name = if !title.is_empty() { title } else { ev.project.trim() };
        if !name.is_empty() {
            if self.names.len() >= MAX_TRACKED_NAMES && !self.names.contains_key(&key) {
                self.names.clear();
            }
            self.names.insert(key.clone(), name.to_string());
        }
        self.known.insert(
            key,
            KnownSession {
                tmux_session_id: ev.tmux_session_id.trim().to_string(),
                attention: attention_of(&ev.state, ev.unread_done),
            },
        );
    }

    fn name_of(&self, key: &str) -> String {
        self.names
            .get(key)
            .cloned()
            .unwrap_or_else(|| key.to_string())
    }

    /// Replaces the known states with the snapshot and reports what changed meanwhile.
    pub fn reconcile_snapshot(&mut self, snap: &SnapshotEvent) -> SnapshotReconcile {
        let startup = !self.has_baseline;
        let mut next: HashMap<String, KnownSession> = HashMap::with_capacity(snap.states.len());
        let mut summary = OfflineSummary {
            startup,
            ..Default::default()
        };
        let mut keys: Vec<&String> = snap.states.keys().collect();
        keys.sort();
        for key in keys {
            let st = &snap.states[key];
            let tmux = st.tmux_session_id.trim().to_string();
            let attention = attention_of(&st.state, st.unread_done);
            // Like the live router, only tmux-backed sessions notify.
            if !tmux.is_empty() {
                let before = self.known.get(key).map(|k| k.attention);
                let entry = || SummaryEntry {
                    node_key: key.clone(),
                    name: self.name_of(key),
                };
                match attention {
                    Attention::Waiting if startup || before != Some(Attention::Waiting) => {
                        summary.waiting.push(entry());
                    }
                    Attention::Done if !startup && before != Some(Attention::Done) => {
                        summary.done.push(entry());
                    }
                    _ => {}
                }
            }
            next.insert(
                key.clone(),
                KnownSession {
                    tmux_session_id: tmux,
                    attention,
                },
            );
        }
        let resolved_tags = self
            .known
            .iter()
            .filter(|(key, k)| {
                k.attention != Attention::None
                    && next.get(*key).map_or(true, |n| n.attention == Attention::None)
            })
            .map(|(key, _)| toast_tag_for_node(key))
            .collect();
        self.known = next;
        self.has_baseline = true;
        SnapshotReconcile {
            summary,
            resolved_tags,
        }
    }
}

/// A server timestamp, comparable: UTC in Go's `RFC3339Nano`, which cuts trailing zeros off the
/// fraction, so the strings themselves are not.
#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord)]
struct ServerTime {
    seconds: String,
    nanos: u32,
}

impl ServerTime {
    fn parse(raw: &str) -> Option<Self> {
        let utc = raw.trim().strip_suffix('Z')?;
        let (seconds, fraction) = utc.split_once('.').unwrap_or((utc, "0"));
        // "2026-12-24T10:00:00"
        if seconds.len() != 19 || fraction.len() > 9 {
            return None;
        }
        Some(Self {
            seconds: seconds.to_string(),
            nanos: format!("{fraction:0<9}").parse().ok()?,
        })
    }
}

/// How long after a `snapshot` events from before it are expected: the server sends them right
/// behind it. The limit keeps a server clock that was set back from hiding new events for long.
const REPLAY_WINDOW: Duration = Duration::from_secs(10);

/// Recognises events that are older than the `snapshot` they arrive behind (R4F-22).
///
/// The server subscribes a client first and then builds the snapshot, which can take seconds.
/// What changes meanwhile is part of the snapshot and still queued as events. Taken for news,
/// they lead a session through states it has already left, and one that the offline summary
/// has just announced as waiting is announced again.
///
/// Relies on the server (`internal/state/machine.go`): `updated_at` in the snapshot and the
/// `timestamp` of a `state_changed` come from the same clock, read while holding the state
/// machine's lock. An event older than `updated_at` was therefore sent before the snapshot was
/// taken, whatever the client's clock says. The reverse does not hold: the event for a session
/// just bound to a conversation carries the time of the binding, not of its last change, and
/// can be newer than `updated_at` although the snapshot includes it. So "not older" means
/// "unknown", and such an event is handled like any other.
#[derive(Debug, Default)]
pub struct ReplayFilter {
    received: Option<Instant>,
    states: HashMap<String, (KnownSession, ServerTime)>,
    /// Time of the last change in the snapshot.
    newest: Option<ServerTime>,
}

impl ReplayFilter {
    pub fn snapshot_received(&mut self, snap: &SnapshotEvent, now: Instant) {
        self.received = Some(now);
        self.states = snap
            .states
            .iter()
            .filter_map(|(key, st)| {
                let known = KnownSession {
                    tmux_session_id: st.tmux_session_id.trim().to_string(),
                    attention: attention_of(&st.state, st.unread_done),
                };
                Some((key.clone(), (known, ServerTime::parse(&st.updated_at)?)))
            })
            .collect();
        self.newest = self.states.values().map(|(_, at)| at.clone()).max();
    }

    /// Time of `ev` while the events queued behind the snapshot may still arrive.
    fn replayed_at(&self, ev: &StateChangedEvent, now: Instant) -> Option<ServerTime> {
        self.received
            .filter(|at| now.saturating_duration_since(*at) < REPLAY_WINDOW)
            .and_then(|_| ServerTime::parse(&ev.timestamp))
    }

    /// Whether the session has already left the state `ev` reports, according to the snapshot:
    /// ignore the event. One that still applies is not outdated, however old it is, because
    /// the user may not have been told yet.
    pub fn is_outdated(&self, ev: &StateChangedEvent, now: Instant) -> bool {
        let Some(at) = self.replayed_at(ev, now) else {
            return false;
        };
        self.states
            .get(ev.node_key.trim())
            .is_some_and(|(known, changed_at)| {
                at < *changed_at
                    && known.tmux_session_id == ev.tmux_session_id.trim()
                    && known.attention != attention_of(&ev.state, ev.unread_done)
            })
    }

    /// Whether the `unread_count` of `ev` is older than the snapshot. The last change before
    /// the snapshot does not count as older, so the final value is always taken.
    pub fn has_outdated_count(&self, ev: &StateChangedEvent, now: Instant) -> bool {
        self.replayed_at(ev, now)
            .zip(self.newest.as_ref())
            .is_some_and(|(at, newest)| at < *newest)
    }
}

#[derive(Debug, Default)]
pub struct SseParser {
    pending_utf8: Vec<u8>,
    line_buf: String,
    saw_cr: bool,
    event_name: Option<String>,
    data_lines: Vec<String>,
    last_id: Option<String>,
    has_id: bool,
    retry_ms: Option<u64>,
}

impl SseParser {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn push_bytes(&mut self, chunk: &[u8]) -> Vec<SseFrame> {
        if chunk.is_empty() {
            return Vec::new();
        }
        self.pending_utf8.extend_from_slice(chunk);

        let mut text = String::new();
        let mut offset = 0;
        while offset < self.pending_utf8.len() {
            match std::str::from_utf8(&self.pending_utf8[offset..]) {
                Ok(valid) => {
                    text.push_str(valid);
                    offset = self.pending_utf8.len();
                }
                Err(err) => {
                    let valid_up_to = err.valid_up_to();
                    if valid_up_to > 0 {
                        let valid = std::str::from_utf8(
                            &self.pending_utf8[offset..offset + valid_up_to],
                        )
                        .expect("valid_up_to slice must be valid UTF-8");
                        text.push_str(valid);
                        offset += valid_up_to;
                    }
                    match err.error_len() {
                        Some(bad_len) => {
                            text.push('\u{FFFD}');
                            offset += bad_len;
                        }
                        None => {
                            // Incomplete trailing multi-byte sequence; wait for next chunk.
                            break;
                        }
                    }
                }
            }
        }
        self.pending_utf8.drain(..offset);

        self.push_str(&text)
    }

    pub fn push_str(&mut self, input: &str) -> Vec<SseFrame> {
        let mut frames = Vec::new();
        for ch in input.chars() {
            if self.saw_cr {
                self.saw_cr = false;
                if ch == '\n' {
                    continue;
                }
            }

            match ch {
                '\r' => {
                    self.saw_cr = true;
                    let line = std::mem::take(&mut self.line_buf);
                    if let Some(frame) = self.process_line(&line) {
                        frames.push(frame);
                    }
                }
                '\n' => {
                    let line = std::mem::take(&mut self.line_buf);
                    if let Some(frame) = self.process_line(&line) {
                        frames.push(frame);
                    }
                }
                _ => {
                    // Strip UTF-8 BOM only at very beginning of an empty line buffer
                    if ch == '\u{FEFF}' && self.line_buf.is_empty() && self.data_lines.is_empty() && self.event_name.is_none() {
                        continue;
                    }
                    self.line_buf.push(ch);
                }
            }
        }
        frames
    }

    pub fn finish(&mut self) -> Option<SseFrame> {
        if !self.pending_utf8.is_empty() {
            let lossy = String::from_utf8_lossy(&self.pending_utf8).into_owned();
            self.pending_utf8.clear();
            let _ = self.push_str(&lossy);
        }
        if !self.line_buf.is_empty() {
            let line = std::mem::take(&mut self.line_buf);
            if let Some(frame) = self.process_line(&line) {
                return Some(frame);
            }
        }
        self.dispatch_frame()
    }

    fn process_line(&mut self, line: &str) -> Option<SseFrame> {
        if line.is_empty() {
            return self.dispatch_frame();
        }
        if line.starts_with(':') {
            return None;
        }

        let (field, value) = match line.split_once(':') {
            Some((f, rest)) => (f, rest.strip_prefix(' ').unwrap_or(rest)),
            None => (line, ""),
        };

        match field {
            "event" => {
                self.event_name = Some(value.to_string());
            }
            "data" => {
                self.data_lines.push(value.to_string());
            }
            "id" => {
                if !value.contains('\0') {
                    self.last_id = Some(value.to_string());
                    self.has_id = true;
                }
            }
            "retry" => {
                if !value.is_empty() && value.chars().all(|c| c.is_ascii_digit()) {
                    if let Ok(ms) = value.parse::<u64>() {
                        self.retry_ms = Some(ms);
                    }
                }
            }
            _ => {}
        }
        None
    }

    fn dispatch_frame(&mut self) -> Option<SseFrame> {
        let has_payload =
            !self.data_lines.is_empty() || self.event_name.is_some() || self.has_id || self.retry_ms.is_some();
        if !has_payload {
            return None;
        }

        let event = self
            .event_name
            .take()
            .unwrap_or_else(|| "message".to_string());
        let data = std::mem::take(&mut self.data_lines).join("\n");
        let id = if self.has_id {
            self.last_id.clone()
        } else {
            None
        };
        self.has_id = false;
        let retry_ms = self.retry_ms.take();

        if data.is_empty() && event == "message" && id.is_none() {
            return None;
        }

        Some(SseFrame {
            event,
            data,
            id,
            retry_ms,
        })
    }
}

#[derive(Debug, Clone)]
pub struct ReconnectBackoff {
    initial: Duration,
    max: Duration,
    current: Duration,
    attempts: u32,
}

impl Default for ReconnectBackoff {
    fn default() -> Self {
        Self::new(Duration::from_secs(1), Duration::from_secs(30))
    }
}

impl ReconnectBackoff {
    pub fn new(initial: Duration, max: Duration) -> Self {
        let initial = initial.max(Duration::from_millis(100));
        let max = max.max(initial);
        Self {
            initial,
            max,
            current: initial,
            attempts: 0,
        }
    }

    pub fn next_delay(&mut self) -> Duration {
        let delay = self.current.min(self.max);
        self.attempts = self.attempts.saturating_add(1);
        self.current = self.current.saturating_mul(2).min(self.max);
        delay
    }

    pub fn reset(&mut self) {
        self.current = self.initial;
        self.attempts = 0;
    }

    pub fn attempts(&self) -> u32 {
        self.attempts
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_multiline_data_and_crlf_and_comments() {
        let mut parser = SseParser::new();
        let raw = concat!(
            ": keep-alive comment\r\n",
            "id: 42\r\n",
            "event: state_changed\r\n",
            "data: {\"node_key\":\"av:1\",",
            "\r\n",
            "data: \"state\":\"waiting_input\"}\r\n",
            "\r\n"
        );
        let frames = parser.push_str(raw);
        assert_eq!(frames.len(), 1);
        assert_eq!(frames[0].event, "state_changed");
        assert_eq!(frames[0].id.as_deref(), Some("42"));
        assert_eq!(
            frames[0].data,
            "{\"node_key\":\"av:1\",\n\"state\":\"waiting_input\"}"
        );
    }

    #[test]
    fn handles_chunked_multibyte_utf8_boundaries() {
        let mut parser = SseParser::new();
        let payload = "event: state_changed\ndata: {\"node_key\":\"tmux:$1:1\",\"state\":\"waiting_input\",\"title\":\"中文标题 🚀\",\"should_notify\":true}\n\n";
        let bytes = payload.as_bytes();
        let mut collected = Vec::new();
        // Feed 3 bytes at a time to split multi-byte UTF-8 characters across chunks.
        for chunk in bytes.chunks(3) {
            collected.extend(parser.push_bytes(chunk));
        }
        assert_eq!(collected.len(), 1);
        let ev = parse_state_changed(&collected[0]).unwrap().unwrap();
        assert_eq!(ev.title, "中文标题 🚀");
        assert_eq!(ev.state, "waiting_input");
        assert!(ev.should_notify);
    }

    #[test]
    fn ignores_non_state_changed_frames() {
        let mut parser = SseParser::new();
        let frames = parser.push_str("event: heartbeat\ndata: {\"ts\":\"2026-12-11T00:00:00Z\"}\n\n");
        assert_eq!(frames.len(), 1);
        assert!(parse_state_changed(&frames[0]).unwrap().is_none());
    }

    fn snapshot_frame(json: &str) -> SseFrame {
        SseFrame {
            event: "snapshot".to_string(),
            data: json.to_string(),
            id: None,
            retry_ms: None,
        }
    }

    fn state_event(key: &str, tmux: &str, state: &str, title: &str) -> StateChangedEvent {
        StateChangedEvent {
            node_key: key.to_string(),
            tmux_session_id: tmux.to_string(),
            av_session_id: String::new(),
            title: title.to_string(),
            project: String::new(),
            profile_id: String::new(),
            state: state.to_string(),
            detail: String::new(),
            unread_done: false,
            unread_count: 0,
            should_notify: true,
            timestamp: String::new(),
        }
    }

    #[test]
    fn parses_snapshot_states_and_skips_the_tree() {
        let frame = snapshot_frame(
            r#"{"tree":{"roots":[{"big":"x"}]},"unread_count":2,"states":{"tmux:$1:1":{"node_key":"tmux:$1:1","tmux_session_id":"$1","agent_type":"claude","state":"waiting_input","unread_done":false,"updated_at":"t"},"av:x":{"state":"done","unread_done":true}}}"#,
        );
        let snap = parse_snapshot(&frame).unwrap().unwrap();
        assert_eq!(snap.unread_count, Some(2));
        assert_eq!(snap.states.len(), 2);
        assert_eq!(snap.states["tmux:$1:1"].state, "waiting_input");
        assert_eq!(snap.states["av:x"].node_key, "av:x", "missing node_key falls back to the map key");
        assert!(parse_snapshot(&SseFrame { event: "heartbeat".into(), data: "{}".into(), id: None, retry_ms: None })
            .unwrap()
            .is_none());
        // A states-only snapshot (Build failed or timed out on the server) parses too.
        let states_only = parse_snapshot(&snapshot_frame(r#"{"states":{},"unread_count":0}"#)).unwrap().unwrap();
        assert!(states_only.states.is_empty());
    }

    #[test]
    fn reconnect_snapshot_reports_sessions_that_started_waiting_while_offline() {
        // R3-M-05: only `state_changed` was handled, so a session that started waiting during a
        // disconnect never produced a toast after reconnecting.
        let mut tracker = SessionTracker::new();
        let first = parse_snapshot(&snapshot_frame(
            r#"{"states":{"tmux:$1:1":{"tmux_session_id":"$1","state":"working"},"tmux:$2:1":{"tmux_session_id":"$2","state":"waiting_input"},"tmux:$3:1":{"tmux_session_id":"$3","state":"done","unread_done":true}}}"#,
        ))
        .unwrap()
        .unwrap();
        let startup = tracker.reconcile_snapshot(&first);
        assert!(startup.summary.startup);
        assert_eq!(
            startup.summary.waiting.iter().map(|e| e.node_key.as_str()).collect::<Vec<_>>(),
            vec!["tmux:$2:1"],
            "start-up lists what is waiting now"
        );
        assert!(startup.summary.done.is_empty(), "old done sessions are not re-announced at start-up");

        tracker.observe_state_changed(&state_event("tmux:$1:1", "$1", "working", "Build API"));

        // Disconnected; meanwhile $1 started waiting, $2 was approved and finished, $4 appeared.
        let after = parse_snapshot(&snapshot_frame(
            r#"{"states":{"tmux:$1:1":{"tmux_session_id":"$1","state":"waiting_input"},"tmux:$2:1":{"tmux_session_id":"$2","state":"done","unread_done":true},"tmux:$3:1":{"tmux_session_id":"$3","state":"done","unread_done":true},"tmux:$4:1":{"tmux_session_id":"$4","state":"waiting_input"},"av:only":{"state":"waiting_input"}}}"#,
        ))
        .unwrap()
        .unwrap();
        let rec = tracker.reconcile_snapshot(&after);
        assert!(!rec.summary.startup);
        let waiting: Vec<_> = rec.summary.waiting.iter().map(|e| e.node_key.as_str()).collect();
        assert_eq!(waiting, vec!["tmux:$1:1", "tmux:$4:1"], "non-tmux sessions never notify");
        assert_eq!(rec.summary.waiting[0].name, "Build API", "titles come from earlier events");
        let done: Vec<_> = rec.summary.done.iter().map(|e| e.node_key.as_str()).collect();
        assert_eq!(done, vec!["tmux:$2:1"], "$3 was already done before");

        let cfg = DesktopConfig::default();
        let action = rec.summary.to_action(&cfg).unwrap();
        assert_eq!(action.title, "离线期间 3 个会话待处理");
        assert_eq!(action.body, "等待确认：Build API、tmux:$4:1\n已完成：tmux:$2:1");
        assert_eq!(action.click, ToastClick::Node("tmux:$1:1".to_string()));
        assert!(action.options.long_duration);

        // Toggles are honored.
        let only_done = DesktopConfig { notify_on_waiting: false, ..Default::default() };
        assert_eq!(rec.summary.to_action(&only_done).unwrap().title, "离线期间 1 个会话待处理");
        let none = DesktopConfig { notify_on_waiting: false, notify_on_done: false, ..Default::default() };
        assert!(rec.summary.to_action(&none).is_none());

        // An identical snapshot right after reports nothing new.
        let again = tracker.reconcile_snapshot(&after);
        assert!(again.summary.is_empty());
        assert!(again.resolved_tags.is_empty());
    }

    #[test]
    fn snapshot_reports_resolved_sessions_for_toast_retraction() {
        let mut tracker = SessionTracker::new();
        tracker.reconcile_snapshot(&parse_snapshot(&snapshot_frame(
            r#"{"states":{"tmux:$1:1":{"tmux_session_id":"$1","state":"waiting_input"},"tmux:$2:1":{"tmux_session_id":"$2","state":"done"}}}"#,
        )).unwrap().unwrap());
        let rec = tracker.reconcile_snapshot(&parse_snapshot(&snapshot_frame(
            r#"{"states":{"tmux:$1:1":{"tmux_session_id":"$1","state":"working"}}}"#,
        )).unwrap().unwrap());
        let mut tags = rec.resolved_tags.clone();
        tags.sort();
        let mut expected = vec![toast_tag_for_node("tmux:$1:1"), toast_tag_for_node("tmux:$2:1")];
        expected.sort();
        assert_eq!(tags, expected);
    }

    #[test]
    fn reset_makes_the_next_snapshot_a_startup_one() {
        let mut tracker = SessionTracker::new();
        let snap = parse_snapshot(&snapshot_frame(
            r#"{"states":{"tmux:$1:1":{"tmux_session_id":"$1","state":"waiting_input"}}}"#,
        )).unwrap().unwrap();
        tracker.reconcile_snapshot(&snap);
        assert!(tracker.reconcile_snapshot(&snap).summary.is_empty());
        tracker.reset();
        let rec = tracker.reconcile_snapshot(&snap);
        assert!(rec.summary.startup);
        assert_eq!(rec.summary.waiting.len(), 1);
        assert_eq!(rec.summary.to_action(&DesktopConfig::default()).unwrap().title, "1 个会话正在等待确认");
    }

    /// `state_changed` of session `$n` at second `at` of the server clock.
    fn event_at(n: u32, state: &str, at: &str) -> StateChangedEvent {
        StateChangedEvent {
            timestamp: format!("2026-12-24T10:00:{at}Z"),
            should_notify: matches!(state, "waiting_input" | "done"),
            ..state_event(&format!("tmux:${n}:1"), &format!("${n}"), state, "")
        }
    }

    fn snapshot_at(sessions: &[(u32, &str, &str)]) -> SnapshotEvent {
        let states: serde_json::Map<_, _> = sessions
            .iter()
            .map(|(n, state, at)| {
                (
                    format!("tmux:${n}:1"),
                    serde_json::json!({
                        "tmux_session_id": format!("${n}"),
                        "state": state,
                        "updated_at": format!("2026-12-24T10:00:{at}Z"),
                    }),
                )
            })
            .collect();
        let json = serde_json::json!({ "states": states }).to_string();
        parse_snapshot(&snapshot_frame(&json)).unwrap().unwrap()
    }

    #[test]
    fn a_summarised_session_is_not_announced_again_by_events_from_before_the_snapshot() {
        // R4F-22: while the server built the snapshot, the session asked, was approved and
        // asked again. All of that is queued behind the snapshot.
        let snap = snapshot_at(&[(1, "waiting_input", "03.25")]);
        let queued = [
            event_at(1, "waiting_input", "01"),
            event_at(1, "working", "02.5"),
            event_at(1, "waiting_input", "03.25"),
        ];
        let cfg = DesktopConfig::default();
        let now = Instant::now();
        let mut router = crate::notify::NotificationRouter::new();
        let mut replay = ReplayFilter::default();
        replay.snapshot_received(&snap, now);
        router.sync_snapshot(&snap);
        router.mark_notified("tmux:$1:1", "waiting_input", now);

        let mut announce = |ev: &StateChangedEvent| {
            !replay.is_outdated(ev, now)
                && router.evaluate_at(ev, &cfg, false, None, now).is_some()
        };
        for ev in &queued {
            assert!(!announce(ev), "{} at {}", ev.state, ev.timestamp);
        }
        // What happens after the snapshot is news.
        assert!(!announce(&event_at(1, "working", "04")));
        assert!(announce(&event_at(1, "waiting_input", "04.000000001")));
    }

    #[test]
    fn a_change_during_the_first_connect_is_announced_once_if_it_still_applies() {
        // R4F-22: the workbench is on screen, so the first snapshot is only the baseline.
        let announced = |snap: SnapshotEvent, queued: &[StateChangedEvent]| {
            let now = Instant::now();
            let mut tracker = SessionTracker::new();
            let mut router = crate::notify::NotificationRouter::new();
            let mut replay = ReplayFilter::default();
            router.sync_snapshot(&snap);
            replay.snapshot_received(&snap, now);
            assert!(tracker.reconcile_snapshot(&snap).summary.startup);

            let cfg = DesktopConfig::default();
            let mut states = Vec::new();
            for ev in queued {
                if replay.is_outdated(ev, now) {
                    continue;
                }
                tracker.observe_state_changed(ev);
                states.extend(router.evaluate_at(ev, &cfg, false, None, now).map(|a| a.state));
            }
            // The replay must not have moved the known states back: the same snapshot again
            // (a reconnect) has nothing to report.
            let again = tracker.reconcile_snapshot(&snap);
            assert!(again.summary.is_empty() && again.resolved_tags.is_empty(), "{again:?}");
            states
        };

        for state in ["waiting_input", "done"] {
            // Still waiting / finished at the snapshot: exactly one notification.
            assert_eq!(
                announced(snapshot_at(&[(1, state, "02")]), &[event_at(1, state, "02")]),
                [state]
            );
            // Also when it went back and forth meanwhile.
            assert_eq!(
                announced(
                    snapshot_at(&[(1, state, "03")]),
                    &[event_at(1, state, "01"), event_at(1, "working", "02"), event_at(1, state, "03")],
                ),
                [state]
            );
            // Handled before the snapshot: the old event is no news.
            assert!(announced(
                snapshot_at(&[(1, "working", "03")]),
                &[event_at(1, state, "02"), event_at(1, "working", "03")],
            )
            .is_empty());
        }
    }

    #[test]
    fn a_session_bound_before_the_snapshot_is_announced_once() {
        // Its event has the time of the binding (05), later than `updated_at` (02): the filter
        // cannot tell that it is from before the snapshot, and must not guess.
        let snap = snapshot_at(&[(1, "waiting_input", "02"), (2, "working", "04")]);
        let bound = event_at(1, "waiting_input", "05");
        let now = Instant::now();
        let mut replay = ReplayFilter::default();
        replay.snapshot_received(&snap, now);
        assert!(!replay.is_outdated(&bound, now));
        assert!(!replay.has_outdated_count(&bound, now));

        let cfg = DesktopConfig::default();
        // First connect, nothing summarised: the event is the only announcement.
        let mut router = crate::notify::NotificationRouter::new();
        router.sync_snapshot(&snap);
        assert!(router.evaluate_at(&bound, &cfg, false, None, now).is_some());
        assert!(router.evaluate_at(&bound, &cfg, false, None, now).is_none());
        // Reconnect: the summary was the announcement.
        let mut router = crate::notify::NotificationRouter::new();
        router.sync_snapshot(&snap);
        router.mark_notified("tmux:$1:1", "waiting_input", now);
        assert!(router.evaluate_at(&bound, &cfg, false, None, now).is_none());

        // Approved between the binding and the snapshot: that change is newer than both.
        replay.snapshot_received(&snapshot_at(&[(1, "working", "06")]), now);
        assert!(replay.is_outdated(&bound, now));
    }

    #[test]
    fn only_states_the_session_has_left_are_outdated() {
        let now = Instant::now();
        let mut replay = ReplayFilter::default();
        assert!(!replay.is_outdated(&event_at(1, "working", "00"), now), "no snapshot yet");
        replay.snapshot_received(
            &snapshot_at(&[(1, "waiting_input", "05"), (2, "working", "09.1")]),
            now,
        );
        // Not summarised (the window was in front): the event is the only announcement.
        assert!(!replay.is_outdated(&event_at(1, "waiting_input", "01"), now));
        assert!(replay.is_outdated(&event_at(1, "working", "04.999999999"), now));
        assert!(replay.is_outdated(&event_at(2, "done", "09.09"), now), "as numbers, 09.09 < 09.1");
        // Same time or newer, another session, unknown time: never dropped.
        assert!(!replay.is_outdated(&event_at(1, "working", "05"), now));
        assert!(!replay.is_outdated(&event_at(2, "done", "09.11"), now));
        assert!(!replay.is_outdated(&event_at(3, "waiting_input", "01"), now));
        let mut reused_key = event_at(1, "working", "01");
        reused_key.tmux_session_id = "$7".to_string();
        assert!(!replay.is_outdated(&reused_key, now));
        for timestamp in ["", "t", "2026-12-24T10:00:01+08:00", "2026-12-24T10:00:01.xZ"] {
            let mut ev = event_at(1, "working", "01");
            ev.timestamp = timestamp.to_string();
            assert!(!replay.is_outdated(&ev, now), "{timestamp:?}");
        }
        // The server clock was set back later on: only the first seconds are affected.
        let later = now + REPLAY_WINDOW;
        assert!(!replay.is_outdated(&event_at(1, "working", "01"), later));
        assert!(!replay.has_outdated_count(&event_at(1, "working", "01"), later));

        // An older server without `updated_at`.
        let mut old_server = snapshot_at(&[(1, "waiting_input", "05")]);
        old_server.states.values_mut().for_each(|st| st.updated_at.clear());
        replay.snapshot_received(&old_server, now);
        assert!(!replay.is_outdated(&event_at(1, "working", "01"), now));
        assert!(!replay.has_outdated_count(&event_at(1, "working", "01"), now));
    }

    #[test]
    fn a_pending_count_from_before_the_snapshot_is_recognised() {
        // `$2` became idle (nothing pending) before `$1` started waiting. The old zero must
        // not retract the summary about `$1`.
        let now = Instant::now();
        let mut replay = ReplayFilter::default();
        replay.snapshot_received(&snapshot_at(&[(1, "waiting_input", "03"), (2, "idle", "02")]), now);
        let idle = event_at(2, "idle", "02");
        assert!(!replay.is_outdated(&idle, now), "still its state");
        assert!(replay.has_outdated_count(&idle, now));
        assert!(!replay.has_outdated_count(&event_at(1, "waiting_input", "03"), now));
        assert!(!replay.has_outdated_count(&event_at(2, "working", "03.5"), now));
    }

    #[test]
    fn reconnect_backoff_doubles_and_caps_at_30s() {
        let mut backoff = ReconnectBackoff::default();
        assert_eq!(backoff.next_delay(), Duration::from_secs(1));
        assert_eq!(backoff.next_delay(), Duration::from_secs(2));
        assert_eq!(backoff.next_delay(), Duration::from_secs(4));
        assert_eq!(backoff.next_delay(), Duration::from_secs(8));
        assert_eq!(backoff.next_delay(), Duration::from_secs(16));
        assert_eq!(backoff.next_delay(), Duration::from_secs(30));
        assert_eq!(backoff.next_delay(), Duration::from_secs(30));
        assert_eq!(backoff.attempts(), 7);

        backoff.reset();
        assert_eq!(backoff.attempts(), 0);
        assert_eq!(backoff.next_delay(), Duration::from_secs(1));
    }

    #[test]
    fn handles_one_byte_utf8_and_split_crlf_and_bom() {
        let mut parser = SseParser::new();
        let payload = "\u{FEFF}event: state_changed\r\ndata: {\"node_key\":\"tmux:$1:1\",\"state\":\"done\",\"title\":\"测试🚀\",\"should_notify\":true}\r\n\r\n";
        let mut collected = Vec::new();
        for b in payload.as_bytes() {
            collected.extend(parser.push_bytes(&[*b]));
        }
        assert_eq!(collected.len(), 1);
        let ev = parse_state_changed(&collected[0]).unwrap().unwrap();
        assert_eq!(ev.title, "测试🚀");
        assert_eq!(ev.state, "done");
    }
}
