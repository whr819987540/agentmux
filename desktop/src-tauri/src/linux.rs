//! Linux desktop integration, the counterpart of the Win32 code in `win32.rs`:
//! freedesktop notifications over D-Bus, a single-instance lock, XDG autostart and
//! WebKitGTK load results. Everything uses the GLib/GTK crates Tauri already links.

use super::{ToastDispatchReport, ToastSpec, AUMID};
use agentmux_core::shell::{
    autostart_desktop_entry, desktop_entry_exec, LogicalWindowSize, MainLoadOutcome, WebEngine,
    WEB_ERROR_CANNOT_CONNECT, WEB_ERROR_CERTIFICATE, WEB_ERROR_CONNECTION_ABORTED,
    WEB_ERROR_HOST_NAME_NOT_RESOLVED, WEB_ERROR_OPERATION_CANCELED, WEB_ERROR_PAGE_PROCESS_GONE,
    WEB_ERROR_TIMEOUT, WEB_ERROR_UNKNOWN, WEB_ERROR_UNREACHABLE,
};
use agentmux_core::ToastClick;
use gtk::gdk::prelude::DisplayExtManual;
use gtk::gio;
use gtk::glib::{self, prelude::*};
use gtk::prelude::{GtkWindowExt, WidgetExt};
use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::fs::{File, OpenOptions, TryLockError};
use std::os::unix::net::{UnixListener, UnixStream};
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::rc::Rc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, Once, OnceLock};
use std::time::{Duration, Instant};
use tauri::AppHandle;
use webkit2gtk::{
    LoadEvent, NetworkError, PolicyError, URIResponseExt, WebProcessTerminationReason,
    WebResourceExt, WebViewExt,
};

const PROGRAM_NAME: &str = "agentmux-desktop";
/// Id (without `.desktop`) of the entry installed by the `.deb`.
const DESKTOP_ENTRY_ID: &str = "AgentMux";
/// Exists while the package built by the Tauri bundler (`agent-mux`) is installed.
const DPKG_FILE_LIST: &str = "/var/lib/dpkg/info/agent-mux.list";
const TOAST_ICON_PNG: &[u8] = include_bytes!("../icons/128x128.png");

// ---------------------------------------------------------------------------------------
// Process setup and launching other programs
// ---------------------------------------------------------------------------------------

/// Runs first in `run()`, before any thread or GTK exists.
pub fn init_process_aumid() {
    let _ = started_program();
    // WebKitGTK's DMA-BUF renderer is known to show a blank window with NVIDIA's driver on
    // some setups (tauri-apps/tauri#9394). A value set by the user (also `0`) wins.
    if std::env::var_os("WEBKIT_DISABLE_DMABUF_RENDERER").is_none()
        && Path::new("/proc/driver/nvidia/version").exists()
    {
        std::env::set_var("WEBKIT_DISABLE_DMABUF_RENDERER", "1");
    }
    glib::set_prgname(Some(PROGRAM_NAME));
    glib::set_application_name("AgentMux");
}

fn env_path(name: &str) -> Option<PathBuf> {
    std::env::var_os(name)
        .filter(|v| !v.is_empty())
        .map(PathBuf::from)
}

/// Path the running program was started from, read once at startup: when a package upgrade
/// replaces the file, `/proc/self/exe` becomes `<path> (deleted)`, which is no use for the
/// autostart entry or for starting the new version (R4-desktop-04).
fn started_program() -> Result<PathBuf, String> {
    static PROGRAM: OnceLock<Result<PathBuf, String>> = OnceLock::new();
    PROGRAM
        .get_or_init(|| std::env::current_exe().map_err(|e| format!("无法确定程序路径: {e}")))
        .clone()
}

/// `(kind, file)` of the running program: the AppImage file itself when started from one
/// (`current_exe` is then inside a mount that disappears on exit).
pub fn installed_program() -> Result<(agentmux_core::InstallKind, PathBuf), String> {
    let exe = started_program()?;
    let (appimage, appdir) = (env_path("APPIMAGE"), env_path("APPDIR"));
    let mut kind =
        agentmux_core::detect_linux_install_kind(&exe, appimage.as_deref(), appdir.as_deref());
    // Repackaged for another distribution: apt cannot update it.
    if kind == agentmux_core::InstallKind::Deb && !Path::new(DPKG_FILE_LIST).exists() {
        kind = agentmux_core::InstallKind::Unmanaged;
    }
    let file = agentmux_core::own_appimage(&exe, appimage.as_deref(), appdir.as_deref())
        .map(Path::to_path_buf)
        .unwrap_or(exe);
    Ok((kind, file))
}

/// `value` (a `:`-separated list) without the entries below `appdir`; `None` when nothing
/// is left.
fn without_appdir_entries(value: &str, appdir: &str) -> Option<String> {
    let kept: Vec<&str> = value
        .split(':')
        .filter(|entry| !entry.is_empty() && !Path::new(entry).starts_with(appdir))
        .collect();
    (!kept.is_empty()).then(|| kept.join(":"))
}

/// A command that does not inherit the AppImage runtime's environment: its library and
/// GTK/GIO module paths break other programs (the browser, `pkexec`) and the next AppImage.
pub fn system_command(program: impl AsRef<std::ffi::OsStr>) -> Command {
    let mut cmd = Command::new(program);
    let (Some(appdir), Ok((agentmux_core::InstallKind::AppImage, _))) =
        (env_path("APPDIR"), installed_program())
    else {
        return cmd;
    };
    let appdir = appdir.to_string_lossy().into_owned();
    for (name, value) in std::env::vars_os() {
        let (Some(name), Some(value)) = (name.to_str(), value.to_str()) else {
            continue;
        };
        if value.contains(&appdir) {
            match without_appdir_entries(value, &appdir) {
                Some(rest) => cmd.env(name, rest),
                None => cmd.env_remove(name),
            };
        }
    }
    // Set by the AppImage runtime and by linuxdeploy's GTK hook without naming the mount.
    for name in ["APPDIR", "APPIMAGE", "ARGV0", "OWD", "GDK_BACKEND", "GTK_THEME"] {
        cmd.env_remove(name);
    }
    cmd
}

/// Starts `program` once this process is gone, so both never use the WebKit profile and the
/// tray at the same time.
pub fn relaunch_after_exit(program: &Path) -> Result<(), String> {
    launch_after_exit_of(std::process::id(), program)
        .map(drop)
        .map_err(|e| format!("重新启动 AgentMux 失败: {e}"))
}

/// Waits for process `pid` (at most 30 s) in a helper that outlives this process and its
/// terminal, then becomes `program`.
fn launch_after_exit_of(pid: u32, program: &Path) -> std::io::Result<std::process::Child> {
    const WAIT_AND_EXEC: &str = r#"i=0
while kill -0 "$1" 2>/dev/null && [ "$i" -lt 150 ]; do i=$((i+1)); sleep 0.2; done
exec "$2""#;
    system_command("/bin/sh")
        .args(["-c", WAIT_AND_EXEC, "agentmux-relaunch"])
        .arg(pid.to_string())
        .arg(program)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .process_group(0)
        .spawn()
}

pub fn open_external_url(url: &str) -> Result<(), String> {
    let mut child = system_command("xdg-open")
        .arg(url)
        .stdin(Stdio::null())
        .spawn()
        .map_err(|e| format!("打开浏览器失败（xdg-open）: {e}"))?;
    // xdg-open reports a missing browser right away, but may also stay in the foreground as
    // long as the browser it started: wait briefly, then only reap it.
    let deadline = Instant::now() + Duration::from_secs(3);
    while Instant::now() < deadline {
        match child.try_wait() {
            Ok(Some(status)) if status.success() => return Ok(()),
            Ok(Some(status)) => return Err(format!("打开系统默认浏览器失败（xdg-open {status}）")),
            Ok(None) => std::thread::sleep(Duration::from_millis(50)),
            Err(e) => return Err(format!("等待 xdg-open 失败: {e}")),
        }
    }
    let _ = std::thread::Builder::new()
        .name("agentmux-open-url".to_string())
        .spawn(move || child.wait());
    Ok(())
}

// ---------------------------------------------------------------------------------------
// Single instance
// ---------------------------------------------------------------------------------------

const ACTIVATE_RETRY_COUNT: usize = 20;
const ACTIVATE_RETRY_DELAY: Duration = Duration::from_millis(25);

/// Holds the single-instance file lock and the socket later launches connect to.
///
/// The kernel drops the lock with the process, so a crash never blocks the next start; a
/// socket file left behind is replaced by the next holder of the lock.
pub struct SingleInstanceGuard {
    lock: Option<File>,
    socket: Option<(UnixListener, PathBuf)>,
    stop: Arc<AtomicBool>,
    watcher: Option<std::thread::JoinHandle<()>>,
}

impl SingleInstanceGuard {
    fn new(lock: Option<File>, socket: Option<(UnixListener, PathBuf)>) -> Self {
        Self {
            lock,
            socket,
            stop: Arc::new(AtomicBool::new(false)),
            watcher: None,
        }
    }

    /// Calls `on_activate` for every later launch, including one that connected before this
    /// call (it waits in the listen queue).
    pub fn start_watcher(&mut self, on_activate: impl Fn() + Send + 'static) {
        if self.watcher.is_some() {
            return;
        }
        let Some(listener) = self.socket.as_ref().and_then(|(l, _)| l.try_clone().ok()) else {
            return;
        };
        let stop = self.stop.clone();
        self.watcher = std::thread::Builder::new()
            .name("agentmux-single-instance".to_string())
            .spawn(move || loop {
                let accepted = listener.accept();
                if stop.load(Ordering::SeqCst) {
                    break;
                }
                match accepted {
                    Ok(_) => on_activate(),
                    // Out of file descriptors or similar: do not spin.
                    Err(_) => std::thread::sleep(Duration::from_secs(1)),
                }
            })
            .ok();
    }

    pub fn release(&mut self) {
        self.stop.store(true, Ordering::SeqCst);
        if let Some((listener, path)) = self.socket.take() {
            if let Some(watcher) = self.watcher.take() {
                // Wake the blocking accept(). Without a connection it cannot be joined.
                if UnixStream::connect(&path).is_ok() {
                    let _ = watcher.join();
                }
            }
            drop(listener);
            let _ = std::fs::remove_file(&path);
        }
        // Last: whoever gets the lock next binds the socket path again.
        self.lock = None;
    }
}

impl Drop for SingleInstanceGuard {
    fn drop(&mut self) {
        self.release();
    }
}

fn signal_existing_instance(socket: &Path) {
    for attempt in 0..ACTIVATE_RETRY_COUNT {
        if UnixStream::connect(socket).is_ok() {
            return;
        }
        if attempt + 1 < ACTIVATE_RETRY_COUNT {
            std::thread::sleep(ACTIVATE_RETRY_DELAY);
        }
    }
}

fn acquire_single_instance_in(dir: &Path) -> Option<SingleInstanceGuard> {
    let socket_path = dir.join(format!("{AUMID}.sock"));
    let lock = OpenOptions::new()
        .create(true)
        .truncate(false)
        .write(true)
        .open(dir.join(format!("{AUMID}.lock")));
    // Fail open on unexpected errors so the primary launch is never bricked.
    let Ok(lock) = lock else {
        return Some(SingleInstanceGuard::new(None, None));
    };
    match lock.try_lock() {
        Ok(()) => {}
        Err(TryLockError::WouldBlock) => {
            signal_existing_instance(&socket_path);
            return None;
        }
        Err(TryLockError::Error(_)) => return Some(SingleInstanceGuard::new(None, None)),
    }
    let _ = std::fs::remove_file(&socket_path);
    let socket = UnixListener::bind(&socket_path)
        .ok()
        .map(|listener| (listener, socket_path));
    Some(SingleInstanceGuard::new(Some(lock), socket))
}

pub fn acquire_single_instance() -> Option<SingleInstanceGuard> {
    // Both are private to the user; never fall back to a shared directory like /tmp.
    let dir = env_path("XDG_RUNTIME_DIR")
        .filter(|dir| dir.is_absolute() && dir.is_dir())
        .or_else(|| {
            let dir = agentmux_core::config::config_file_path()
                .ok()?
                .parent()?
                .to_path_buf();
            std::fs::create_dir_all(&dir).ok()?;
            Some(dir)
        });
    match dir {
        Some(dir) => acquire_single_instance_in(&dir),
        None => Some(SingleInstanceGuard::new(None, None)),
    }
}

// ---------------------------------------------------------------------------------------
// Start at login
// ---------------------------------------------------------------------------------------

fn autostart_file() -> Result<PathBuf, String> {
    let config = agentmux_core::config::config_file_path().map_err(|e| e.to_string())?;
    config
        .parent()
        .and_then(Path::parent)
        .map(|dir| dir.join("autostart").join(format!("{AUMID}.desktop")))
        .ok_or_else(|| "无法确定自启动目录".to_string())
}

/// `Exec=` value of the current autostart entry, if any.
pub fn read_autostart() -> Option<String> {
    let entry = std::fs::read_to_string(autostart_file().ok()?).ok()?;
    desktop_entry_exec(&entry).map(str::to_string)
}

/// Writes (`Some(exec)`) or removes (`None`) the autostart entry.
pub fn write_autostart(exec: Option<&str>) -> Result<(), String> {
    let path = autostart_file()?;
    match exec {
        Some(exec) => {
            if let Some(dir) = path.parent() {
                std::fs::create_dir_all(dir).map_err(|e| format!("创建自启动目录失败: {e}"))?;
            }
            agentmux_core::atomic_write_file(&path, autostart_desktop_entry(exec).as_bytes(), false)
                .map_err(|e| format!("写入自启动项失败: {e}"))
        }
        None => match std::fs::remove_file(&path) {
            Err(e) if e.kind() != std::io::ErrorKind::NotFound => {
                Err(format!("删除自启动项失败: {e}"))
            }
            _ => Ok(()),
        },
    }
}

// ---------------------------------------------------------------------------------------
// WebKitGTK
// ---------------------------------------------------------------------------------------

/// Maps a WebKitGTK load error to the shared `WEB_ERROR_*` classification.
fn web_error_status(error: &glib::Error) -> i32 {
    use gio::IOErrorEnum as Io;
    if error.matches(NetworkError::Cancelled)
        || error.matches(Io::Cancelled)
        // The navigation guard refused it, or it became a download.
        || error.matches(PolicyError::FrameLoadInterruptedByPolicyChange)
    {
        return WEB_ERROR_OPERATION_CANCELED;
    }
    if error.is::<gio::ResolverError>() || error.matches(Io::HostNotFound) {
        return WEB_ERROR_HOST_NAME_NOT_RESOLVED;
    }
    if error.is::<gio::TlsError>() {
        return WEB_ERROR_CERTIFICATE;
    }
    match error.kind::<Io>() {
        Some(Io::TimedOut) => WEB_ERROR_TIMEOUT,
        Some(Io::ConnectionRefused) => WEB_ERROR_CANNOT_CONNECT,
        Some(Io::HostUnreachable | Io::NetworkUnreachable) => WEB_ERROR_UNREACHABLE,
        // `ConnectionClosed` is the same code as `BrokenPipe`.
        Some(Io::BrokenPipe | Io::NotConnected | Io::PartialInput) => WEB_ERROR_CONNECTION_ABORTED,
        _ => WEB_ERROR_UNKNOWN,
    }
}

/// Reports the result of every top-level navigation of `"main"` to `on_load` and replaces
/// WebKitGTK's own error page (the caller shows the offline page instead). The death of the
/// page process is reported as [`WEB_ERROR_PAGE_PROCESS_GONE`] (R4-desktop-06).
pub fn configure_webview2(
    window: &tauri::WebviewWindow,
    on_load: impl FnMut(String, MainLoadOutcome) + Send + 'static,
) {
    let _ = window.with_webview(move |webview| {
        let view = webview.inner();
        let on_load = Rc::new(RefCell::new(on_load));
        // `load-changed: finished` also follows a failed load.
        let failed = Rc::new(Cell::new(false));

        let report = {
            let failed = failed.clone();
            let on_load = on_load.clone();
            move |url: &str, web_error_status: i32| {
                failed.set(true);
                on_load.borrow_mut()(
                    url.to_string(),
                    MainLoadOutcome {
                        engine: WebEngine::WebKitGtk,
                        is_success: false,
                        web_error_status,
                        http_status: None,
                    },
                );
            }
        };
        let report_tls = report.clone();
        let report_gone = report.clone();
        view.connect_load_failed(move |_, _, url, error| {
            report(url, web_error_status(error));
            true
        });
        view.connect_load_failed_with_tls_errors(move |_, url, _, _| {
            report_tls(url, WEB_ERROR_CERTIFICATE);
            true
        });
        // Not emitted for a view that is being closed; ending it on purpose is no crash.
        view.connect_web_process_terminated(move |view, reason| {
            if reason != WebProcessTerminationReason::TerminatedByApi && !view.in_destruction() {
                report_gone(
                    &view.uri().unwrap_or_default(),
                    WEB_ERROR_PAGE_PROCESS_GONE,
                );
            }
        });
        view.connect_load_changed(move |view, event| match event {
            LoadEvent::Started => failed.set(false),
            LoadEvent::Finished if !failed.get() => {
                let http_status = view
                    .main_resource()
                    .and_then(|resource| resource.response())
                    .and_then(|response| i32::try_from(response.status_code()).ok());
                on_load.borrow_mut()(
                    view.uri().map(|uri| uri.to_string()).unwrap_or_default(),
                    MainLoadOutcome {
                        engine: WebEngine::WebKitGtk,
                        is_success: true,
                        web_error_status: WEB_ERROR_UNKNOWN,
                        http_status,
                    },
                );
            }
            _ => {}
        });
    });
}

/// Size of the window in physical pixels, the way `set_size` takes it, and on Wayland also in
/// logical ones (R4F-23, see `WindowGeometry::logical`). Main thread only.
///
/// `inner_size` is the whole surface. With client-side decorations (Wayland) that includes the
/// title bar and the shadow GTK draws, which `set_size` adds on top, so saving it made the
/// window grow on every start (R4-desktop-02). Without them (X11) both are the same.
pub fn restorable_size(
    window: &tauri::Window,
) -> Option<(u32, u32, Option<LogicalWindowSize>)> {
    let window = window.gtk_window().ok()?;
    let (width, height) = window.size();
    let logical = LogicalWindowSize {
        width: width.try_into().ok()?,
        height: height.try_into().ok()?,
    };
    let scale = u32::try_from(window.scale_factor()).ok()?;
    Some((
        logical.width.checked_mul(scale)?,
        logical.height.checked_mul(scale)?,
        window.display().backend().is_wayland().then_some(logical),
    ))
}

/// Nothing to do: hiding the GTK window unmaps the webview, and WebKitGTK then reports the
/// page as hidden and throttles it.
pub fn set_webview_visible(_window: &tauri::WebviewWindow, _visible: bool) {}

/// WebKitGTK has no equivalent of WebView2's `TrySuspend`.
pub fn try_suspend_webview(_window: &tauri::WebviewWindow) {}

// ---------------------------------------------------------------------------------------
// Attention request
// ---------------------------------------------------------------------------------------

fn is_gnome() -> bool {
    std::env::var("XDG_CURRENT_DESKTOP")
        .is_ok_and(|v| v.split(':').any(|d| d.eq_ignore_ascii_case("gnome")))
}

/// Tells docks implementing the Unity launcher API (Ubuntu Dock, KDE, Plank) whether the
/// icon wants attention.
fn set_launcher_urgent(urgent: bool) {
    let Ok(bus) = session_bus() else {
        return;
    };
    let props = glib::VariantDict::new(None);
    props.insert("urgent", urgent);
    let args = (
        format!("application://{DESKTOP_ENTRY_ID}.desktop"),
        props.end(),
    );
    // The second value must be `a{sv}` itself, not a boxed variant.
    let args = glib::Variant::tuple_from_iter([args.0.to_variant(), args.1]);
    let _ = bus.emit_signal(
        None,
        "/com/whrpc/agentmux",
        "com.canonical.Unity.LauncherEntry",
        "Update",
        Some(&args),
    );
}

pub fn flash_window(window: &tauri::WebviewWindow) {
    set_launcher_urgent(true);
    // GNOME Shell turns the urgency hint into its own "AgentMux is ready" notification,
    // which would double every one of ours.
    if !is_gnome() {
        let _ = window.request_user_attention(Some(tauri::UserAttentionType::Informational));
    }
}

/// The window has focus again. Windows ends the flashing itself; here the app has to.
pub fn clear_attention(window: &tauri::WebviewWindow) {
    set_launcher_urgent(false);
    if !is_gnome() {
        let _ = window.request_user_attention(None);
    }
}

// ---------------------------------------------------------------------------------------
// Notifications (org.freedesktop.Notifications)
// ---------------------------------------------------------------------------------------

const NOTIFY_NAME: &str = "org.freedesktop.Notifications";
const NOTIFY_PATH: &str = "/org/freedesktop/Notifications";
const NOTIFY_TIMEOUT_MS: i32 = 5_000;
/// Notifications remembered for their click target. Servers that never report a
/// notification as closed must not grow this forever.
const MAX_TRACKED: usize = 256;

#[derive(Default)]
struct ShownToasts {
    clicks: HashMap<u32, ToastClick>,
    ids_by_tag: HashMap<String, u32>,
}

impl ShownToasts {
    /// The notification a new one with `tag` replaces (`0`: none).
    fn replaces(&self, tag: Option<&str>) -> u32 {
        tag.and_then(|t| self.ids_by_tag.get(t)).copied().unwrap_or(0)
    }

    fn shown(&mut self, id: u32, tag: Option<String>, click: ToastClick) {
        while self.clicks.len() >= MAX_TRACKED && !self.clicks.contains_key(&id) {
            // Ids grow, so the smallest is the oldest.
            match self.clicks.keys().min().copied() {
                Some(oldest) => self.closed(oldest),
                None => break,
            }
        }
        // The id may have belonged to another tag (a server restart starts at 1 again).
        self.ids_by_tag.retain(|_, known| *known != id);
        self.clicks.insert(id, click);
        if let Some(tag) = tag {
            self.ids_by_tag.insert(tag, id);
        }
    }

    fn closed(&mut self, id: u32) {
        self.clicks.remove(&id);
        self.ids_by_tag.retain(|_, known| *known != id);
    }
}

fn shown_toasts() -> std::sync::MutexGuard<'static, ShownToasts> {
    static SHOWN: OnceLock<Mutex<ShownToasts>> = OnceLock::new();
    SHOWN
        .get_or_init(Default::default)
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner())
}

fn session_bus() -> Result<gio::DBusConnection, String> {
    gio::bus_get_sync(gio::BusType::Session, gio::Cancellable::NONE)
        .map_err(|e| format!("连接 D-Bus 会话总线失败: {}", e.message()))
}

fn call_notifications(
    method: &str,
    args: Option<&glib::Variant>,
) -> Result<glib::Variant, String> {
    session_bus()?
        .call_sync(
            Some(NOTIFY_NAME),
            NOTIFY_PATH,
            NOTIFY_NAME,
            method,
            args,
            None,
            gio::DBusCallFlags::NONE,
            NOTIFY_TIMEOUT_MS,
            gio::Cancellable::NONE,
        )
        .map_err(|e| {
            if e.matches(gio::DBusError::ServiceUnknown) || e.matches(gio::DBusError::NameHasNoOwner)
            {
                "桌面环境没有运行通知服务 (org.freedesktop.Notifications)".to_string()
            } else {
                format!("系统通知服务调用失败 ({method}): {}", e.message())
            }
        })
}

/// Same values as the Windows notification setting shown in the settings window.
pub fn query_notification_setting() -> String {
    match call_notifications("GetServerInformation", None) {
        Ok(_) => "enabled".to_string(),
        Err(e) => format!("error: {e}"),
    }
}

/// Whether the server parses markup in the body, which then has to be escaped.
fn body_is_markup() -> bool {
    static MARKUP: OnceLock<bool> = OnceLock::new();
    if let Some(known) = MARKUP.get() {
        return *known;
    }
    let Some((caps,)) = call_notifications("GetCapabilities", None)
        .ok()
        .and_then(|reply| reply.get::<(Vec<String>,)>())
    else {
        return false;
    };
    *MARKUP.get_or_init(|| caps.iter().any(|cap| cap == "body-markup"))
}

fn toast_icon_file() -> Option<PathBuf> {
    static ICON: OnceLock<Option<PathBuf>> = OnceLock::new();
    ICON.get_or_init(|| {
        let dir = glib::user_cache_dir().join("agentmux");
        std::fs::create_dir_all(&dir).ok()?;
        let path = dir.join("toast-icon.png");
        if std::fs::read(&path).ok().as_deref() != Some(TOAST_ICON_PNG) {
            agentmux_core::atomic_write_file(&path, TOAST_ICON_PNG, false).ok()?;
        }
        Some(path)
    })
    .clone()
}

fn on_toast_clicked(app: &AppHandle, click: ToastClick) {
    match click {
        ToastClick::Main => crate::focus_main_window(app),
        ToastClick::Node(key) => crate::focus_main_and_select_node(app, &key),
        ToastClick::Settings => {
            let target = app.clone();
            tauri::async_runtime::spawn(async move {
                let _ = crate::open_settings_window_async(target).await;
            });
        }
    }
}

/// Listens for clicks. Signals are delivered on the main thread, whose GLib loop always runs.
fn subscribe_to_notification_signals(app: &AppHandle) {
    static SUBSCRIBED: Once = Once::new();
    let handle = app.clone();
    SUBSCRIBED.call_once(|| {
        let _ = app.run_on_main_thread(move || {
            let Ok(bus) = session_bus() else {
                return;
            };
            let subscription = bus.subscribe_to_signal(
                Some(NOTIFY_NAME),
                Some(NOTIFY_NAME),
                None,
                Some(NOTIFY_PATH),
                None,
                gio::DBusSignalFlags::NONE,
                move |signal| match signal.signal_name {
                    "ActionInvoked" => {
                        if let Some((id, _action)) = signal.parameters.get::<(u32, String)>() {
                            // Other applications' notifications are reported here as well.
                            let click = shown_toasts().clicks.get(&id).cloned();
                            if let Some(click) = click {
                                on_toast_clicked(&handle, click);
                            }
                        }
                    }
                    "NotificationClosed" => {
                        if let Some((id, _reason)) = signal.parameters.get::<(u32, u32)>() {
                            shown_toasts().closed(id);
                        }
                    }
                    _ => {}
                },
            );
            // Dropping it would unsubscribe; it lives as long as the process.
            std::mem::forget(subscription);
        });
    });
}

pub fn show_toast(app: AppHandle, spec: ToastSpec) -> Result<ToastDispatchReport, String> {
    subscribe_to_notification_signals(&app);

    let body = if body_is_markup() {
        glib::markup_escape_text(&spec.body).to_string()
    } else {
        spec.body.clone()
    };
    let hints = glib::VariantDict::new(None);
    hints.insert("desktop-entry", DESKTOP_ENTRY_ID);
    if spec.options.silent {
        hints.insert("suppress-sound", true);
    } else {
        hints.insert("sound-name", "message-new-instant");
    }
    let expire_ms: i32 = if spec.options.long_duration { 25_000 } else { -1 };
    let icon = toast_icon_file()
        .map(|path| path.to_string_lossy().into_owned())
        .unwrap_or_default();

    // Never held across a D-Bus call: the click handler on the main thread takes it too.
    let replaces = shown_toasts().replaces(spec.tag.as_deref());
    let args = glib::Variant::tuple_from_iter([
        "AgentMux".to_variant(),
        replaces.to_variant(),
        icon.to_variant(),
        spec.title.to_variant(),
        body.to_variant(),
        // "default" is a click on the notification itself.
        vec!["default".to_string(), "打开".to_string()].to_variant(),
        hints.end(),
        expire_ms.to_variant(),
    ]);
    let (id,) = call_notifications("Notify", Some(&args))?
        .get::<(u32,)>()
        .ok_or_else(|| "系统通知服务返回了无效的结果".to_string())?;
    shown_toasts().shown(id, spec.tag, spec.click);

    Ok(ToastDispatchReport {
        aumid: AUMID.to_string(),
        windows_setting: "enabled".to_string(),
    })
}

/// Retracts a tagged notification (fire-and-forget). The id is resolved right here, so a
/// new notification with the same tag queued afterwards is never the one that gets closed.
pub fn remove_toast(tag: String) {
    let id = {
        let mut shown = shown_toasts();
        let id = shown.replaces(Some(&tag));
        shown.closed(id);
        id
    };
    if id == 0 {
        return;
    }
    let _ = std::thread::Builder::new()
        .name("agentmux-close-toast".to_string())
        .spawn(move || call_notifications("CloseNotification", Some(&(id,).to_variant())));
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::mpsc;

    fn temp_dir(label: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("amx-{label}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn second_instance_activates_the_first_and_release_frees_the_lock() {
        let dir = temp_dir("single");
        let mut first = acquire_single_instance_in(&dir).expect("first instance");
        // A launch before the watcher runs must not get lost.
        assert!(acquire_single_instance_in(&dir).is_none());

        let (tx, rx) = mpsc::channel();
        first.start_watcher(move || tx.send(()).unwrap());
        rx.recv_timeout(Duration::from_secs(5)).expect("queued activation");
        assert!(acquire_single_instance_in(&dir).is_none());
        rx.recv_timeout(Duration::from_secs(5)).expect("second activation");

        first.release();
        assert!(rx.try_recv().is_err(), "release() must not look like a launch");
        let again = acquire_single_instance_in(&dir).expect("lock is free after release");
        assert!(again.lock.is_some() && again.socket.is_some());
        drop(again);
        let _ = std::fs::remove_dir_all(&dir);
    }

    const REPLACED_PROGRAM_ENV: &str = "AMX_TEST_REPLACED_PROGRAM";

    /// Does nothing by itself: it is the program started by the next test.
    #[test]
    fn replaced_program_child() {
        if std::env::var_os(REPLACED_PROGRAM_ENV).is_none() {
            return;
        }
        let path = std::env::current_exe().unwrap();
        init_process_aumid();
        std::fs::remove_file(&path).unwrap();
        assert_ne!(std::env::current_exe().unwrap(), path, "the premise of this test");
        assert_eq!(installed_program().unwrap().1, path);
    }

    #[test]
    fn program_path_survives_replacing_the_file() {
        // R4-desktop-04. A hard link of the test program (hence in the same directory), which
        // the child deletes while it runs, as a package upgrade does.
        let exe = std::env::current_exe().unwrap();
        let link = exe.with_file_name(format!("amx-replaced-{}", std::process::id()));
        let _ = std::fs::remove_file(&link);
        std::fs::hard_link(&exe, &link).unwrap();
        let (_, module) = module_path!().split_once("::").unwrap();
        let output = Command::new(&link)
            .args(["--exact", &format!("{module}::replaced_program_child")])
            .env(REPLACED_PROGRAM_ENV, "1")
            .output()
            .unwrap();
        let replaced = !link.exists();
        let _ = std::fs::remove_file(&link);
        assert!(output.status.success(), "{output:?}");
        assert!(replaced, "the child did not run: {output:?}");
    }

    #[test]
    fn stale_socket_of_a_crashed_instance_is_replaced() {
        let dir = temp_dir("stale");
        drop(UnixListener::bind(dir.join(format!("{AUMID}.sock"))).unwrap());
        let guard = acquire_single_instance_in(&dir).expect("stale socket is no instance");
        assert!(guard.socket.is_some());
        drop(guard);
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn load_errors_map_to_the_shared_classification() {
        let err = |e: glib::Error| web_error_status(&e);
        assert_eq!(
            err(glib::Error::new(NetworkError::Cancelled, "x")),
            WEB_ERROR_OPERATION_CANCELED
        );
        assert_eq!(
            err(glib::Error::new(PolicyError::FrameLoadInterruptedByPolicyChange, "x")),
            WEB_ERROR_OPERATION_CANCELED
        );
        assert_eq!(
            err(glib::Error::new(gio::ResolverError::NotFound, "x")),
            WEB_ERROR_HOST_NAME_NOT_RESOLVED
        );
        assert_eq!(
            err(glib::Error::new(gio::IOErrorEnum::ConnectionRefused, "x")),
            WEB_ERROR_CANNOT_CONNECT
        );
        assert_eq!(
            err(glib::Error::new(gio::TlsError::BadCertificate, "x")),
            WEB_ERROR_CERTIFICATE
        );
        assert_eq!(
            err(glib::Error::new(NetworkError::Failed, "x")),
            WEB_ERROR_UNKNOWN
        );
    }

    #[test]
    fn relaunch_waits_for_the_old_process() {
        use std::os::unix::fs::PermissionsExt;

        let dir = temp_dir("relaunch");
        let program = dir.join("new version.sh");
        let started = dir.join("started");
        std::fs::write(&program, format!("#!/bin/sh\n: > '{}'\n", started.display())).unwrap();
        std::fs::set_permissions(&program, std::fs::Permissions::from_mode(0o755)).unwrap();

        let mut old = Command::new("sleep").arg("30").spawn().unwrap();
        let mut helper = launch_after_exit_of(old.id(), &program).unwrap();
        std::thread::sleep(Duration::from_millis(600));
        assert!(!started.exists(), "must not start next to the old process");
        old.kill().unwrap();
        old.wait().unwrap();
        assert!(helper.wait().unwrap().success());
        assert!(started.exists());
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn appimage_entries_are_removed_from_path_lists() {
        let mount = "/tmp/.mount_AgentM1";
        assert_eq!(
            without_appdir_entries("/tmp/.mount_AgentM1/usr/lib:/opt/lib::/usr/lib", mount),
            Some("/opt/lib:/usr/lib".to_string())
        );
        assert_eq!(
            without_appdir_entries("/tmp/.mount_AgentM1/usr/lib/gio/modules", mount),
            None
        );
        assert_eq!(
            without_appdir_entries("/tmp/.mount_AgentM12/usr/lib", mount),
            Some("/tmp/.mount_AgentM12/usr/lib".to_string())
        );
    }

    #[test]
    fn shown_toasts_replace_per_tag_and_stay_bounded() {
        let mut shown = ShownToasts::default();
        shown.shown(7, Some("a".to_string()), ToastClick::Main);
        assert_eq!(shown.replaces(Some("a")), 7);
        assert_eq!((shown.replaces(Some("b")), shown.replaces(None)), (0, 0));
        // The notification server restarted and hands out 7 again.
        shown.shown(7, Some("b".to_string()), ToastClick::Settings);
        assert_eq!((shown.replaces(Some("a")), shown.replaces(Some("b"))), (0, 7));
        shown.closed(7);
        assert!(shown.clicks.is_empty() && shown.ids_by_tag.is_empty());

        for id in 1..=(MAX_TRACKED as u32 + 10) {
            shown.shown(id, Some(format!("t{id}")), ToastClick::Main);
        }
        assert_eq!(shown.clicks.len(), MAX_TRACKED);
        assert_eq!(shown.ids_by_tag.len(), MAX_TRACKED);
        assert!(!shown.clicks.contains_key(&10) && shown.clicks.contains_key(&11));
    }
}
