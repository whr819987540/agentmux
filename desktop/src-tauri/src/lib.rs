mod connection_test;
mod notifications;
mod sse_client;
mod updater;
mod win32;

use agentmux_core::shell::{
    autostart_command, autostart_needs_write, fit_logical_size, is_offline_page_url,
    launched_minimized, load_window_geometry, main_load_failure, offline_page_url,
    restore_main_geometry, save_window_geometry, HiddenSuspendTimer, LogicalWindowSize,
    MainLoadOutcome, MainLoadState, MainPlacement, MainWindowView, PageCrashRecovery,
    WindowGeometry, WorkArea, MAIN_MIN_SIZE, SUSPEND_HIDDEN_AFTER, WEB_ERROR_PAGE_PROCESS_GONE,
};
use agentmux_core::{
    build_init_script, normalize_external_http_url, normalize_tag,
    remote_url_from_redirect, toast_tag_for_node, ActiveSession, ConfigNotice, DesktopConfig,
    MainNavigationDecision, MainNavigationTracker, NotificationStatusSnapshot, ToastClick,
    UpdateStatusSnapshot, STATIC_TRUSTED_ORIGINS,
};
use serde::Serialize;
use std::collections::HashSet;
use std::future::Future;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, Instant};
use tauri::ipc::CapabilityBuilder;
use tauri::menu::{Menu, MenuItem, PredefinedMenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::webview::{NewWindowResponse, PageLoadEvent};
use tauri::{
    AppHandle, Emitter, Manager, RunEvent, State, WebviewUrl, WebviewWindowBuilder, WindowEvent,
};
use tokio::sync::{watch, Mutex as AsyncMutex};

const NOTIFICATION_STATUS_EVENT: &str = "agentmux://notification-status";
const WINDOW_FOCUS_EVENT: &str = "agentmux://window-focus";
const FOCUS_NODE_EVENT: &str = "agentmux://focus-node";
const SETTINGS_RELOAD_EVENT: &str = "agentmux://settings-reload";

const MAIN_WINDOW_DESTROY_TIMEOUT: Duration = Duration::from_secs(5);
const MAIN_WINDOW_DESTROY_POLL_INTERVAL: Duration = Duration::from_millis(100);
/// Background rebuild of `"main"` after a failed recreate (R2-L-15): attempt `n` waits
/// `n * MAIN_WINDOW_REPAIR_BASE_DELAY` first (2s, 4s, 6s, 8s, 10s ≈ 30s total).
const MAIN_WINDOW_REPAIR_ATTEMPTS: u32 = 5;
const MAIN_WINDOW_REPAIR_BASE_DELAY: Duration = Duration::from_secs(2);

const APP_STATE_UNAVAILABLE: &str = "应用状态尚未初始化，请稍后重试";

/// Must match `capabilities/remote-main.json`. R3-L-02: the remote page only needs to listen
/// to desktop events (`agentmux://focus-node`, `agentmux://window-focus`,
/// `agentmux://notification-status`) on top of the app commands below. `core:default` also
/// granted `core:image:default` (`from_path` reads any PNG on disk), `core:tray:default`
/// (`remove_by_id`), `core:event:default` (`emit`/`emit_to`, i.e. forging desktop events) and
/// the window/webview/menu/app/path/resources sets, none of which the Web UI uses.
/// R3-H-04: `get_notification_status` (read-only) gives the Web UI the current channel state
/// before the first `agentmux://notification-status` event arrives.
const REMOTE_MAIN_PERMISSIONS: &[&str] = &[
    "core:event:allow-listen",
    "core:event:allow-unlisten",
    "allow-set-active-session",
    "allow-get-notification-status",
    "allow-get-update-status",
    "allow-check-for-updates",
    "allow-open-update-dialog",
    "allow-prepare-desktop-update",
    "allow-cancel-prepared-desktop-update",
    "allow-start-desktop-update",
    "allow-send-test-notification",
    "allow-open-settings-dialog",
    "allow-open-external-url",
];

pub(crate) struct WindowOpenGate {
    opening: Arc<AtomicBool>,
}

impl WindowOpenGate {
    fn new() -> Self {
        Self {
            opening: Arc::new(AtomicBool::new(false)),
        }
    }

    pub(crate) fn try_begin(&self) -> Option<WindowOpenGuard> {
        self.opening
            .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .ok()
            .map(|_| WindowOpenGuard {
                flag: self.opening.clone(),
            })
    }
}

pub(crate) struct WindowOpenGuard {
    flag: Arc<AtomicBool>,
}

impl Drop for WindowOpenGuard {
    fn drop(&mut self) {
        self.flag.store(false, Ordering::SeqCst);
    }
}

pub(crate) struct WindowOpenGates {
    pub(crate) settings: WindowOpenGate,
    pub(crate) update: WindowOpenGate,
}

impl Default for WindowOpenGates {
    fn default() -> Self {
        Self {
            settings: WindowOpenGate::new(),
            update: WindowOpenGate::new(),
        }
    }
}

pub(crate) struct WindowDestroySignal {
    tx: watch::Sender<u64>,
}

impl WindowDestroySignal {
    fn new() -> Self {
        let (tx, _rx) = watch::channel(0u64);
        Self { tx }
    }

    fn subscribe(&self) -> watch::Receiver<u64> {
        let mut rx = self.tx.subscribe();
        let _ = rx.borrow_and_update();
        rx
    }

    fn notify_destroyed(&self) {
        self.tx.send_modify(|seq| *seq = seq.wrapping_add(1));
    }
}

pub(crate) struct RecreateCounter {
    active: Arc<AtomicUsize>,
}

impl RecreateCounter {
    fn new() -> Self {
        Self {
            active: Arc::new(AtomicUsize::new(0)),
        }
    }

    fn enter(&self) -> RecreateGuard {
        self.active.fetch_add(1, Ordering::SeqCst);
        RecreateGuard {
            active: self.active.clone(),
        }
    }

    fn is_active(&self) -> bool {
        self.active.load(Ordering::SeqCst) > 0
    }
}

struct RecreateGuard {
    active: Arc<AtomicUsize>,
}

impl Drop for RecreateGuard {
    fn drop(&mut self) {
        self.active.fetch_sub(1, Ordering::SeqCst);
    }
}

#[derive(Default)]
pub(crate) struct FocusDeduplicator {
    last: Mutex<Option<bool>>,
}

impl FocusDeduplicator {
    fn should_emit(&self, focused: bool) -> bool {
        let mut guard = self
            .last
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if *guard == Some(focused) {
            return false;
        }
        *guard = Some(focused);
        true
    }

    fn reset(&self) {
        let mut guard = self
            .last
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        *guard = None;
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum WindowCloseDecision {
    HideToTray,
    ExitApp,
    AllowClose,
}

fn should_treat_main_as_present(main_window_exists: bool, main_recreating: bool) -> bool {
    main_window_exists || main_recreating
}

fn should_emit_settings_reload(was_visible: bool) -> bool {
    !was_visible
}

fn decide_window_close(label: &str, close_to_tray: bool, main_exists: bool) -> WindowCloseDecision {
    match label {
        "main" => {
            if close_to_tray {
                WindowCloseDecision::HideToTray
            } else {
                WindowCloseDecision::ExitApp
            }
        }
        "settings" => {
            if main_exists {
                // R3-L-20: destroy it instead of keeping a hidden webview alive that receives
                // every broadcast event; `open_settings_window_async` rebuilds it on demand.
                WindowCloseDecision::AllowClose
            } else if close_to_tray {
                // The tray is the only entry left: keep the app (and this window) alive.
                WindowCloseDecision::HideToTray
            } else {
                WindowCloseDecision::ExitApp
            }
        }
        _ => WindowCloseDecision::AllowClose,
    }
}

fn dispatch_once_with_fallback<E>(
    primary: impl FnOnce() -> Result<(), E>,
    fallback: impl FnOnce(),
) {
    if primary().is_err() {
        fallback();
    }
}

async fn wait_for_window_destroyed<F>(
    mut destroyed_rx: watch::Receiver<u64>,
    timeout: Duration,
    poll_interval: Duration,
    mut is_gone: F,
) -> Result<(), String>
where
    F: FnMut() -> bool,
{
    let deadline = tokio::time::Instant::now() + timeout;
    loop {
        if is_gone() {
            return Ok(());
        }
        let now = tokio::time::Instant::now();
        if now >= deadline {
            return Err("等待旧主窗口销毁超时，请重试".to_string());
        }
        let step = poll_interval.min(deadline.saturating_duration_since(now));
        match tokio::time::timeout(step, destroyed_rx.changed()).await {
            Ok(Ok(())) => {
                // WindowEvent::Destroyed fired; re-check `is_gone()` on next iteration.
            }
            Ok(Err(_)) => {
                return if is_gone() {
                    Ok(())
                } else {
                    Err("旧主窗口销毁通知通道已关闭".to_string())
                };
            }
            Err(_) => {
                // Periodic fallback poll tick; re-check `is_gone()`.
            }
        }
    }
}

pub(crate) struct AppState {
    pub(crate) config: RwLock<DesktopConfig>,
    pub(crate) config_write_lock: Mutex<()>,
    pub(crate) config_tx: watch::Sender<DesktopConfig>,
    pub(crate) updater: Arc<updater::DesktopUpdater>,
    pub(crate) active_session: RwLock<Option<ActiveSession>>,
    pub(crate) notif_status: RwLock<NotificationStatusSnapshot>,
    pub(crate) granted_remote_origins: RwLock<HashSet<String>>,
    pub(crate) window_gates: WindowOpenGates,
    pub(crate) main_window_lock: AsyncMutex<()>,
    pub(crate) main_destroyed: WindowDestroySignal,
    pub(crate) main_recreating: RecreateCounter,
    pub(crate) main_focus_dedup: FocusDeduplicator,
    /// Config the live `"main"` window was built from (URL, navigation allow-list and
    /// injected token are baked in at build time). Used to detect a stale main window.
    pub(crate) main_window_config: Mutex<Option<DesktopConfig>>,
    pub(crate) single_instance: Mutex<Option<win32::SingleInstanceGuard>>,
    /// Problems found while loading `desktop.toml` (R3-M-18) and automatic migrations
    /// (R3-H-02), shown by the settings page until the next successful save.
    pub(crate) config_notices: RwLock<Vec<ConfigNotice>>,
    /// Toast dispatcher, mute state and tray indicator (R3-M-14, R3-M-15).
    pub(crate) notifications: notifications::NotificationHub,
    /// Workbench load failures and the offline page (R3-M-16).
    pub(crate) main_load: Mutex<MainLoadState>,
    /// Hidden/minimized tracking for WebView2 visibility and suspension (R3-M-27).
    pub(crate) main_hidden: Mutex<HiddenSuspendTimer>,
    /// Last normal placement and the maximized state of `"main"` (R3-L-15).
    pub(crate) main_placement: Mutex<MainPlacement>,
}

impl AppState {
    fn current_config(&self) -> Result<DesktopConfig, String> {
        self.config
            .read()
            .map(|guard| guard.clone())
            .map_err(|e| e.to_string())
    }

    fn record_main_window_config(&self, cfg: &DesktopConfig) {
        let mut guard = self
            .main_window_config
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        *guard = Some(cfg.clone());
    }

    /// Returns `true` when the existing `"main"` window was built from a config whose
    /// URL/token differ from `current` (or its build config is unknown).
    fn main_window_is_stale(&self, current: &DesktopConfig) -> bool {
        let guard = self
            .main_window_config
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        is_main_window_stale(guard.as_ref(), current)
    }
}

fn is_main_window_stale(built_from: Option<&DesktopConfig>, current: &DesktopConfig) -> bool {
    built_from.map_or(true, |built| built.main_window_changed(current))
}

/// Looks up `AppState` without panicking. The state is managed at the very start of
/// `setup`, but callbacks must never assume it (R2-M-08).
fn app_state(app: &AppHandle) -> Result<State<'_, AppState>, String> {
    app.try_state::<AppState>()
        .ok_or_else(|| APP_STATE_UNAVAILABLE.to_string())
}

/// How a (re)built `"main"` window is presented.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct MainWindowPresentation {
    visible: bool,
    focus: bool,
    minimized: bool,
}

impl MainWindowPresentation {
    /// Shown and focused (user explicitly asked for the main window).
    const FOREGROUND: Self = Self {
        visible: true,
        focus: true,
        minimized: false,
    };

    /// Built hidden in the tray (`--minimized` start at login, R3-M-17).
    const HIDDEN: Self = Self {
        visible: false,
        focus: false,
        minimized: false,
    };

    /// Keep the current visible/minimized state without stealing focus (e.g. from settings).
    fn preserve(win: &tauri::WebviewWindow) -> Self {
        let visible = win.is_visible().unwrap_or(false);
        let minimized = visible && win.is_minimized().unwrap_or(false);
        Self {
            visible,
            focus: false,
            minimized,
        }
    }
}

/// Runs `op` up to `attempts` times, sleeping `attempt * base_delay` before each attempt,
/// and stops at the first success. Returns the last error when every attempt failed.
async fn retry_with_linear_backoff<F, Fut>(
    attempts: u32,
    base_delay: Duration,
    mut op: F,
) -> Result<(), String>
where
    F: FnMut() -> Fut,
    Fut: Future<Output = Result<(), String>>,
{
    let mut last_err = "未执行任何重试".to_string();
    for attempt in 1..=attempts {
        tokio::time::sleep(base_delay.saturating_mul(attempt)).await;
        match op().await {
            Ok(()) => return Ok(()),
            Err(err) => last_err = err,
        }
    }
    Err(last_err)
}

fn build_remote_main_capability(identifier: String, origin_pattern: String) -> CapabilityBuilder {
    let mut builder = CapabilityBuilder::new(identifier)
        .window("main")
        .local(false)
        .remote(origin_pattern);
    for permission in REMOTE_MAIN_PERMISSIONS {
        builder = builder.permission(*permission);
    }
    builder
}

/// Grants the least-privilege bridge capability to the configured remote origin.
///
/// Tauri 2.13 offers no API to revoke a runtime capability (`RuntimeAuthority` only has
/// `add_capability`), so grants for a previous `remote_url` stay in the ACL until the
/// process restarts. They are unreachable, though: `"main"` is the only window the
/// capability applies to, and its `on_navigation` allow-list (built from the same config
/// as the window) only admits the *current* remote origin plus the static trusted origins,
/// so a stale origin can never be loaded into it (R2-L-17).
fn grant_remote_origin_capability(app: &AppHandle, cfg: &DesktopConfig) -> Result<(), String> {
    let origin = cfg.allowed_origin().map_err(|e| e.to_string())?;
    // `add_capability` does not return an error for a pattern it cannot parse but panics with
    // the ACL locked, after which every IPC call aborts the process (R4-desktop-03).
    origin
        .parse::<tauri::utils::url::UrlPattern>()
        .map_err(|e| format!("不支持的远端地址 {}: {e}", cfg.remote_url))?;
    let state = app_state(app)?;
    let seq = {
        let mut guard = state
            .granted_remote_origins
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if guard.contains(&origin) {
            return Ok(());
        }
        guard.insert(origin.clone());
        guard.len()
    };

    let identifier = format!("remote-main-dynamic-{seq}");
    if let Err(err) = app.add_capability(build_remote_main_capability(identifier, origin.clone())) {
        let mut guard = state
            .granted_remote_origins
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        guard.remove(&origin);
        return Err(err.to_string());
    }

    Ok(())
}

pub(crate) fn update_notification_status(
    app: &AppHandle,
    mutate: impl FnOnce(&mut NotificationStatusSnapshot),
) -> NotificationStatusSnapshot {
    let snapshot = {
        let state = app.state::<AppState>();
        let mut guard = state
            .notif_status
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        mutate(&mut guard);
        guard.clone()
    };
    // R3-H-04: broadcast to every webview, including the remote `"main"` window (its
    // capability grants `core:event:allow-listen`), so the Web UI can show a banner.
    let _ = app.emit(NOTIFICATION_STATUS_EVENT, &snapshot);
    notifications::refresh_tray(app, &snapshot);
    snapshot
}

/// Keeps the outcome of the last suspend for the settings page. Not broadcast like other
/// status changes: that would run a script in the webview that was just suspended.
#[cfg(windows)]
pub(crate) fn record_webview_suspend(app: &AppHandle, result: Result<(), String>) {
    if let Some(state) = app.try_state::<AppState>() {
        state
            .notif_status
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
            .webview_suspend = Some(agentmux_core::WebviewSuspendStatus::new(
            result,
            std::time::SystemTime::now(),
        ));
    }
}

pub fn record_toast_async_failure(app: &AppHandle, err: String) {
    let _ = update_notification_status(app, |st| {
        st.last_toast_error = Some(err);
    });
}

fn clear_active_session(app: &AppHandle) {
    if let Some(state) = app.try_state::<AppState>() {
        let mut guard = state
            .active_session
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        *guard = None;
    }
}

fn reset_notified_main_focus(app: &AppHandle) {
    if let Some(state) = app.try_state::<AppState>() {
        state.main_focus_dedup.reset();
    }
}

fn is_recreating_main(app: &AppHandle) -> bool {
    app.try_state::<AppState>()
        .map(|state| state.main_recreating.is_active())
        .unwrap_or(false)
}

pub fn focus_main_window(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.unminimize();
        let _ = win.set_focus();
        on_main_shown(app, &win);
    } else if let Some(settings) = app.get_webview_window("settings") {
        let _ = settings.show();
        let _ = settings.unminimize();
        let _ = settings.set_focus();
    } else {
        let target = app.clone();
        tauri::async_runtime::spawn(async move {
            activate_existing_instance_async(target).await;
        });
    }
}

fn dispatch_focus_node_to_window(app: &AppHandle, win: &tauri::WebviewWindow, node_key: &str) {
    if node_key.trim().is_empty() {
        return;
    }
    dispatch_once_with_fallback(
        || {
            let json_key = serde_json::to_string(node_key).map_err(|_| ())?;
            let js = format!(
                "window.__agentmuxFocusNode && window.__agentmuxFocusNode({json_key});"
            );
            win.eval(&js).map_err(|_| ())
        },
        || {
            let _ = app.emit_to("main", FOCUS_NODE_EVENT, node_key.to_string());
        },
    );
}

pub fn focus_main_and_select_node(app: &AppHandle, node_key: &str) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.unminimize();
        let _ = win.set_focus();
        // Resume a suspended webview before the script that selects the node (R3-M-27).
        on_main_shown(app, &win);
        dispatch_focus_node_to_window(app, &win, node_key);
        return;
    }

    let target = app.clone();
    let key = node_key.to_string();
    tauri::async_runtime::spawn(async move {
        let has_token = target
            .try_state::<AppState>()
            .and_then(|st| st.config.read().ok().map(|g| !g.auth_token.trim().is_empty()))
            .unwrap_or(false);
        if has_token {
            let _ = ensure_main_window_with_focus_async(target, Some(key)).await;
        } else {
            let _ = open_settings_window_async(target).await;
        }
    });
}

fn notify_main_webview_focus(app: &AppHandle, focused: bool) {
    let Some(win) = app.get_webview_window("main") else {
        return;
    };
    if let Some(state) = app.try_state::<AppState>() {
        if !state.main_focus_dedup.should_emit(focused) {
            return;
        }
    }
    let js = format!(
        "window.__agentmuxWindowFocusChanged && window.__agentmuxWindowFocusChanged({focused});"
    );
    dispatch_once_with_fallback(
        || win.eval(&js),
        || {
            let _ = app.emit_to("main", WINDOW_FOCUS_EVENT, focused);
        },
    );
}

fn handle_new_window_request_with(
    url: url::Url,
    open_fn: impl FnOnce(String),
) -> NewWindowResponse<tauri::Wry> {
    if let Ok(validated) = normalize_external_http_url(url.as_str()) {
        open_fn(validated);
    }
    NewWindowResponse::Deny
}

fn open_external_url_in_background(validated: String) {
    tauri::async_runtime::spawn_blocking(move || {
        let _ = win32::open_external_url(&validated);
    });
}

fn handle_new_window_request(url: url::Url) -> NewWindowResponse<tauri::Wry> {
    handle_new_window_request_with(url, open_external_url_in_background)
}

/// Top-level navigation guard for `"main"` (R2-M-09 / R2-L-17): only trusted origins load
/// inside the webview; other `http(s)` links open in the default browser (mirroring
/// `handle_new_window_request`), everything else is cancelled. A redirect away from a
/// trusted origin is cancelled too and handed to `redirected_fn` (R3-H-02).
fn apply_main_navigation_decision(
    decision: MainNavigationDecision,
    open_fn: impl FnOnce(String),
    redirected_fn: impl FnOnce(String),
) -> bool {
    match decision {
        MainNavigationDecision::Allow => true,
        MainNavigationDecision::OpenExternally(validated) => {
            open_fn(validated);
            false
        }
        MainNavigationDecision::RedirectedAway(target) => {
            redirected_fn(target);
            false
        }
        MainNavigationDecision::Deny => false,
    }
}

/// [`apply_main_navigation_decision`] for a page that finished loading (no redirect pending).
#[cfg(test)]
fn handle_main_navigation_with(
    url: &url::Url,
    trusted_origins: &[String],
    open_fn: impl FnOnce(String),
) -> bool {
    let decision = agentmux_core::decide_main_navigation(url, trusted_origins);
    apply_main_navigation_decision(decision, open_fn, |_| {})
}

fn main_window_redirect_message(configured: &str, target: &str, suggestion: Option<&str>) -> String {
    match suggestion {
        Some(new_url) => format!(
            "工作台地址 {configured} 被重定向到 {target}，未在主窗口中打开。远端服务可能已迁移到 {new_url}，可在设置中改用新地址"
        ),
        None => format!(
            "工作台地址 {configured} 被重定向到 {target}，未在主窗口中打开。请检查远端地址配置"
        ),
    }
}

/// The configured workbench redirected `"main"` to another origin (R3-H-02). Instead of the
/// old behaviour (cancel + open the target in the browser on every window build, leaving a
/// blank main window), surface the redirect in the settings page and offer to migrate.
fn report_main_window_redirect(app: &AppHandle, configured: &url::Url, target: String) {
    let suggestion = remote_url_from_redirect(configured, &target);
    let message = main_window_redirect_message(configured.as_str(), &target, suggestion.as_deref());
    let handle = app.clone();
    tauri::async_runtime::spawn(async move {
        update_notification_status(&handle, |st| {
            st.main_window_error = Some(message);
            if suggestion.is_some() {
                st.suggested_remote_url = suggestion;
            }
        });
        let _ = open_settings_window_async(handle).await;
    });
}

fn static_remote_origin_patterns() -> Vec<String> {
    STATIC_TRUSTED_ORIGINS
        .iter()
        .map(|origin| format!("{origin}/*"))
        .collect()
}

/// Starts reacting to second-instance launches. Must run only after `AppState` is managed
/// and the initial window exists (R2-M-08).
fn start_single_instance_watcher(app: &AppHandle) {
    let Some(state) = app.try_state::<AppState>() else {
        return;
    };
    let mut guard = state
        .single_instance
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner());
    if let Some(single_instance) = guard.as_mut() {
        let activate_handle = app.clone();
        single_instance.start_watcher(move || {
            let target = activate_handle.clone();
            tauri::async_runtime::spawn(async move {
                activate_existing_instance_async(target).await;
            });
        });
    }
}

pub(crate) fn release_single_instance(app: &AppHandle) {
    if let Some(state) = app.try_state::<AppState>() {
        if let Ok(mut guard) = state.single_instance.lock() {
            if let Some(mut si) = guard.take() {
                si.release();
            }
        }
    }
}

pub(crate) async fn activate_existing_instance_async(app: AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.unminimize();
        let _ = win.set_focus();
        on_main_shown(&app, &win);
        return;
    }

    // The single-instance watcher is only started at the end of `setup` (after
    // `app.manage` and the initial window), but never assume it: a missing state must not
    // be misread as "no token" and must not panic the task (R2-M-08).
    let Some(state) = app.try_state::<AppState>() else {
        return;
    };
    let has_token = state
        .config
        .read()
        .map(|g| !g.auth_token.trim().is_empty())
        .unwrap_or(false);
    if has_token {
        let _ = ensure_main_window_async(app).await;
    } else {
        let _ = open_settings_window_async(app).await;
    }
}

/// Work areas of all monitors plus the primary one (R3-L-15).
fn monitor_work_areas(app: &AppHandle) -> (Vec<WorkArea>, Option<WorkArea>) {
    let to_area = |m: &tauri::Monitor| {
        let area = m.work_area();
        WorkArea {
            x: area.position.x,
            y: area.position.y,
            width: area.size.width,
            height: area.size.height,
            scale: m.scale_factor(),
        }
    };
    let areas: Vec<WorkArea> = app
        .available_monitors()
        .map(|list| list.iter().map(to_area).collect())
        .unwrap_or_default();
    let primary = app
        .primary_monitor()
        .ok()
        .flatten()
        .map(|m| to_area(&m))
        .or_else(|| areas.first().copied());
    (areas, primary)
}

/// Logical size for a fixed-size dialog, shrunk to fit the primary work area (R3-L-15: at
/// 150 % scaling 780 logical px are taller than a 1080p screen).
fn fitted_dialog_size(app: &AppHandle, desired: (f64, f64), min: (f64, f64)) -> (f64, f64) {
    match monitor_work_areas(app).1 {
        Some(area) => fit_logical_size(desired, min, &area),
        None => desired,
    }
}

fn window_state_path() -> Option<std::path::PathBuf> {
    let config = agentmux_core::config::config_file_path().ok()?;
    Some(config.parent()?.join("window-state.json"))
}

/// Placement for a new `"main"`: the saved one if it still fits a monitor, otherwise the
/// default size fitted to the primary work area (R3-L-15). Returns the scale of the monitor
/// it lands on, for the builder's logical units.
fn main_window_placement(app: &AppHandle) -> Option<(WindowGeometry, f64)> {
    let (areas, primary) = monitor_work_areas(app);
    let primary = primary?;
    let saved = app
        .try_state::<AppState>()
        .and_then(|st| {
            st.main_placement
                .lock()
                .unwrap_or_else(|p| p.into_inner())
                .geometry()
        })
        .or_else(|| window_state_path().and_then(|p| load_window_geometry(&p)));
    let geometry = restore_main_geometry(saved.as_ref(), &areas, &primary);
    let center = (
        i64::from(geometry.x) + i64::from(geometry.width / 2),
        i64::from(geometry.y) + i64::from(geometry.height / 2),
    );
    let scale = areas
        .iter()
        .find(|a| {
            center.0 >= i64::from(a.x)
                && center.0 < i64::from(a.x) + i64::from(a.width)
                && center.1 >= i64::from(a.y)
                && center.1 < i64::from(a.y) + i64::from(a.height)
        })
        .map(|a| a.scale)
        .unwrap_or(primary.scale);
    Some((geometry, if scale > 0.0 { scale } else { 1.0 }))
}

fn main_window_view(win: &tauri::Window) -> MainWindowView {
    MainWindowView {
        visible: win.is_visible().unwrap_or(false),
        minimized: win.is_minimized().unwrap_or(true),
        maximized: win.is_maximized().unwrap_or(false),
    }
}

/// Size of the window in physical pixels, the way `set_size` takes it, and on Wayland also in
/// logical ones.
fn restorable_size(win: &tauri::Window) -> Option<(u32, u32, Option<LogicalWindowSize>)> {
    #[cfg(target_os = "linux")]
    return win32::restorable_size(win);
    #[cfg(not(target_os = "linux"))]
    win.inner_size()
        .ok()
        .map(|size| (size.width, size.height, None))
}

/// Remembers the current placement of `"main"` (R3-L-15). Main thread only.
fn remember_main_geometry(app: &AppHandle, win: &tauri::Window) {
    let view = main_window_view(win);
    let normal = win
        .outer_position()
        .ok()
        .zip(restorable_size(win))
        .map(|(pos, (width, height, logical))| WindowGeometry {
            x: pos.x,
            y: pos.y,
            width,
            height,
            maximized: false,
            logical,
        });
    if let Some(state) = app.try_state::<AppState>() {
        state
            .main_placement
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .observe(view, normal);
    }
}

/// Remembers only whether `"main"` is maximized. Callable from any thread.
fn remember_main_maximized(state: &AppState, win: &tauri::WebviewWindow) {
    let view = main_window_view(&win.as_ref().window());
    state
        .main_placement
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .observe(view, None);
}

/// Writes the last normal placement and the maximized state to `window-state.json`.
fn persist_main_geometry(app: &AppHandle) {
    let Some(state) = app.try_state::<AppState>() else {
        return;
    };
    if let Some(win) = app.get_webview_window("main") {
        remember_main_maximized(&state, &win);
    }
    let geometry = state
        .main_placement
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .geometry();
    if let (Some(geometry), Some(path)) = (geometry, window_state_path()) {
        let _ = save_window_geometry(&path, &geometry);
    }
}

/// `"main"` went off screen (hidden to the tray or minimized): make WebView2 invisible and
/// suspend it after a while (R3-M-27).
fn on_main_hidden(app: &AppHandle, win: &tauri::WebviewWindow) {
    let Some(state) = app.try_state::<AppState>() else {
        return;
    };
    let token = state
        .main_hidden
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .on_hidden();
    let Some(token) = token else {
        return;
    };
    win32::set_webview_visible(win, false);
    let handle = app.clone();
    tauri::async_runtime::spawn(async move {
        tokio::time::sleep(SUSPEND_HIDDEN_AFTER).await;
        let still_hidden = handle.try_state::<AppState>().is_some_and(|st| {
            st.main_hidden
                .lock()
                .unwrap_or_else(|p| p.into_inner())
                .should_suspend(token)
        });
        if still_hidden {
            if let Some(win) = handle.get_webview_window("main") {
                win32::try_suspend_webview(&win);
            }
        }
    });
}

/// `"main"` is on screen again: visible (and resumed) WebView2 (R3-M-27).
fn on_main_shown(app: &AppHandle, win: &tauri::WebviewWindow) {
    let was_hidden = app.try_state::<AppState>().is_some_and(|st| {
        st.main_hidden
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .on_shown()
    });
    if was_hidden {
        win32::set_webview_visible(win, true);
    }
    // R4-desktop-05: a window built hidden or minimized could not be maximized then.
    let maximize = app.try_state::<AppState>().is_some_and(|st| {
        st.main_placement
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .take_maximize_on_show()
    });
    if maximize {
        let _ = win.maximize();
    }
}

/// Result of a top-level navigation in `"main"` (R3-M-16): on failure show the local offline
/// page (retry / settings) instead of WebView2's error page; on success forget the failure.
/// Also gets the death of the page process (R4-desktop-06), whatever page it was showing.
fn handle_main_load_result(app: &AppHandle, url: String, outcome: MainLoadOutcome) {
    let process_gone = outcome.web_error_status == WEB_ERROR_PAGE_PROCESS_GONE;
    if !process_gone && url::Url::parse(&url).is_ok_and(|u| is_offline_page_url(&u)) {
        return;
    }
    let Some(state) = app.try_state::<AppState>() else {
        return;
    };
    match main_load_failure(&outcome) {
        None => {
            if outcome.is_success {
                let recovered = state
                    .main_load
                    .lock()
                    .unwrap_or_else(|p| p.into_inner())
                    .on_loaded();
                if recovered {
                    let _ = update_notification_status(app, |st| st.main_window_error = None);
                }
            }
        }
        Some(reason) => {
            let (attempt, recovery) = {
                let mut load = state.main_load.lock().unwrap_or_else(|p| p.into_inner());
                if process_gone {
                    load.on_page_crash(reason.clone(), Instant::now())
                } else {
                    (
                        load.on_failure(reason.clone()),
                        PageCrashRecovery::ShowOfflinePage,
                    )
                }
            };
            let _ = update_notification_status(app, |st| {
                st.main_window_error = Some(format!("工作台加载失败：{reason}"));
            });
            let offline = offline_page_url(cfg!(windows), &reason, attempt);
            let handle = app.clone();
            // Not from inside the WebView2 event handler.
            tauri::async_runtime::spawn(async move {
                if let PageCrashRecovery::ReloadAfter(delay) = recovery {
                    tokio::time::sleep(delay).await;
                    let still_down = handle.try_state::<AppState>().is_some_and(|st| {
                        st.main_load
                            .lock()
                            .unwrap_or_else(|p| p.into_inner())
                            .is_attempt(attempt)
                    });
                    if still_down {
                        let _ = reload_main_window_async(handle, false).await;
                    }
                    return;
                }
                let Some(win) = handle.get_webview_window("main") else {
                    return;
                };
                if let Some(state) = handle.try_state::<AppState>() {
                    state
                        .main_load
                        .lock()
                        .unwrap_or_else(|p| p.into_inner())
                        .arm_offline_navigation();
                }
                let _ = win.navigate(offline);
            });
        }
    }
}

/// `true` while `"main"` shows the offline page instead of the workbench (R3-M-16).
pub(crate) fn main_load_failed(app: &AppHandle) -> bool {
    app.try_state::<AppState>().is_some_and(|st| {
        st.main_load
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .failure()
            .is_some()
    })
}

/// Loads the configured workbench URL in `"main"` again (tray "重新加载工作台", the offline
/// page, and automatically when the notification channel reconnects; R3-M-16). `present`
/// also brings the window up.
pub(crate) async fn reload_main_window_async(app: AppHandle, present: bool) -> Result<(), String> {
    let state = app_state(&app)?;
    let _op_lock = state.main_window_lock.lock().await;
    let cfg = state.current_config()?;
    match app.get_webview_window("main") {
        Some(existing) if !state.main_window_is_stale(&cfg) => {
            let url = cfg.webview_url().map_err(|e| e.to_string())?;
            existing.navigate(url).map_err(|e| e.to_string())?;
            if present {
                let _ = existing.show();
                let _ = existing.unminimize();
                let _ = existing.set_focus();
                on_main_shown(&app, &existing);
            }
            Ok(())
        }
        Some(existing) => {
            let presentation = if present {
                MainWindowPresentation::FOREGROUND
            } else {
                MainWindowPresentation::preserve(&existing)
            };
            replace_main_window_locked(&app, &state, existing, cfg, presentation, None).await
        }
        None if present && !cfg.auth_token.trim().is_empty() => {
            build_main_window_locked(&app, cfg, MainWindowPresentation::FOREGROUND, None).await
        }
        None => Ok(()),
    }
}

/// Keeps the HKCU Run entry in line with `launch_at_login` (R3-M-17). `force` also removes
/// the entry when disabled (an explicit change in the settings page).
#[cfg(windows)]
fn sync_autostart(enabled: bool, force: bool) -> Result<(), String> {
    let current = win32::read_autostart();
    if enabled {
        let exe = std::env::current_exe().map_err(|e| format!("无法确定程序路径: {e}"))?;
        let desired = autostart_command(&exe);
        if autostart_needs_write(current.as_deref(), &desired) {
            win32::write_autostart(Some(&desired))?;
        }
        Ok(())
    } else if force && current.is_some() {
        win32::write_autostart(None)
    } else {
        Ok(())
    }
}

/// Keeps the XDG autostart entry in line with `launch_at_login`. Only the command is
/// compared: an entry the user disabled in the desktop's startup settings stays disabled.
#[cfg(target_os = "linux")]
fn sync_autostart(enabled: bool, force: bool) -> Result<(), String> {
    // Keep the Windows helpers referenced on every platform.
    let _ = (autostart_command, autostart_needs_write);
    let current = win32::read_autostart();
    if enabled {
        let (_, program) = win32::installed_program()?;
        let desired = agentmux_core::shell::autostart_desktop_exec(&program);
        if current.as_deref() != Some(desired.as_str()) {
            win32::write_autostart(Some(&desired))?;
        }
        Ok(())
    } else if force {
        win32::write_autostart(None)
    } else {
        Ok(())
    }
}

#[cfg(not(any(windows, target_os = "linux")))]
fn sync_autostart(_enabled: bool, _force: bool) -> Result<(), String> {
    // Keep the shared helpers referenced on every platform.
    let _ = (autostart_command, autostart_needs_write);
    Ok(())
}

fn build_main_window_blocking(
    app: &AppHandle,
    cfg: &DesktopConfig,
    presentation: MainWindowPresentation,
    initial_focus_node: Option<&str>,
) -> Result<(), String> {
    let MainWindowPresentation {
        visible,
        focus,
        minimized,
    } = presentation;
    grant_remote_origin_capability(app, cfg)?;
    let url = cfg
        .webview_url_with_focus(initial_focus_node)
        .map_err(|e| e.to_string())?;
    let token_origin = cfg.remote_origin().map_err(|e| e.to_string())?;
    let trusted_origins = cfg.trusted_main_origins().map_err(|e| e.to_string())?;
    let init_script = build_init_script(&cfg.auth_token, &token_origin);
    let configured_url = cfg.webview_url().map_err(|e| e.to_string())?;

    // R3-H-02: tells a redirect of the configured workbench apart from a followed link.
    let nav_tracker = Arc::new(Mutex::new(MainNavigationTracker::with_initial_navigation(
        Instant::now(),
    )));
    let load_tracker = nav_tracker.clone();
    let nav_app = app.clone();

    if let Some(state) = app.try_state::<AppState>() {
        let mut guard = state
            .notif_status
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        guard.main_window_error = None;
        drop(guard);
        // A new window starts without a load failure and on screen (R3-M-16, R3-M-27).
        state
            .main_load
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
            .reset();
        *state
            .main_hidden
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner()) = HiddenSuspendTimer::default();
    }

    // R3-L-15: restore the last placement (or fit the default to the screen) instead of a
    // fixed 1360x860 that overflows small screens at 150 % scaling.
    let placement = main_window_placement(app);
    let mut builder = WebviewWindowBuilder::new(app, "main", WebviewUrl::External(url))
        .title("AgentMux")
        .min_inner_size(MAIN_MIN_SIZE.0, MAIN_MIN_SIZE.1);
    let logical_size = placement.map(|(g, scale)| g.logical_size(scale));
    builder = match placement.zip(logical_size) {
        Some(((g, scale), (width, height))) => builder
            .inner_size(width, height)
            .position(f64::from(g.x) / scale, f64::from(g.y) / scale),
        None => builder.inner_size(1360.0, 860.0).center(),
    };

    // The terminal writes the clipboard without a user gesture (OSC 52) and reads images from
    // it; WebView2 asks the user for that instead.
    #[cfg(target_os = "linux")]
    let builder = builder.enable_clipboard_access();

    let win = builder
        .visible(visible)
        .focused(visible && focus && !minimized)
        .initialization_script(&init_script)
        .on_navigation(move |url| {
            // R3-M-16: the local offline page is allowed only right after Rust itself sent
            // the window there; a page cannot navigate the workbench to it.
            if is_offline_page_url(url) {
                return nav_app.try_state::<AppState>().is_some_and(|st| {
                    st.main_load
                        .lock()
                        .unwrap_or_else(|poisoned| poisoned.into_inner())
                        .take_offline_navigation()
                });
            }
            let decision = nav_tracker
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner())
                .decide(url, &trusted_origins, Instant::now());
            apply_main_navigation_decision(decision, open_external_url_in_background, |target| {
                report_main_window_redirect(&nav_app, &configured_url, target)
            })
        })
        .on_page_load(move |_win, payload| {
            if matches!(payload.event(), PageLoadEvent::Started | PageLoadEvent::Finished) {
                load_tracker
                    .lock()
                    .unwrap_or_else(|poisoned| poisoned.into_inner())
                    .page_load_event();
            }
        })
        .on_new_window(|url, _features| handle_new_window_request(url))
        // The Web UI uses HTML5 drag & drop (drag a session onto another to relate them, drop
        // files from Explorer onto a terminal to upload them); Tauri's native drop handler
        // replaces WebView2's and swallows those events on Windows. The app consumes no Tauri
        // file-drop events, so nothing else depends on it. Without it WebView2 keeps
        // `AllowExternalDrop = true` (`configure_webview2`; FALSE would block in-page drags
        // too). The page's window-level guard stops unhandled drops from navigating, and
        // `on_navigation` is the backstop.
        .disable_drag_drop_handler()
        .build()
        .map_err(|e| e.to_string())?;

    if let Some(state) = app.try_state::<AppState>() {
        state.record_main_window_config(cfg);
    }
    let load_app = app.clone();
    win32::configure_webview2(&win, move |url, outcome| {
        handle_main_load_result(&load_app, url, outcome)
    });
    if let Some(((g, _), (width, height))) = placement.zip(logical_size) {
        // The builder took logical units; pin the exact physical placement (mixed DPI).
        // GTK sizes are logical: a physical one would be converted with the scale of whichever
        // monitor the Wayland compositor has put the window on (R4F-23). X11 has one scale.
        let size = if cfg!(target_os = "linux") {
            tauri::Size::Logical(tauri::LogicalSize::new(width, height))
        } else {
            tauri::Size::Physical(tauri::PhysicalSize::new(g.width, g.height))
        };
        let _ = win.set_size(size);
        let _ = win.set_position(tauri::PhysicalPosition::new(g.x, g.y));
        let maximize = app.try_state::<AppState>().is_some_and(|state| {
            state
                .main_placement
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner())
                .built(g, visible && !minimized)
        });
        if maximize {
            let _ = win.maximize();
        }
    }
    if visible && minimized {
        let _ = win.minimize();
    } else if visible && focus {
        let _ = win.show();
        let _ = win.set_focus();
    }
    if !visible || minimized {
        on_main_hidden(app, &win);
    }
    Ok(())
}

fn build_settings_window_blocking(app: &AppHandle) -> Result<(), String> {
    let (width, height) = fitted_dialog_size(app, (580.0, 780.0), (460.0, 560.0));
    let win = WebviewWindowBuilder::new(app, "settings", WebviewUrl::App("settings.html".into()))
        .title("AgentMux 设置")
        .inner_size(width, height)
        .min_inner_size(460.0_f64.min(width), 560.0_f64.min(height))
        .center()
        .build()
        .map_err(|e| e.to_string())?;

    let _ = win.show();
    let _ = win.set_focus();
    Ok(())
}

fn build_update_window_blocking(app: &AppHandle, focus: bool) -> Result<(), String> {
    let (width, height) = fitted_dialog_size(app, (560.0, 560.0), (460.0, 440.0));
    let win = WebviewWindowBuilder::new(app, "update", WebviewUrl::App("update.html".into()))
        .title("AgentMux 版本更新")
        .inner_size(width, height)
        .min_inner_size(460.0_f64.min(width), 440.0_f64.min(height))
        .center()
        // R3-L-06: an automatic update prompt opens without taking the keyboard focus.
        .focused(focus)
        .build()
        .map_err(|e| e.to_string())?;

    if focus {
        let _ = win.show();
        let _ = win.set_focus();
    }
    Ok(())
}

/// Builds `"main"` from `cfg` on a blocking worker thread (off the Windows WebView2/UI
/// thread, avoiding wry#583 reentrancy deadlocks). Caller must hold `main_window_lock`.
async fn build_main_window_locked(
    app: &AppHandle,
    cfg: DesktopConfig,
    presentation: MainWindowPresentation,
    focus_node: Option<String>,
) -> Result<(), String> {
    grant_remote_origin_capability(app, &cfg)?;
    let _ = cfg
        .webview_url_with_focus(focus_node.as_deref())
        .map_err(|e| e.to_string())?;

    let app_for_build = app.clone();
    tauri::async_runtime::spawn_blocking(move || {
        build_main_window_blocking(&app_for_build, &cfg, presentation, focus_node.as_deref())
    })
    .await
    .map_err(|e| format!("创建主窗口任务异常: {e}"))?
}

/// Destroys `existing` and builds a replacement from `cfg`. Waits for the old window to
/// emit `WindowEvent::Destroyed` and disappear from Tauri's registry first, preventing
/// `WindowLabelAlreadyExists("main")`. Caller must hold `main_window_lock`.
async fn replace_main_window_locked(
    app: &AppHandle,
    state: &AppState,
    existing: tauri::WebviewWindow,
    cfg: DesktopConfig,
    presentation: MainWindowPresentation,
    focus_node: Option<String>,
) -> Result<(), String> {
    grant_remote_origin_capability(app, &cfg)?;
    let _ = cfg
        .webview_url_with_focus(focus_node.as_deref())
        .map_err(|e| e.to_string())?;

    // R4-desktop-05: the replacement is maximized if this one is.
    remember_main_maximized(state, &existing);
    let _recreate_guard = state.main_recreating.enter();
    let destroyed_rx = state.main_destroyed.subscribe();

    if let Err(err) = existing.destroy() {
        if app.get_webview_window("main").is_some() {
            return Err(format!("销毁旧主窗口失败: {err}"));
        }
    }

    wait_for_window_destroyed(
        destroyed_rx,
        MAIN_WINDOW_DESTROY_TIMEOUT,
        MAIN_WINDOW_DESTROY_POLL_INTERVAL,
        || app.get_webview_window("main").is_none(),
    )
    .await?;

    clear_active_session(app);
    reset_notified_main_focus(app);

    build_main_window_locked(app, cfg, presentation, focus_node)
        .await
        .map_err(|e| format!("重建主窗口失败: {e}"))
}

/// Ensures the `"main"` window exists, reflects the latest `AppState.config` and is
/// focused, optionally navigating to `focus_node`. Runs under `main_window_lock`; a main
/// window built from an outdated URL/token (e.g. a recreate that failed or has not run yet)
/// is replaced instead of merely focused.
pub(crate) async fn ensure_main_window_with_focus_async(
    app: AppHandle,
    focus_node: Option<String>,
) -> Result<(), String> {
    let state = app_state(&app)?;
    let _op_lock = state.main_window_lock.lock().await;
    let cfg = state.current_config()?;

    if let Some(existing) = app.get_webview_window("main") {
        if !state.main_window_is_stale(&cfg) {
            let _ = existing.show();
            let _ = existing.unminimize();
            let _ = existing.set_focus();
            on_main_shown(&app, &existing);
            if let Some(key) = focus_node.as_deref() {
                dispatch_focus_node_to_window(&app, &existing, key);
            }
            return Ok(());
        }
        return replace_main_window_locked(
            &app,
            &state,
            existing,
            cfg,
            MainWindowPresentation::FOREGROUND,
            focus_node,
        )
        .await;
    }

    build_main_window_locked(&app, cfg, MainWindowPresentation::FOREGROUND, focus_node).await
}

pub(crate) async fn ensure_main_window_async(app: AppHandle) -> Result<(), String> {
    ensure_main_window_with_focus_async(app, None).await
}

/// Safely recreates `"main"` when it currently exists and was built from an outdated
/// `remote_url`/`auth_token`. Reads the latest `AppState.config` under `main_window_lock`
/// and preserves the window's visible/minimized state without stealing focus from
/// `"settings"`. A no-op when `"main"` is absent or already up to date.
pub(crate) async fn recreate_main_window_if_exists_async(app: AppHandle) -> Result<(), String> {
    let state = app_state(&app)?;
    let _op_lock = state.main_window_lock.lock().await;

    let Some(existing) = app.get_webview_window("main") else {
        return Ok(());
    };
    let cfg = state.current_config()?;
    if !state.main_window_is_stale(&cfg) {
        return Ok(());
    }
    let presentation = MainWindowPresentation::preserve(&existing);
    replace_main_window_locked(&app, &state, existing, cfg, presentation, None).await
}

/// One background repair pass: brings `"main"` back in line with the latest config,
/// rebuilding it with `presentation` if a previous recreate destroyed it without building
/// the replacement.
async fn reconcile_main_window_async(
    app: AppHandle,
    presentation: MainWindowPresentation,
) -> Result<(), String> {
    let state = app_state(&app)?;
    let _op_lock = state.main_window_lock.lock().await;
    let cfg = state.current_config()?;

    match app.get_webview_window("main") {
        Some(existing) => {
            if !state.main_window_is_stale(&cfg) {
                return Ok(());
            }
            let current = MainWindowPresentation::preserve(&existing);
            replace_main_window_locked(&app, &state, existing, cfg, current, None).await
        }
        None => build_main_window_locked(&app, cfg, presentation, None).await,
    }
}

/// Retries the main-window rebuild in the background after `save_desktop_config` already
/// persisted the new config but the inline recreate failed (R2-L-15). Holds a
/// `RecreateGuard` for its whole duration so a transiently missing `"main"` is not
/// mistaken for "user closed the last window" (which would exit the app).
fn spawn_main_window_repair(app: AppHandle, presentation: MainWindowPresentation) {
    let Some(state) = app.try_state::<AppState>() else {
        return;
    };
    let recreate_guard = state.main_recreating.enter();
    tauri::async_runtime::spawn(async move {
        let _recreate_guard = recreate_guard;
        let _ = retry_with_linear_backoff(
            MAIN_WINDOW_REPAIR_ATTEMPTS,
            MAIN_WINDOW_REPAIR_BASE_DELAY,
            || reconcile_main_window_async(app.clone(), presentation),
        )
        .await;
    });
}

pub(crate) async fn open_settings_window_async(app: AppHandle) -> Result<(), String> {
    if let Some(existing) = app.get_webview_window("settings") {
        let was_visible = existing.is_visible().unwrap_or(false);
        if should_emit_settings_reload(was_visible) {
            let _ = app.emit_to("settings", SETTINGS_RELOAD_EVENT, ());
        }
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

    let state = app_state(&app)?;
    let Some(_gate) = state.window_gates.settings.try_begin() else {
        return Ok(());
    };

    if let Some(existing) = app.get_webview_window("settings") {
        let was_visible = existing.is_visible().unwrap_or(false);
        if should_emit_settings_reload(was_visible) {
            let _ = app.emit_to("settings", SETTINGS_RELOAD_EVENT, ());
        }
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

    let app_for_build = app.clone();
    tauri::async_runtime::spawn_blocking(move || build_settings_window_blocking(&app_for_build))
        .await
        .map_err(|e| format!("创建设置窗口任务异常: {e}"))?
}

pub(crate) async fn open_update_window_async(app: AppHandle) -> Result<(), String> {
    open_update_window_with_focus_async(app, true).await
}

/// Opens the update dialog; `focus = false` for automatic prompts (R3-L-06).
pub(crate) async fn open_update_window_with_focus_async(
    app: AppHandle,
    focus: bool,
) -> Result<(), String> {
    if let Some(existing) = app.get_webview_window("update") {
        if focus {
            let _ = existing.show();
            let _ = existing.unminimize();
            let _ = existing.set_focus();
        }
        return Ok(());
    }

    let state = app_state(&app)?;
    let Some(_gate) = state.window_gates.update.try_begin() else {
        return Ok(());
    };

    if let Some(existing) = app.get_webview_window("update") {
        if focus {
            let _ = existing.show();
            let _ = existing.unminimize();
            let _ = existing.set_focus();
        }
        return Ok(());
    }

    let app_for_build = app.clone();
    tauri::async_runtime::spawn_blocking(move || build_update_window_blocking(&app_for_build, focus))
        .await
        .map_err(|e| format!("创建更新窗口任务异常: {e}"))?
}

/// Result of `get_desktop_config`: the config fields stay flat (the settings page reads
/// `cfg.remote_url` etc.) and `config_notices` carries load problems / migrations
/// (R3-M-18, R3-H-02).
#[derive(Debug, Clone, Serialize)]
struct DesktopConfigView {
    #[serde(flatten)]
    config: DesktopConfig,
    config_notices: Vec<ConfigNotice>,
}

#[tauri::command]
fn get_desktop_config(state: State<'_, AppState>) -> Result<DesktopConfigView, String> {
    let config = state
        .config
        .read()
        .map(|guard| guard.clone())
        .map_err(|e| e.to_string())?;
    let config_notices = state
        .config_notices
        .read()
        .map(|guard| guard.clone())
        .unwrap_or_default();
    Ok(DesktopConfigView {
        config,
        config_notices,
    })
}

/// Result of `save_desktop_config`. The saved config is flattened so existing callers
/// can keep reading `saved.remote_url` etc.; `main_window_warning` is set when the config
/// was persisted but rebuilding `"main"` failed (a background retry is then running).
#[derive(Debug, Clone, Serialize)]
struct SaveDesktopConfigResponse {
    #[serde(flatten)]
    config: DesktopConfig,
    #[serde(skip_serializing_if = "Option::is_none")]
    main_window_warning: Option<String>,
    /// Registering / removing the login entry failed (R3-M-17); the config is saved.
    #[serde(skip_serializing_if = "Option::is_none")]
    autostart_warning: Option<String>,
}

fn main_window_recreate_warning(err: &str) -> String {
    format!("配置已保存，但主窗口重建失败（{err}），正在后台自动重试")
}

#[tauri::command]
async fn save_desktop_config(
    app: AppHandle,
    config: DesktopConfig,
) -> Result<SaveDesktopConfigResponse, String> {
    let app_for_save = app.clone();
    let (normalized, url_or_token_changed, autostart_changed) =
        tauri::async_runtime::spawn_blocking(move || -> Result<(DesktopConfig, bool, bool), String> {
            let state = app_state(&app_for_save)?;
            let _write_lock = state
                .config_write_lock
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner());

            let current = state
                .config
                .read()
                .map_err(|e| e.to_string())?
                .clone();
            let merged = current
                .merge_user_settings(config)
                .map_err(|e| e.to_string())?;
            let _ = merged.webview_url().map_err(|e| e.to_string())?;
            grant_remote_origin_capability(&app_for_save, &merged)?;
            agentmux_core::config::save(&merged).map_err(|e| e.to_string())?;

            let changed = current.main_window_changed(&merged);
            {
                let mut guard = state.config.write().map_err(|e| e.to_string())?;
                *guard = merged.clone();
            }
            // The file on disk is valid again (R3-M-18); load notices no longer apply.
            if let Ok(mut notices) = state.config_notices.write() {
                notices.clear();
            }
            if current.remote_url != merged.remote_url {
                // A redirect hint (R3-H-02) was for the previous address.
                let _ = update_notification_status(&app_for_save, |st| {
                    st.suggested_remote_url = None;
                    st.main_window_error = None;
                });
            }

            state
                .updater
                .set_skipped_version(merged.skipped_update_version.clone());
            let _ = state.config_tx.send(merged.clone());

            let autostart_changed = current.launch_at_login != merged.launch_at_login;
            Ok((merged, changed, autostart_changed))
        })
        .await
        .map_err(|e| format!("保存配置任务异常: {e}"))??;

    let mut autostart_warning = None;
    if autostart_changed {
        let enabled = normalized.launch_at_login;
        let res = tauri::async_runtime::spawn_blocking(move || sync_autostart(enabled, true))
            .await
            .map_err(|e| format!("开机启动设置任务异常: {e}"))
            .and_then(|r| r);
        if let Err(err) = res {
            autostart_warning = Some(format!("配置已保存，但开机启动设置失败：{err}"));
        }
    }

    // The config is already persisted, applied and broadcast at this point, so a failed
    // window rebuild must not be reported as a failed save (R2-L-15): surface it as a
    // warning and keep retrying in the background.
    let mut main_window_warning = None;
    if url_or_token_changed {
        let presentation = app
            .get_webview_window("main")
            .map(|win| MainWindowPresentation::preserve(&win))
            .unwrap_or(MainWindowPresentation {
                visible: true,
                focus: false,
                minimized: false,
            });
        if let Err(err) = recreate_main_window_if_exists_async(app.clone()).await {
            main_window_warning = Some(main_window_recreate_warning(&err));
            spawn_main_window_repair(app.clone(), presentation);
        }
    }

    Ok(SaveDesktopConfigResponse {
        config: normalized,
        main_window_warning,
        autostart_warning,
    })
}

#[tauri::command]
fn set_active_session(
    app: AppHandle,
    state: State<'_, AppState>,
    node_key: Option<String>,
    tmux_session_id: Option<String>,
    av_session_id: Option<String>,
) -> Result<(), String> {
    let candidate = ActiveSession {
        node_key: node_key.unwrap_or_default().trim().to_string(),
        tmux_session_id: tmux_session_id.unwrap_or_default().trim().to_string(),
        av_session_id: av_session_id.unwrap_or_default().trim().to_string(),
    };
    // R3-M-15: the user is looking at this session now; its toast is stale.
    if !candidate.node_key.is_empty() {
        notifications::retract_toast(&app, toast_tag_for_node(&candidate.node_key));
    }
    let mut guard = state.active_session.write().map_err(|e| e.to_string())?;
    if candidate.is_empty() {
        *guard = None;
    } else {
        *guard = Some(candidate);
    }
    Ok(())
}

#[tauri::command]
async fn get_notification_status(app: AppHandle) -> NotificationStatusSnapshot {
    let win_setting = tauri::async_runtime::spawn_blocking(win32::query_notification_setting)
        .await
        .unwrap_or_else(|e| format!("error: 查询系统通知状态任务异常: {e}"));
    update_notification_status(&app, |st| {
        st.aumid = win32::AUMID.to_string();
        st.windows_setting = win_setting;
    })
}

#[tauri::command]
async fn send_test_notification(app: AppHandle) -> Result<NotificationStatusSnapshot, String> {
    let app_for_toast = app.clone();
    let title = "AgentMux 测试通知".to_string();
    let body = "如果你看到这条系统通知，说明桌面通知工作正常。点击可返回工作台。".to_string();
    let summary = format!("{title} — {body}");

    let spec = win32::ToastSpec {
        title,
        body,
        click: ToastClick::Main,
        tag: None,
        options: Default::default(),
    };
    let res = tauri::async_runtime::spawn_blocking(move || win32::show_toast(app_for_toast, spec))
    .await
    .map_err(|e| format!("测试通知任务异常: {e}"))?;

    match res {
        Ok(report) => {
            let snap = update_notification_status(&app, |st| {
                st.toasts_sent = st.toasts_sent.saturating_add(1);
                st.aumid = report.aumid;
                st.windows_setting = report.windows_setting;
                st.last_toast_summary = Some(summary);
                st.last_toast_error = None;
            });
            Ok(snap)
        }
        Err(err) => {
            let win_setting =
                tauri::async_runtime::spawn_blocking(win32::query_notification_setting)
                    .await
                    .unwrap_or_else(|e| format!("error: 查询系统通知状态任务异常: {e}"));
            let _ = update_notification_status(&app, |st| {
                st.aumid = win32::AUMID.to_string();
                st.windows_setting = win_setting;
                st.last_toast_error = Some(err.clone());
            });
            Err(err)
        }
    }
}

#[tauri::command]
async fn open_settings_dialog(app: AppHandle) -> Result<(), String> {
    open_settings_window_async(app).await
}

#[tauri::command]
async fn open_main_window(app: AppHandle) -> Result<(), String> {
    ensure_main_window_async(app.clone()).await?;
    if let Some(settings) = app.get_webview_window("settings") {
        // R3-L-20: main exists now, so the settings window is closed, not kept hidden.
        let _ = settings.close();
    }
    Ok(())
}

/// The offline page's "立即重试" (R3-M-16).
#[tauri::command]
async fn reload_main_window(app: AppHandle) -> Result<(), String> {
    reload_main_window_async(app, false).await
}

/// "测试连接" in the settings page, with the values currently in the form (R3-M-18).
#[tauri::command]
async fn test_remote_connection(
    remote_url: String,
    auth_token: Option<String>,
    ca_cert_path: Option<String>,
) -> agentmux_core::probe::ConnectionTestReport {
    let cfg = DesktopConfig {
        remote_url,
        auth_token: auth_token.unwrap_or_default(),
        ca_cert_path: ca_cert_path
            .map(|p| p.trim().to_string())
            .filter(|p| !p.is_empty()),
        ..Default::default()
    };
    connection_test::run(cfg).await
}

#[tauri::command]
fn close_settings_window(app: AppHandle, state: State<'_, AppState>) -> Result<(), String> {
    let close_to_tray = state
        .config
        .read()
        .map(|c| c.close_to_tray)
        .unwrap_or(true);
    let main_exists = should_treat_main_as_present(
        app.get_webview_window("main").is_some(),
        is_recreating_main(&app),
    );
    match decide_window_close("settings", close_to_tray, main_exists) {
        WindowCloseDecision::ExitApp => {
            app.exit(0);
        }
        WindowCloseDecision::AllowClose => {
            // R3-L-20: destroyed, rebuilt on demand.
            if let Some(settings) = app.get_webview_window("settings") {
                let _ = settings.close();
            }
        }
        WindowCloseDecision::HideToTray => {
            if let Some(settings) = app.get_webview_window("settings") {
                let _ = settings.hide();
            }
        }
    }
    Ok(())
}

#[tauri::command]
fn get_app_version(app: AppHandle) -> String {
    updater::current_app_version(&app)
}

#[tauri::command]
fn get_update_status(state: State<'_, AppState>) -> UpdateStatusSnapshot {
    state.updater.snapshot()
}

#[tauri::command]
async fn check_for_updates(
    app: AppHandle,
    open_dialog_if_available: Option<bool>,
) -> Result<UpdateStatusSnapshot, String> {
    updater::check_for_updates_impl(&app, open_dialog_if_available.unwrap_or(false)).await
}

#[tauri::command]
fn prepare_desktop_update(app: AppHandle) -> Result<(), String> {
    updater::start_prepare_impl(app)
}

#[tauri::command]
fn cancel_prepared_desktop_update(app: AppHandle) -> Result<(), String> {
    updater::cancel_prepared_impl(app)
}

#[tauri::command]
fn start_desktop_update(app: AppHandle) -> Result<(), String> {
    updater::start_install_impl(app)
}

#[tauri::command]
async fn skip_update_version(app: AppHandle, version: String) -> Result<DesktopConfig, String> {
    let normalized_ver = normalize_tag(&version);
    let skipped = if normalized_ver.is_empty() {
        None
    } else {
        Some(normalized_ver)
    };

    let app_for_save = app.clone();
    let updated = tauri::async_runtime::spawn_blocking(move || -> Result<DesktopConfig, String> {
        let state = app_state(&app_for_save)?;
        let _write_lock = state
            .config_write_lock
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let mut candidate = state
            .config
            .read()
            .map_err(|e| e.to_string())?
            .clone();
        candidate.skipped_update_version = skipped.clone();
        agentmux_core::config::save(&candidate).map_err(|e| e.to_string())?;
        {
            let mut guard = state.config.write().map_err(|e| e.to_string())?;
            *guard = candidate.clone();
        }
        state.updater.set_skipped_version(skipped);
        state.updater.mark_session_dismissed();
        let _ = state.config_tx.send(candidate.clone());
        Ok(candidate)
    })
    .await
    .map_err(|e| format!("保存跳过版本配置任务异常: {e}"))??;

    if let Some(win) = app.get_webview_window("update") {
        let _ = win.close();
    }

    Ok(updated)
}

#[tauri::command]
fn dismiss_update_window(app: AppHandle, state: State<'_, AppState>) -> Result<(), String> {
    state.updater.mark_session_dismissed();
    if let Some(win) = app.get_webview_window("update") {
        let _ = win.close();
    }
    Ok(())
}

#[tauri::command]
async fn open_update_dialog(app: AppHandle) -> Result<(), String> {
    open_update_window_async(app).await
}

#[tauri::command]
async fn open_external_url(url: String) -> Result<(), String> {
    let validated = normalize_external_http_url(&url)?;
    tauri::async_runtime::spawn_blocking(move || win32::open_external_url(&validated))
        .await
        .map_err(|e| format!("打开外部链接任务异常: {e}"))?
}

#[tauri::command]
async fn open_release_page(url: String) -> Result<(), String> {
    tauri::async_runtime::spawn_blocking(move || updater::open_release_page_url(&url))
        .await
        .map_err(|e| format!("打开发布页面任务异常: {e}"))?
}

fn setup_tray(app: &tauri::App) -> tauri::Result<()> {
    // R3-M-14: the first line shows the notification channel state and pending count.
    let status_item = MenuItem::with_id(app, "status", "通知：连接中…", false, None::<&str>)?;
    let open_item = MenuItem::with_id(app, "open", "打开", true, None::<&str>)?;
    // R3-M-16: a workbench stuck on an error page had no way to reload (F5 is disabled).
    let reload_item = MenuItem::with_id(app, "reload", "重新加载工作台", true, None::<&str>)?;
    let settings_item = MenuItem::with_id(app, "settings", "设置...", true, None::<&str>)?;
    // R3-M-15: pause toasts (and taskbar flashing) without turning them off in settings.
    let mute_30_item = MenuItem::with_id(app, "mute_30", "暂停通知 30 分钟", true, None::<&str>)?;
    let mute_60_item = MenuItem::with_id(app, "mute_60", "暂停通知 1 小时", true, None::<&str>)?;
    let unmute_item = MenuItem::with_id(app, "unmute", "恢复通知", false, None::<&str>)?;
    let update_item = MenuItem::with_id(app, "check_update", "检查更新...", true, None::<&str>)?;
    let quit_item = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;
    let separator_top = PredefinedMenuItem::separator(app)?;
    let separator_mute = PredefinedMenuItem::separator(app)?;
    let separator_bottom = PredefinedMenuItem::separator(app)?;

    let menu = Menu::with_items(
        app,
        &[
            &status_item,
            &separator_top,
            &open_item,
            &reload_item,
            &settings_item,
            &separator_mute,
            &mute_30_item,
            &mute_60_item,
            &unmute_item,
            &separator_bottom,
            &update_item,
            &quit_item,
        ],
    )?;
    if let Some(state) = app.try_state::<AppState>() {
        let mut tray = state
            .notifications
            .tray
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        tray.status_item = Some(status_item.clone());
        tray.unmute_item = Some(unmute_item.clone());
    }

    let mut builder = TrayIconBuilder::with_id(notifications::TRAY_ID)
        .menu(&menu)
        .tooltip("AgentMux")
        .show_menu_on_left_click(false)
        .on_menu_event(|app, event| match event.id().as_ref() {
            "mute_30" => notifications::mute_for_minutes(app, 30),
            "mute_60" => notifications::mute_for_minutes(app, 60),
            "unmute" => notifications::unmute(app),
            "reload" => {
                let handle = app.clone();
                tauri::async_runtime::spawn(async move {
                    let _ = reload_main_window_async(handle, true).await;
                });
            }
            "open" => {
                let handle = app.clone();
                tauri::async_runtime::spawn(async move {
                    let _ = ensure_main_window_async(handle).await;
                });
            }
            "settings" => {
                let handle = app.clone();
                tauri::async_runtime::spawn(async move {
                    let _ = open_settings_window_async(handle).await;
                });
            }
            "check_update" => {
                let handle = app.clone();
                tauri::async_runtime::spawn(async move {
                    let _ = open_update_window_async(handle.clone()).await;
                    let _ = updater::check_for_updates_impl(&handle, false).await;
                });
            }
            "quit" => {
                app.exit(0);
            }
            _ => {}
        })
        .on_tray_icon_event(|tray, event| {
            if let TrayIconEvent::Click {
                button: MouseButton::Left,
                button_state: MouseButtonState::Up,
                ..
            } = event
            {
                let handle = tray.app_handle().clone();
                tauri::async_runtime::spawn(async move {
                    let _ = ensure_main_window_async(handle).await;
                });
            }
        });

    if let Some(icon) = app.default_window_icon().cloned() {
        builder = builder.icon(icon);
    } else if let Ok(img) = tauri::image::Image::from_bytes(include_bytes!("../icons/icon.png")) {
        builder = builder.icon(img);
    }

    builder.build(app)?;
    Ok(())
}

/// Reports how the previous update ended, as recorded by the update helper (R3-L-06).
fn report_previous_update_result(app: &AppHandle, current_version: &str) {
    let Some(marker) = updater::take_update_result_marker() else {
        return;
    };
    let (title, body) = marker.notice(current_version);
    let success = marker.is_success();
    if !success {
        if let Some(state) = app.try_state::<AppState>() {
            if let Ok(mut notices) = state.config_notices.write() {
                notices.push(ConfigNotice {
                    level: "error".to_string(),
                    message: format!("{title}：{body}"),
                });
            }
        }
    }
    notifications::queue_toast(
        app,
        agentmux_core::NotificationAction {
            node_key: String::new(),
            title,
            body,
            state: "hint".to_string(),
            flash_taskbar: false,
            show_toast: true,
            tag: "update-result".to_string(),
            click: if success {
                ToastClick::Main
            } else {
                ToastClick::Settings
            },
            options: agentmux_core::ToastXmlOptions {
                long_duration: !success,
                silent: success,
            },
        },
    );
}

pub fn run() {
    win32::init_process_aumid();

    let Some(single_instance) = win32::acquire_single_instance() else {
        return;
    };

    // R3-M-18: never silently replace an unreadable config with defaults (the next save
    // used to overwrite the user's file): back it up and report it in the settings page.
    let load_report = agentmux_core::load_with_recovery();
    if load_report.should_persist_migration() {
        // R3-H-02: write the migrated default URL back so the file matches what runs.
        let _ = agentmux_core::config::save(&load_report.config);
    }
    let config_load_failed = load_report.error.is_some();
    // R3-M-17: started from the login entry: stay in the tray.
    let start_minimized = launched_minimized(std::env::args());
    let initial_config_notices = load_report.notices();
    let initial_config = load_report.config;
    let (config_tx, config_rx) = watch::channel(initial_config.clone());

    let app = tauri::Builder::default()
        .invoke_handler(tauri::generate_handler![
            get_desktop_config,
            save_desktop_config,
            set_active_session,
            get_notification_status,
            send_test_notification,
            open_settings_dialog,
            open_main_window,
            close_settings_window,
            get_app_version,
            get_update_status,
            check_for_updates,
            prepare_desktop_update,
            cancel_prepared_desktop_update,
            start_desktop_update,
            skip_update_version,
            dismiss_update_window,
            open_update_dialog,
            open_external_url,
            open_release_page,
            reload_main_window,
            test_remote_connection
        ])
        .setup(move |app| {
            let current_ver = updater::current_app_version(app.handle());
            let desktop_updater = Arc::new(updater::DesktopUpdater::new(
                &current_ver,
                initial_config.skipped_update_version.clone(),
            ));

            let initial_notif_status = NotificationStatusSnapshot {
                aumid: win32::AUMID.to_string(),
                channel_state: if initial_config.auth_token.trim().is_empty() {
                    agentmux_core::ChannelState::Unconfigured.as_str().to_string()
                } else {
                    agentmux_core::ChannelState::Connecting.as_str().to_string()
                },
                ..Default::default()
            };

            let initial_granted_origins: HashSet<String> =
                static_remote_origin_patterns().into_iter().collect();

            let handle = app.handle().clone();
            let (notification_hub, toast_rx) = notifications::NotificationHub::new();

            // Startup order matters (R2-M-08): manage state, then build the initial window,
            // and only then start anything that can open/activate windows asynchronously
            // (tray, SSE toasts, second-instance activation). Nothing else can race with the
            // initial `"main"`/`"settings"` creation, and every later callback finds both
            // `AppState` and the initial window in place.
            app.manage(AppState {
                config: RwLock::new(initial_config.clone()),
                config_write_lock: Mutex::new(()),
                config_tx,
                updater: desktop_updater,
                active_session: RwLock::new(None),
                notif_status: RwLock::new(initial_notif_status),
                granted_remote_origins: RwLock::new(initial_granted_origins),
                window_gates: WindowOpenGates::default(),
                main_window_lock: AsyncMutex::new(()),
                main_destroyed: WindowDestroySignal::new(),
                main_recreating: RecreateCounter::new(),
                main_focus_dedup: FocusDeduplicator::default(),
                main_window_config: Mutex::new(None),
                single_instance: Mutex::new(Some(single_instance)),
                config_notices: RwLock::new(initial_config_notices),
                notifications: notification_hub,
                main_load: Mutex::new(MainLoadState::default()),
                main_hidden: Mutex::new(HiddenSuspendTimer::default()),
                main_placement: Mutex::new(MainPlacement::default()),
            });

            grant_remote_origin_capability(&handle, &initial_config)
                .map_err(|e| std::io::Error::new(std::io::ErrorKind::Other, e))?;

            if initial_config.auth_token.trim().is_empty() {
                build_settings_window_blocking(&handle)
                    .map_err(|e| std::io::Error::new(std::io::ErrorKind::Other, e))?;
            } else {
                let presentation = if start_minimized && !config_load_failed {
                    MainWindowPresentation::HIDDEN
                } else {
                    MainWindowPresentation::FOREGROUND
                };
                build_main_window_blocking(&handle, &initial_config, presentation, None)
                .map_err(|e| std::io::Error::new(std::io::ErrorKind::Other, e))?;
                if config_load_failed {
                    // R3-M-18: the file could not be used as-is; show what happened.
                    let _ = build_settings_window_blocking(&handle);
                }
            }

            setup_tray(app)?;
            {
                // Paint the tray from the initial status (tooltip, status line).
                let snapshot = app_state(&handle)
                    .map(|st| {
                        st.notif_status
                            .read()
                            .unwrap_or_else(|poisoned| poisoned.into_inner())
                            .clone()
                    })
                    .unwrap_or_default();
                notifications::refresh_tray(&handle, &snapshot);
            }

            notifications::spawn_toast_dispatcher(handle.clone(), toast_rx);
            report_previous_update_result(&handle, &current_ver);
            if initial_config.launch_at_login {
                // R3-M-17: a moved portable exe re-registers its new path.
                tauri::async_runtime::spawn_blocking(|| {
                    let _ = sync_autostart(true, false);
                });
            }
            sse_client::spawn_sse_subscriber(handle.clone(), config_rx);
            updater::spawn_auto_update_checker(handle.clone());
            {
                let notif_handle = handle.clone();
                tauri::async_runtime::spawn_blocking(move || {
                    let win_setting = win32::query_notification_setting();
                    let _ = update_notification_status(&notif_handle, |st| {
                        st.aumid = win32::AUMID.to_string();
                        st.windows_setting = win_setting;
                    });
                });
            }

            // Last step: a second launch that signalled before this point left the
            // auto-reset event signalled, so the watcher fires right away and simply
            // focuses the window created above.
            start_single_instance_watcher(&handle);

            Ok(())
        })
        .on_window_event(|window, event| {
            let label = window.label();
            match event {
                WindowEvent::Focused(focused) if label == "main" => {
                    notify_main_webview_focus(window.app_handle(), *focused);
                    if *focused {
                        if let Some(win) = window.app_handle().get_webview_window("main") {
                            on_main_shown(window.app_handle(), &win);
                            #[cfg(target_os = "linux")]
                            win32::clear_attention(&win);
                        }
                    }
                }
                WindowEvent::Resized(_) if label == "main" => {
                    let app_handle = window.app_handle();
                    if let Some(win) = app_handle.get_webview_window("main") {
                        // R3-M-27: minimize / restore toggle WebView2 visibility.
                        if win.is_minimized().unwrap_or(false) {
                            on_main_hidden(app_handle, &win);
                        } else if win.is_visible().unwrap_or(false) {
                            on_main_shown(app_handle, &win);
                        }
                    }
                    remember_main_geometry(app_handle, window);
                }
                WindowEvent::Moved(_) if label == "main" => {
                    remember_main_geometry(window.app_handle(), window);
                }
                WindowEvent::Destroyed if label == "main" => {
                    clear_active_session(window.app_handle());
                    reset_notified_main_focus(window.app_handle());
                    if let Some(state) = window.app_handle().try_state::<AppState>() {
                        state.main_destroyed.notify_destroyed();
                    }
                }
                WindowEvent::CloseRequested { api, .. } => {
                    let app_handle = window.app_handle();
                    let close_to_tray = app_handle
                        .state::<AppState>()
                        .config
                        .read()
                        .map(|c| c.close_to_tray)
                        .unwrap_or(true);
                    let main_exists = should_treat_main_as_present(
                        app_handle.get_webview_window("main").is_some(),
                        is_recreating_main(app_handle),
                    );

                    match decide_window_close(label, close_to_tray, main_exists) {
                        WindowCloseDecision::HideToTray => {
                            if label == "main" {
                                notify_main_webview_focus(app_handle, false);
                                remember_main_geometry(app_handle, window);
                                persist_main_geometry(app_handle);
                            }
                            api.prevent_close();
                            let _ = window.hide();
                            if label == "main" {
                                if let Some(win) = app_handle.get_webview_window("main") {
                                    on_main_hidden(app_handle, &win);
                                }
                                // R3-M-14: say once that closing did not quit the app.
                                notifications::show_tray_hint_once(app_handle);
                            }
                        }
                        WindowCloseDecision::ExitApp => {
                            if label == "main" {
                                clear_active_session(app_handle);
                                notify_main_webview_focus(app_handle, false);
                                remember_main_geometry(app_handle, window);
                                persist_main_geometry(app_handle);
                            }
                            api.prevent_close();
                            app_handle.exit(0);
                        }
                        WindowCloseDecision::AllowClose => {
                            if label == "update" {
                                app_handle
                                    .state::<AppState>()
                                    .updater
                                    .mark_session_dismissed();
                            }
                        }
                    }
                }
                _ => {}
            }
        })
        .build(tauri::generate_context!())
        .expect("error while building AgentMux desktop client");

    app.run(|app_handle, event| match event {
        RunEvent::ExitRequested { code, api, .. } => {
            if code.is_none() && is_recreating_main(app_handle) {
                api.prevent_exit();
            } else {
                // Tray "退出" / update: keep the window placement (R3-L-15).
                persist_main_geometry(app_handle);
            }
        }
        RunEvent::Exit => {
            release_single_instance(app_handle);
        }
        _ => {}
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    use agentmux_core::allowed_remote_origin;
    use tauri::ipc::Origin;
    use url::Url;

    const REMOTE_ALLOWED_COMMANDS: &[&str] = &[
        "set_active_session",
        // R3-H-04: initial notification channel state for the Web banner.
        "get_notification_status",
        "get_update_status",
        "check_for_updates",
        "open_update_dialog",
        "prepare_desktop_update",
        "cancel_prepared_desktop_update",
        "start_desktop_update",
        "send_test_notification",
        "open_settings_dialog",
        "open_external_url",
        "plugin:event|listen",
        "plugin:event|unlisten",
    ];

    const REMOTE_DENIED_COMMANDS: &[&str] = &[
        "get_desktop_config",
        "save_desktop_config",
        "open_release_page",
        "skip_update_version",
        "dismiss_update_window",
        "open_main_window",
        "close_settings_window",
        "reload_main_window",
        "test_remote_connection",
        // R3-L-02: core plugin commands the old `core:default` grant exposed.
        "plugin:image|from_path",
        "plugin:image|from_bytes",
        "plugin:image|new",
        "plugin:tray|remove_by_id",
        "plugin:tray|new",
        "plugin:tray|set_icon",
        "plugin:event|emit",
        "plugin:event|emit_to",
        "plugin:window|close",
        "plugin:window|destroy",
        "plugin:window|set_title",
        "plugin:window|hide",
        "plugin:webview|create_webview_window",
        "plugin:webview|set_webview_zoom",
        "plugin:menu|new",
        "plugin:app|version",
        "plugin:app|app_hide",
        "plugin:path|resolve_directory",
        "plugin:resources|close",
    ];

    #[test]
    fn remote_main_static_acl_allows_only_cockpit_bridge_commands() {
        let mut ctx: tauri::Context<tauri::Wry> = tauri::generate_context!();
        let authority = ctx.runtime_authority_mut();

        for raw_url in [
            "http://127.0.0.1:22180/",
            "http://127.0.0.1:22180/?token=abc#focus=proj:1",
            "http://localhost:22180/term/",
        ] {
            let origin = Origin::Remote {
                url: Url::parse(raw_url).unwrap(),
            };
            for cmd in REMOTE_ALLOWED_COMMANDS {
                assert!(
                    authority
                        .resolve_access(cmd, "main", "main", &origin)
                        .is_some(),
                    "expected remote main to allow '{cmd}' for {raw_url}"
                );
            }
            for cmd in REMOTE_DENIED_COMMANDS {
                assert!(
                    authority
                        .resolve_access(cmd, "main", "main", &origin)
                        .is_none(),
                    "expected remote main to deny '{cmd}' for {raw_url}"
                );
            }
        }

        // R3-H-02: AgentsView (untrusted transcripts) is no longer statically trusted.
        for raw_url in ["https://evil.example.com/term/", "https://av.whrpc/term/"] {
            let untrusted = Origin::Remote {
                url: Url::parse(raw_url).unwrap(),
            };
            for cmd in REMOTE_ALLOWED_COMMANDS {
                assert!(
                    authority
                        .resolve_access(cmd, "main", "main", &untrusted)
                        .is_none(),
                    "expected untrusted remote origin {raw_url} to deny '{cmd}'"
                );
            }
        }
    }

    #[test]
    fn remote_main_permission_list_matches_capability_file() {
        let raw = include_str!("../capabilities/remote-main.json");
        let parsed: serde_json::Value = serde_json::from_str(raw).unwrap();
        let perms: Vec<String> = parsed["permissions"]
            .as_array()
            .unwrap()
            .iter()
            .map(|v| v.as_str().unwrap().to_string())
            .collect();
        let expected: Vec<String> = REMOTE_MAIN_PERMISSIONS.iter().map(|p| p.to_string()).collect();
        assert_eq!(perms, expected, "remote-main.json and REMOTE_MAIN_PERMISSIONS drifted");
        assert!(
            !perms.iter().any(|p| p == "core:default" || p.ends_with(":default")),
            "R3-L-02: no blanket core:*:default sets for the remote page"
        );
    }

    #[test]
    fn dynamic_acl_grants_custom_remote_origin_with_least_privilege() {
        let mut ctx: tauri::Context<tauri::Wry> = tauri::generate_context!();
        let authority = ctx.runtime_authority_mut();

        let custom_url = "https://lan.example.local:8443/term/";
        let custom_origin = Origin::Remote {
            url: Url::parse(custom_url).unwrap(),
        };
        assert!(
            authority
                .resolve_access("check_for_updates", "main", "main", &custom_origin)
                .is_none(),
            "custom origin should be denied before dynamic capability is added"
        );

        let pattern = allowed_remote_origin(custom_url).unwrap();
        authority
            .add_capability(build_remote_main_capability(
                "remote-main-dynamic-test".to_string(),
                pattern,
            ))
            .unwrap();

        for cmd in REMOTE_ALLOWED_COMMANDS {
            assert!(
                authority
                    .resolve_access(cmd, "main", "main", &custom_origin)
                    .is_some(),
                "expected dynamic remote main to allow '{cmd}' for {custom_url}"
            );
        }
        for cmd in REMOTE_DENIED_COMMANDS {
            assert!(
                authority
                    .resolve_access(cmd, "main", "main", &custom_origin)
                    .is_none(),
                "expected dynamic remote main to deny '{cmd}' for {custom_url}"
            );
        }

        let other_origin = Origin::Remote {
            url: Url::parse("https://other.example.local:8443/term/").unwrap(),
        };
        assert!(
            authority
                .resolve_access("check_for_updates", "main", "main", &other_origin)
                .is_none(),
            "unrelated origin should remain denied"
        );
    }

    #[test]
    fn dynamic_acl_supports_ipv6_and_takes_the_host_literally() {
        // R4-desktop-03: an IPv6 literal made `add_capability` panic; a `*` host would have
        // granted the bridge to other hosts.
        for (remote_url, denied) in [
            (
                "http://[::1]:22180/",
                ["http://[::2]:22180/", "http://[::1]:22181/", "https://[::1]:22180/"],
            ),
            (
                "https://[FD7A:115C:A1E0::1]/term/",
                [
                    "https://[fd7a:115c:a1e0::2]/term/",
                    "https://[fd7a:115c:a1e0::1]:8443/term/",
                    "https://evil.example.com/",
                ],
            ),
            (
                "http://*.example.com/",
                [
                    "http://evil.example.com/",
                    "http://a.b.example.com/",
                    "http://example.com/",
                ],
            ),
        ] {
            let mut ctx: tauri::Context<tauri::Wry> = tauri::generate_context!();
            let authority = ctx.runtime_authority_mut();
            let cfg = DesktopConfig {
                remote_url: remote_url.to_string(),
                ..Default::default()
            };
            authority
                .add_capability(build_remote_main_capability(
                    "remote-main-dynamic-test".to_string(),
                    cfg.allowed_origin().unwrap(),
                ))
                .unwrap();
            let access = |url: &str, cmd: &str| {
                let origin = Origin::Remote {
                    url: Url::parse(url).unwrap(),
                };
                authority
                    .resolve_access(cmd, "main", "main", &origin)
                    .is_some()
            };

            // What Tauri sees: the page itself, and the bare origin of an IPC request.
            let page = cfg.webview_url_with_focus(Some("tmux:$1:1")).unwrap();
            for url in [page.as_str(), &cfg.remote_origin().unwrap()] {
                for cmd in REMOTE_ALLOWED_COMMANDS {
                    assert!(access(url, cmd), "'{cmd}' for {url}");
                }
                for cmd in REMOTE_DENIED_COMMANDS {
                    assert!(!access(url, cmd), "'{cmd}' for {url}");
                }
            }
            for url in denied {
                assert!(!access(url, "check_for_updates"), "{remote_url} grants {url}");
            }
        }
    }

    #[test]
    fn local_settings_and_update_windows_retain_full_management_acl() {
        let mut ctx: tauri::Context<tauri::Wry> = tauri::generate_context!();
        let authority = ctx.runtime_authority_mut();

        let settings_cmds = [
            "get_desktop_config",
            "save_desktop_config",
            "get_notification_status",
            "send_test_notification",
            "open_settings_dialog",
            "open_main_window",
            "close_settings_window",
            "get_app_version",
            "get_update_status",
            "check_for_updates",
            "prepare_desktop_update",
            "cancel_prepared_desktop_update",
            "start_desktop_update",
            "open_update_dialog",
            "open_external_url",
            "test_remote_connection",
            "plugin:event|listen",
        ];
        for cmd in settings_cmds {
            assert!(
                authority
                    .resolve_access(cmd, "settings", "settings", &Origin::Local)
                    .is_some(),
                "expected local settings window to allow '{cmd}'"
            );
        }

        let update_cmds = [
            "get_update_status",
            "check_for_updates",
            "prepare_desktop_update",
            "cancel_prepared_desktop_update",
            "start_desktop_update",
            "skip_update_version",
            "dismiss_update_window",
            "open_external_url",
            "open_release_page",
            "plugin:event|listen",
        ];
        for cmd in update_cmds {
            assert!(
                authority
                    .resolve_access(cmd, "update", "update", &Origin::Local)
                    .is_some(),
                "expected local update window to allow '{cmd}'"
            );
        }

        assert!(
            authority
                .resolve_access("get_desktop_config", "main", "main", &Origin::Local)
                .is_none(),
            "main window should not receive local settings permissions"
        );
    }

    #[test]
    fn local_offline_page_in_main_can_only_retry_or_open_settings() {
        // R3-M-16: the offline page runs at the local origin inside "main".
        let mut ctx: tauri::Context<tauri::Wry> = tauri::generate_context!();
        let authority = ctx.runtime_authority_mut();
        for cmd in ["reload_main_window", "open_settings_dialog"] {
            assert!(
                authority
                    .resolve_access(cmd, "main", "main", &Origin::Local)
                    .is_some(),
                "offline page must be allowed to call '{cmd}'"
            );
        }
        for cmd in [
            "get_desktop_config",
            "save_desktop_config",
            "test_remote_connection",
            "open_external_url",
            "prepare_desktop_update",
            "cancel_prepared_desktop_update",
            "start_desktop_update",
            "set_active_session",
            "plugin:event|emit",
            "plugin:image|from_path",
        ] {
            assert!(
                authority
                    .resolve_access(cmd, "main", "main", &Origin::Local)
                    .is_none(),
                "offline page must not get '{cmd}'"
            );
        }
    }

    #[test]
    fn offline_page_navigation_is_one_shot_and_rust_armed() {
        let offline = agentmux_core::shell::offline_page_url(true, "x", 1);
        assert!(is_offline_page_url(&offline));
        let mut state = MainLoadState::default();
        assert!(!state.take_offline_navigation());
        state.arm_offline_navigation();
        assert!(state.take_offline_navigation());
        assert!(!state.take_offline_navigation());
    }

    #[test]
    fn new_window_handler_opens_http_urls_externally_and_denies_webview_popup() {
        let mut opened: Option<String> = None;
        let valid_url =
            Url::parse("https://av.whrpc/sessions/antigravity-cli/cf1d4e9e-5d73-490a").unwrap();
        let resp = handle_new_window_request_with(valid_url, |u| {
            opened = Some(u);
        });
        assert!(matches!(resp, NewWindowResponse::Deny));
        assert_eq!(
            opened.as_deref(),
            Some("https://av.whrpc/sessions/antigravity-cli/cf1d4e9e-5d73-490a")
        );

        let mut blocked_opened: Option<String> = None;
        let unsafe_url = Url::parse("file:///C:/Windows/System32/calc.exe").unwrap();
        let unsafe_resp = handle_new_window_request_with(unsafe_url, |u| {
            blocked_opened = Some(u);
        });
        assert!(matches!(unsafe_resp, NewWindowResponse::Deny));
        assert_eq!(blocked_opened, None);
    }

    #[test]
    fn remote_main_capability_file_matches_static_trusted_origins() {
        let raw = include_str!("../capabilities/remote-main.json");
        let parsed: serde_json::Value = serde_json::from_str(raw).unwrap();
        let urls: Vec<String> = parsed["remote"]["urls"]
            .as_array()
            .expect("remote-main.json must list remote.urls")
            .iter()
            .map(|v| v.as_str().unwrap().to_string())
            .collect();
        assert_eq!(
            urls,
            static_remote_origin_patterns(),
            "capabilities/remote-main.json and agentmux_core::STATIC_TRUSTED_ORIGINS drifted"
        );
    }

    #[test]
    fn main_navigation_guard_keeps_external_pages_out_of_main_window() {
        let cfg = DesktopConfig {
            remote_url: "https://lan.example.local:8443/term/".to_string(),
            auth_token: "tok".to_string(),
            ..Default::default()
        };
        let trusted = cfg.trusted_main_origins().unwrap();

        let mut opened: Vec<String> = Vec::new();
        let mut navigate = |raw: &str| {
            handle_main_navigation_with(&Url::parse(raw).unwrap(), &trusted, |u| opened.push(u))
        };

        assert!(navigate("https://lan.example.local:8443/term/"));
        assert!(navigate(
            "https://lan.example.local:8443/term/#focus=tmux%3A%241"
        ));
        assert!(navigate("http://127.0.0.1:22180/"));
        // A dragged/clicked external link never loads in "main"; it opens in the browser.
        assert!(!navigate("https://evil.example.com/steal"));
        // R3-H-02: AgentsView is an ordinary external site now.
        assert!(!navigate("https://av.whrpc/term/"));
        // Non-http(s) targets are cancelled without opening anything.
        assert!(!navigate("file:///C:/Users/me/secret.txt"));
        assert!(!navigate("data:text/html,hi"));
        assert_eq!(
            opened,
            vec![
                "https://evil.example.com/steal".to_string(),
                "https://av.whrpc/term/".to_string()
            ]
        );
    }

    #[test]
    fn main_window_redirect_is_reported_not_opened_in_the_browser() {
        // R3-H-02: the configured workbench 302s to another origin while loading.
        let cfg = DesktopConfig {
            remote_url: "https://old.example/term/".to_string(),
            auth_token: "tok".to_string(),
            ..Default::default()
        };
        let trusted = cfg.trusted_main_origins().unwrap();
        let t0 = Instant::now();
        let mut tracker = MainNavigationTracker::with_initial_navigation(t0);
        let mut opened = Vec::new();
        let mut redirected = Vec::new();
        let mut step = |raw: &str, tracker: &mut MainNavigationTracker| {
            let decision = tracker.decide(&Url::parse(raw).unwrap(), &trusted, Instant::now());
            apply_main_navigation_decision(decision, |u| opened.push(u), |u| redirected.push(u))
        };
        assert!(step("https://old.example/term/", &mut tracker));
        assert!(!step("https://new.example/", &mut tracker));
        assert!(opened.is_empty(), "a redirect must not pop up the browser");
        assert_eq!(redirected, vec!["https://new.example/".to_string()]);

        let configured = cfg.webview_url().unwrap();
        let suggestion = remote_url_from_redirect(&configured, "https://new.example/");
        assert_eq!(suggestion.as_deref(), Some("https://new.example/"));
        let msg = main_window_redirect_message(configured.as_str(), "https://new.example/", suggestion.as_deref());
        assert!(msg.contains("https://new.example/") && msg.contains("设置"));
    }

    #[test]
    fn stale_dynamic_origin_is_unreachable_after_remote_url_change() {
        // remote_url A -> B: A's dynamically granted capability cannot be revoked at runtime
        // (Tauri 2.13 has no remove API), but the main window built for B refuses to load A.
        let mut ctx: tauri::Context<tauri::Wry> = tauri::generate_context!();
        let authority = ctx.runtime_authority_mut();
        let old_cfg = DesktopConfig {
            remote_url: "https://old.example.local/term/".to_string(),
            ..Default::default()
        };
        authority
            .add_capability(build_remote_main_capability(
                "remote-main-dynamic-1".to_string(),
                old_cfg.allowed_origin().unwrap(),
            ))
            .unwrap();
        let old_origin = Origin::Remote {
            url: Url::parse("https://old.example.local/term/").unwrap(),
        };
        assert!(authority
            .resolve_access("start_desktop_update", "main", "main", &old_origin)
            .is_some());

        let new_cfg = DesktopConfig {
            remote_url: "https://new.example.local/term/".to_string(),
            ..Default::default()
        };
        let trusted = new_cfg.trusted_main_origins().unwrap();
        assert!(!trusted.contains(&"https://old.example.local".to_string()));
        let mut opened = None;
        assert!(!handle_main_navigation_with(
            &Url::parse("https://old.example.local/term/").unwrap(),
            &trusted,
            |u| opened = Some(u),
        ));
        assert_eq!(opened.as_deref(), Some("https://old.example.local/term/"));
    }

    #[test]
    fn main_window_staleness_tracks_url_and_token_only() {
        let built = DesktopConfig {
            auth_token: "tok".to_string(),
            ..Default::default()
        };
        assert!(
            is_main_window_stale(None, &built),
            "unknown build config is stale"
        );
        assert!(!is_main_window_stale(Some(&built), &built));
        let toggled = DesktopConfig {
            notify_on_done: false,
            close_to_tray: false,
            ..built.clone()
        };
        assert!(!is_main_window_stale(Some(&built), &toggled));
        let new_token = DesktopConfig {
            auth_token: "tok-2".to_string(),
            ..built.clone()
        };
        assert!(is_main_window_stale(Some(&built), &new_token));
    }

    #[test]
    fn save_response_keeps_config_fields_flat_and_warning_optional() {
        let cfg = DesktopConfig {
            auth_token: "tok".to_string(),
            ..Default::default()
        };
        let ok = serde_json::to_value(SaveDesktopConfigResponse {
            config: cfg.clone(),
            main_window_warning: None,
            autostart_warning: None,
        })
        .unwrap();
        assert_eq!(ok["remote_url"], cfg.remote_url.as_str());
        assert_eq!(ok["auth_token"], "tok");
        assert!(ok.get("main_window_warning").is_none());
        assert!(ok.get("autostart_warning").is_none());
        assert_eq!(ok["launch_at_login"], false);

        let warned = serde_json::to_value(SaveDesktopConfigResponse {
            config: cfg,
            main_window_warning: Some(main_window_recreate_warning("等待旧主窗口销毁超时，请重试")),
            autostart_warning: None,
        })
        .unwrap();
        let warning = warned["main_window_warning"].as_str().unwrap();
        assert!(warning.contains("配置已保存"));
        assert!(warning.contains("后台"));
        assert_eq!(warned["auth_token"], "tok");
    }

    #[tokio::test]
    async fn retry_with_linear_backoff_stops_at_first_success() {
        let calls = Arc::new(AtomicUsize::new(0));
        let counter = calls.clone();
        let res = retry_with_linear_backoff(5, Duration::from_millis(1), || {
            let counter = counter.clone();
            async move {
                let n = counter.fetch_add(1, Ordering::SeqCst) + 1;
                if n < 3 {
                    Err(format!("attempt {n} failed"))
                } else {
                    Ok(())
                }
            }
        })
        .await;
        assert!(res.is_ok());
        assert_eq!(calls.load(Ordering::SeqCst), 3);

        let calls = Arc::new(AtomicUsize::new(0));
        let counter = calls.clone();
        let err = retry_with_linear_backoff(3, Duration::from_millis(1), || {
            let counter = counter.clone();
            async move {
                let n = counter.fetch_add(1, Ordering::SeqCst) + 1;
                Err::<(), String>(format!("attempt {n} failed"))
            }
        })
        .await
        .expect_err("all attempts failing must surface the last error");
        assert_eq!(err, "attempt 3 failed");
        assert_eq!(calls.load(Ordering::SeqCst), 3);
    }

    #[test]
    fn window_open_gate_deduplicates_concurrent_creation_and_resets_on_drop() {
        let gates = WindowOpenGates::default();

        let first = gates.update.try_begin();
        assert!(first.is_some(), "initial acquire must succeed");
        assert!(
            gates.update.try_begin().is_none(),
            "concurrent update window creation must be rejected while first is in flight"
        );
        // Independent gates must not block each other.
        let settings = gates.settings.try_begin();
        assert!(settings.is_some(), "settings gate should stay independent");

        drop(first);
        drop(settings);

        assert!(
            gates.update.try_begin().is_some(),
            "update gate must unlock automatically once guard is dropped"
        );
    }

    #[tokio::test]
    async fn wait_for_window_destroyed_wakes_promptly_on_signal() {
        let signal = Arc::new(WindowDestroySignal::new());
        let rx = signal.subscribe();
        let gone = Arc::new(AtomicBool::new(false));

        let sig_task = signal.clone();
        let gone_task = gone.clone();
        tokio::spawn(async move {
            tokio::time::sleep(Duration::from_millis(25)).await;
            gone_task.store(true, Ordering::SeqCst);
            sig_task.notify_destroyed();
        });

        wait_for_window_destroyed(
            rx,
            Duration::from_secs(2),
            Duration::from_millis(200),
            || gone.load(Ordering::SeqCst),
        )
        .await
        .expect("waiter should complete once WindowEvent::Destroyed fires");
    }

    #[tokio::test]
    async fn wait_for_window_destroyed_times_out_when_window_never_disappears() {
        let signal = WindowDestroySignal::new();
        let rx = signal.subscribe();

        let err = wait_for_window_destroyed(
            rx,
            Duration::from_millis(60),
            Duration::from_millis(20),
            || false,
        )
        .await
        .expect_err("waiter must fail with timeout if window stays alive");
        assert!(err.contains("超时"));
    }

    #[test]
    fn recreate_counter_tracks_guards_and_clears_on_drop() {
        let counter = RecreateCounter::new();
        assert!(!counter.is_active());
        let g1 = counter.enter();
        assert!(counter.is_active());
        let g2 = counter.enter();
        assert!(counter.is_active());
        drop(g1);
        assert!(counter.is_active());
        drop(g2);
        assert!(!counter.is_active());
    }

    #[test]
    fn decide_window_close_exits_when_close_to_tray_is_disabled() {
        assert_eq!(
            decide_window_close("main", false, true),
            WindowCloseDecision::ExitApp
        );
        assert_eq!(
            decide_window_close("main", true, true),
            WindowCloseDecision::HideToTray
        );
        // R3-L-20: with main present the settings window is destroyed (rebuilt on demand)
        // instead of keeping a hidden webview that receives every broadcast event.
        assert_eq!(
            decide_window_close("settings", false, true),
            WindowCloseDecision::AllowClose
        );
        assert_eq!(
            decide_window_close("settings", true, true),
            WindowCloseDecision::AllowClose
        );
        // Without main, the tray is the only entry: keep it alive hidden.
        assert_eq!(
            decide_window_close("settings", true, false),
            WindowCloseDecision::HideToTray
        );
        // Closing settings when no main window exists and close_to_tray is false exits cleanly.
        assert_eq!(
            decide_window_close("settings", false, false),
            WindowCloseDecision::ExitApp
        );
        // Closing settings while main is transiently absent mid-recreation must NOT exit the app.
        assert_eq!(
            decide_window_close(
                "settings",
                false,
                should_treat_main_as_present(false, true),
            ),
            WindowCloseDecision::AllowClose
        );
        assert_eq!(
            decide_window_close("update", false, true),
            WindowCloseDecision::AllowClose
        );
    }

    #[test]
    fn settings_reload_emits_only_when_reopening_hidden_window() {
        assert!(should_emit_settings_reload(false));
        assert!(!should_emit_settings_reload(true));
    }

    #[test]
    fn dispatch_once_with_fallback_never_invokes_both_eval_and_emit() {
        let mut fallback_calls = 0usize;
        dispatch_once_with_fallback(|| Ok::<(), &str>(()), || fallback_calls += 1);
        assert_eq!(
            fallback_calls, 0,
            "fallback emit must not run when primary eval succeeds"
        );

        dispatch_once_with_fallback(|| Err("eval failed"), || fallback_calls += 1);
        assert_eq!(
            fallback_calls, 1,
            "fallback emit must run exactly once when primary eval fails"
        );
    }

    #[test]
    fn focus_deduplicator_suppresses_consecutive_identical_states_and_resets() {
        let dedup = FocusDeduplicator::default();
        assert!(dedup.should_emit(true));
        assert!(!dedup.should_emit(true));
        assert!(dedup.should_emit(false));
        assert!(!dedup.should_emit(false));
        dedup.reset();
        assert!(dedup.should_emit(false));
    }
}
