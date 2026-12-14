use crate::config::DesktopConfig;
use crate::sse::StateChangedEvent;
use serde::{Deserialize, Serialize};
use std::collections::{HashSet, VecDeque};

const MAX_DEDUP_ENTRIES: usize = 512;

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
    format!(
        "<toast activationType=\"foreground\" launch=\"{}\"><visual><binding template=\"ToastGeneric\"><text>{}</text><text>{}</text></binding></visual></toast>",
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
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NotificationAction {
    pub node_key: String,
    pub title: String,
    pub body: String,
    pub state: String,
    pub flash_taskbar: bool,
    pub show_toast: bool,
}

#[derive(Debug, Default)]
pub struct NotificationRouter {
    seen_order: VecDeque<String>,
    seen_set: HashSet<String>,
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

        let dedup_key = format!("{}|{}|{}", event.node_key, event.timestamp, event.state);
        if !event.timestamp.is_empty() && self.seen_set.contains(&dedup_key) {
            return None;
        }
        if !event.timestamp.is_empty() {
            self.record_seen(dedup_key);
        }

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
        })
    }

    fn record_seen(&mut self, key: String) {
        if self.seen_set.insert(key.clone()) {
            self.seen_order.push_back(key);
            while self.seen_order.len() > MAX_DEDUP_ENTRIES {
                if let Some(evicted) = self.seen_order.pop_front() {
                    self.seen_set.remove(&evicted);
                }
            }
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
    fn deduplicates_by_node_key_and_timestamp() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let ev = sample_event("waiting_input", "2026-12-11T10:00:00Z");

        assert!(router.evaluate(&ev, &cfg, false, None).is_some());
        assert!(router.evaluate(&ev, &cfg, false, None).is_none());

        let later = sample_event("waiting_input", "2026-12-11T10:00:05Z");
        assert!(router.evaluate(&later, &cfg, false, None).is_some());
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
            let ev = sample_event("waiting_input", &format!("2026-12-11T10:00:{i:04}"));
            assert!(router.evaluate(&ev, &cfg, false, None).is_some());
        }
        assert_eq!(router.seen_order.len(), MAX_DEDUP_ENTRIES);
        assert_eq!(router.seen_set.len(), MAX_DEDUP_ENTRIES);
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
}
