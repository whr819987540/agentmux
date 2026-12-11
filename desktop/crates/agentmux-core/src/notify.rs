use crate::config::DesktopConfig;
use crate::sse::StateChangedEvent;
use std::collections::{HashSet, VecDeque};

const MAX_DEDUP_ENTRIES: usize = 512;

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
    ) -> Option<NotificationAction> {
        if !event.should_notify {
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

        if window_focused_and_active {
            return None;
        }

        let dedup_key = format!("{}|{}|{}", event.node_key, event.timestamp, event.state);
        if !event.timestamp.is_empty() && self.seen_set.contains(&dedup_key) {
            return None;
        }
        if !event.timestamp.is_empty() {
            self.record_seen(dedup_key);
        }

        let display_name = if !event.title.trim().is_empty() {
            event.title.trim()
        } else if !event.project.trim().is_empty() {
            event.project.trim()
        } else {
            event.node_key.as_str()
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

        let detail = event.detail.trim();
        let body = if !detail.is_empty() {
            if !event.project.trim().is_empty() && event.title.trim() != event.project.trim() {
                format!("[{}] {}", event.project.trim(), detail)
            } else {
                detail.to_string()
            }
        } else if !event.project.trim().is_empty() && event.title.trim() != event.project.trim() {
            format!("[{}] {}", event.project.trim(), fallback_body)
        } else {
            fallback_body
        };

        Some(NotificationAction {
            node_key: event.node_key.clone(),
            title,
            body,
            state: event.state.clone(),
            flash_taskbar: config.flash_taskbar,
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

    #[test]
    fn suppresses_when_window_is_focused_and_active() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let ev = sample_event("waiting_input", "2026-12-11T10:00:00Z");

        assert!(router.evaluate(&ev, &cfg, true).is_none());
        // Still fires once window becomes unfocused because focused evaluation didn't mark it notified.
        let action = router.evaluate(&ev, &cfg, false).unwrap();
        assert!(action.show_toast);
        assert!(action.flash_taskbar);
        assert_eq!(action.title, "等待确认 · Refactor SSE parser");
        assert_eq!(action.body, "[agentmux] Allow running cargo test?");
    }

    #[test]
    fn deduplicates_by_node_key_and_timestamp() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        let ev = sample_event("waiting_input", "2026-12-11T10:00:00Z");

        assert!(router.evaluate(&ev, &cfg, false).is_some());
        assert!(router.evaluate(&ev, &cfg, false).is_none());

        let later = sample_event("waiting_input", "2026-12-11T10:00:05Z");
        assert!(router.evaluate(&later, &cfg, false).is_some());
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
        assert!(router.evaluate(&done_ev, &cfg, false).is_none());

        cfg.notify_on_done = true;
        let action = router.evaluate(&done_ev, &cfg, false).unwrap();
        assert_eq!(action.title, "任务完成 · Refactor SSE parser");
        assert!(!action.flash_taskbar);
        assert!(action.show_toast);
    }

    #[test]
    fn ignores_non_notifiable_states_or_should_notify_false() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();

        let working = sample_event("working", "2026-12-11T10:02:00Z");
        assert!(router.evaluate(&working, &cfg, false).is_none());

        let mut suppressed = sample_event("waiting_input", "2026-12-11T10:03:00Z");
        suppressed.should_notify = false;
        assert!(router.evaluate(&suppressed, &cfg, false).is_none());
    }

    #[test]
    fn dedup_cache_stays_bounded() {
        let mut router = NotificationRouter::new();
        let cfg = DesktopConfig::default();
        for i in 0..(MAX_DEDUP_ENTRIES + 50) {
            let ev = sample_event("waiting_input", &format!("2026-12-11T10:00:{i:04}"));
            assert!(router.evaluate(&ev, &cfg, false).is_some());
        }
        assert_eq!(router.seen_order.len(), MAX_DEDUP_ENTRIES);
        assert_eq!(router.seen_set.len(), MAX_DEDUP_ENTRIES);
    }
}
