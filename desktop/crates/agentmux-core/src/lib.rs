pub mod config;
pub mod notify;
pub mod sse;

pub use config::{
    allowed_remote_origin, build_init_script, normalize_remote_url, sse_events_url, webview_url,
    ConfigError, DesktopConfig, DEFAULT_REMOTE_URL,
};
pub use notify::{NotificationAction, NotificationRouter};
pub use sse::{parse_state_changed, ReconnectBackoff, SseFrame, SseParser, StateChangedEvent};
