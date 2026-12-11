mod sse_client;
mod win32;

use agentmux_core::DesktopConfig;
use std::sync::RwLock;
use tauri::menu::{Menu, MenuItem};
use tauri::tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent};
use tauri::{AppHandle, Emitter, Manager, State, WebviewUrl, WebviewWindowBuilder, WindowEvent};
use tokio::sync::watch;

struct AppState {
    config: RwLock<DesktopConfig>,
    config_tx: watch::Sender<DesktopConfig>,
}

fn build_init_script(token: &str) -> String {
    let token_json = serde_json::to_string(token).unwrap_or_else(|_| "\"\"".to_string());
    format!(
        r#"(function() {{
  try {{
    var tok = {token_json};
    if (tok && tok.length > 0) {{
      localStorage.setItem('agentmux_token', tok);
    }}
  }} catch (_) {{}}

  window.__agentmuxFocusNode = function(nodeKey) {{
    try {{
      if (typeof nodeKey === 'string' && nodeKey.length > 0) {{
        window.location.hash = 'focus=' + encodeURIComponent(nodeKey);
        window.dispatchEvent(new CustomEvent('agentmux://focus-node', {{
          detail: {{ node_key: nodeKey }}
        }}));
      }}
    }} catch (_) {{}}
  }};

  window.addEventListener('keydown', function(e) {{
    if (!e) return;
    var key = (e.key || '').toLowerCase();
    var ctrl = e.ctrlKey && !e.metaKey;
    if (ctrl && !e.altKey && (key === 'w' || key === 't' || key === 'n' || key === 'tab')) {{
      e.preventDefault();
      return;
    }}
    if (ctrl && e.shiftKey && !e.altKey && key === 'u') {{
      e.preventDefault();
      return;
    }}
    if (e.altKey && !ctrl && !e.metaKey && key === 'n') {{
      e.preventDefault();
      return;
    }}
  }}, {{ capture: true }});
}})();"#
    )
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
        .inner_size(580.0, 580.0)
        .min_inner_size(460.0, 480.0)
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

fn setup_tray(app: &tauri::App) -> tauri::Result<()> {
    let open_item = MenuItem::with_id(app, "open", "打开", true, None::<&str>)?;
    let settings_item = MenuItem::with_id(app, "settings", "设置...", true, None::<&str>)?;
    let quit_item = MenuItem::with_id(app, "quit", "退出", true, None::<&str>)?;

    let menu = Menu::with_items(app, &[&open_item, &settings_item, &quit_item])?;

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
        .manage(AppState {
            config: RwLock::new(initial_config.clone()),
            config_tx,
        })
        .invoke_handler(tauri::generate_handler![
            get_desktop_config,
            save_desktop_config,
            open_main_window,
            close_settings_window
        ])
        .setup(move |app| {
            setup_tray(app)?;

            let handle = app.handle().clone();
            sse_client::spawn_sse_subscriber(handle.clone(), config_rx);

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
                }
            }
        })
        .run(tauri::generate_context!())
        .expect("error while running AgentMux desktop client");
}
