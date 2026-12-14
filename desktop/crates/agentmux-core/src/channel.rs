//! Health of the background notification channel (the desktop SSE subscription) and the
//! state derived from it for the tray and the remote main window (R3-H-04, R3-M-14, R3-M-15).

use serde::{Deserialize, Serialize};
use std::time::{Duration, Instant};

/// Consecutive failures of a kind that will not fix itself (401, TLS, redirect) before the
/// user is alerted. One failure can be a race with a token rotation or a server restart.
pub const PERSISTENT_FAILURE_ALERT_THRESHOLD: u32 = 2;

/// How long the channel may be down for transient reasons (network, timeouts, 5xx) before
/// the user is alerted. Sleep/resume and server restarts usually recover well within this.
pub const OFFLINE_ALERT_AFTER: Duration = Duration::from_secs(120);

/// State of the notification channel, serialized as the `channel_state` field of the
/// `agentmux://notification-status` payload (contract with the Web UI, R3-H-04).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ChannelState {
    /// No auth token configured: the channel is not started.
    Unconfigured,
    /// First connection attempt since start or reconfiguration.
    Connecting,
    Connected,
    /// Transient failure (network, timeout, stream dropped, 5xx); retrying with backoff.
    Reconnecting,
    /// HTTP 401/403: the token in `desktop.toml` is rejected.
    AuthFailed,
    /// Certificate / TLS handshake failure.
    TlsError,
    /// The server answered with a redirect (service moved, R3-H-02).
    Redirected,
    /// The server answered but not like an AgentMux SSE endpoint (4xx, wrong content type).
    Error,
}

impl ChannelState {
    pub fn as_str(self) -> &'static str {
        match self {
            ChannelState::Unconfigured => "unconfigured",
            ChannelState::Connecting => "connecting",
            ChannelState::Connected => "connected",
            ChannelState::Reconnecting => "reconnecting",
            ChannelState::AuthFailed => "auth_failed",
            ChannelState::TlsError => "tls_error",
            ChannelState::Redirected => "redirected",
            ChannelState::Error => "error",
        }
    }

    /// Short Chinese label for the tray menu / tooltip.
    pub fn label(self) -> &'static str {
        match self {
            ChannelState::Unconfigured => "未配置访问令牌",
            ChannelState::Connecting => "连接中",
            ChannelState::Connected => "已连接",
            ChannelState::Reconnecting => "重连中",
            ChannelState::AuthFailed => "令牌被拒绝",
            ChannelState::TlsError => "证书错误",
            ChannelState::Redirected => "服务已迁移",
            ChannelState::Error => "连接异常",
        }
    }
}

/// Why one connection attempt failed.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ChannelFailure {
    Auth,
    Tls,
    Redirect,
    /// The server answered something that is not an AgentMux SSE stream.
    BadResponse,
    /// Network error, timeout, 5xx, stream dropped: expected to recover on its own.
    Transient,
}

impl ChannelFailure {
    /// Classifies a non-success HTTP status of the SSE request.
    pub fn from_http_status(status: u16) -> Self {
        match status {
            401 | 403 => ChannelFailure::Auth,
            300..=399 => ChannelFailure::Redirect,
            500..=599 | 408 | 429 => ChannelFailure::Transient,
            _ => ChannelFailure::BadResponse,
        }
    }

    fn state(self) -> ChannelState {
        match self {
            ChannelFailure::Auth => ChannelState::AuthFailed,
            ChannelFailure::Tls => ChannelState::TlsError,
            ChannelFailure::Redirect => ChannelState::Redirected,
            ChannelFailure::BadResponse => ChannelState::Error,
            ChannelFailure::Transient => ChannelState::Reconnecting,
        }
    }

    fn is_persistent(self) -> bool {
        !matches!(self, ChannelFailure::Transient)
    }
}

/// Raised once per outage when the user should be told that notifications stopped.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ChannelAlert {
    pub state: ChannelState,
    pub detail: String,
}

/// Tracks the notification channel across reconnects and decides when an outage deserves
/// an alert (R3-H-04). Before, errors only landed in the settings page while the SSE loop
/// retried forever, so a rotated token or a broken certificate silenced every toast without
/// any visible sign.
#[derive(Debug, Clone)]
pub struct ChannelHealth {
    state: ChannelState,
    detail: Option<String>,
    consecutive_persistent: u32,
    down_since: Option<Instant>,
    alerted: bool,
}

impl Default for ChannelHealth {
    fn default() -> Self {
        Self {
            state: ChannelState::Connecting,
            detail: None,
            consecutive_persistent: 0,
            down_since: None,
            alerted: false,
        }
    }
}

impl ChannelHealth {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn state(&self) -> ChannelState {
        self.state
    }

    pub fn detail(&self) -> Option<&str> {
        self.detail.as_deref()
    }

    /// `true` while an alert is standing for the current outage: the tray shows "通知已断开"
    /// and the Web UI shows its banner (`channel_alert` in the status payload).
    pub fn alert_active(&self) -> bool {
        self.alerted
    }

    /// No token configured: nothing to alert about (the settings window is shown instead).
    pub fn on_unconfigured(&mut self) {
        *self = Self {
            state: ChannelState::Unconfigured,
            ..Self::default()
        };
    }

    /// The connection settings changed: forget the previous outage.
    pub fn on_reconfigured(&mut self) {
        *self = Self::default();
    }

    /// A connection attempt starts. Keeps a failure state (and its detail) visible while the
    /// retry is in flight so the UI does not flicker between "error" and "connecting".
    pub fn on_attempt(&mut self) {
        if matches!(
            self.state,
            ChannelState::Unconfigured | ChannelState::Connected
        ) {
            self.state = ChannelState::Connecting;
            self.detail = None;
        }
    }

    /// The SSE response was accepted. Returns `true` when this ends an alerted outage.
    pub fn on_connected(&mut self) -> bool {
        let recovered = self.alerted;
        self.state = ChannelState::Connected;
        self.detail = None;
        self.consecutive_persistent = 0;
        self.down_since = None;
        self.alerted = false;
        recovered
    }

    /// A connection attempt failed or an established stream ended. Returns an alert the
    /// first time the outage crosses the threshold for its kind.
    pub fn on_failure(
        &mut self,
        kind: ChannelFailure,
        detail: impl Into<String>,
        now: Instant,
    ) -> Option<ChannelAlert> {
        let detail = detail.into();
        self.state = kind.state();
        self.detail = Some(detail.clone());
        let down_since = *self.down_since.get_or_insert(now);
        if kind.is_persistent() {
            self.consecutive_persistent = self.consecutive_persistent.saturating_add(1);
        } else {
            self.consecutive_persistent = 0;
        }
        if self.alerted {
            return None;
        }
        let should_alert = if kind.is_persistent() {
            self.consecutive_persistent >= PERSISTENT_FAILURE_ALERT_THRESHOLD
        } else {
            now.saturating_duration_since(down_since) >= OFFLINE_ALERT_AFTER
        };
        if !should_alert {
            return None;
        }
        self.alerted = true;
        Some(ChannelAlert {
            state: self.state,
            detail,
        })
    }
}

/// Toast text for a channel alert (R3-H-04). Clicking it opens the settings page.
pub fn channel_alert_toast(alert: &ChannelAlert) -> (String, String) {
    let hint = match alert.state {
        ChannelState::AuthFailed => "桌面端保存的访问令牌被服务端拒绝，点击打开设置更新令牌。",
        ChannelState::TlsError => "无法验证服务端证书，点击打开设置检查证书配置。",
        ChannelState::Redirected => "远端服务地址已变化，点击打开设置改用新地址。",
        _ => "点击打开设置查看原因。恢复连接后会自动补报离线期间的待处理会话。",
    };
    (
        "AgentMux 通知已断开".to_string(),
        format!("{hint}\n{}", alert.detail),
    )
}

/// "Pause notifications for N minutes" from the tray (R3-M-15).
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct MuteState {
    until: Option<Instant>,
}

impl MuteState {
    pub fn mute_for(&mut self, duration: Duration, now: Instant) {
        self.until = Some(now + duration);
    }

    pub fn clear(&mut self) {
        self.until = None;
    }

    pub fn is_muted(&self, now: Instant) -> bool {
        self.until.is_some_and(|until| now < until)
    }

    /// Remaining mute time, `None` when not muted.
    pub fn remaining(&self, now: Instant) -> Option<Duration> {
        self.until
            .filter(|until| now < *until)
            .map(|until| until.saturating_duration_since(now))
    }
}

/// Which badge the tray icon carries (R3-M-14).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum TrayBadge {
    None,
    /// Sessions wait for the user (unread / waiting).
    Pending,
    /// The notification channel is down (alert standing).
    Offline,
}

/// Everything the tray shows; recomputed on every status change and applied only when it
/// differs from what is already shown.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TrayView {
    pub tooltip: String,
    pub status_line: String,
    pub badge: TrayBadge,
    pub muted: bool,
}

/// Windows limits `NOTIFYICONDATA.szTip` to 128 UTF-16 units including the terminator.
const MAX_TOOLTIP_CHARS: usize = 120;

fn truncate_chars(raw: &str, max: usize) -> String {
    if raw.chars().count() <= max {
        return raw.to_string();
    }
    let mut out: String = raw.chars().take(max.saturating_sub(1)).collect();
    out.push('…');
    out
}

/// Builds the tray tooltip, status menu line and badge (R3-M-14). Before, the tray icon and
/// tooltip were static, so a window hidden to the tray gave no sign of waiting sessions or a
/// dead notification channel (`FlashWindowEx` on a hidden window does nothing).
pub fn tray_view(
    state: ChannelState,
    alert: bool,
    unread_count: Option<u64>,
    mute_remaining: Option<Duration>,
) -> TrayView {
    let pending = unread_count.unwrap_or(0);
    let channel = if alert {
        format!("通知已断开（{}）", state.label())
    } else {
        format!("通知{}", state.label())
    };
    let mut status_line = channel.clone();
    if pending > 0 {
        status_line.push_str(&format!(" · {pending} 个待处理"));
    }
    if let Some(left) = mute_remaining {
        let minutes = left.as_secs().div_ceil(60).max(1);
        status_line.push_str(&format!(" · 已暂停 {minutes} 分钟"));
    }

    let tooltip = if alert {
        format!("AgentMux · {channel}")
    } else if pending > 0 {
        format!("AgentMux · {pending} 个会话待处理")
    } else {
        "AgentMux".to_string()
    };
    let tooltip = if mute_remaining.is_some() {
        format!("{tooltip} · 通知已暂停")
    } else {
        tooltip
    };

    let badge = if alert {
        TrayBadge::Offline
    } else if pending > 0 {
        TrayBadge::Pending
    } else {
        TrayBadge::None
    };
    TrayView {
        tooltip: truncate_chars(&tooltip, MAX_TOOLTIP_CHARS),
        status_line,
        badge,
        muted: mute_remaining.is_some(),
    }
}

/// Draws a filled status dot with a dark ring into the bottom-right corner of an RGBA icon
/// (R3-M-14). Generated at runtime from the existing app icon, so no extra image assets are
/// shipped. Returns `None` when `rgba` does not match `width * height * 4`.
pub fn badge_rgba(rgba: &[u8], width: u32, height: u32, badge: TrayBadge) -> Option<Vec<u8>> {
    let (w, h) = (width as usize, height as usize);
    if w == 0 || h == 0 || rgba.len() != w * h * 4 {
        return None;
    }
    let mut out = rgba.to_vec();
    let color: [u8; 3] = match badge {
        TrayBadge::None => return Some(out),
        TrayBadge::Pending => [0xF5, 0x9E, 0x0B],
        TrayBadge::Offline => [0xEF, 0x44, 0x44],
    };
    let size = w.min(h) as f32;
    let radius = (size * 0.25).max(2.5);
    let ring = (size * 0.06).max(1.0);
    let cx = w as f32 - radius - ring;
    let cy = h as f32 - radius - ring;
    for y in 0..h {
        for x in 0..w {
            let dx = x as f32 + 0.5 - cx;
            let dy = y as f32 + 0.5 - cy;
            let dist = (dx * dx + dy * dy).sqrt();
            let px = (y * w + x) * 4;
            if dist <= radius {
                out[px..px + 3].copy_from_slice(&color);
                out[px + 3] = 0xFF;
            } else if dist <= radius + ring {
                out[px..px + 3].copy_from_slice(&[0x12, 0x13, 0x16]);
                out[px + 3] = 0xFF;
            }
        }
    }
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn channel_state_serializes_to_the_web_contract_strings() {
        for (state, s) in [
            (ChannelState::Unconfigured, "unconfigured"),
            (ChannelState::Connecting, "connecting"),
            (ChannelState::Connected, "connected"),
            (ChannelState::Reconnecting, "reconnecting"),
            (ChannelState::AuthFailed, "auth_failed"),
            (ChannelState::TlsError, "tls_error"),
            (ChannelState::Redirected, "redirected"),
            (ChannelState::Error, "error"),
        ] {
            assert_eq!(state.as_str(), s);
            assert_eq!(serde_json::to_value(state).unwrap(), serde_json::json!(s));
        }
    }

    #[test]
    fn http_status_classification() {
        assert_eq!(ChannelFailure::from_http_status(401), ChannelFailure::Auth);
        assert_eq!(ChannelFailure::from_http_status(403), ChannelFailure::Auth);
        assert_eq!(
            ChannelFailure::from_http_status(302),
            ChannelFailure::Redirect
        );
        assert_eq!(
            ChannelFailure::from_http_status(308),
            ChannelFailure::Redirect
        );
        assert_eq!(
            ChannelFailure::from_http_status(502),
            ChannelFailure::Transient
        );
        assert_eq!(
            ChannelFailure::from_http_status(429),
            ChannelFailure::Transient
        );
        assert_eq!(
            ChannelFailure::from_http_status(404),
            ChannelFailure::BadResponse
        );
    }

    #[test]
    fn repeated_401_alerts_once_and_clears_on_reconnect() {
        // R3-H-04: a rotated token used to leave the SSE loop retrying silently forever.
        let t0 = Instant::now();
        let mut health = ChannelHealth::new();
        health.on_attempt();
        assert_eq!(
            health.on_failure(ChannelFailure::Auth, "HTTP 401", t0),
            None
        );
        assert_eq!(health.state(), ChannelState::AuthFailed);
        assert!(!health.alert_active());

        health.on_attempt();
        assert_eq!(
            health.state(),
            ChannelState::AuthFailed,
            "attempts keep the failure visible"
        );
        let alert = health
            .on_failure(
                ChannelFailure::Auth,
                "HTTP 401",
                t0 + Duration::from_secs(1),
            )
            .expect("second consecutive 401 alerts");
        assert_eq!(alert.state, ChannelState::AuthFailed);
        assert!(health.alert_active());

        for i in 2..10 {
            assert_eq!(
                health.on_failure(
                    ChannelFailure::Auth,
                    "HTTP 401",
                    t0 + Duration::from_secs(i)
                ),
                None,
                "only one alert per outage"
            );
        }

        assert!(health.on_connected(), "reconnect ends the alerted outage");
        assert!(!health.alert_active());
        assert_eq!(health.state(), ChannelState::Connected);
        assert_eq!(health.detail(), None);

        // A new outage can alert again.
        health.on_failure(ChannelFailure::Tls, "cert", t0 + Duration::from_secs(20));
        assert!(health
            .on_failure(ChannelFailure::Tls, "cert", t0 + Duration::from_secs(21))
            .is_some());
    }

    #[test]
    fn transient_outages_alert_only_after_sustained_downtime() {
        let t0 = Instant::now();
        let mut health = ChannelHealth::new();
        health.on_connected();
        for s in [0u64, 1, 3, 7, 15, 31, 61, 91] {
            assert_eq!(
                health.on_failure(
                    ChannelFailure::Transient,
                    "connect refused",
                    t0 + Duration::from_secs(s)
                ),
                None
            );
            assert_eq!(health.state(), ChannelState::Reconnecting);
        }
        let alert = health
            .on_failure(
                ChannelFailure::Transient,
                "connect refused",
                t0 + OFFLINE_ALERT_AFTER,
            )
            .expect("two minutes offline alerts");
        assert_eq!(alert.state, ChannelState::Reconnecting);

        // A quick blip that recovers never alerts.
        let mut blip = ChannelHealth::new();
        blip.on_failure(ChannelFailure::Transient, "reset", t0);
        assert!(!blip.on_connected());
        assert!(
            blip.on_failure(ChannelFailure::Transient, "reset", t0 + OFFLINE_ALERT_AFTER)
                .is_none(),
            "downtime is measured from the latest outage start"
        );
    }

    #[test]
    fn interleaved_transient_failures_reset_the_persistent_counter() {
        let t0 = Instant::now();
        let mut health = ChannelHealth::new();
        assert!(health.on_failure(ChannelFailure::Auth, "401", t0).is_none());
        assert!(health
            .on_failure(ChannelFailure::Transient, "timeout", t0)
            .is_none());
        assert!(health.on_failure(ChannelFailure::Auth, "401", t0).is_none());
        assert!(health.on_failure(ChannelFailure::Auth, "401", t0).is_some());
    }

    #[test]
    fn unconfigured_and_reconfigured_reset_everything() {
        let t0 = Instant::now();
        let mut health = ChannelHealth::new();
        health.on_failure(ChannelFailure::Auth, "401", t0);
        health.on_failure(ChannelFailure::Auth, "401", t0);
        assert!(health.alert_active());
        health.on_unconfigured();
        assert_eq!(health.state(), ChannelState::Unconfigured);
        assert!(!health.alert_active());
        health.on_attempt();
        assert_eq!(health.state(), ChannelState::Connecting);
        health.on_failure(ChannelFailure::Redirect, "302", t0);
        health.on_reconfigured();
        assert_eq!(health.state(), ChannelState::Connecting);
        assert!(health
            .on_failure(ChannelFailure::Redirect, "302", t0)
            .is_none());
    }

    #[test]
    fn alert_toast_names_the_fix() {
        let (title, body) = channel_alert_toast(&ChannelAlert {
            state: ChannelState::AuthFailed,
            detail: "SSE 鉴权失败 (HTTP 401)".to_string(),
        });
        assert_eq!(title, "AgentMux 通知已断开");
        assert!(body.contains("令牌") && body.contains("HTTP 401"));
    }

    #[test]
    fn mute_expires() {
        let t0 = Instant::now();
        let mut mute = MuteState::default();
        assert!(!mute.is_muted(t0));
        mute.mute_for(Duration::from_secs(30 * 60), t0);
        assert!(mute.is_muted(t0 + Duration::from_secs(60)));
        assert_eq!(
            mute.remaining(t0 + Duration::from_secs(60)),
            Some(Duration::from_secs(29 * 60))
        );
        assert!(!mute.is_muted(t0 + Duration::from_secs(30 * 60)));
        assert_eq!(mute.remaining(t0 + Duration::from_secs(30 * 60)), None);
        mute.mute_for(Duration::from_secs(60), t0);
        mute.clear();
        assert!(!mute.is_muted(t0));
    }

    #[test]
    fn tray_view_reflects_pending_offline_and_mute() {
        let idle = tray_view(ChannelState::Connected, false, Some(0), None);
        assert_eq!(idle.tooltip, "AgentMux");
        assert_eq!(idle.badge, TrayBadge::None);
        assert_eq!(idle.status_line, "通知已连接");

        let pending = tray_view(ChannelState::Connected, false, Some(3), None);
        assert_eq!(pending.tooltip, "AgentMux · 3 个会话待处理");
        assert_eq!(pending.badge, TrayBadge::Pending);
        assert_eq!(pending.status_line, "通知已连接 · 3 个待处理");

        let offline = tray_view(ChannelState::AuthFailed, true, Some(3), None);
        assert_eq!(
            offline.badge,
            TrayBadge::Offline,
            "offline wins over pending"
        );
        assert!(offline.tooltip.contains("通知已断开（令牌被拒绝）"));

        // A transient error without alert does not mark the tray offline yet.
        let retry = tray_view(ChannelState::Reconnecting, false, None, None);
        assert_eq!(retry.badge, TrayBadge::None);
        assert_eq!(retry.status_line, "通知重连中");

        let muted = tray_view(
            ChannelState::Connected,
            false,
            Some(1),
            Some(Duration::from_secs(90)),
        );
        assert!(muted.muted);
        assert!(muted.tooltip.ends_with("通知已暂停"));
        assert!(muted.status_line.contains("已暂停 2 分钟"));

        let long = truncate_chars(&"长".repeat(300), MAX_TOOLTIP_CHARS);
        assert_eq!(long.chars().count(), MAX_TOOLTIP_CHARS);
    }

    #[test]
    fn badge_draws_a_dot_in_the_bottom_right_corner_only() {
        let (w, h) = (32u32, 32u32);
        let base = vec![0x10u8; (w * h * 4) as usize];
        assert_eq!(badge_rgba(&base, w, h, TrayBadge::None).unwrap(), base);
        assert!(badge_rgba(&base, w + 1, h, TrayBadge::Pending).is_none());

        let pending = badge_rgba(&base, w, h, TrayBadge::Pending).unwrap();
        let px = |img: &[u8], x: u32, y: u32| -> [u8; 4] {
            let i = ((y * w + x) * 4) as usize;
            [img[i], img[i + 1], img[i + 2], img[i + 3]]
        };
        assert_eq!(px(&pending, 0, 0), [0x10; 4], "top-left untouched");
        let r = (32.0f32 * 0.25) as u32;
        assert_eq!(px(&pending, w - r - 2, h - r - 2), [0xF5, 0x9E, 0x0B, 0xFF]);
        let offline = badge_rgba(&base, w, h, TrayBadge::Offline).unwrap();
        assert_eq!(px(&offline, w - r - 2, h - r - 2), [0xEF, 0x44, 0x44, 0xFF]);
        assert_ne!(pending, offline);
    }
}
