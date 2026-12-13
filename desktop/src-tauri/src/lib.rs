mod sse_client;
mod updater;
mod win32;

use agentmux_core::{
    build_init_script, normalize_external_http_url, normalize_tag, ActiveSession, DesktopConfig,
    NotificationStatusSnapshot, UpdateStatusSnapshot,
};
use std::collections::HashSet;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::time::Duration;
use tauri::ipc::CapabilityBuilder;
use tauri::menu::{Menu, MenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::webview::NewWindowResponse;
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

const STATIC_REMOTE_ORIGINS: &[&str] = &[
    "https://av.whrpc/*",
    "http://127.0.0.1:22180/*",
    "http://localhost:22180/*",
];

const REMOTE_MAIN_PERMISSIONS: &[&str] = &[
    "core:default",
    "core:event:default",
    "core:window:default",
    "allow-set-active-session",
    "allow-get-update-status",
    "allow-check-for-updates",
    "allow-open-update-dialog",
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
            if main_exists || close_to_tray {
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
    pub(crate) single_instance: Mutex<Option<win32::SingleInstanceGuard>>,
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

fn grant_remote_origin_capability(app: &AppHandle, cfg: &DesktopConfig) -> Result<(), String> {
    let origin = cfg.allowed_origin().map_err(|e| e.to_string())?;
    let state = app.state::<AppState>();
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
    let _ = app.emit(NOTIFICATION_STATUS_EVENT, &snapshot);
    snapshot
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

fn handle_new_window_request(url: url::Url) -> NewWindowResponse<tauri::Wry> {
    handle_new_window_request_with(url, |validated| {
        tauri::async_runtime::spawn_blocking(move || {
            let _ = win32::open_external_url(&validated);
        });
    })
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
        return;
    }

    let has_token = app
        .try_state::<AppState>()
        .and_then(|st| st.config.read().ok().map(|g| !g.auth_token.trim().is_empty()))
        .unwrap_or(false);
    if has_token {
        let _ = ensure_main_window_async(app).await;
    } else {
        let _ = open_settings_window_async(app).await;
    }
}

fn build_main_window_blocking(
    app: &AppHandle,
    cfg: &DesktopConfig,
    visible: bool,
    focus: bool,
    minimized: bool,
    initial_focus_node: Option<&str>,
) -> Result<(), String> {
    grant_remote_origin_capability(app, cfg)?;
    let url = cfg
        .webview_url_with_focus(initial_focus_node)
        .map_err(|e| e.to_string())?;
    let init_script = build_init_script(&cfg.auth_token);

    let win = WebviewWindowBuilder::new(app, "main", WebviewUrl::External(url))
        .title("AgentMux")
        .inner_size(1360.0, 860.0)
        .min_inner_size(900.0, 600.0)
        .center()
        .visible(visible)
        .focused(visible && focus && !minimized)
        .initialization_script(&init_script)
        .on_new_window(|url, _features| handle_new_window_request(url))
        // The Web UI uses HTML5 drag & drop (drag a session onto another to relate them);
        // Tauri's native drop handler replaces WebView2's and swallows those events on Windows.
        // The app consumes no Tauri file-drop events, so nothing else depends on it.
        .disable_drag_drop_handler()
        .build()
        .map_err(|e| e.to_string())?;

    win32::configure_webview2(&win);
    if visible && minimized {
        let _ = win.minimize();
    } else if visible && focus {
        let _ = win.show();
        let _ = win.set_focus();
    }
    Ok(())
}

fn build_settings_window_blocking(app: &AppHandle) -> Result<(), String> {
    let win = WebviewWindowBuilder::new(app, "settings", WebviewUrl::App("settings.html".into()))
        .title("AgentMux 设置")
        .inner_size(580.0, 780.0)
        .min_inner_size(460.0, 560.0)
        .center()
        .build()
        .map_err(|e| e.to_string())?;

    let _ = win.show();
    let _ = win.set_focus();
    Ok(())
}

fn build_update_window_blocking(app: &AppHandle) -> Result<(), String> {
    let win = WebviewWindowBuilder::new(app, "update", WebviewUrl::App("update.html".into()))
        .title("AgentMux 版本更新")
        .inner_size(560.0, 560.0)
        .min_inner_size(460.0, 440.0)
        .center()
        .build()
        .map_err(|e| e.to_string())?;

    let _ = win.show();
    let _ = win.set_focus();
    Ok(())
}

/// Ensures the `"main"` window exists and is focused, optionally navigating to
/// `focus_node`. Always reads the latest `AppState.config` under `main_window_lock`
/// and executes `WebviewWindowBuilder::build()` on a blocking worker thread off the
/// Windows WebView2/UI thread to avoid wry#583 reentrancy deadlocks.
pub(crate) async fn ensure_main_window_with_focus_async(
    app: AppHandle,
    focus_node: Option<String>,
) -> Result<(), String> {
    let state = app.state::<AppState>();
    let _op_lock = state.main_window_lock.lock().await;

    if let Some(existing) = app.get_webview_window("main") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        if let Some(key) = focus_node.as_deref() {
            dispatch_focus_node_to_window(&app, &existing, key);
        }
        return Ok(());
    }

    let cfg = state
        .config
        .read()
        .map(|guard| guard.clone())
        .map_err(|e| e.to_string())?;
    grant_remote_origin_capability(&app, &cfg)?;
    let _ = cfg
        .webview_url_with_focus(focus_node.as_deref())
        .map_err(|e| e.to_string())?;

    let app_for_build = app.clone();
    tauri::async_runtime::spawn_blocking(move || {
        build_main_window_blocking(&app_for_build, &cfg, true, true, false, focus_node.as_deref())
    })
    .await
    .map_err(|e| format!("创建主窗口任务异常: {e}"))?
}

pub(crate) async fn ensure_main_window_async(app: AppHandle) -> Result<(), String> {
    ensure_main_window_with_focus_async(app, None).await
}

/// Safely recreates `"main"` when it currently exists (e.g. after `remote_url`
/// or `auth_token` changes). Reads the latest `AppState.config` under
/// `main_window_lock`, waits for the old `"main"` window to emit
/// `WindowEvent::Destroyed` and disappear from Tauri's window registry before
/// building the replacement window, preventing `WindowLabelAlreadyExists("main")`
/// and stale-config races without stealing focus from `"settings"`.
pub(crate) async fn recreate_main_window_if_exists_async(app: AppHandle) -> Result<(), String> {
    let state = app.state::<AppState>();
    let _op_lock = state.main_window_lock.lock().await;

    let Some(existing) = app.get_webview_window("main") else {
        return Ok(());
    };
    let cfg = state
        .config
        .read()
        .map(|guard| guard.clone())
        .map_err(|e| e.to_string())?;
    grant_remote_origin_capability(&app, &cfg)?;
    let _ = cfg.webview_url().map_err(|e| e.to_string())?;

    let was_visible = existing.is_visible().unwrap_or(false);
    let was_minimized = was_visible && existing.is_minimized().unwrap_or(false);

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

    clear_active_session(&app);
    reset_notified_main_focus(&app);

    let app_for_build = app.clone();
    tauri::async_runtime::spawn_blocking(move || {
        build_main_window_blocking(&app_for_build, &cfg, was_visible, false, was_minimized, None)
    })
    .await
    .map_err(|e| format!("重建主窗口任务异常: {e}"))?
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

    let Some(_gate) = app.state::<AppState>().window_gates.settings.try_begin() else {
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
    if let Some(existing) = app.get_webview_window("update") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

    let Some(_gate) = app.state::<AppState>().window_gates.update.try_begin() else {
        return Ok(());
    };

    if let Some(existing) = app.get_webview_window("update") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

    let app_for_build = app.clone();
    tauri::async_runtime::spawn_blocking(move || build_update_window_blocking(&app_for_build))
        .await
        .map_err(|e| format!("创建更新窗口任务异常: {e}"))?
}

#[tauri::command]
fn get_desktop_config(state: State<'_, AppState>) -> Result<DesktopConfig, String> {
    state
        .config
        .read()
        .map(|guard| guard.clone())
        .map_err(|e| e.to_string())
}

#[tauri::command]
async fn save_desktop_config(
    app: AppHandle,
    config: DesktopConfig,
) -> Result<DesktopConfig, String> {
    let app_for_save = app.clone();
    let (normalized, url_or_token_changed) =
        tauri::async_runtime::spawn_blocking(move || -> Result<(DesktopConfig, bool), String> {
            let state = app_for_save.state::<AppState>();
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

            let changed =
                current.remote_url != merged.remote_url || current.auth_token != merged.auth_token;
            {
                let mut guard = state.config.write().map_err(|e| e.to_string())?;
                *guard = merged.clone();
            }

            state
                .updater
                .set_skipped_version(merged.skipped_update_version.clone());
            let _ = state.config_tx.send(merged.clone());

            Ok((merged, changed))
        })
        .await
        .map_err(|e| format!("保存配置任务异常: {e}"))??;

    if url_or_token_changed {
        recreate_main_window_if_exists_async(app).await?;
    }

    Ok(normalized)
}

#[tauri::command]
fn set_active_session(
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
    let body = "如果你看到这条 Windows Toast，说明桌面通知工作正常。点击可返回工作台。".to_string();
    let summary = format!("{title} — {body}");

    let res = tauri::async_runtime::spawn_blocking(move || {
        win32::show_toast_with_click(app_for_toast, title, body, String::new())
    })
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
        let _ = settings.hide();
    }
    Ok(())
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
        WindowCloseDecision::HideToTray | WindowCloseDecision::AllowClose => {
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
        let state = app_for_save.state::<AppState>();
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
    let open_item = MenuItem::with_id(app, "open", "打开", true, None::<&str>)?;
    let settings_item = MenuItem::with_id(app, "settings", "设置...", true, None::<&str>)?;
    let update_item = MenuItem::with_id(app, "check_update", "检查更新...", true, None::<&str>)?;
    let quit_item = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;

    let menu = Menu::with_items(app, &[&open_item, &settings_item, &update_item, &quit_item])?;

    let mut builder = TrayIconBuilder::with_id("agentmux-tray")
        .menu(&menu)
        .tooltip("AgentMux")
        .show_menu_on_left_click(false)
        .on_menu_event(|app, event| match event.id().as_ref() {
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

pub fn run() {
    win32::init_process_aumid();

    let Some(mut single_instance) = win32::acquire_single_instance() else {
        return;
    };

    let initial_config = agentmux_core::config::load().unwrap_or_default();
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
            start_desktop_update,
            skip_update_version,
            dismiss_update_window,
            open_update_dialog,
            open_external_url,
            open_release_page
        ])
        .setup(move |app| {
            let current_ver = updater::current_app_version(app.handle());
            let desktop_updater = Arc::new(updater::DesktopUpdater::new(
                &current_ver,
                initial_config.skipped_update_version.clone(),
            ));

            let initial_notif_status = NotificationStatusSnapshot {
                aumid: win32::AUMID.to_string(),
                ..Default::default()
            };

            let initial_granted_origins: HashSet<String> = STATIC_REMOTE_ORIGINS
                .iter()
                .map(|origin| (*origin).to_string())
                .collect();

            let handle = app.handle().clone();
            {
                let activate_handle = handle.clone();
                single_instance.start_watcher(move || {
                    let target = activate_handle.clone();
                    tauri::async_runtime::spawn(async move {
                        activate_existing_instance_async(target).await;
                    });
                });
            }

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
                single_instance: Mutex::new(Some(single_instance)),
            });

            setup_tray(app)?;

            grant_remote_origin_capability(&handle, &initial_config)
                .map_err(|e| std::io::Error::new(std::io::ErrorKind::Other, e))?;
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

            if initial_config.auth_token.trim().is_empty() {
                build_settings_window_blocking(&handle)
                    .map_err(|e| std::io::Error::new(std::io::ErrorKind::Other, e))?;
            } else {
                build_main_window_blocking(&handle, &initial_config, true, true, false, None)
                    .map_err(|e| std::io::Error::new(std::io::ErrorKind::Other, e))?;
            }

            Ok(())
        })
        .on_window_event(|window, event| {
            let label = window.label();
            match event {
                WindowEvent::Focused(focused) if label == "main" => {
                    notify_main_webview_focus(window.app_handle(), *focused);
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
                            }
                            api.prevent_close();
                            let _ = window.hide();
                        }
                        WindowCloseDecision::ExitApp => {
                            if label == "main" {
                                clear_active_session(app_handle);
                                notify_main_webview_focus(app_handle, false);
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
        "get_update_status",
        "check_for_updates",
        "open_update_dialog",
        "start_desktop_update",
        "send_test_notification",
        "open_settings_dialog",
        "open_external_url",
        "plugin:event|listen",
    ];

    const REMOTE_DENIED_COMMANDS: &[&str] = &[
        "get_desktop_config",
        "save_desktop_config",
        "open_release_page",
        "skip_update_version",
        "dismiss_update_window",
        "open_main_window",
        "close_settings_window",
    ];

    #[test]
    fn remote_main_static_acl_allows_only_cockpit_bridge_commands() {
        let mut ctx: tauri::Context<tauri::Wry> = tauri::generate_context!();
        let authority = ctx.runtime_authority_mut();

        for raw_url in [
            "https://av.whrpc/term/",
            "https://av.whrpc/term/?token=abc#focus=proj:1",
            "http://127.0.0.1:22180/",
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

        let untrusted = Origin::Remote {
            url: Url::parse("https://evil.example.com/term/").unwrap(),
        };
        for cmd in REMOTE_ALLOWED_COMMANDS {
            assert!(
                authority
                    .resolve_access(cmd, "main", "main", &untrusted)
                    .is_none(),
                "expected untrusted remote origin to deny '{cmd}'"
            );
        }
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
            "start_desktop_update",
            "open_update_dialog",
            "open_external_url",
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
        // Settings window hides when main exists or close_to_tray is enabled.
        assert_eq!(
            decide_window_close("settings", false, true),
            WindowCloseDecision::HideToTray
        );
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
            WindowCloseDecision::HideToTray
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
