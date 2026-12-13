use agentmux_core::{
    parse_state_changed, DesktopConfig, NotificationRouter, ReconnectBackoff, SseParser,
};
use futures_util::{Stream, StreamExt};
use reqwest::header::{ACCEPT, AUTHORIZATION, CONTENT_TYPE};
use std::pin::Pin;
use std::time::Duration;
use tauri::{AppHandle, Manager};
use tokio::sync::watch;

use crate::{update_notification_status, win32, AppState};

const SSE_CONNECT_TIMEOUT: Duration = Duration::from_secs(15);
const SSE_TCP_KEEPALIVE: Duration = Duration::from_secs(30);
const SSE_HTTP2_KEEPALIVE_INTERVAL: Duration = Duration::from_secs(20);
const SSE_HTTP2_KEEPALIVE_TIMEOUT: Duration = Duration::from_secs(10);
const SSE_RESPONSE_HEADER_TIMEOUT: Duration = Duration::from_secs(20);
const SSE_FIRST_CHUNK_TIMEOUT: Duration = Duration::from_secs(20);
const SSE_IDLE_HEARTBEAT_TIMEOUT: Duration = Duration::from_secs(45);

#[derive(Debug, PartialEq, Eq)]
enum SseChunkEvent<B> {
    Chunk { bytes: B, is_first: bool },
    Closed,
    FirstPacketTimeout,
    IdleTimeout,
    StreamError(String),
}

struct SseStreamWatchdog<S> {
    stream: Pin<Box<S>>,
    first_chunk_timeout: Duration,
    idle_timeout: Duration,
    received_first: bool,
}

impl<S, B, E> SseStreamWatchdog<S>
where
    S: Stream<Item = Result<B, E>>,
    B: AsRef<[u8]>,
    E: std::fmt::Display,
{
    fn new(stream: S, first_chunk_timeout: Duration, idle_timeout: Duration) -> Self {
        Self {
            stream: Box::pin(stream),
            first_chunk_timeout,
            idle_timeout,
            received_first: false,
        }
    }

    async fn next_chunk(&mut self) -> SseChunkEvent<B> {
        let timeout = if self.received_first {
            self.idle_timeout
        } else {
            self.first_chunk_timeout
        };
        let deadline = tokio::time::Instant::now() + timeout;

        loop {
            let next_item = match tokio::time::timeout_at(deadline, self.stream.next()).await {
                Ok(item) => item,
                Err(_) => {
                    return if self.received_first {
                        SseChunkEvent::IdleTimeout
                    } else {
                        SseChunkEvent::FirstPacketTimeout
                    };
                }
            };

            match next_item {
                Some(Ok(chunk)) => {
                    if chunk.as_ref().is_empty() {
                        continue;
                    }
                    let is_first = !self.received_first;
                    self.received_first = true;
                    return SseChunkEvent::Chunk {
                        bytes: chunk,
                        is_first,
                    };
                }
                Some(Err(e)) => return SseChunkEvent::StreamError(e.to_string()),
                None => return SseChunkEvent::Closed,
            }
        }
    }
}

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
    let mut builder = reqwest::Client::builder()
        .connect_timeout(SSE_CONNECT_TIMEOUT)
        .tcp_keepalive(Some(SSE_TCP_KEEPALIVE))
        .http2_keep_alive_interval(Some(SSE_HTTP2_KEEPALIVE_INTERVAL))
        .http2_keep_alive_timeout(SSE_HTTP2_KEEPALIVE_TIMEOUT)
        .http2_keep_alive_while_idle(true);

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

fn is_event_stream_content_type(header_val: Option<&str>) -> bool {
    let Some(raw) = header_val else {
        return false;
    };
    let media_type = raw.split(';').next().unwrap_or("").trim();
    media_type.eq_ignore_ascii_case("text/event-stream")
}

fn format_reqwest_error(err: &reqwest::Error) -> String {
    let base = err.to_string();
    let lower = base.to_ascii_lowercase();
    if err.is_timeout() {
        format!("SSE 连接超时: {base}")
    } else if lower.contains("cert")
        || lower.contains("tls")
        || lower.contains("ssl")
        || lower.contains("schannel")
    {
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

    let cfg_for_client = cfg.clone();
    let client = match tauri::async_runtime::spawn_blocking(move || build_http_client(&cfg_for_client))
        .await
        .map_err(|e| format!("创建 HTTP 客户端任务异常: {e}"))
        .and_then(|res| res)
    {
        Ok(c) => c,
        Err(e) => {
            update_notification_status(app, |st| {
                st.sse_state = "error".to_string();
                st.sse_error = Some(e);
            });
            return;
        }
    };

    let resp = match tokio::time::timeout(
        SSE_RESPONSE_HEADER_TIMEOUT,
        client
            .get(events_url)
            .header(AUTHORIZATION, format!("Bearer {}", cfg.auth_token))
            .header(ACCEPT, "text/event-stream")
            .send(),
    )
    .await
    {
        Ok(Ok(r)) => r,
        Ok(Err(e)) => {
            let msg = format_reqwest_error(&e);
            update_notification_status(app, |st| {
                st.sse_state = "error".to_string();
                st.sse_error = Some(msg);
            });
            return;
        }
        Err(_) => {
            update_notification_status(app, |st| {
                st.sse_state = "error".to_string();
                st.sse_error = Some(format!(
                    "SSE 连接响应超时（{}s 未收到服务端响应），正在自动重连...",
                    SSE_RESPONSE_HEADER_TIMEOUT.as_secs()
                ));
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

    let content_type = resp
        .headers()
        .get(CONTENT_TYPE)
        .and_then(|v| v.to_str().ok());
    if !is_event_stream_content_type(content_type) {
        let actual = content_type.unwrap_or("<missing>");
        update_notification_status(app, |st| {
            st.sse_state = "error".to_string();
            st.sse_error = Some(format!(
                "SSE 响应类型异常（期望 text/event-stream，实际 {actual}），请检查远端地址配置"
            ));
        });
        return;
    }

    update_notification_status(app, |st| {
        st.sse_state = "connected".to_string();
        st.sse_error = None;
    });

    let mut parser = SseParser::new();
    let mut watchdog = SseStreamWatchdog::new(
        resp.bytes_stream(),
        SSE_FIRST_CHUNK_TIMEOUT,
        SSE_IDLE_HEARTBEAT_TIMEOUT,
    );

    let err_msg = loop {
        match watchdog.next_chunk().await {
            SseChunkEvent::Chunk { bytes, is_first } => {
                if is_first {
                    backoff.reset();
                }
                for frame in parser.push_bytes(&bytes) {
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
                                    let toast_summary =
                                        format!("{} — {}", action.title, action.body);

                                    let dispatch_res =
                                        tauri::async_runtime::spawn_blocking(move || {
                                            win32::show_toast_with_click(
                                                app_clone, title, body, node_key,
                                            )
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
                                                st.last_toast_error = Some(format!(
                                                    "Toast 后台任务异常: {join_err}"
                                                ));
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
            SseChunkEvent::FirstPacketTimeout => {
                break format!(
                    "SSE 首包超时（{}s 未收到服务端数据），正在自动重连...",
                    SSE_FIRST_CHUNK_TIMEOUT.as_secs()
                );
            }
            SseChunkEvent::IdleTimeout => {
                break format!(
                    "SSE 心跳超时（{}s 未收到服务端数据），正在自动重连...",
                    SSE_IDLE_HEARTBEAT_TIMEOUT.as_secs()
                );
            }
            SseChunkEvent::StreamError(e) => {
                break format!("SSE 数据流中断: {e}");
            }
            SseChunkEvent::Closed => {
                break "SSE 连接已关闭，正在自动重连...".to_string();
            }
        }
    };

    update_notification_status(app, |st| {
        st.sse_state = "error".to_string();
        st.sse_error = Some(err_msg);
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    use futures_util::stream;

    #[test]
    fn build_http_client_succeeds_with_timeouts_and_keepalive() {
        let cfg = DesktopConfig::default();
        assert!(build_http_client(&cfg).is_ok());
    }

    #[test]
    fn content_type_validator_requires_text_event_stream() {
        assert!(is_event_stream_content_type(Some("text/event-stream")));
        assert!(is_event_stream_content_type(Some(
            "text/event-stream; charset=utf-8"
        )));
        assert!(is_event_stream_content_type(Some(
            "  TEXT/EVENT-STREAM ; charset=UTF-8 "
        )));
        assert!(!is_event_stream_content_type(Some("text/html; charset=utf-8")));
        assert!(!is_event_stream_content_type(Some("application/json")));
        assert!(!is_event_stream_content_type(Some("text/event-stream-extra")));
        assert!(!is_event_stream_content_type(Some("")));
        assert!(!is_event_stream_content_type(None));
    }

    #[tokio::test]
    async fn sse_watchdog_triggers_first_packet_timeout_when_stalled() {
        let stalled = stream::pending::<Result<Vec<u8>, &'static str>>();
        let mut watchdog = SseStreamWatchdog::new(
            stalled,
            Duration::from_millis(40),
            Duration::from_millis(200),
        );
        assert_eq!(watchdog.next_chunk().await, SseChunkEvent::FirstPacketTimeout);
    }

    #[tokio::test]
    async fn sse_watchdog_triggers_idle_timeout_after_initial_packet() {
        let s = stream::unfold(0u8, |step| async move {
            match step {
                0 => Some((
                    Ok::<Vec<u8>, &'static str>(b"event: snapshot\ndata: {}\n\n".to_vec()),
                    1,
                )),
                _ => {
                    tokio::time::sleep(Duration::from_secs(5)).await;
                    None
                }
            }
        });

        let mut watchdog = SseStreamWatchdog::new(
            s,
            Duration::from_millis(200),
            Duration::from_millis(50),
        );
        match watchdog.next_chunk().await {
            SseChunkEvent::Chunk { bytes, is_first } => {
                assert!(is_first);
                assert!(!bytes.is_empty());
            }
            other => panic!("expected first chunk, got {other:?}"),
        }
        assert_eq!(watchdog.next_chunk().await, SseChunkEvent::IdleTimeout);
    }

    #[tokio::test]
    async fn sse_watchdog_stays_alive_across_periodic_heartbeats() {
        let s = stream::unfold(0u8, |step| async move {
            if step >= 4 {
                return None;
            }
            if step > 0 {
                tokio::time::sleep(Duration::from_millis(25)).await;
            }
            Some((
                Ok::<Vec<u8>, &'static str>(b"event: heartbeat\ndata: {}\n\n".to_vec()),
                step + 1,
            ))
        });

        let mut watchdog = SseStreamWatchdog::new(
            s,
            Duration::from_millis(120),
            Duration::from_millis(90),
        );
        let mut first_flags = Vec::new();
        loop {
            match watchdog.next_chunk().await {
                SseChunkEvent::Chunk { is_first, .. } => first_flags.push(is_first),
                SseChunkEvent::Closed => break,
                other => panic!("unexpected watchdog exit during heartbeats: {other:?}"),
            }
        }
        assert_eq!(first_flags, vec![true, false, false, false]);
    }

    #[tokio::test]
    async fn sse_watchdog_does_not_reset_timeout_on_empty_chunks() {
        let s = stream::unfold(0u8, |step| async move {
            if step == 0 {
                return Some((
                    Ok::<Vec<u8>, &'static str>(b"event: snapshot\ndata: {}\n\n".to_vec()),
                    1,
                ));
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
            Some((Ok::<Vec<u8>, &'static str>(Vec::new()), step.saturating_add(1)))
        });

        let mut watchdog = SseStreamWatchdog::new(
            s,
            Duration::from_millis(120),
            Duration::from_millis(65),
        );
        assert!(matches!(
            watchdog.next_chunk().await,
            SseChunkEvent::Chunk { is_first: true, .. }
        ));
        assert_eq!(watchdog.next_chunk().await, SseChunkEvent::IdleTimeout);
    }

    #[tokio::test]
    async fn sse_watchdog_reports_stream_errors() {
        let s = stream::iter(vec![
            Ok::<Vec<u8>, &'static str>(b"event: snapshot\ndata: {}\n\n".to_vec()),
            Err("connection reset"),
        ]);
        let mut watchdog = SseStreamWatchdog::new(
            s,
            Duration::from_millis(100),
            Duration::from_millis(100),
        );
        assert!(matches!(
            watchdog.next_chunk().await,
            SseChunkEvent::Chunk { is_first: true, .. }
        ));
        assert_eq!(
            watchdog.next_chunk().await,
            SseChunkEvent::StreamError("connection reset".to_string())
        );
    }
}
