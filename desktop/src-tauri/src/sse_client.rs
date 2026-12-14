use agentmux_core::{
    parse_state_changed, remote_url_from_redirect, DesktopConfig, NotificationRouter,
    ReconnectBackoff, SseParser,
};
use futures_util::{Stream, StreamExt};
use reqwest::header::{ACCEPT, AUTHORIZATION, CONTENT_TYPE, LOCATION};
use std::pin::Pin;
use std::time::Duration;
use tauri::{AppHandle, Manager};
use tokio::sync::watch;

use crate::{update_notification_status, win32, AppState};

const SSE_CONNECT_TIMEOUT: Duration = Duration::from_secs(15);
const SSE_TCP_KEEPALIVE: Duration = Duration::from_secs(30);
const SSE_HTTP2_KEEPALIVE_INTERVAL: Duration = Duration::from_secs(20);
const SSE_HTTP2_KEEPALIVE_TIMEOUT: Duration = Duration::from_secs(10);
// Response headers / first chunk may legitimately take a while: the server builds the full
// tree snapshot (AgentsView round-trips) before its first write. Timing out too early turns
// a slow-but-healthy server into an endless reconnect loop where every attempt triggers
// another full build (R2-M-01, client side). Dead connections are still caught by the
// connect timeout, TCP/HTTP2 keepalive and the idle heartbeat watchdog.
const SSE_RESPONSE_HEADER_TIMEOUT: Duration = Duration::from_secs(60);
const SSE_FIRST_CHUNK_TIMEOUT: Duration = Duration::from_secs(60);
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

/// Waits for a config update that changes connection-relevant fields
/// ([`DesktopConfig::sse_connection_changed`]) relative to `active`. Updates that only touch
/// notification toggles, tray or updater preferences are consumed without returning, so the
/// running SSE connection is not interrupted (R2-L-16) — those settings are read live per
/// event instead. Returns `false` once the config channel is closed. Cancel-safe.
async fn wait_for_sse_reconfigure(
    config_rx: &mut watch::Receiver<DesktopConfig>,
    active: &DesktopConfig,
) -> bool {
    loop {
        if config_rx.changed().await.is_err() {
            return false;
        }
        if active.sse_connection_changed(&config_rx.borrow_and_update()) {
            return true;
        }
    }
}

/// Latest notification preferences for routing an event: read from `AppState` at event time
/// so toggles saved while connected take effect without reconnecting.
fn live_notification_config(app: &AppHandle, fallback: &DesktopConfig) -> DesktopConfig {
    app.try_state::<AppState>()
        .and_then(|state| state.config.read().ok().map(|guard| guard.clone()))
        .unwrap_or_else(|| fallback.clone())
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
                        .sse_events_url()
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

            let reconfigured = tokio::select! {
                _ = run_single_connection(&app, &cfg, &mut router, &mut backoff) => None,
                changed = wait_for_sse_reconfigure(&mut config_rx, &cfg) => Some(changed),
            };

            match reconfigured {
                Some(false) => break,
                Some(true) => {
                    backoff.reset();
                    continue;
                }
                None => {}
            }

            let delay = backoff.next_delay();
            tokio::select! {
                _ = tokio::time::sleep(delay) => {}
                changed = wait_for_sse_reconfigure(&mut config_rx, &cfg) => {
                    if !changed {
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
        // R3-H-02: never follow redirects. reqwest drops `Authorization` on a cross-host hop,
        // so following `av.whrpc/term/*` -> `agentmux.whrpc` turned into an endless 401 that
        // blamed the token. A 3xx is reported as "service moved" instead.
        .redirect(reqwest::redirect::Policy::none())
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

/// Error text for an SSE request answered with a redirect (R3-H-02).
fn sse_redirect_message(code: u16, location: &str, suggestion: Option<&str>) -> String {
    match suggestion {
        Some(target) => format!(
            "远端服务已迁移到 {target}（HTTP {code}），请在设置中把远端地址更新为该地址"
        ),
        None if !location.is_empty() => format!(
            "远端地址返回重定向 (HTTP {code} -> {location})，请检查远端地址配置"
        ),
        None => format!("远端地址返回重定向 (HTTP {code})，请检查远端地址配置"),
    }
}

async fn run_single_connection(
    app: &AppHandle,
    cfg: &DesktopConfig,
    router: &mut NotificationRouter,
    backoff: &mut ReconnectBackoff,
) {
    let events_url = match cfg.sse_events_url() {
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

    if resp.status().is_redirection() {
        let code = resp.status().as_u16();
        let location = resp
            .headers()
            .get(LOCATION)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .to_string();
        let suggestion = remote_url_from_redirect(resp.url(), &location);
        let msg = sse_redirect_message(code, &location, suggestion.as_deref());
        update_notification_status(app, |st| {
            st.sse_state = "error".to_string();
            st.sse_error = Some(msg);
            if suggestion.is_some() {
                st.suggested_remote_url = suggestion;
            }
        });
        return;
    }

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
                            let notify_cfg = live_notification_config(app, cfg);

                            if let Some(action) =
                                router.evaluate(&ev, &notify_cfg, focused, active_session.as_ref())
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

    #[tokio::test]
    async fn sse_reconfigure_ignores_notification_toggles_but_reacts_to_connection_fields() {
        let initial = DesktopConfig {
            auth_token: "tok".to_string(),
            ..Default::default()
        };
        let (tx, mut rx) = watch::channel(initial.clone());
        let _ = rx.borrow_and_update();
        let active = initial.clone();

        // Toggle-only updates must not end the wait (i.e. must not drop the connection).
        let toggles = DesktopConfig {
            notify_on_done: false,
            notify_on_waiting: false,
            flash_taskbar: false,
            close_to_tray: false,
            skipped_update_version: Some("v9.9.9".to_string()),
            ..initial.clone()
        };
        tx.send(toggles.clone()).unwrap();
        let waited = tokio::time::timeout(
            Duration::from_millis(50),
            wait_for_sse_reconfigure(&mut rx, &active),
        )
        .await;
        assert!(
            waited.is_err(),
            "toggle-only change must not trigger a reconnect"
        );

        // A connection-relevant change (here: CA bundle path) must end the wait.
        let waiter = tokio::spawn(async move {
            let changed = wait_for_sse_reconfigure(&mut rx, &active).await;
            (changed, rx)
        });
        tx.send(DesktopConfig {
            ca_cert_path: Some("C:/certs/lan.pem".to_string()),
            ..toggles
        })
        .unwrap();
        let (changed, mut rx) = tokio::time::timeout(Duration::from_secs(2), waiter)
            .await
            .expect("connection-relevant change must end the wait promptly")
            .unwrap();
        assert!(changed);

        // Closing the channel reports `false` so the subscriber loop can exit.
        drop(tx);
        assert!(!wait_for_sse_reconfigure(&mut rx, &initial).await);
    }

    #[test]
    fn redirect_message_points_at_migration_instead_of_the_token() {
        let moved = sse_redirect_message(302, "https://agentmux.whrpc/api/events", Some("https://agentmux.whrpc/"));
        assert!(moved.contains("已迁移到 https://agentmux.whrpc/"), "{moved}");
        assert!(!moved.contains("令牌"));
        let odd = sse_redirect_message(307, "ftp://x", None);
        assert!(odd.contains("ftp://x"));
        assert!(sse_redirect_message(301, "", None).contains("301"));
    }

    #[tokio::test]
    async fn sse_client_does_not_follow_redirects() {
        // R3-H-02: a local one-shot server answers 302 to another host; the client must
        // surface the 302 (not follow it and lose the Authorization header).
        use std::io::{Read, Write};
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        let server = std::thread::spawn(move || {
            let (mut sock, _) = listener.accept().unwrap();
            let mut buf = [0u8; 2048];
            let _ = sock.read(&mut buf);
            let _ = sock.write_all(
                b"HTTP/1.1 302 Found\r\nLocation: http://moved.invalid/api/events\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
            );
        });
        let client = build_http_client(&DesktopConfig::default()).unwrap();
        let resp = client
            .get(format!("http://{addr}/term/api/events"))
            .header(AUTHORIZATION, "Bearer tok")
            .send()
            .await
            .expect("a redirect response is not an error");
        assert_eq!(resp.status().as_u16(), 302);
        let location = resp.headers().get(LOCATION).unwrap().to_str().unwrap().to_string();
        assert_eq!(
            remote_url_from_redirect(resp.url(), &location).as_deref(),
            Some("http://moved.invalid/")
        );
        server.join().unwrap();
    }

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
