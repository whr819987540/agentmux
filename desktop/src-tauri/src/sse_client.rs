use agentmux_core::{
    parse_state_changed, DesktopConfig, NotificationRouter, ReconnectBackoff, SseParser,
};
use futures_util::StreamExt;
use reqwest::header::{ACCEPT, AUTHORIZATION};
use tauri::{AppHandle, Manager};
use tokio::sync::watch;

use crate::{update_notification_status, win32, AppState};

pub fn spawn_sse_subscriber(app: AppHandle, mut config_rx: watch::Receiver<DesktopConfig>) {
    tauri::async_runtime::spawn(async move {
        let mut router = NotificationRouter::new();
        let mut backoff = ReconnectBackoff::default();

        loop {
            let cfg = config_rx.borrow_and_update().clone();
            if cfg.auth_token.trim().is_empty() {
                update_notification_status(&app, |st| {
                    st.sse_state = "idle".to_string();
                    st.sse_url = cfg
                        .sse_events_url(false)
                        .map(|u| u.to_string())
                        .unwrap_or_default();
                    st.sse_error = Some("未配置访问令牌 (Auth Token)".to_string());
                });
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
            .map_err(|e| format!("读取自定义根证书 '{ca_path}' 失败: {e}"))?;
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
                return Err(format!("证书文件 '{ca_path}' 中未找到有效 PEM 证书"));
            }
            Err(e) => {
                return Err(format!("解析 PEM 证书 '{ca_path}' 失败: {e}"));
            }
        }
    }

    builder
        .build()
        .map_err(|e| format!("创建 HTTP 客户端失败: {e}"))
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

fn format_reqwest_error(err: &reqwest::Error) -> String {
    let base = err.to_string();
    let lower = base.to_ascii_lowercase();
    if lower.contains("cert") || lower.contains("tls") || lower.contains("ssl") || lower.contains("schannel") {
        format!("TLS/证书校验失败: {base}（请确认局域网根证书已导入 Windows 受信任根证书颁发机构）")
    } else {
        format!("SSE 连接失败: {base}")
    }
}

async fn run_single_connection(
    app: &AppHandle,
    cfg: &DesktopConfig,
    router: &mut NotificationRouter,
    backoff: &mut ReconnectBackoff,
) {
    let events_url = match cfg.sse_events_url(false) {
        Ok(u) => u,
        Err(e) => {
            update_notification_status(app, |st| {
                st.sse_state = "error".to_string();
                st.sse_error = Some(format!("远端地址无效: {e}"));
            });
            return;
        }
    };

    let url_str = events_url.to_string();
    update_notification_status(app, |st| {
        st.sse_state = "connecting".to_string();
        st.sse_url = url_str.clone();
        st.sse_error = None;
    });

    let client = match build_http_client(cfg) {
        Ok(c) => c,
        Err(e) => {
            update_notification_status(app, |st| {
                st.sse_state = "error".to_string();
                st.sse_error = Some(e);
            });
            return;
        }
    };

    let resp = match client
        .get(events_url)
        .header(AUTHORIZATION, format!("Bearer {}", cfg.auth_token))
        .header(ACCEPT, "text/event-stream")
        .send()
        .await
    {
        Ok(r) => r,
        Err(e) => {
            let msg = format_reqwest_error(&e);
            update_notification_status(app, |st| {
                st.sse_state = "error".to_string();
                st.sse_error = Some(msg);
            });
            return;
        }
    };

    if !resp.status().is_success() {
        let code = resp.status();
        let msg = if code.as_u16() == 401 {
            "SSE 鉴权失败 (HTTP 401)，请检查访问令牌 (Auth Token)".to_string()
        } else {
            format!("SSE 服务端返回异常状态码: HTTP {code}")
        };
        update_notification_status(app, |st| {
            st.sse_state = "error".to_string();
            st.sse_error = Some(msg);
        });
        return;
    }

    backoff.reset();
    update_notification_status(app, |st| {
        st.sse_state = "connected".to_string();
        st.sse_error = None;
    });

    let mut parser = SseParser::new();
    let mut stream = resp.bytes_stream();

    while let Some(item) = stream.next().await {
        let chunk = match item {
            Ok(c) => c,
            Err(e) => {
                update_notification_status(app, |st| {
                    st.sse_state = "error".to_string();
                    st.sse_error = Some(format!("SSE 数据流中断: {e}"));
                });
                return;
            }
        };
        for frame in parser.push_bytes(&chunk) {
            match parse_state_changed(&frame) {
                Ok(Some(ev)) => {
                    let ev_label = if !ev.title.trim().is_empty() {
                        ev.title.trim().to_string()
                    } else {
                        ev.node_key.clone()
                    };
                    let summary = format!(
                        "{} · {} (should_notify={})",
                        ev.state, ev_label, ev.should_notify
                    );
                    update_notification_status(app, |st| {
                        st.events_received = st.events_received.saturating_add(1);
                        st.last_event_summary = Some(summary);
                    });

                    let focused = is_window_focused_and_active(app);
                    let active_session = app
                        .state::<AppState>()
                        .active_session
                        .read()
                        .ok()
                        .and_then(|g| g.clone());

                    if let Some(action) =
                        router.evaluate(&ev, cfg, focused, active_session.as_ref())
                    {
                        if action.flash_taskbar {
                            if let Some(win) = app.get_webview_window("main") {
                                win32::flash_window(&win);
                            }
                        }
                        if action.show_toast {
                            let app_clone = app.clone();
                            let title = action.title.clone();
                            let body = action.body.clone();
                            let node_key = action.node_key.clone();
                            let toast_summary = format!("{} — {}", action.title, action.body);

                            let dispatch_res = tauri::async_runtime::spawn_blocking(move || {
                                win32::show_toast_with_click(app_clone, title, body, node_key)
                            })
                            .await;

                            match dispatch_res {
                                Ok(Ok(report)) => {
                                    update_notification_status(app, |st| {
                                        st.toasts_sent = st.toasts_sent.saturating_add(1);
                                        st.aumid = report.aumid;
                                        st.windows_setting = report.windows_setting;
                                        st.last_toast_summary = Some(toast_summary);
                                        st.last_toast_error = None;
                                    });
                                }
                                Ok(Err(err)) => {
                                    update_notification_status(app, |st| {
                                        st.last_toast_error = Some(err);
                                    });
                                }
                                Err(join_err) => {
                                    update_notification_status(app, |st| {
                                        st.last_toast_error =
                                            Some(format!("Toast 后台任务异常: {join_err}"));
                                    });
                                }
                            }
                        }
                    }
                }
                Ok(None) => {}
                Err(e) => {
                    update_notification_status(app, |st| {
                        st.last_event_summary = Some(format!("解析 state_changed 失败: {e}"));
                    });
                }
            }
        }
    }

    update_notification_status(app, |st| {
        st.sse_state = "error".to_string();
        st.sse_error = Some("SSE 连接已关闭，正在自动重连...".to_string());
    });
}
