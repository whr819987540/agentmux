use agentmux_core::{
    parse_state_changed, DesktopConfig, NotificationRouter, ReconnectBackoff, SseParser,
};
use futures_util::StreamExt;
use reqwest::header::{ACCEPT, AUTHORIZATION};
use tauri::{AppHandle, Manager};
use tokio::sync::watch;

use crate::win32;

pub fn spawn_sse_subscriber(app: AppHandle, mut config_rx: watch::Receiver<DesktopConfig>) {
    tauri::async_runtime::spawn(async move {
        let mut router = NotificationRouter::new();
        let mut backoff = ReconnectBackoff::default();

        loop {
            let cfg = config_rx.borrow_and_update().clone();
            if cfg.auth_token.trim().is_empty() {
                if config_rx.changed().await.is_err() {
                    break;
                }
                backoff.reset();
                continue;
            }

            let cancelled = tokio::select! {
                _ = run_single_connection(&app, &cfg, &mut router, &mut backoff) => false,
                res = config_rx.changed() => {
                    if res.is_err() {
                        break;
                    }
                    true
                }
            };

            if cancelled {
                backoff.reset();
                continue;
            }

            let delay = backoff.next_delay();
            tokio::select! {
                _ = tokio::time::sleep(delay) => {}
                res = config_rx.changed() => {
                    if res.is_err() {
                        break;
                    }
                    backoff.reset();
                }
            }
        }
    });
}

fn build_http_client(cfg: &DesktopConfig) -> Result<reqwest::Client, String> {
    let mut builder = reqwest::Client::builder();

    if let Some(ca_path) = cfg.ca_cert_path.as_deref() {
        let pem_bytes = std::fs::read(ca_path)
            .map_err(|e| format!("failed to read ca_cert_path '{ca_path}': {e}"))?;
        let certs = reqwest::Certificate::from_pem_bundle(&pem_bytes).or_else(|_| {
            reqwest::Certificate::from_pem(&pem_bytes).map(|single| vec![single])
        });
        match certs {
            Ok(list) if !list.is_empty() => {
                for cert in list {
                    builder = builder.add_root_certificate(cert);
                }
            }
            Ok(_) => {
                return Err(format!("no certificates found in '{ca_path}'"));
            }
            Err(e) => {
                return Err(format!("invalid PEM certificate '{ca_path}': {e}"));
            }
        }
    }

    builder
        .build()
        .map_err(|e| format!("failed to build reqwest client: {e}"))
}

fn is_window_focused_and_active(app: &AppHandle) -> bool {
    let Some(win) = app.get_webview_window("main") else {
        return false;
    };
    let visible = win.is_visible().unwrap_or(false);
    let minimized = win.is_minimized().unwrap_or(false);
    let focused = win.is_focused().unwrap_or(false);
    visible && !minimized && focused
}

async fn run_single_connection(
    app: &AppHandle,
    cfg: &DesktopConfig,
    router: &mut NotificationRouter,
    backoff: &mut ReconnectBackoff,
) {
    let Ok(events_url) = cfg.sse_events_url(false) else {
        return;
    };
    let Ok(client) = build_http_client(cfg) else {
        return;
    };

    let resp = match client
        .get(events_url)
        .header(AUTHORIZATION, format!("Bearer {}", cfg.auth_token))
        .header(ACCEPT, "text/event-stream")
        .send()
        .await
    {
        Ok(r) => r,
        Err(_) => return,
    };

    if !resp.status().is_success() {
        return;
    }

    backoff.reset();
    let mut parser = SseParser::new();
    let mut stream = resp.bytes_stream();

    while let Some(item) = stream.next().await {
        let Ok(chunk) = item else {
            break;
        };
        for frame in parser.push_bytes(&chunk) {
            if let Ok(Some(ev)) = parse_state_changed(&frame) {
                let focused = is_window_focused_and_active(app);
                if let Some(action) = router.evaluate(&ev, cfg, focused) {
                    if action.flash_taskbar {
                        if let Some(win) = app.get_webview_window("main") {
                            win32::flash_window(&win);
                        }
                    }
                    if action.show_toast {
                        win32::show_toast_with_click(
                            app.clone(),
                            action.title,
                            action.body,
                            action.node_key,
                        );
                    }
                }
            }
        }
    }
}
