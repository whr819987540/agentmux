mod sse_client;
mod updater;
mod win32;

use agentmux_core::{
    build_init_script, normalize_external_http_url, normalize_tag, ActiveSession, DesktopConfig,
    NotificationStatusSnapshot, UpdateStatusSnapshot,
};
use std::collections::HashSet;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use tauri::ipc::CapabilityBuilder;
use tauri::menu::{Menu, MenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::webview::NewWindowResponse;
use tauri::{
    AppHandle, Emitter, Manager, RunEvent, State, WebviewUrl, WebviewWindowBuilder, WindowEvent,
};
use tokio::sync::watch;

const NOTIFICATION_STATUS_EVENT: &str = "agentmux://notification-status";
const WINDOW_FOCUS_EVENT: &str = "agentmux://window-focus";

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
    opening: AtomicBool,
}

impl WindowOpenGate {
    const fn new() -> Self {
        Self {
            opening: AtomicBool::new(false),
        }
    }

    pub(crate) fn try_begin(&self) -> Option<WindowOpenGuard<'_>> {
        self.opening
            .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
            .ok()
            .map(|_| WindowOpenGuard {
                flag: &self.opening,
            })
    }
}

pub(crate) struct WindowOpenGuard<'a> {
    flag: &'a AtomicBool,
}

impl Drop for WindowOpenGuard<'_> {
    fn drop(&mut self) {
        self.flag.store(false, Ordering::SeqCst);
    }
}

pub(crate) struct WindowOpenGates {
    pub(crate) main: WindowOpenGate,
    pub(crate) settings: WindowOpenGate,
    pub(crate) update: WindowOpenGate,
}

impl Default for WindowOpenGates {
    fn default() -> Self {
        Self {
            main: WindowOpenGate::new(),
            settings: WindowOpenGate::new(),
            update: WindowOpenGate::new(),
        }
    }
}

pub(crate) struct AppState {
    pub(crate) config: RwLock<DesktopConfig>,
    pub(crate) config_tx: watch::Sender<DesktopConfig>,
    pub(crate) updater: Arc<updater::DesktopUpdater>,
    pub(crate) active_session: RwLock<Option<ActiveSession>>,
    pub(crate) notif_status: RwLock<NotificationStatusSnapshot>,
    pub(crate) granted_remote_origins: RwLock<HashSet<String>>,
    pub(crate) window_gates: WindowOpenGates,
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

pub fn focus_main_window(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.unminimize();
        let _ = win.set_focus();
    }
}

pub fn focus_main_and_select_node(app: &AppHandle, node_key: &str) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.unminimize();
        let _ = win.set_focus();
        if let Ok(json_key) = serde_json::to_string(node_key) {
            let js = format!(
                "window.__agentmuxFocusNode && window.__agentmuxFocusNode({json_key});"
            );
            let _ = win.eval(&js);
        }
    }
    let _ = app.emit("agentmux://focus-node", node_key.to_string());
}

fn notify_main_webview_focus(app: &AppHandle, focused: bool) {
    if let Some(win) = app.get_webview_window("main") {
        let js = format!(
            "window.__agentmuxWindowFocusChanged && window.__agentmuxWindowFocusChanged({focused});"
        );
        let _ = win.eval(&js);
    }
    let _ = app.emit(WINDOW_FOCUS_EVENT, focused);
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

pub(crate) fn activate_existing_instance(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.show();
        let _ = win.unminimize();
        let _ = win.set_focus();
        return;
    }

    let cfg = app
        .try_state::<AppState>()
        .and_then(|st| st.config.read().ok().map(|g| g.clone()));
    if let Some(cfg) = cfg {
        if cfg.auth_token.trim().is_empty() {
            let _ = open_settings_window(app);
        } else {
            let _ = ensure_main_window(app, &cfg, false);
        }
    } else {
        let _ = open_settings_window(app);
    }
}

fn ensure_main_window(app: &AppHandle, cfg: &DesktopConfig, recreate: bool) -> Result<(), String> {
    grant_remote_origin_capability(app, cfg)?;
    if !recreate {
        if let Some(existing) = app.get_webview_window("main") {
            let _ = existing.show();
            let _ = existing.unminimize();
            let _ = existing.set_focus();
            return Ok(());
        }
    }

    let state = app.state::<AppState>();
    let Some(_gate) = state.window_gates.main.try_begin() else {
        return Ok(());
    };

    if recreate {
        if let Some(existing) = app.get_webview_window("main") {
            let _ = existing.destroy();
        }
    } else if let Some(existing) = app.get_webview_window("main") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

    let url = cfg.webview_url().map_err(|e| e.to_string())?;
    let init_script = build_init_script(&cfg.auth_token);

    let win = WebviewWindowBuilder::new(app, "main", WebviewUrl::External(url))
        .title("AgentMux")
        .inner_size(1360.0, 860.0)
        .min_inner_size(900.0, 600.0)
        .center()
        .initialization_script(&init_script)
        .on_new_window(|url, _features| handle_new_window_request(url))
        .build()
        .map_err(|e| e.to_string())?;

    win32::configure_webview2(&win);
    let _ = win.show();
    let _ = win.set_focus();
    Ok(())
}

fn open_settings_window(app: &AppHandle) -> Result<(), String> {
    if let Some(existing) = app.get_webview_window("settings") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

    let state = app.state::<AppState>();
    let Some(_gate) = state.window_gates.settings.try_begin() else {
        return Ok(());
    };

    if let Some(existing) = app.get_webview_window("settings") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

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

pub(crate) fn open_update_window(app: &AppHandle) -> Result<(), String> {
    if let Some(existing) = app.get_webview_window("update") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

    let state = app.state::<AppState>();
    let Some(_gate) = state.window_gates.update.try_begin() else {
        return Ok(());
    };

    if let Some(existing) = app.get_webview_window("update") {
        let _ = existing.show();
        let _ = existing.unminimize();
        let _ = existing.set_focus();
        return Ok(());
    }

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

#[tauri::command]
fn get_desktop_config(state: State<'_, AppState>) -> Result<DesktopConfig, String> {
    state
        .config
        .read()
        .map(|guard| guard.clone())
        .map_err(|e| e.to_string())
}

#[tauri::command]
fn save_desktop_config(
    app: AppHandle,
    state: State<'_, AppState>,
    config: DesktopConfig,
) -> Result<DesktopConfig, String> {
    let normalized = config.normalized().map_err(|e| e.to_string())?;
    agentmux_core::config::save(&normalized).map_err(|e| e.to_string())?;
    grant_remote_origin_capability(&app, &normalized)?;

    let (url_or_token_changed, main_exists) = {
        let mut guard = state.config.write().map_err(|e| e.to_string())?;
        let changed =
            guard.remote_url != normalized.remote_url || guard.auth_token != normalized.auth_token;
        *guard = normalized.clone();
        (changed, app.get_webview_window("main").is_some())
    };

    state
        .updater
        .set_skipped_version(normalized.skipped_update_version.clone());
    let _ = state.config_tx.send(normalized.clone());

    if main_exists && url_or_token_changed {
        let was_visible = app
            .get_webview_window("main")
            .and_then(|w| w.is_visible().ok())
            .unwrap_or(false);
        ensure_main_window(&app, &normalized, true)?;
        if !was_visible {
            if let Some(w) = app.get_webview_window("main") {
                let _ = w.hide();
            }
        }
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
fn open_settings_dialog(app: AppHandle) -> Result<(), String> {
    open_settings_window(&app)
}

#[tauri::command]
fn open_main_window(app: AppHandle, state: State<'_, AppState>) -> Result<(), String> {
    let cfg = state
        .config
        .read()
        .map(|guard| guard.clone())
        .map_err(|e| e.to_string())?;
    ensure_main_window(&app, &cfg, false)?;
    if let Some(settings) = app.get_webview_window("settings") {
        let _ = settings.hide();
    }
    Ok(())
}

#[tauri::command]
fn close_settings_window(app: AppHandle) -> Result<(), String> {
    if let Some(settings) = app.get_webview_window("settings") {
        let _ = settings.hide();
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
fn skip_update_version(
    app: AppHandle,
    state: State<'_, AppState>,
    version: String,
) -> Result<DesktopConfig, String> {
    let normalized_ver = normalize_tag(&version);
    let skipped = if normalized_ver.is_empty() {
        None
    } else {
        Some(normalized_ver)
    };

    let updated = {
        let mut guard = state.config.write().map_err(|e| e.to_string())?;
        guard.skipped_update_version = skipped.clone();
        guard.clone()
    };

    agentmux_core::config::save(&updated).map_err(|e| e.to_string())?;
    state.updater.set_skipped_version(skipped);
    state.updater.mark_session_dismissed();
    let _ = state.config_tx.send(updated.clone());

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
fn open_update_dialog(app: AppHandle) -> Result<(), String> {
    open_update_window(&app)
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
                let cfg = app
                    .state::<AppState>()
                    .config
                    .read()
                    .ok()
                    .map(|g| g.clone());
                if let Some(cfg) = cfg {
                    let _ = ensure_main_window(app, &cfg, false);
                }
            }
            "settings" => {
                let _ = open_settings_window(app);
            }
            "check_update" => {
                let _ = open_update_window(app);
                let handle = app.clone();
                tauri::async_runtime::spawn(async move {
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
                let app = tray.app_handle();
                let cfg = app
                    .state::<AppState>()
                    .config
                    .read()
                    .ok()
                    .map(|g| g.clone());
                if let Some(cfg) = cfg {
                    let _ = ensure_main_window(app, &cfg, false);
                }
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
                    let main_handle = activate_handle.clone();
                    let _ = activate_handle.run_on_main_thread(move || {
                        activate_existing_instance(&main_handle);
                    });
                });
            }

            app.manage(AppState {
                config: RwLock::new(initial_config.clone()),
                config_tx,
                updater: desktop_updater,
                active_session: RwLock::new(None),
                notif_status: RwLock::new(initial_notif_status),
                granted_remote_origins: RwLock::new(initial_granted_origins),
                window_gates: WindowOpenGates::default(),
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
                open_settings_window(&handle)
                    .map_err(|e| std::io::Error::new(std::io::ErrorKind::Other, e))?;
            } else {
                ensure_main_window(&handle, &initial_config, false)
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
                WindowEvent::CloseRequested { api, .. } => {
                    if label == "main" {
                        let close_to_tray = window
                            .app_handle()
                            .state::<AppState>()
                            .config
                            .read()
                            .map(|c| c.close_to_tray)
                            .unwrap_or(true);
                        if close_to_tray {
                            notify_main_webview_focus(window.app_handle(), false);
                            api.prevent_close();
                            let _ = window.hide();
                        }
                    } else if label == "settings" {
                        api.prevent_close();
                        let _ = window.hide();
                    } else if label == "update" {
                        window
                            .app_handle()
                            .state::<AppState>()
                            .updater
                            .mark_session_dismissed();
                    }
                }
                _ => {}
            }
        })
        .build(tauri::generate_context!())
        .expect("error while building AgentMux desktop client");

    app.run(|app_handle, event| {
        if matches!(event, RunEvent::Exit) {
            release_single_instance(app_handle);
        }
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
}
