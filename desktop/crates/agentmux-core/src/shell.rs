//! Desktop shell helpers: workbench load failures (R3-M-16), start at login (R3-M-17),
//! WebView2 visibility (R3-M-27) and window geometry (R3-L-15).

use serde::{Deserialize, Serialize};
use std::path::Path;
use std::time::Duration;
use url::Url;

// ---------------------------------------------------------------------------------------
// R3-M-16: workbench load failures
// ---------------------------------------------------------------------------------------

/// Local page shown in `"main"` when the workbench cannot be loaded.
pub const OFFLINE_PAGE: &str = "offline.html";

/// `COREWEBVIEW2_WEB_ERROR_STATUS_OPERATION_CANCELED`: the navigation was replaced or
/// cancelled (e.g. by the navigation guard); not a load failure.
pub const WEB_ERROR_OPERATION_CANCELED: i32 = 14;

/// Error statuses used for WebKitGTK, which has no such enum: the equivalent
/// `COREWEBVIEW2_WEB_ERROR_STATUS` values, so both engines share the classification below.
pub const WEB_ERROR_UNKNOWN: i32 = 0;
pub const WEB_ERROR_CERTIFICATE: i32 = 5;
pub const WEB_ERROR_UNREACHABLE: i32 = 6;
pub const WEB_ERROR_TIMEOUT: i32 = 7;
pub const WEB_ERROR_CONNECTION_ABORTED: i32 = 9;
pub const WEB_ERROR_CANNOT_CONNECT: i32 = 12;
pub const WEB_ERROR_HOST_NAME_NOT_RESOLVED: i32 = 13;

/// Browser engine that renders the workbench.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum WebEngine {
    WebView2,
    WebKitGtk,
}

/// What the web engine reported for a top-level navigation of `"main"`.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct MainLoadOutcome {
    pub engine: WebEngine,
    pub is_success: bool,
    /// `COREWEBVIEW2_WEB_ERROR_STATUS` value (or its equivalent, see `WEB_ERROR_*`).
    pub web_error_status: i32,
    /// HTTP status of the main document, when the engine knows it (0 / `None` otherwise).
    pub http_status: Option<i32>,
}

/// Describes why the workbench failed to load, or `None` when it loaded (or the navigation
/// was merely cancelled). An HTTP 5xx document (e.g. the reverse proxy's 502 while the
/// server restarts) counts as a failure even when the engine rendered it.
pub fn main_load_failure(outcome: &MainLoadOutcome) -> Option<String> {
    let http = outcome.http_status.filter(|code| *code > 0);
    if let Some(code) = http.filter(|code| *code >= 500) {
        return Some(format!("服务端返回 HTTP {code}（服务可能正在重启）"));
    }
    if outcome.is_success || outcome.web_error_status == WEB_ERROR_OPERATION_CANCELED {
        return None;
    }
    let reason = match outcome.web_error_status {
        1..=5 => match outcome.engine {
            WebEngine::WebView2 => "证书校验失败（工作台由 WebView2 加载，只信任 Windows 证书存储：请把根证书导入「受信任的根证书颁发机构」）",
            WebEngine::WebKitGtk => "证书校验失败（工作台由 WebKitGTK 加载，只信任系统证书：请把根证书放入 /usr/local/share/ca-certificates/ 并运行 sudo update-ca-certificates）",
        },
        6 => "服务器不可达",
        7 => "连接超时",
        8 => "服务端响应无效",
        9..=11 => "连接被中断",
        12 => "无法连接服务器（服务未启动或网络尚未就绪）",
        13 => "无法解析服务器地址（DNS；Tailscale 等网络可能尚未就绪）",
        15 => "重定向失败",
        17 | 18 => "服务器要求身份验证",
        _ => "页面加载失败",
    };
    Some(match (http, outcome.engine) {
        (Some(code), _) => format!("{reason}（HTTP {code}）"),
        (None, WebEngine::WebView2) => {
            format!("{reason}（WebView2 错误 {}）", outcome.web_error_status)
        }
        (None, WebEngine::WebKitGtk) => reason.to_string(),
    })
}

/// Delay before the offline page retries by itself: 15 s, 30 s, then every 60 s.
pub fn offline_retry_delay(consecutive_failures: u32) -> Duration {
    match consecutive_failures {
        0 | 1 => Duration::from_secs(15),
        2 => Duration::from_secs(30),
        _ => Duration::from_secs(60),
    }
}

/// URL of the local offline page (`http://tauri.localhost/...` on Windows, the `tauri://`
/// custom protocol elsewhere), carrying the reason and the retry delay.
pub fn offline_page_url(windows: bool, reason: &str, consecutive_failures: u32) -> Url {
    let base = if windows {
        "http://tauri.localhost/"
    } else {
        "tauri://localhost/"
    };
    let mut url = Url::parse(base)
        .and_then(|b| b.join(OFFLINE_PAGE))
        .expect("static offline page URL");
    url.query_pairs_mut()
        .append_pair("reason", reason)
        .append_pair(
            "retry",
            &offline_retry_delay(consecutive_failures)
                .as_secs()
                .to_string(),
        )
        .append_pair("attempt", &consecutive_failures.to_string());
    url
}

/// Whether `url` is the app's own offline page (either platform form).
pub fn is_offline_page_url(url: &Url) -> bool {
    let local = match (url.scheme(), url.host_str()) {
        ("http" | "https", Some("tauri.localhost")) => true,
        ("tauri", Some("localhost")) => true,
        _ => false,
    };
    local && url.path() == format!("/{OFFLINE_PAGE}")
}

/// Load state of the workbench in `"main"` (R3-M-16).
#[derive(Debug, Default)]
pub struct MainLoadState {
    failure: Option<String>,
    consecutive_failures: u32,
    /// Set right before Rust itself navigates `"main"` to the offline page, consumed by the
    /// navigation guard: a page cannot send the window there on its own.
    offline_navigation_armed: bool,
}

impl MainLoadState {
    /// Records a failed load; returns how many loads failed in a row.
    pub fn on_failure(&mut self, reason: String) -> u32 {
        self.failure = Some(reason);
        self.consecutive_failures = self.consecutive_failures.saturating_add(1);
        self.consecutive_failures
    }

    /// The workbench loaded: forget the failure. Returns `true` if it had failed before.
    pub fn on_loaded(&mut self) -> bool {
        self.consecutive_failures = 0;
        self.failure.take().is_some()
    }

    pub fn failure(&self) -> Option<&str> {
        self.failure.as_deref()
    }

    pub fn arm_offline_navigation(&mut self) {
        self.offline_navigation_armed = true;
    }

    /// Navigation guard: allows exactly one navigation to the offline page after arming.
    pub fn take_offline_navigation(&mut self) -> bool {
        std::mem::take(&mut self.offline_navigation_armed)
    }

    /// A new window starts fresh.
    pub fn reset(&mut self) {
        *self = Self::default();
    }
}

// ---------------------------------------------------------------------------------------
// R3-M-17: start at login
// ---------------------------------------------------------------------------------------

/// Command-line flag: start hidden in the tray (used by the login entry).
pub const MINIMIZED_ARG: &str = "--minimized";
/// Value name under `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`.
pub const AUTOSTART_VALUE_NAME: &str = "AgentMux";

/// The command line registered to start AgentMux at login.
pub fn autostart_command(exe: &Path) -> String {
    format!("\"{}\" {MINIMIZED_ARG}", exe.display())
}

/// Whether the process was started with [`MINIMIZED_ARG`] (the first item is the program).
pub fn launched_minimized<I, S>(args: I) -> bool
where
    I: IntoIterator<Item = S>,
    S: AsRef<str>,
{
    args.into_iter()
        .skip(1)
        .any(|arg| arg.as_ref().trim().eq_ignore_ascii_case(MINIMIZED_ARG))
}

/// Whether the registered login command must be (re)written, e.g. because a portable exe
/// was moved. Windows paths are case-insensitive.
pub fn autostart_needs_write(current: Option<&str>, desired: &str) -> bool {
    match current {
        Some(existing) => !existing.trim().eq_ignore_ascii_case(desired.trim()),
        None => true,
    }
}

/// `Exec=` value of the XDG autostart entry (`~/.config/autostart/*.desktop`), the Linux
/// counterpart of [`autostart_command`]. The path is quoted as the Desktop Entry
/// Specification requires: `"`, `` ` ``, `$` and `\` are escaped inside the quotes, that
/// backslash is escaped once more by the string value rules, and `%` starts a field code.
pub fn autostart_desktop_exec(exe: &Path) -> String {
    let mut quoted = String::new();
    for c in exe.to_string_lossy().chars() {
        match c {
            '"' | '`' | '$' => {
                quoted.push_str(r"\\");
                quoted.push(c);
            }
            '\\' => quoted.push_str(r"\\\\"),
            '%' => quoted.push_str("%%"),
            _ => quoted.push(c),
        }
    }
    format!("\"{quoted}\" {MINIMIZED_ARG}")
}

/// The whole autostart entry for `exec` (see [`autostart_desktop_exec`]).
pub fn autostart_desktop_entry(exec: &str) -> String {
    format!(
        "[Desktop Entry]\nType=Application\nName={AUTOSTART_VALUE_NAME}\n\
         Comment=AgentMux desktop client\nExec={exec}\nIcon=agentmux-desktop\n\
         Terminal=false\nX-GNOME-Autostart-enabled=true\n"
    )
}

/// The `Exec=` value of a desktop entry, or `None` without one.
pub fn desktop_entry_exec(entry: &str) -> Option<&str> {
    entry
        .lines()
        .find_map(|line| line.trim().strip_prefix("Exec="))
        .map(str::trim)
}

// ---------------------------------------------------------------------------------------
// R3-M-27: WebView2 visibility
// ---------------------------------------------------------------------------------------

/// A workbench hidden this long is suspended (`TrySuspend`); showing it resumes it.
pub const SUSPEND_HIDDEN_AFTER: Duration = Duration::from_secs(10 * 60);

/// Tracks whether `"main"` is hidden and lets a delayed suspend check that nothing changed
/// in between.
#[derive(Debug, Default)]
pub struct HiddenSuspendTimer {
    generation: u64,
    hidden: bool,
}

impl HiddenSuspendTimer {
    /// The window was hidden or minimized. Returns a token for the delayed suspend, or
    /// `None` if it already was hidden (a suspend is already scheduled).
    pub fn on_hidden(&mut self) -> Option<u64> {
        if self.hidden {
            return None;
        }
        self.hidden = true;
        self.generation = self.generation.wrapping_add(1);
        Some(self.generation)
    }

    /// The window is on screen again. Returns `true` if it was hidden.
    pub fn on_shown(&mut self) -> bool {
        let was_hidden = self.hidden;
        self.hidden = false;
        self.generation = self.generation.wrapping_add(1);
        was_hidden
    }

    pub fn is_hidden(&self) -> bool {
        self.hidden
    }

    /// Whether the suspend scheduled with `token` is still wanted.
    pub fn should_suspend(&self, token: u64) -> bool {
        self.hidden && self.generation == token
    }
}

// ---------------------------------------------------------------------------------------
// R3-L-15: window geometry
// ---------------------------------------------------------------------------------------

/// Logical default and minimum size of `"main"`.
pub const MAIN_DEFAULT_SIZE: (f64, f64) = (1360.0, 860.0);
pub const MAIN_MIN_SIZE: (f64, f64) = (900.0, 600.0);
/// Share of the work area a default-sized window may take at most.
const MAX_WORK_AREA_SHARE: f64 = 0.92;
/// How much of a saved window must still be on some monitor to reuse its position.
const MIN_VISIBLE_PX: i64 = 96;

/// Saved placement of `"main"` in physical pixels (outer position, inner size).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct WindowGeometry {
    pub x: i32,
    pub y: i32,
    pub width: u32,
    pub height: u32,
    #[serde(default)]
    pub maximized: bool,
}

/// A monitor's work area (without the taskbar) in physical pixels.
#[derive(Debug, Clone, Copy, PartialEq)]
pub struct WorkArea {
    pub x: i32,
    pub y: i32,
    pub width: u32,
    pub height: u32,
    pub scale: f64,
}

impl WorkArea {
    fn overlap(&self, g: &WindowGeometry) -> (i64, i64) {
        let left = i64::from(self.x.max(g.x));
        let top = i64::from(self.y.max(g.y));
        let right =
            (i64::from(self.x) + i64::from(self.width)).min(i64::from(g.x) + i64::from(g.width));
        let bottom =
            (i64::from(self.y) + i64::from(self.height)).min(i64::from(g.y) + i64::from(g.height));
        ((right - left).max(0), (bottom - top).max(0))
    }
}

/// Fits a logical size into `area`: at most [`MAX_WORK_AREA_SHARE`] of it, never below
/// `min` unless the area itself is smaller (R3-L-15: fixed sizes used to overflow at 150 %).
pub fn fit_logical_size(desired: (f64, f64), min: (f64, f64), area: &WorkArea) -> (f64, f64) {
    let scale = if area.scale > 0.0 { area.scale } else { 1.0 };
    let avail_w = f64::from(area.width) / scale;
    let avail_h = f64::from(area.height) / scale;
    let fit = |want: f64, min: f64, avail: f64| {
        want.min(avail * MAX_WORK_AREA_SHARE)
            .max(min.min(avail))
            .floor()
    };
    (
        fit(desired.0, min.0, avail_w),
        fit(desired.1, min.1, avail_h),
    )
}

/// Default placement on `area`: the default size fitted to it, centered.
pub fn default_main_geometry(area: &WorkArea) -> WindowGeometry {
    let scale = if area.scale > 0.0 { area.scale } else { 1.0 };
    let (w, h) = fit_logical_size(MAIN_DEFAULT_SIZE, MAIN_MIN_SIZE, area);
    let width = ((w * scale).round() as u32).min(area.width);
    let height = ((h * scale).round() as u32).min(area.height);
    WindowGeometry {
        x: area.x + ((area.width - width) / 2) as i32,
        y: area.y + ((area.height - height) / 2) as i32,
        width,
        height,
        maximized: false,
    }
}

/// Where to put `"main"`: the saved placement if enough of it is still on a monitor
/// (shrunk and moved into that monitor's work area), otherwise the default on `fallback`.
pub fn restore_main_geometry(
    saved: Option<&WindowGeometry>,
    areas: &[WorkArea],
    fallback: &WorkArea,
) -> WindowGeometry {
    if let Some(saved) = saved.filter(|g| g.width > 0 && g.height > 0) {
        let best = areas
            .iter()
            .map(|area| {
                let (w, h) = area.overlap(saved);
                (area, w, h)
            })
            .filter(|(_, w, h)| *w >= MIN_VISIBLE_PX && *h >= MIN_VISIBLE_PX / 2)
            .max_by_key(|(_, w, h)| w * h);
        if let Some((area, _, _)) = best {
            let width = saved.width.min(area.width);
            let height = saved.height.min(area.height);
            let max_x = area.x + (area.width - width) as i32;
            let max_y = area.y + (area.height - height) as i32;
            return WindowGeometry {
                x: saved.x.clamp(area.x, max_x),
                y: saved.y.clamp(area.y, max_y),
                width,
                height,
                maximized: saved.maximized,
            };
        }
    }
    let mut geometry = default_main_geometry(fallback);
    geometry.maximized = saved.is_some_and(|g| g.maximized);
    geometry
}

/// Reads `window-state.json`; anything unreadable counts as "nothing saved".
pub fn load_window_geometry(path: &Path) -> Option<WindowGeometry> {
    let raw = std::fs::read_to_string(path).ok()?;
    serde_json::from_str(raw.trim_start_matches('\u{feff}')).ok()
}

pub fn save_window_geometry(path: &Path, geometry: &WindowGeometry) -> std::io::Result<()> {
    let data = serde_json::to_vec_pretty(geometry).map_err(std::io::Error::other)?;
    crate::config::atomic_write_file(path, &data, false)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;

    fn outcome(ok: bool, status: i32, http: Option<i32>) -> MainLoadOutcome {
        MainLoadOutcome {
            engine: WebEngine::WebView2,
            is_success: ok,
            web_error_status: status,
            http_status: http,
        }
    }

    #[test]
    fn load_failures_are_classified_and_cancellations_ignored() {
        // R3-M-16: before, a failed first load left the WebView2 error page with no way back.
        assert_eq!(main_load_failure(&outcome(true, 0, Some(200))), None);
        assert_eq!(
            main_load_failure(&outcome(false, WEB_ERROR_OPERATION_CANCELED, None)),
            None,
            "a navigation replaced by another (or blocked by the guard) is not a failure"
        );
        let dns = main_load_failure(&outcome(false, 13, None)).unwrap();
        assert!(dns.contains("DNS") && dns.contains("WebView2 错误 13"));
        assert!(main_load_failure(&outcome(false, 12, None))
            .unwrap()
            .contains("无法连接"));
        assert!(main_load_failure(&outcome(false, 2, None))
            .unwrap()
            .contains("Windows 证书存储"));
        assert_eq!(
            main_load_failure(&outcome(false, 0, Some(404))).unwrap(),
            "页面加载失败（HTTP 404）"
        );
        let proxy = main_load_failure(&outcome(true, 0, Some(502))).unwrap();
        assert!(
            proxy.contains("HTTP 502"),
            "a rendered 502 page still counts"
        );
    }

    #[test]
    fn webkitgtk_load_failures_use_linux_wording() {
        let fail = |status| {
            main_load_failure(&MainLoadOutcome {
                engine: WebEngine::WebKitGtk,
                ..outcome(false, status, None)
            })
        };
        let tls = fail(WEB_ERROR_CERTIFICATE).unwrap();
        assert!(tls.contains("update-ca-certificates") && !tls.contains("Windows"));
        let dns = fail(WEB_ERROR_HOST_NAME_NOT_RESOLVED).unwrap();
        assert!(dns.contains("DNS") && !dns.contains("WebView2"));
        assert_eq!(fail(WEB_ERROR_OPERATION_CANCELED), None);
    }

    #[test]
    fn autostart_desktop_entry_quotes_the_path_and_round_trips() {
        let exec = autostart_desktop_exec(Path::new("/opt/My Apps/AgentMux 100%.AppImage"));
        assert_eq!(exec, r#""/opt/My Apps/AgentMux 100%%.AppImage" --minimized"#);
        assert_eq!(
            autostart_desktop_exec(Path::new(r#"/a$b"c\d"#)),
            r#""/a\\$b\\"c\\\\d" --minimized"#
        );
        let entry = autostart_desktop_entry(&exec);
        assert!(entry.starts_with("[Desktop Entry]\nType=Application\n"));
        assert_eq!(desktop_entry_exec(&entry), Some(exec.as_str()));
        assert_eq!(desktop_entry_exec("[Desktop Entry]\nName=x\n"), None);
    }

    #[test]
    fn offline_page_url_round_trips_and_only_matches_the_local_page() {
        let win = offline_page_url(true, "无法连接 & 重试", 2);
        assert_eq!(win.host_str(), Some("tauri.localhost"));
        assert!(is_offline_page_url(&win));
        let pairs: std::collections::HashMap<_, _> = win.query_pairs().into_owned().collect();
        assert_eq!(pairs["reason"], "无法连接 & 重试");
        assert_eq!(pairs["retry"], "30");
        assert_eq!(pairs["attempt"], "2");
        assert!(is_offline_page_url(&offline_page_url(false, "x", 1)));

        for other in [
            "https://agentmux.whrpc/offline.html",
            "http://tauri.localhost/settings.html",
            "http://tauri.localhost.evil.example/offline.html",
        ] {
            assert!(!is_offline_page_url(&Url::parse(other).unwrap()), "{other}");
        }
        assert_eq!(offline_retry_delay(1), Duration::from_secs(15));
        assert_eq!(offline_retry_delay(9), Duration::from_secs(60));
    }

    #[test]
    fn offline_navigation_must_be_armed_once_by_rust() {
        let mut state = MainLoadState::default();
        assert!(
            !state.take_offline_navigation(),
            "a page cannot open it unarmed"
        );
        state.arm_offline_navigation();
        assert!(state.take_offline_navigation());
        assert!(
            !state.take_offline_navigation(),
            "one navigation per arming"
        );

        assert_eq!(state.on_failure("a".into()), 1);
        assert_eq!(state.on_failure("b".into()), 2);
        assert_eq!(state.failure(), Some("b"));
        assert!(state.on_loaded());
        assert!(!state.on_loaded());
        assert_eq!(
            state.on_failure("c".into()),
            1,
            "counter restarts after a success"
        );
    }

    #[test]
    fn autostart_command_and_minimized_flag() {
        let exe = PathBuf::from(r"C:\Program Files\AgentMux\AgentMux.exe");
        let cmd = autostart_command(&exe);
        assert_eq!(
            cmd,
            "\"C:\\Program Files\\AgentMux\\AgentMux.exe\" --minimized"
        );
        assert!(!autostart_needs_write(
            Some(&cmd.to_uppercase().replace("--MINIMIZED", "--minimized")),
            &cmd
        ));
        assert!(autostart_needs_write(None, &cmd));
        assert!(autostart_needs_write(
            Some("\"D:\\old\\AgentMux.exe\" --minimized"),
            &cmd
        ));

        assert!(launched_minimized(["agentmux.exe", "--minimized"]));
        assert!(
            !launched_minimized(["--minimized"]),
            "argv[0] is the program"
        );
        assert!(!launched_minimized(["agentmux.exe"]));
    }

    #[test]
    fn hidden_timer_suspends_only_if_still_hidden_since_scheduling() {
        let mut timer = HiddenSuspendTimer::default();
        let token = timer.on_hidden().unwrap();
        assert!(
            timer.on_hidden().is_none(),
            "already hidden: no second schedule"
        );
        assert!(timer.should_suspend(token));
        assert!(timer.on_shown());
        assert!(!timer.should_suspend(token), "shown again before the delay");
        let second = timer.on_hidden().unwrap();
        assert!(!timer.should_suspend(token));
        assert!(timer.should_suspend(second));
        assert!(!HiddenSuspendTimer::default().on_shown());
    }

    fn area(x: i32, y: i32, w: u32, h: u32, scale: f64) -> WorkArea {
        WorkArea {
            x,
            y,
            width: w,
            height: h,
            scale,
        }
    }

    #[test]
    fn default_size_fits_a_scaled_small_screen() {
        // 1920x1080 at 150 %: 1280x~1000 logical. 1360x860 logical used to overflow.
        let laptop = area(0, 0, 1920, 1032, 1.5);
        let g = default_main_geometry(&laptop);
        assert!(g.width <= 1920 && g.height <= 1032, "{g:?}");
        assert!(g.x >= 0 && g.y >= 0);
        assert_eq!(
            fit_logical_size((580.0, 780.0), (460.0, 560.0), &laptop).1,
            632.0
        );

        let big = area(0, 0, 2560, 1400, 1.0);
        let g = default_main_geometry(&big);
        assert_eq!((g.width, g.height), (1360, 860));
        assert_eq!((g.x, g.y), (600, 270));
    }

    #[test]
    fn saved_geometry_is_kept_clamped_or_replaced() {
        let primary = area(0, 0, 1920, 1040, 1.0);
        let right = area(1920, 0, 2560, 1400, 1.0);
        let areas = [primary, right];

        let saved = WindowGeometry {
            x: 2000,
            y: 100,
            width: 1500,
            height: 900,
            maximized: true,
        };
        assert_eq!(restore_main_geometry(Some(&saved), &areas, &primary), saved);

        // Partly off the bottom-right of the primary monitor: moved back inside.
        let spill = WindowGeometry {
            x: 1000,
            y: 600,
            width: 800,
            height: 600,
            maximized: false,
        };
        let fixed = restore_main_geometry(Some(&spill), &[primary], &primary);
        assert_eq!(
            (fixed.x, fixed.y, fixed.width, fixed.height),
            (1000, 440, 800, 600)
        );

        // Monitor unplugged: back to the default on the primary one, keeping "maximized".
        let gone = WindowGeometry {
            x: 5000,
            y: 100,
            width: 1200,
            height: 800,
            maximized: true,
        };
        let fallback = restore_main_geometry(Some(&gone), &[primary], &primary);
        assert!(fallback.maximized);
        assert_eq!(
            fallback,
            WindowGeometry {
                maximized: true,
                ..default_main_geometry(&primary)
            }
        );

        // Larger than the monitor now: shrunk to fit.
        let huge = WindowGeometry {
            x: 0,
            y: 0,
            width: 4000,
            height: 3000,
            maximized: false,
        };
        let shrunk = restore_main_geometry(Some(&huge), &[primary], &primary);
        assert_eq!((shrunk.width, shrunk.height), (1920, 1040));

        assert_eq!(
            restore_main_geometry(None, &areas, &primary),
            default_main_geometry(&primary)
        );
    }

    #[test]
    fn window_geometry_file_round_trips_and_tolerates_garbage() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("window-state.json");
        assert_eq!(load_window_geometry(&path), None);
        let g = WindowGeometry {
            x: -8,
            y: 20,
            width: 1400,
            height: 900,
            maximized: true,
        };
        save_window_geometry(&path, &g).unwrap();
        assert_eq!(load_window_geometry(&path), Some(g));
        std::fs::write(&path, "{not json").unwrap();
        assert_eq!(load_window_geometry(&path), None);
        std::fs::write(&path, "\u{feff}{\"x\":1,\"y\":2,\"width\":3,\"height\":4}").unwrap();
        assert_eq!(
            load_window_geometry(&path),
            Some(WindowGeometry {
                x: 1,
                y: 2,
                width: 3,
                height: 4,
                maximized: false
            })
        );
    }
}
