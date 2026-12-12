mod sse_client;
mod updater;
mod win32;

use agentmux_core::{build_init_script, normalize_tag, DesktopConfig, UpdateStatusSnapshot};
use std::sync::{Arc, RwLock};
use tauri::menu::{Menu, MenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::{AppHandle, Emitter, Manager, State, WebviewUrl, WebviewWindowBuilder, WindowEvent};
use tokio::sync::watch;

pub(crate) struct AppState {
    pub(crate) config: RwLock<DesktopConfig>,
    pub(crate) config_tx: watch::Sender<DesktopConfig>,
    pub(crate) updater: Arc<updater::DesktopUpdater>,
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

fn ensure_main_window(app: &AppHandle, cfg: &DesktopConfig, recreate: bool) -> Result<(), String> {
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

    let win = WebviewWindowBuilder::new(app, "settings", WebviewUrl::App("settings.html".into()))
        .title("AgentMux 设置")
        .inner_size(580.0, 690.0)
        .min_inner_size(460.0, 540.0)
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

    let win = WebviewWindowBuilder::new(app, "update", WebviewUrl::App("update.html".into()))
        .title("AgentMux 版本更新")
        .inner_size(540.0, 500.0)
        .min_inner_size(440.0, 380.0)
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
fn open_release_page(url: String) -> Result<(), String> {
    updater::open_release_page_url(&url)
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
    let initial_config = agentmux_core::config::load().unwrap_or_default();
    let (config_tx, config_rx) = watch::channel(initial_config.clone());

    tauri::Builder::default()
        .invoke_handler(tauri::generate_handler![
            get_desktop_config,
            save_desktop_config,
            open_main_window,
            close_settings_window,
            get_app_version,
            get_update_status,
            check_for_updates,
            start_desktop_update,
            skip_update_version,
            dismiss_update_window,
            open_update_dialog,
            open_release_page
        ])
        .setup(move |app| {
            let current_ver = updater::current_app_version(app.handle());
            let desktop_updater = Arc::new(updater::DesktopUpdater::new(
                &current_ver,
                initial_config.skipped_update_version.clone(),
            ));

            app.manage(AppState {
                config: RwLock::new(initial_config.clone()),
                config_tx,
                updater: desktop_updater,
            });

            setup_tray(app)?;

            let handle = app.handle().clone();
            sse_client::spawn_sse_subscriber(handle.clone(), config_rx);
            updater::spawn_auto_update_checker(handle.clone());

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
            if let WindowEvent::CloseRequested { api, .. } = event {
                let label = window.label();
                if label == "main" {
                    let close_to_tray = window
                        .app_handle()
                        .state::<AppState>()
                        .config
                        .read()
                        .map(|c| c.close_to_tray)
                        .unwrap_or(true);
                    if close_to_tray {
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
        })
        .run(tauri::generate_context!())
        .expect("error while running AgentMux desktop client");
}
