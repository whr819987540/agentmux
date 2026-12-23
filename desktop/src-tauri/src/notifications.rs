//! Toast dispatch, notification channel alerts and the tray indicator
//! (R3-H-04, R3-M-14, R3-M-15).

use agentmux_core::{
    badge_rgba, channel_alert_toast, coalesce_burst, tray_view, ChannelAlert, ChannelHealth,
    ChannelState, MuteState, NotificationAction, NotificationStatusSnapshot, ToastClick,
    ToastXmlOptions, TrayBadge, TrayView, TOAST_BURST_WINDOW, TOAST_TAG_CHANNEL,
};
use std::collections::{HashMap, HashSet};
use std::sync::Mutex;
use std::time::{Duration, Instant};
use tauri::image::Image;
use tauri::menu::MenuItem;
use tauri::{AppHandle, Manager, Wry};
use tokio::sync::mpsc;

use crate::{update_notification_status, win32, AppState};

pub(crate) const TRAY_ID: &str = "agentmux-tray";
const TAG_TRAY_HINT: &str = "tray-hint";

/// Work for the toast dispatcher task.
#[derive(Debug)]
pub(crate) enum ToastJob {
    Show(NotificationAction),
    /// Remove the toast with this tag from the Action Center (R3-M-15).
    Retract(String),
}

/// Tray handles and what they currently show.
#[derive(Default)]
pub(crate) struct TrayState {
    pub(crate) status_item: Option<MenuItem<Wry>>,
    pub(crate) unmute_item: Option<MenuItem<Wry>>,
    applied: Option<TrayView>,
    icons: HashMap<TrayBadge, Image<'static>>,
}

/// Notification state shared by the SSE task, commands and the tray.
pub(crate) struct NotificationHub {
    pub(crate) toast_tx: mpsc::UnboundedSender<ToastJob>,
    pub(crate) mute: Mutex<MuteState>,
    pub(crate) tray: Mutex<TrayState>,
}

impl NotificationHub {
    pub(crate) fn new() -> (Self, mpsc::UnboundedReceiver<ToastJob>) {
        let (toast_tx, toast_rx) = mpsc::unbounded_channel();
        (
            Self {
                toast_tx,
                mute: Mutex::new(MuteState::default()),
                tray: Mutex::new(TrayState::default()),
            },
            toast_rx,
        )
    }

    fn mute_remaining(&self) -> Option<Duration> {
        self.mute
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .remaining(Instant::now())
    }
}

fn hub(app: &AppHandle) -> Option<tauri::State<'_, AppState>> {
    app.try_state::<AppState>()
}

/// The workbench is on screen and has keyboard focus.
pub(crate) fn main_window_focused(app: &AppHandle) -> bool {
    let Some(win) = app.get_webview_window("main") else {
        return false;
    };
    let visible = win.is_visible().unwrap_or(false);
    let minimized = win.is_minimized().unwrap_or(false);
    let focused = win.is_focused().unwrap_or(false);
    visible && !minimized && focused
}

/// The workbench is on screen (possibly behind other windows).
pub(crate) fn main_window_visible(app: &AppHandle) -> bool {
    let Some(win) = app.get_webview_window("main") else {
        return false;
    };
    win.is_visible().unwrap_or(false) && !win.is_minimized().unwrap_or(false)
}

/// Shows the "still running in the tray" toast the first time the workbench is closed to the
/// tray, and remembers that in `desktop.toml` (R3-M-14).
pub(crate) fn show_tray_hint_once(app: &AppHandle) {
    let handle = app.clone();
    tauri::async_runtime::spawn_blocking(move || {
        let Some(state) = handle.try_state::<AppState>() else {
            return;
        };
        let _write_lock = state
            .config_write_lock
            .lock()
            .unwrap_or_else(|p| p.into_inner());
        let mut candidate = match state.config.read() {
            Ok(cfg) if !cfg.tray_hint_shown => cfg.clone(),
            _ => return,
        };
        candidate.tray_hint_shown = true;
        // Show it at most once per run even if the file cannot be written.
        let _ = agentmux_core::config::save(&candidate);
        if let Ok(mut guard) = state.config.write() {
            *guard = candidate;
        }
        drop(_write_lock);
        queue_toast(&handle, tray_hint_action());
    });
}

/// `true` while toasts and taskbar flashing are paused from the tray (R3-M-15).
pub(crate) fn is_muted(app: &AppHandle) -> bool {
    hub(app).is_some_and(|st| st.notifications.mute_remaining().is_some())
}

/// Queues a toast without waiting for WinRT (R3-M-15: the SSE read loop used to await each
/// toast for up to 5 s).
pub(crate) fn queue_toast(app: &AppHandle, action: NotificationAction) {
    if let Some(st) = hub(app) {
        let _ = st.notifications.toast_tx.send(ToastJob::Show(action));
    }
}

/// Queues the retraction of a tagged toast.
pub(crate) fn retract_toast(app: &AppHandle, tag: String) {
    if let Some(st) = hub(app) {
        let _ = st.notifications.toast_tx.send(ToastJob::Retract(tag));
    }
}

/// Copies the channel health into the status payload (`agentmux://notification-status`).
pub(crate) fn apply_channel(st: &mut NotificationStatusSnapshot, health: &ChannelHealth) {
    st.channel_state = health.state().as_str().to_string();
    st.channel_detail = health.detail().map(str::to_string);
    st.channel_alert = health.alert_active();
}

/// One toast per outage when the notification channel goes down for good (R3-H-04).
pub(crate) fn raise_channel_alert(app: &AppHandle, alert: &ChannelAlert) {
    let (title, body) = channel_alert_toast(alert);
    queue_toast(
        app,
        NotificationAction {
            node_key: String::new(),
            title,
            body,
            state: "alert".to_string(),
            flash_taskbar: false,
            show_toast: true,
            tag: TOAST_TAG_CHANNEL.to_string(),
            click: ToastClick::Settings,
            options: ToastXmlOptions {
                long_duration: true,
                silent: false,
            },
        },
    );
}

/// Channel recovered: the "disconnected" toast is stale.
pub(crate) fn clear_channel_alert(app: &AppHandle) {
    retract_toast(app, TOAST_TAG_CHANNEL.to_string());
}

/// The one-time "still running in the tray" toast (R3-M-14).
pub(crate) fn tray_hint_action() -> NotificationAction {
    NotificationAction {
        node_key: String::new(),
        title: "AgentMux 仍在后台运行".to_string(),
        // Linux trays only open a menu, and a desktop may have no tray at all.
        body: if cfg!(target_os = "linux") {
            "在托盘图标菜单中选择「打开」，或再次启动 AgentMux，即可重新打开工作台。若希望关闭窗口即退出，可在设置中取消「最小化到系统托盘」。"
        } else {
            "点击托盘图标可重新打开工作台，待处理会话会显示在托盘图标上。若希望关闭窗口即退出，可在设置中取消「最小化到系统托盘」。"
        }
        .to_string(),
        state: "hint".to_string(),
        flash_taskbar: false,
        show_toast: true,
        tag: TAG_TRAY_HINT.to_string(),
        click: ToastClick::Main,
        options: ToastXmlOptions {
            long_duration: false,
            silent: true,
        },
    }
}

/// Starts the dispatcher that shows toasts off the SSE task, merging bursts (R3-M-15).
pub(crate) fn spawn_toast_dispatcher(app: AppHandle, mut rx: mpsc::UnboundedReceiver<ToastJob>) {
    tauri::async_runtime::spawn(async move {
        let mut shown_tags: HashSet<String> = HashSet::new();
        while let Some(job) = rx.recv().await {
            let first = match job {
                ToastJob::Retract(tag) => {
                    retract_now(&mut shown_tags, tag);
                    continue;
                }
                ToastJob::Show(action) => action,
            };

            // Collect everything that arrives within the burst window.
            let mut batch = vec![first];
            let deadline = tokio::time::Instant::now() + TOAST_BURST_WINDOW;
            loop {
                match tokio::time::timeout_at(deadline, rx.recv()).await {
                    Ok(Some(ToastJob::Show(action))) => batch.push(action),
                    Ok(Some(ToastJob::Retract(tag))) => {
                        // Handled before it was shown: drop the pending toast too.
                        batch.retain(|a| a.tag != tag);
                        retract_now(&mut shown_tags, tag);
                    }
                    Ok(None) => return,
                    Err(_) => break,
                }
            }

            if is_muted(&app) {
                continue;
            }
            for action in coalesce_burst(batch) {
                show_now(&app, &mut shown_tags, action).await;
            }
        }
    });
}

fn retract_now(shown_tags: &mut HashSet<String>, tag: String) {
    // Only call into WinRT for toasts this process showed: `working`/`idle` updates are
    // frequent and most sessions never had a toast.
    if shown_tags.remove(&tag) {
        win32::remove_toast(tag);
    }
}

async fn show_now(app: &AppHandle, shown_tags: &mut HashSet<String>, action: NotificationAction) {
    let summary = format!("{} — {}", action.title, action.body);
    let tag = action.tag.clone();
    let spec = win32::ToastSpec {
        title: action.title,
        body: action.body,
        click: action.click,
        tag: (!tag.is_empty()).then(|| tag.clone()),
        options: action.options,
    };
    let app_for_toast = app.clone();
    let res =
        tauri::async_runtime::spawn_blocking(move || win32::show_toast(app_for_toast, spec)).await;
    match res {
        Ok(Ok(report)) => {
            if !tag.is_empty() {
                shown_tags.insert(tag);
            }
            update_notification_status(app, |st| {
                st.toasts_sent = st.toasts_sent.saturating_add(1);
                st.aumid = report.aumid;
                st.windows_setting = report.windows_setting;
                st.last_toast_summary = Some(summary);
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
                st.last_toast_error = Some(format!("Toast 后台任务异常: {join_err}"));
            });
        }
    }
}

/// Pauses toasts and taskbar flashing for `minutes` (tray menu, R3-M-15).
pub(crate) fn mute_for_minutes(app: &AppHandle, minutes: u64) {
    let Some(st) = hub(app) else {
        return;
    };
    st.notifications
        .mute
        .lock()
        .unwrap_or_else(|p| p.into_inner())
        .mute_for(Duration::from_secs(minutes * 60), Instant::now());
    publish_mute(app);
    // Keep the remaining time in the tray fresh and clear the state when it expires.
    let handle = app.clone();
    tauri::async_runtime::spawn(async move {
        loop {
            tokio::time::sleep(Duration::from_secs(60)).await;
            let still_muted = is_muted(&handle);
            publish_mute(&handle);
            if !still_muted {
                break;
            }
        }
    });
}

pub(crate) fn unmute(app: &AppHandle) {
    if let Some(st) = hub(app) {
        st.notifications
            .mute
            .lock()
            .unwrap_or_else(|p| p.into_inner())
            .clear();
    }
    publish_mute(app);
}

fn publish_mute(app: &AppHandle) {
    let remaining = hub(app).and_then(|st| st.notifications.mute_remaining());
    update_notification_status(app, |st| {
        st.muted_for_secs = remaining.map(|d| d.as_secs().max(1));
    });
}

fn icon_for(app: &AppHandle, tray: &mut TrayState, badge: TrayBadge) -> Option<Image<'static>> {
    if let Some(icon) = tray.icons.get(&badge) {
        return Some(icon.clone());
    }
    let base = app.default_window_icon()?.clone().to_owned();
    let icon = match badge {
        TrayBadge::None => base,
        _ => {
            let rgba = badge_rgba(base.rgba(), base.width(), base.height(), badge)?;
            Image::new_owned(rgba, base.width(), base.height())
        }
    };
    tray.icons.insert(badge, icon.clone());
    Some(icon)
}

/// Brings the tray tooltip, status line, badge icon and mute item in line with `snap`
/// (R3-M-14). The view is applied on the main thread (where tray calls run anyway), so the
/// tray lock is never held while another thread waits for the main thread.
pub(crate) fn refresh_tray(app: &AppHandle, snap: &NotificationStatusSnapshot) {
    let Some(st) = hub(app) else {
        return;
    };
    let state = channel_state_from_str(&snap.channel_state);
    let view = tray_view(
        state,
        snap.channel_alert,
        snap.unread_count,
        st.notifications.mute_remaining(),
    );
    let handle = app.clone();
    let _ = app.run_on_main_thread(move || apply_tray_view(&handle, view));
}

fn apply_tray_view(app: &AppHandle, view: TrayView) {
    let Some(st) = hub(app) else {
        return;
    };
    let mut tray = st
        .notifications
        .tray
        .lock()
        .unwrap_or_else(|p| p.into_inner());
    if tray.applied.as_ref() == Some(&view) {
        return;
    }
    let Some(icon_handle) = app.tray_by_id(TRAY_ID) else {
        return;
    };
    let previous = tray.applied.clone();
    let _ = icon_handle.set_tooltip(Some(view.tooltip.as_str()));
    if previous.as_ref().map(|p| p.badge) != Some(view.badge) {
        if let Some(icon) = icon_for(app, &mut tray, view.badge) {
            let _ = icon_handle.set_icon(Some(icon));
        }
    }
    if let Some(item) = tray.status_item.as_ref() {
        let _ = item.set_text(&view.status_line);
    }
    if let Some(item) = tray.unmute_item.as_ref() {
        let _ = item.set_enabled(view.muted);
    }
    tray.applied = Some(view);
}

fn channel_state_from_str(raw: &str) -> ChannelState {
    match raw {
        "unconfigured" => ChannelState::Unconfigured,
        "connected" => ChannelState::Connected,
        "reconnecting" => ChannelState::Reconnecting,
        "auth_failed" => ChannelState::AuthFailed,
        "tls_error" => ChannelState::TlsError,
        "redirected" => ChannelState::Redirected,
        "error" => ChannelState::Error,
        _ => ChannelState::Connecting,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn channel_state_strings_round_trip_for_the_tray() {
        for state in [
            ChannelState::Unconfigured,
            ChannelState::Connecting,
            ChannelState::Connected,
            ChannelState::Reconnecting,
            ChannelState::AuthFailed,
            ChannelState::TlsError,
            ChannelState::Redirected,
            ChannelState::Error,
        ] {
            assert_eq!(channel_state_from_str(state.as_str()), state);
        }
        assert_eq!(channel_state_from_str("whatever"), ChannelState::Connecting);
    }

    #[test]
    fn channel_alert_toast_opens_settings_and_replaces_itself() {
        let (title, body) = channel_alert_toast(&ChannelAlert {
            state: ChannelState::TlsError,
            detail: "x".to_string(),
        });
        assert!(title.contains("通知已断开"));
        assert!(body.contains("证书"));
        let hint = tray_hint_action();
        assert_eq!(hint.click, ToastClick::Main);
        assert!(hint.options.silent);
    }
}
