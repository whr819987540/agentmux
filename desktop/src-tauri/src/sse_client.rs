use agentmux_core::{
    parse_snapshot, parse_state_changed, remote_url_from_redirect, should_retract_toast,
    toast_tag_for_node, ChannelFailure, ChannelHealth, DesktopConfig, NotificationRouter,
    NotificationStatusSnapshot, ReconnectBackoff, ReplayFilter, SessionTracker, SnapshotEvent,
    SnapshotReconcile, SseParser, TOAST_TAG_SUMMARY,
};
use futures_util::{Stream, StreamExt};
use reqwest::header::{ACCEPT, AUTHORIZATION, CONTENT_TYPE, LOCATION};
use std::pin::Pin;
use std::time::{Duration, Instant};
use tauri::{AppHandle, Manager};
use tokio::sync::watch;

use crate::notifications::{
    apply_channel, clear_channel_alert, is_muted, main_window_focused, main_window_visible,
    queue_toast, raise_channel_alert, retract_toast,
};
use crate::{update_notification_status, win32, AppState};

/// Per-subscription state that survives reconnects.
#[derive(Default)]
struct SseState {
    router: NotificationRouter,
    /// Last known session states, for offline catch-up (R3-M-05).
    tracker: SessionTracker,
    /// Tells events from before the last snapshot (R4F-22).
    replay: ReplayFilter,
    /// Channel health and alerting (R3-H-04).
    health: ChannelHealth,
    backoff: ReconnectBackoff,
}

impl SseState {
    /// The connection settings changed (other server or token): start over.
    fn reconfigured(&mut self, app: &AppHandle) {
        self.backoff.reset();
        self.tracker.reset();
        self.replay = ReplayFilter::default();
        if self.health.alert_active() {
            clear_channel_alert(app);
        }
        self.health.on_reconfigured();
    }

    /// Brings the known session states and the notification dedup in line with a `snapshot`.
    fn reconcile_snapshot(&mut self, snap: &SnapshotEvent) -> SnapshotReconcile {
        // R4-desktop-01: before the caller records what the offline summary announces.
        self.router.sync_snapshot(snap);
        self.replay.snapshot_received(snap, Instant::now());
        self.tracker.reconcile_snapshot(snap)
    }
}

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
        let mut sse = SseState::default();

        loop {
            let cfg = config_rx.borrow_and_update().clone();
            if cfg.auth_token.trim().is_empty() {
                if sse.health.alert_active() {
                    clear_channel_alert(&app);
                }
                sse.health.on_unconfigured();
                sse.tracker.reset();
                let health = &sse.health;
                update_notification_status(&app, |st| {
                    st.sse_state = "idle".to_string();
                    st.sse_url = cfg
                        .sse_events_url()
                        .map(|u| u.to_string())
                        .unwrap_or_default();
                    st.sse_error = Some("未配置访问令牌 (Auth Token)".to_string());
                    st.unread_count = None;
                    apply_channel(st, health);
                    st.channel_detail = Some("未配置访问令牌 (Auth Token)".to_string());
                });
                if config_rx.changed().await.is_err() {
                    break;
                }
                sse.reconfigured(&app);
                continue;
            }

            let reconfigured = tokio::select! {
                _ = run_single_connection(&app, &cfg, &mut sse) => None,
                changed = wait_for_sse_reconfigure(&mut config_rx, &cfg) => Some(changed),
            };

            match reconfigured {
                Some(false) => break,
                Some(true) => {
                    sse.reconfigured(&app);
                    continue;
                }
                None => {}
            }

            let delay = sse.backoff.next_delay();
            tokio::select! {
                _ = tokio::time::sleep(delay) => {}
                changed = wait_for_sse_reconfigure(&mut config_rx, &cfg) => {
                    if !changed {
                        break;
                    }
                    sse.reconfigured(&app);
                }
            }
        }
    });
}

/// Records a failed attempt (or a dropped stream): updates the status payload and raises the
/// one-per-outage alert when the failure persists (R3-H-04).
fn record_failure(
    app: &AppHandle,
    sse: &mut SseState,
    kind: ChannelFailure,
    message: String,
    extra: impl FnOnce(&mut NotificationStatusSnapshot),
) {
    let alert = sse.health.on_failure(kind, message.clone(), Instant::now());
    let health = &sse.health;
    update_notification_status(app, |st| {
        st.sse_state = "error".to_string();
        st.sse_error = Some(message);
        apply_channel(st, health);
        extra(st);
    });
    if let Some(alert) = alert {
        if !is_muted(app) {
            raise_channel_alert(app, &alert);
        }
    }
}

pub(crate) fn build_http_client(cfg: &DesktopConfig) -> Result<reqwest::Client, String> {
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

fn is_event_stream_content_type(header_val: Option<&str>) -> bool {
    let Some(raw) = header_val else {
        return false;
    };
    let media_type = raw.split(';').next().unwrap_or("").trim();
    media_type.eq_ignore_ascii_case("text/event-stream")
}

/// Full error text including the source chain (reqwest's `Display` hides the TLS/DNS cause).
pub(crate) fn error_chain_text(err: &(dyn std::error::Error + 'static)) -> String {
    let mut text = err.to_string();
    let mut source = err.source();
    while let Some(cause) = source {
        let part = cause.to_string();
        if !text.contains(&part) {
            text.push_str(": ");
            text.push_str(&part);
        }
        source = cause.source();
    }
    text
}

fn is_tls_error_text(lower: &str) -> bool {
    lower.contains("cert")
        || lower.contains("tls")
        || lower.contains("ssl")
        || lower.contains("schannel")
}

fn classify_reqwest_error(err: &reqwest::Error) -> (ChannelFailure, String) {
    let base = error_chain_text(err);
    let lower = base.to_ascii_lowercase();
    if err.is_timeout() {
        (ChannelFailure::Transient, format!("SSE 连接超时: {base}"))
    } else if is_tls_error_text(&lower) {
        (
            ChannelFailure::Tls,
            format!(
                "TLS/证书校验失败: {base}（{}）",
                agentmux_core::probe::notification_tls_hint(cfg!(windows))
            ),
        )
    } else {
        (ChannelFailure::Transient, format!("SSE 连接失败: {base}"))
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

async fn run_single_connection(app: &AppHandle, cfg: &DesktopConfig, sse: &mut SseState) {
    let events_url = match cfg.sse_events_url() {
        Ok(u) => u,
        Err(e) => {
            record_failure(app, sse, ChannelFailure::BadResponse, format!("远端地址无效: {e}"), |_| {});
            return;
        }
    };

    let url_str = events_url.to_string();
    sse.health.on_attempt();
    let health = &sse.health;
    update_notification_status(app, |st| {
        st.sse_state = "connecting".to_string();
        st.sse_url = url_str.clone();
        st.sse_error = None;
        apply_channel(st, health);
    });

    let cfg_for_client = cfg.clone();
    let client = match tauri::async_runtime::spawn_blocking(move || build_http_client(&cfg_for_client))
        .await
        .map_err(|e| format!("创建 HTTP 客户端任务异常: {e}"))
        .and_then(|res| res)
    {
        Ok(c) => c,
        Err(e) => {
            // Unreadable / invalid custom CA bundle.
            record_failure(app, sse, ChannelFailure::Tls, e, |_| {});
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
            let (kind, msg) = classify_reqwest_error(&e);
            record_failure(app, sse, kind, msg, |_| {});
            return;
        }
        Err(_) => {
            let msg = format!(
                "SSE 连接响应超时（{}s 未收到服务端响应），正在自动重连...",
                SSE_RESPONSE_HEADER_TIMEOUT.as_secs()
            );
            record_failure(app, sse, ChannelFailure::Transient, msg, |_| {});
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
        record_failure(app, sse, ChannelFailure::Redirect, msg, |st| {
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
        record_failure(app, sse, ChannelFailure::from_http_status(code.as_u16()), msg, |_| {});
        return;
    }

    let content_type = resp
        .headers()
        .get(CONTENT_TYPE)
        .and_then(|v| v.to_str().ok());
    if !is_event_stream_content_type(content_type) {
        let actual = content_type.unwrap_or("<missing>");
        let msg = format!(
            "SSE 响应类型异常（期望 text/event-stream，实际 {actual}），请检查远端地址配置"
        );
        record_failure(app, sse, ChannelFailure::BadResponse, msg, |_| {});
        return;
    }

    if sse.health.on_connected() {
        clear_channel_alert(app);
    }
    if crate::main_load_failed(app) {
        // R3-M-16: the server is reachable again; reload a workbench stuck on the offline
        // page without changing its visibility.
        let handle = app.clone();
        tauri::async_runtime::spawn(async move {
            let _ = crate::reload_main_window_async(handle, false).await;
        });
    }
    let health = &sse.health;
    update_notification_status(app, |st| {
        st.sse_state = "connected".to_string();
        st.sse_error = None;
        apply_channel(st, health);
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
                    sse.backoff.reset();
                }
                for frame in parser.push_bytes(&bytes) {
                    if frame.event == "snapshot" {
                        handle_snapshot_frame(app, cfg, sse, &frame);
                        continue;
                    }
                    match parse_state_changed(&frame) {
                        Ok(Some(ev)) => {
                            let now = Instant::now();
                            // R4F-22: the snapshot already has what came after this.
                            if sse.replay.is_outdated(&ev, now) {
                                continue;
                            }
                            // R3-M-05: remember the state for offline catch-up.
                            sse.tracker.observe_state_changed(&ev);
                            // R3-M-15: the session moved on; its toast is stale.
                            if should_retract_toast(&ev.state, ev.unread_done) {
                                retract_toast(app, toast_tag_for_node(&ev.node_key));
                            }
                            let ev_label = if !ev.title.trim().is_empty() {
                                ev.title.trim().to_string()
                            } else {
                                ev.node_key.clone()
                            };
                            let summary = format!(
                                "{} · {} (should_notify={})",
                                ev.state, ev_label, ev.should_notify
                            );
                            let unread = (!sse.replay.has_outdated_count(&ev, now))
                                .then_some(ev.unread_count as u64);
                            if unread == Some(0) {
                                // Nothing pending any more: a merged summary is stale too.
                                retract_toast(app, TOAST_TAG_SUMMARY.to_string());
                            }
                            update_notification_status(app, |st| {
                                st.events_received = st.events_received.saturating_add(1);
                                st.last_event_summary = Some(summary);
                                st.unread_count = unread.or(st.unread_count);
                            });

                            let focused = main_window_focused(app);
                            let active_session = app
                                .state::<AppState>()
                                .active_session
                                .read()
                                .ok()
                                .and_then(|g| g.clone());
                            let notify_cfg = live_notification_config(app, cfg);

                            if let Some(action) = sse.router.evaluate(
                                &ev,
                                &notify_cfg,
                                focused,
                                active_session.as_ref(),
                            ) {
                                deliver(app, action);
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

    record_failure(app, sse, ChannelFailure::Transient, err_msg, |_| {});
}

/// Flashes the taskbar (unless muted) and queues the toast; never waits for WinRT
/// (R3-M-15: the read loop used to await every toast for up to 5 s).
fn deliver(app: &AppHandle, action: agentmux_core::NotificationAction) {
    let muted = is_muted(app);
    if action.flash_taskbar && !muted {
        if let Some(win) = app.get_webview_window("main") {
            win32::flash_window(&win);
        }
    }
    if action.show_toast {
        queue_toast(app, action);
    }
}

/// Handles the server's per-connection `snapshot` (R3-M-05): reconcile it with the states
/// known before the disconnect, retract toasts of sessions that were handled meanwhile and
/// summarise what started waiting or finished while offline in one toast.
fn handle_snapshot_frame(
    app: &AppHandle,
    cfg: &DesktopConfig,
    sse: &mut SseState,
    frame: &agentmux_core::SseFrame,
) {
    let snap = match parse_snapshot(frame) {
        Ok(Some(snap)) => snap,
        Ok(None) => return,
        Err(e) => {
            update_notification_status(app, |st| {
                st.last_event_summary = Some(format!("解析 snapshot 失败: {e}"));
            });
            return;
        }
    };
    let reconcile = sse.reconcile_snapshot(&snap);
    for tag in reconcile.resolved_tags {
        retract_toast(app, tag);
    }
    if let Some(count) = snap.unread_count {
        if count == 0 {
            retract_toast(app, TOAST_TAG_SUMMARY.to_string());
        }
        update_notification_status(app, |st| st.unread_count = Some(count));
    }

    let focused = main_window_focused(app);
    // First snapshot after start-up: only worth a toast when the workbench is not on screen
    // (hidden to the tray, minimized, autostarted). After a reconnect: unless the user is
    // looking at the workbench right now.
    let wanted = if reconcile.summary.startup {
        !main_window_visible(app)
    } else {
        !focused
    };
    if !wanted || reconcile.summary.is_empty() {
        return;
    }
    let notify_cfg = live_notification_config(app, cfg);
    if let Some(mut action) = reconcile.summary.to_action(&notify_cfg) {
        let now = Instant::now();
        for entry in &reconcile.summary.waiting {
            sse.router.mark_notified(&entry.node_key, "waiting_input", now);
        }
        for entry in &reconcile.summary.done {
            sse.router.mark_notified(&entry.node_key, "done", now);
        }
        action.flash_taskbar = action.flash_taskbar && !focused;
        deliver(app, action);
    }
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
    fn a_reconnect_snapshot_updates_the_notification_dedup_too() {
        // R4-desktop-01: waiting (announced) -> disconnected, approved -> waiting again.
        let frame = |event: &str, data: &str| agentmux_core::SseFrame {
            event: event.to_string(),
            data: data.to_string(),
            id: None,
            retry_ms: None,
        };
        let waiting = parse_state_changed(&frame(
            "state_changed",
            r#"{"node_key":"tmux:$1:1","tmux_session_id":"$1","state":"waiting_input","should_notify":true}"#,
        ))
        .unwrap()
        .unwrap();
        let snapshot = parse_snapshot(&frame(
            "snapshot",
            r#"{"states":{"tmux:$1:1":{"tmux_session_id":"$1","state":"working"}}}"#,
        ))
        .unwrap()
        .unwrap();

        let cfg = DesktopConfig::default();
        let mut sse = SseState::default();
        sse.tracker.observe_state_changed(&waiting);
        assert!(sse.router.evaluate(&waiting, &cfg, false, None).is_some());
        assert!(sse.router.evaluate(&waiting, &cfg, false, None).is_none());
        let reconcile = sse.reconcile_snapshot(&snapshot);
        assert_eq!(reconcile.resolved_tags, [toast_tag_for_node("tmux:$1:1")]);
        assert!(sse.router.evaluate(&waiting, &cfg, false, None).is_some());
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
    fn tls_errors_are_recognised_in_the_error_chain() {
        assert!(is_tls_error_text("error sending request: schannel: the certificate chain was issued by an authority that is not trusted"));
        assert!(is_tls_error_text("invalid peer certificate"));
        assert!(!is_tls_error_text("connection refused"));

        #[derive(Debug)]
        struct Inner;
        impl std::fmt::Display for Inner {
            fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                write!(f, "certificate verify failed")
            }
        }
        impl std::error::Error for Inner {}
        #[derive(Debug)]
        struct Outer(Inner);
        impl std::fmt::Display for Outer {
            fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                write!(f, "error sending request")
            }
        }
        impl std::error::Error for Outer {
            fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
                Some(&self.0)
            }
        }
        assert_eq!(
            error_chain_text(&Outer(Inner)),
            "error sending request: certificate verify failed"
        );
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
