pub mod channel;
pub mod config;
pub mod notify;
pub mod probe;
pub mod shell;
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
pub use channel::{
    badge_rgba, channel_alert_toast, tray_view, ChannelAlert, ChannelFailure, ChannelHealth,
    ChannelState, MuteState, TrayBadge, TrayView,
};
pub use notify::{
    build_toast_xml, build_toast_xml_with, coalesce_burst, is_valid_xml_1_0_char,
    sanitize_notification_text, should_retract_toast, toast_tag_for_node, xml_escape,
    ActiveSession, NotificationAction, NotificationRouter, NotificationStatusSnapshot, ToastClick,
    ToastXmlOptions, WebviewSuspendStatus, TOAST_BURST_WINDOW, TOAST_GROUP, TOAST_TAG_CHANNEL,
    TOAST_TAG_SUMMARY,
};
pub use sse::{
    parse_snapshot, parse_state_changed, OfflineSummary, ReconnectBackoff, ReplayFilter,
    SessionTracker, SnapshotEvent, SnapshotReconcile, SnapshotSessionState, SseFrame, SseParser,
    StateChangedEvent, SummaryEntry,
};
pub use update::{
    build_canonical_fallback_release, build_fallback_release_from_checksums,
    build_installer_update_ps1, build_portable_replace_ps1,
    detect_install_kind, detect_linux_install_kind, evaluate_release, installer_launch, is_allowed_download_url,
    is_allowed_release_page_url, is_newer_version, normalize_tag, own_appimage,
    parse_release_tag_from_redirect_location, parse_semver, parse_sha256_sums,
    parse_update_result_marker, select_release_assets, sha256_file_hex, sha256_hex,
    should_prompt_user, EvaluatedRelease, GitHubAsset, GitHubRelease, InstallKind,
    InstallerLaunch, SelectedAssets, SemVer, UpdatePhase, UpdateResultMarker,
    UpdateStatusSnapshot, DEFAULT_GITHUB_API_BASE, DEFAULT_GITHUB_WEB_BASE, DEFAULT_UPDATE_REPO,
    UPDATE_RESULT_MARKER_FILE,
};
