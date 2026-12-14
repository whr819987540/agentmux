pub mod config;
pub mod notify;
pub mod sse;
pub mod update;

pub use config::{
    allowed_remote_origin, atomic_write_file, build_init_script, decide_main_navigation,
    load_from_path_with_recovery, load_with_recovery, normalize_external_http_url,
    normalize_remote_url, remote_origin, remote_url_from_redirect, sse_events_url,
    trusted_main_origins, webview_url, webview_url_with_focus, ConfigError, ConfigLoadReport,
    ConfigNotice, DesktopConfig, MainNavigationDecision, MainNavigationTracker,
    DEFAULT_REMOTE_URL, LEGACY_DEFAULT_REMOTE_URLS, MAIN_REDIRECT_WINDOW, STATIC_TRUSTED_ORIGINS,
};
pub use notify::{
    build_toast_xml, is_valid_xml_1_0_char, sanitize_notification_text, xml_escape, ActiveSession,
    NotificationAction, NotificationRouter, NotificationStatusSnapshot,
};
pub use sse::{parse_state_changed, ReconnectBackoff, SseFrame, SseParser, StateChangedEvent};
pub use update::{
    build_portable_replace_ps1, detect_install_kind, evaluate_release, installer_launch,
    is_allowed_download_url, is_allowed_release_page_url, is_newer_version, normalize_tag,
    parse_semver, parse_sha256_sums, select_windows_assets, sha256_file_hex, sha256_hex,
    should_prompt_user, EvaluatedRelease, GitHubAsset, GitHubRelease, InstallKind,
    InstallerLaunch, SelectedWindowsAssets, SemVer, UpdatePhase, UpdateStatusSnapshot,
    DEFAULT_GITHUB_API_BASE, DEFAULT_UPDATE_REPO,
};
