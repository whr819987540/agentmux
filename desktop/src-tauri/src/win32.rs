//! Platform layer of the desktop client. Windows is implemented here, Linux in `linux.rs`
//! behind the same functions, and other platforms get stubs.

pub const AUMID: &str = "com.whrpc.agentmux";
#[cfg(windows)]
pub const SINGLE_INSTANCE_MUTEX: &str = "Local\\com.whrpc.agentmux.single-instance.mutex";
#[cfg(windows)]
pub const SINGLE_INSTANCE_ACTIVATE_EVENT: &str =
    "Local\\com.whrpc.agentmux.single-instance.activate";

#[derive(Debug, Clone)]
pub struct ToastDispatchReport {
    pub aumid: String,
    pub windows_setting: String,
}

/// One toast to show (R3-M-15: tagged so a session's toasts replace each other and can be
/// retracted once handled).
#[derive(Debug, Clone)]
pub struct ToastSpec {
    pub title: String,
    pub body: String,
    pub click: agentmux_core::ToastClick,
    /// Toast tag within [`agentmux_core::TOAST_GROUP`]; `None` for one-off toasts.
    pub tag: Option<String>,
    pub options: agentmux_core::ToastXmlOptions,
}

#[cfg(windows)]
mod imp {
    use super::{
        ToastDispatchReport, ToastSpec, AUMID, SINGLE_INSTANCE_ACTIVATE_EVENT,
        SINGLE_INSTANCE_MUTEX,
    };
    use agentmux_core::{ToastClick, TOAST_GROUP};
    use std::collections::{HashMap, VecDeque};
    use std::path::PathBuf;
    use std::sync::{mpsc, Once, OnceLock};
    use std::time::Duration;
    use tauri::{AppHandle, Manager};
    use agentmux_core::shell::{MainLoadOutcome, WebEngine, AUTOSTART_VALUE_NAME};
    use webview2_com::Microsoft::Web::WebView2::Win32::{
        ICoreWebView2Controller4, ICoreWebView2NavigationCompletedEventArgs2,
        ICoreWebView2Settings3, ICoreWebView2_3, COREWEBVIEW2_WEB_ERROR_STATUS,
    };
    use webview2_com::{take_pwstr, NavigationCompletedEventHandler, TrySuspendCompletedHandler};
    use windows::core::{Interface, BOOL, HRESULT, HSTRING, PCWSTR, PWSTR};
    use windows::Data::Xml::Dom::XmlDocument;
    use windows::Foundation::TypedEventHandler;
    use windows::UI::Notifications::{
        NotificationSetting, ToastFailedEventArgs, ToastNotification, ToastNotificationManager,
    };
    use windows::Win32::Foundation::{
        CloseHandle, GetLastError, ERROR_ACCESS_DENIED, ERROR_ALREADY_EXISTS, ERROR_SUCCESS,
        HANDLE, WAIT_EVENT, WAIT_OBJECT_0,
    };
    use windows::Win32::System::Com::{
        CoInitializeEx, CoUninitialize, COINIT_APARTMENTTHREADED, COINIT_DISABLE_OLE1DDE,
        COINIT_MULTITHREADED,
    };
    use windows::Win32::System::Registry::{
        RegCloseKey, RegCreateKeyExW, RegDeleteKeyValueW, RegGetValueW, RegSetValueExW, HKEY,
        HKEY_CURRENT_USER, KEY_WRITE, REG_DWORD, REG_OPTION_NON_VOLATILE, REG_SZ, RRF_RT_REG_SZ,
    };
    use windows::Win32::System::Threading::{
        CreateEventW, CreateMutexW, OpenEventW, SetEvent, WaitForMultipleObjects,
        EVENT_MODIFY_STATE, INFINITE,
    };
    use windows::Win32::UI::Shell::{SetCurrentProcessExplicitAppUserModelID, ShellExecuteW};
    use windows::Win32::UI::WindowsAndMessaging::{
        AllowSetForegroundWindow, FlashWindowEx, ASFW_ANY, FLASHWINFO, FLASHW_ALL,
        FLASHW_TIMERNOFG, SW_SHOWNORMAL,
    };

    /// Untagged toasts kept alive for their in-process click handlers.
    const MAX_RETAINED_UNTAGGED: usize = 32;
    /// Tagged toasts (one per session) kept alive; a new toast with the same tag replaces
    /// the old one in the Action Center, so this bounds the live set instead of dropping
    /// the handlers of toasts that are still visible (R3-M-15).
    const MAX_RETAINED_TAGGED: usize = 256;
    const TOAST_ICON_PNG: &[u8] = include_bytes!("../icons/128x128.png");
    const ACTIVATE_EVENT_RETRY_COUNT: usize = 20;
    const ACTIVATE_EVENT_RETRY_DELAY_MS: u64 = 25;

    static AUMID_INIT: Once = Once::new();
    static TOAST_WORKER: OnceLock<mpsc::Sender<ToastWorkerRequest>> = OnceLock::new();

    struct OwnedHandle(HANDLE);

    // Win32 kernel synchronization handles (mutexes, events) are process-wide kernel object
    // references that may be signaled/waited/closed across threads with proper synchronization.
    unsafe impl Send for OwnedHandle {}
    unsafe impl Sync for OwnedHandle {}

    impl OwnedHandle {
        fn raw(&self) -> HANDLE {
            self.0
        }

        fn as_usize(&self) -> usize {
            self.0 .0 as usize
        }
    }

    impl Drop for OwnedHandle {
        fn drop(&mut self) {
            if !self.0.is_invalid() {
                unsafe {
                    let _ = CloseHandle(self.0);
                }
            }
        }
    }

    /// Holds the process-wide Win32 single-instance mutex and optional activation event watcher.
    ///
    /// Dropping or calling `release()` signals the watcher thread to stop, joins it, and then
    /// closes the underlying kernel handles in a safe order.
    pub struct SingleInstanceGuard {
        mutex: Option<OwnedHandle>,
        activate_event: Option<OwnedHandle>,
        shutdown_event: Option<OwnedHandle>,
        watcher: Option<std::thread::JoinHandle<()>>,
    }

    impl SingleInstanceGuard {
        pub fn start_watcher(&mut self, on_activate: impl Fn() + Send + 'static) {
            if self.watcher.is_some() {
                return;
            }
            let Some(activate) = self.activate_event.as_ref() else {
                return;
            };
            let Ok(shutdown_handle) = (unsafe { CreateEventW(None, true, false, PCWSTR::null()) })
            else {
                return;
            };
            let shutdown = OwnedHandle(shutdown_handle);
            let shutdown_raw = shutdown.as_usize();
            let activate_raw = activate.as_usize();

            let Ok(join_handle) = std::thread::Builder::new()
                .name("agentmux-single-instance".to_string())
                .spawn(move || loop {
                    let handles = [
                        HANDLE(shutdown_raw as *mut std::ffi::c_void),
                        HANDLE(activate_raw as *mut std::ffi::c_void),
                    ];
                    let wait = unsafe { WaitForMultipleObjects(&handles, false, INFINITE) };
                    if wait == WAIT_OBJECT_0 {
                        break;
                    }
                    if wait == WAIT_EVENT(WAIT_OBJECT_0.0 + 1) {
                        on_activate();
                        continue;
                    }
                    break;
                })
            else {
                return;
            };

            self.shutdown_event = Some(shutdown);
            self.watcher = Some(join_handle);
        }

        pub fn release(&mut self) {
            if let Some(shutdown) = self.shutdown_event.as_ref() {
                unsafe {
                    let _ = SetEvent(shutdown.raw());
                }
            }
            if let Some(handle) = self.watcher.take() {
                let _ = handle.join();
            }
            self.shutdown_event = None;
            self.activate_event = None;
            self.mutex = None;
        }
    }

    impl Drop for SingleInstanceGuard {
        fn drop(&mut self) {
            self.release();
        }
    }

    fn signal_existing_instance(event_name: &str) {
        let event_w = wide_null(event_name);
        for attempt in 0..ACTIVATE_EVENT_RETRY_COUNT {
            if let Ok(ev) =
                unsafe { OpenEventW(EVENT_MODIFY_STATE, false, PCWSTR(event_w.as_ptr())) }
            {
                unsafe {
                    let _ = AllowSetForegroundWindow(ASFW_ANY);
                    let _ = SetEvent(ev);
                    let _ = CloseHandle(ev);
                }
                return;
            }
            if attempt + 1 < ACTIVATE_EVENT_RETRY_COUNT {
                std::thread::sleep(Duration::from_millis(ACTIVATE_EVENT_RETRY_DELAY_MS));
            }
        }
    }

    pub(crate) fn acquire_single_instance_named(
        mutex_name: &str,
        event_name: &str,
    ) -> Option<SingleInstanceGuard> {
        let mutex_w = wide_null(mutex_name);
        match unsafe { CreateMutexW(None, false, PCWSTR(mutex_w.as_ptr())) } {
            Ok(handle) => {
                let last_err = unsafe { GetLastError() };
                if last_err == ERROR_ALREADY_EXISTS {
                    unsafe {
                        let _ = CloseHandle(handle);
                    }
                    signal_existing_instance(event_name);
                    return None;
                }
                let event_w = wide_null(event_name);
                let activate_event =
                    unsafe { CreateEventW(None, false, false, PCWSTR(event_w.as_ptr())) }
                        .ok()
                        .map(OwnedHandle);
                Some(SingleInstanceGuard {
                    mutex: Some(OwnedHandle(handle)),
                    activate_event,
                    shutdown_event: None,
                    watcher: None,
                })
            }
            Err(err) => {
                if err.code() == HRESULT::from_win32(ERROR_ACCESS_DENIED.0) {
                    signal_existing_instance(event_name);
                    return None;
                }
                // Fail open on unexpected OS mutex errors so the primary launch is never bricked.
                Some(SingleInstanceGuard {
                    mutex: None,
                    activate_event: None,
                    shutdown_event: None,
                    watcher: None,
                })
            }
        }
    }

    pub fn acquire_single_instance() -> Option<SingleInstanceGuard> {
        acquire_single_instance_named(SINGLE_INSTANCE_MUTEX, SINGLE_INSTANCE_ACTIVATE_EVENT)
    }

    struct ComMtaGuard {
        should_uninit: bool,
    }

    impl ComMtaGuard {
        fn init() -> Self {
            let hr = unsafe { CoInitializeEx(None, COINIT_MULTITHREADED) };
            Self {
                should_uninit: hr.is_ok(),
            }
        }
    }

    impl Drop for ComMtaGuard {
        fn drop(&mut self) {
            if self.should_uninit {
                unsafe {
                    CoUninitialize();
                }
            }
        }
    }

    struct ComStaGuard {
        should_uninit: bool,
    }

    impl ComStaGuard {
        fn init() -> Self {
            let hr = unsafe {
                CoInitializeEx(None, COINIT_APARTMENTTHREADED | COINIT_DISABLE_OLE1DDE)
            };
            Self {
                should_uninit: hr.is_ok(),
            }
        }
    }

    impl Drop for ComStaGuard {
        fn drop(&mut self) {
            if self.should_uninit {
                unsafe {
                    CoUninitialize();
                }
            }
        }
    }

    enum ToastWorkerRequest {
        ShowToast {
            app: AppHandle,
            spec: ToastSpec,
            reply: mpsc::Sender<Result<ToastDispatchReport, String>>,
        },
        RemoveToast {
            tag: String,
        },
        QuerySetting {
            reply: mpsc::Sender<String>,
        },
    }

    /// Keeps `ToastNotification` objects alive so their Activated/Failed handlers fire.
    #[derive(Default)]
    struct RetainedToasts {
        tagged: HashMap<String, ToastNotification>,
        tagged_order: VecDeque<String>,
        untagged: VecDeque<ToastNotification>,
    }

    impl RetainedToasts {
        fn keep(&mut self, tag: Option<&str>, toast: ToastNotification) {
            match tag {
                Some(tag) => {
                    if self.tagged.insert(tag.to_string(), toast).is_none() {
                        self.tagged_order.push_back(tag.to_string());
                    }
                    while self.tagged.len() > MAX_RETAINED_TAGGED {
                        match self.tagged_order.pop_front() {
                            Some(old) => {
                                self.tagged.remove(&old);
                            }
                            None => break,
                        }
                    }
                }
                None => {
                    self.untagged.push_back(toast);
                    while self.untagged.len() > MAX_RETAINED_UNTAGGED {
                        self.untagged.pop_front();
                    }
                }
            }
        }

        fn forget(&mut self, tag: &str) {
            if self.tagged.remove(tag).is_some() {
                self.tagged_order.retain(|t| t != tag);
            }
        }
    }

    /// Removes a toast from the Action Center (R3-M-15: the session was focused or left
    /// `waiting_input`/`done`).
    fn remove_toast_on_worker(tag: &str, retained: &mut RetainedToasts) {
        retained.forget(tag);
        if let Ok(history) = ToastNotificationManager::History() {
            let _ = history.RemoveGroupedTagWithId(
                &HSTRING::from(tag),
                &HSTRING::from(TOAST_GROUP),
                &HSTRING::from(AUMID),
            );
        }
    }

    fn wide_null(s: &str) -> Vec<u16> {
        s.encode_utf16().chain(std::iter::once(0)).collect()
    }

    pub(crate) fn ensure_toast_icon_in_dir(base: &std::path::Path) -> Option<PathBuf> {
        let dir = base.join("agentmux");
        std::fs::create_dir_all(&dir).ok()?;
        let icon_path = dir.join("toast-icon.png");
        let needs_write = std::fs::read(&icon_path).ok().as_deref() != Some(TOAST_ICON_PNG);
        if needs_write {
            agentmux_core::atomic_write_file(&icon_path, TOAST_ICON_PNG, false).ok()?;
        }
        Some(icon_path)
    }

    fn ensure_toast_icon_file() -> Option<PathBuf> {
        let base = std::env::var_os("LOCALAPPDATA")
            .map(PathBuf::from)
            .unwrap_or_else(std::env::temp_dir);
        ensure_toast_icon_in_dir(&base)
    }

    unsafe fn reg_set_sz(hkey: HKEY, name: &str, value: &str) {
        let name_w = wide_null(name);
        let value_w = wide_null(value);
        let bytes =
            std::slice::from_raw_parts(value_w.as_ptr() as *const u8, value_w.len() * 2);
        let _ = RegSetValueExW(
            hkey,
            PCWSTR(name_w.as_ptr()),
            None,
            REG_SZ,
            Some(bytes),
        );
    }

    unsafe fn reg_set_dword(hkey: HKEY, name: &str, value: u32) {
        let name_w = wide_null(name);
        let bytes = value.to_le_bytes();
        let _ = RegSetValueExW(
            hkey,
            PCWSTR(name_w.as_ptr()),
            None,
            REG_DWORD,
            Some(&bytes),
        );
    }

    pub fn init_process_aumid() {
        AUMID_INIT.call_once(|| unsafe {
            let aumid_w = wide_null(AUMID);
            let _ = SetCurrentProcessExplicitAppUserModelID(PCWSTR(aumid_w.as_ptr()));

            let subkey = wide_null(&format!("Software\\Classes\\AppUserModelId\\{AUMID}"));
            let mut hkey = HKEY::default();
            let rc = RegCreateKeyExW(
                HKEY_CURRENT_USER,
                PCWSTR(subkey.as_ptr()),
                None,
                None,
                REG_OPTION_NON_VOLATILE,
                KEY_WRITE,
                None,
                &mut hkey,
                None,
            );
            if rc == ERROR_SUCCESS {
                reg_set_sz(hkey, "DisplayName", "AgentMux");
                reg_set_dword(hkey, "ShowInSettings", 1);
                if let Some(icon_path) = ensure_toast_icon_file() {
                    reg_set_sz(hkey, "IconUri", &icon_path.to_string_lossy());
                }
                let _ = RegCloseKey(hkey);
            }
        });
    }

    fn format_notification_setting(setting: NotificationSetting) -> (&'static str, Option<&'static str>) {
        match setting {
            NotificationSetting::Enabled => ("enabled", None),
            NotificationSetting::DisabledForApplication => (
                "disabled_for_app",
                Some("Windows 通知设置已对 AgentMux 关闭，请在「系统 → 通知」中开启 AgentMux"),
            ),
            NotificationSetting::DisabledForUser => (
                "disabled_for_user",
                Some("Windows 系统通知已全局关闭，请在「系统 → 通知」中开启通知"),
            ),
            NotificationSetting::DisabledByGroupPolicy => (
                "disabled_by_group_policy",
                Some("Windows 组策略已禁用系统通知"),
            ),
            NotificationSetting::DisabledByManifest => (
                "disabled_by_manifest",
                Some("应用 AUMID 未被系统识别为可通知应用，建议通过 NSIS/MSI 安装版启动"),
            ),
            _ => ("unknown", None),
        }
    }

    fn query_notification_setting_on_worker() -> String {
        init_process_aumid();
        match ToastNotificationManager::CreateToastNotifierWithId(&HSTRING::from(AUMID)) {
            Ok(notifier) => match notifier.Setting() {
                Ok(setting) => format_notification_setting(setting).0.to_string(),
                Err(e) => format!("error: {e}"),
            },
            Err(e) => format!("error: {e}"),
        }
    }

    /// Queries the Windows toast notification setting via the dedicated MTA worker thread.
    ///
    /// Never initializes COM on the calling thread so Tauri's main UI thread remains free
    /// to initialize STA via `OleInitialize` when creating WebView windows.
    pub fn query_notification_setting() -> String {
        let (reply_tx, reply_rx) = mpsc::channel();
        if let Err(e) = toast_worker_sender().send(ToastWorkerRequest::QuerySetting {
            reply: reply_tx,
        }) {
            return format!("error: 发送通知状态查询到 WinRT 线程失败: {e}");
        }
        match reply_rx.recv_timeout(std::time::Duration::from_secs(5)) {
            Ok(setting) => setting,
            Err(_) => "error: 查询 Windows 通知状态超时".to_string(),
        }
    }

    /// Configures the `"main"` WebView2 and reports the result of every top-level
    /// navigation to `on_load` (R3-M-16: Tauri only exposes "page load finished", not
    /// whether the page is WebView2's error page).
    pub fn configure_webview2(
        window: &tauri::WebviewWindow,
        on_load: impl FnMut(String, MainLoadOutcome) + Send + 'static,
    ) {
        let _ = window.with_webview(move |webview| unsafe {
            let controller = webview.controller();
            if let Ok(core) = controller.CoreWebView2() {
                let mut on_load = on_load;
                let handler = NavigationCompletedEventHandler::create(Box::new(
                    move |sender, args| {
                        let Some(args) = args else {
                            return Ok(());
                        };
                        let mut ok = BOOL::default();
                        args.IsSuccess(&mut ok)?;
                        let mut status = COREWEBVIEW2_WEB_ERROR_STATUS::default();
                        args.WebErrorStatus(&mut status)?;
                        let http_status = args
                            .cast::<ICoreWebView2NavigationCompletedEventArgs2>()
                            .ok()
                            .and_then(|args2| {
                                let mut code = 0i32;
                                args2.HttpStatusCode(&mut code).ok().map(|_| code)
                            });
                        let url = sender
                            .and_then(|wv| {
                                let mut raw = PWSTR::null();
                                wv.Source(&mut raw).ok()?;
                                Some(take_pwstr(raw))
                            })
                            .unwrap_or_default();
                        on_load(
                            url,
                            MainLoadOutcome {
                                engine: WebEngine::WebView2,
                                is_success: ok.as_bool(),
                                web_error_status: status.0,
                                http_status,
                            },
                        );
                        Ok(())
                    },
                ));
                let mut token = 0i64;
                let _ = core.add_NavigationCompleted(&handler, &mut token);
            }
            // `"main"` is built with `disable_drag_drop_handler()` so in-page HTML5 drag & drop
            // works. `AllowExternalDrop` must stay TRUE (WebView2's default, set explicitly so
            // nobody turns it off again): despite its name, FALSE makes WebView2 refuse every
            // OLE drop, including drags that start inside the page, so dragging a session onto
            // another showed the no-drop cursor and never fired dragover/drop. It also lets
            // files dragged from Explorer reach the page, which uploads them into the terminal.
            // A drop nothing in the page handles would navigate the window (R2-M-09); that is
            // covered by the page's window-level guard (`web/src/lib/utils/strayDrop.ts`
            // blocks every file drop and links outside text fields), the `on_navigation`
            // allow-list, and the init script handing its token only to trusted origins.
            if let Ok(controller4) = controller.cast::<ICoreWebView2Controller4>() {
                let _ = controller4.SetAllowExternalDrop(true);
            }
            if let Ok(core) = controller.CoreWebView2() {
                if let Ok(settings) = core.Settings() {
                    if let Ok(settings3) = settings.cast::<ICoreWebView2Settings3>() {
                        let _ = settings3.SetAreBrowserAcceleratorKeysEnabled(false);
                    }
                }
            }
        });
    }

    /// Tells WebView2 whether the page is on screen (R3-M-27): a hidden window otherwise
    /// keeps rendering, animating and running timers at full speed, and the page never sees
    /// `document.visibilityState === "hidden"`. Becoming visible also resumes a suspended
    /// webview.
    pub fn set_webview_visible(window: &tauri::WebviewWindow, visible: bool) {
        let _ = window.with_webview(move |webview| unsafe {
            let _ = webview.controller().SetIsVisible(visible);
        });
    }

    /// Suspends the (already invisible) webview to save CPU and memory (R3-M-27). The
    /// result is recorded for the settings page: WebView2 may refuse.
    pub fn try_suspend_webview(window: &tauri::WebviewWindow) {
        let app = window.app_handle().clone();
        let _ = window.with_webview(move |webview| unsafe {
            let controller = webview.controller();
            let _ = controller.SetIsVisible(false);
            let on_done = app.clone();
            let handler = TrySuspendCompletedHandler::create(Box::new(move |hr, suspended| {
                let result = match hr {
                    Ok(()) if suspended => Ok(()),
                    Ok(()) => Err("WebView2 拒绝休眠".to_string()),
                    Err(e) => Err(e.to_string()),
                };
                crate::record_webview_suspend(&on_done, result);
                Ok(())
            }));
            let started = controller
                .CoreWebView2()
                .and_then(|core| core.cast::<ICoreWebView2_3>())
                .and_then(|core3| core3.TrySuspend(&handler));
            if let Err(e) = started {
                crate::record_webview_suspend(&app, Err(e.to_string()));
            }
        });
    }

    const RUN_KEY: &str = r"Software\Microsoft\Windows\CurrentVersion\Run";

    /// Current login command of AgentMux under the HKCU Run key (R3-M-17).
    pub fn read_autostart() -> Option<String> {
        let subkey = wide_null(RUN_KEY);
        let name = wide_null(AUTOSTART_VALUE_NAME);
        let mut buf = vec![0u16; 2048];
        let mut size = (buf.len() * 2) as u32;
        let rc = unsafe {
            RegGetValueW(
                HKEY_CURRENT_USER,
                PCWSTR(subkey.as_ptr()),
                PCWSTR(name.as_ptr()),
                RRF_RT_REG_SZ,
                None,
                Some(buf.as_mut_ptr().cast()),
                Some(&mut size),
            )
        };
        if rc != ERROR_SUCCESS {
            return None;
        }
        let len = (size as usize / 2).min(buf.len());
        let text = String::from_utf16_lossy(&buf[..len]);
        Some(text.trim_end_matches('\0').to_string())
    }

    /// Registers (`Some(command)`) or removes (`None`) the login entry (R3-M-17).
    pub fn write_autostart(command: Option<&str>) -> Result<(), String> {
        let subkey = wide_null(RUN_KEY);
        let name = wide_null(AUTOSTART_VALUE_NAME);
        unsafe {
            match command {
                Some(command) => {
                    let mut hkey = HKEY::default();
                    let rc = RegCreateKeyExW(
                        HKEY_CURRENT_USER,
                        PCWSTR(subkey.as_ptr()),
                        None,
                        None,
                        REG_OPTION_NON_VOLATILE,
                        KEY_WRITE,
                        None,
                        &mut hkey,
                        None,
                    );
                    if rc != ERROR_SUCCESS {
                        return Err(format!("打开注册表启动项失败 ({})", rc.0));
                    }
                    let value_w = wide_null(command);
                    let bytes = std::slice::from_raw_parts(
                        value_w.as_ptr() as *const u8,
                        value_w.len() * 2,
                    );
                    let rc = RegSetValueExW(
                        hkey,
                        PCWSTR(name.as_ptr()),
                        None,
                        REG_SZ,
                        Some(bytes),
                    );
                    let _ = RegCloseKey(hkey);
                    if rc != ERROR_SUCCESS {
                        return Err(format!("写入注册表启动项失败 ({})", rc.0));
                    }
                    Ok(())
                }
                None => {
                    let rc = RegDeleteKeyValueW(
                        HKEY_CURRENT_USER,
                        PCWSTR(subkey.as_ptr()),
                        PCWSTR(name.as_ptr()),
                    );
                    // ERROR_FILE_NOT_FOUND: nothing registered, which is the goal.
                    if rc == ERROR_SUCCESS || rc.0 == 2 {
                        Ok(())
                    } else {
                        Err(format!("删除注册表启动项失败 ({})", rc.0))
                    }
                }
            }
        }
    }

    pub fn flash_window(window: &tauri::WebviewWindow) {
        if let Ok(hwnd) = window.hwnd() {
            let info = FLASHWINFO {
                cbSize: std::mem::size_of::<FLASHWINFO>() as u32,
                hwnd,
                dwFlags: FLASHW_ALL | FLASHW_TIMERNOFG,
                uCount: 5,
                dwTimeout: 0,
            };
            unsafe {
                let _ = FlashWindowEx(&info);
            }
        }
    }

    fn dispatch_toast_on_worker(
        app: &AppHandle,
        spec: &ToastSpec,
        retained: &mut RetainedToasts,
    ) -> Result<ToastDispatchReport, String> {
        init_process_aumid();

        let xml = agentmux_core::build_toast_xml_with(
            spec.click.launch_arg(),
            &spec.title,
            &spec.body,
            spec.options,
        );

        let doc = XmlDocument::new().map_err(|e| format!("创建 Toast XML 文档失败: {e}"))?;
        doc.LoadXml(&HSTRING::from(xml))
            .map_err(|e| format!("解析 Toast XML 失败: {e}"))?;
        let toast = ToastNotification::CreateToastNotification(&doc)
            .map_err(|e| format!("创建 ToastNotification 对象失败: {e}"))?;
        if let Some(tag) = spec.tag.as_deref() {
            // R3-M-15: same tag + group replaces the previous toast of this session.
            let _ = toast.SetTag(&HSTRING::from(tag));
            let _ = toast.SetGroup(&HSTRING::from(TOAST_GROUP));
        }

        let app_for_click = app.clone();
        let click = spec.click.clone();
        let activated_handler = TypedEventHandler::new(move |_sender, _args| {
            match &click {
                ToastClick::Main => crate::focus_main_window(&app_for_click),
                ToastClick::Node(key) => crate::focus_main_and_select_node(&app_for_click, key),
                ToastClick::Settings => {
                    let target = app_for_click.clone();
                    tauri::async_runtime::spawn(async move {
                        let _ = crate::open_settings_window_async(target).await;
                    });
                }
            }
            Ok(())
        });
        let _ = toast.Activated(&activated_handler);

        let app_for_fail = app.clone();
        let failed_handler = TypedEventHandler::<ToastNotification, ToastFailedEventArgs>::new(
            move |_sender, args| {
                let detail = args
                    .as_ref()
                    .and_then(|a| a.ErrorCode().ok())
                    .map(|hr| {
                        format!(
                            "Windows Toast 投递失败 (HRESULT 0x{:08X})",
                            hr.0 as u32
                        )
                    })
                    .unwrap_or_else(|| "Windows Toast 投递失败 (未知 WinRT 错误)".to_string());
                crate::record_toast_async_failure(&app_for_fail, detail);
                Ok(())
            },
        );
        let _ = toast.Failed(&failed_handler);

        let notifier =
            ToastNotificationManager::CreateToastNotifierWithId(&HSTRING::from(AUMID))
                .map_err(|e| format!("CreateToastNotifierWithId({AUMID}) 失败: {e}"))?;

        let setting_label = match notifier.Setting() {
            Ok(setting) => {
                let (label, blocked_msg) = format_notification_setting(setting);
                if let Some(msg) = blocked_msg {
                    return Err(msg.to_string());
                }
                label.to_string()
            }
            Err(_) => "unknown".to_string(),
        };

        notifier
            .Show(&toast)
            .map_err(|e| format!("ToastNotifier::Show 失败: {e}"))?;

        // Retain ToastNotification handles so in-process Activated / Failed callbacks stay alive.
        retained.keep(spec.tag.as_deref(), toast);

        Ok(ToastDispatchReport {
            aumid: AUMID.to_string(),
            windows_setting: setting_label,
        })
    }

    fn toast_worker_sender() -> &'static mpsc::Sender<ToastWorkerRequest> {
        TOAST_WORKER.get_or_init(|| {
            let (tx, rx) = mpsc::channel::<ToastWorkerRequest>();
            std::thread::Builder::new()
                .name("agentmux-win-toast".to_string())
                .spawn(move || {
                    let _com = ComMtaGuard::init();
                    init_process_aumid();
                    let mut retained = RetainedToasts::default();
                    while let Ok(req) = rx.recv() {
                        match req {
                            ToastWorkerRequest::ShowToast { app, spec, reply } => {
                                let res = dispatch_toast_on_worker(&app, &spec, &mut retained);
                                let _ = reply.send(res);
                            }
                            ToastWorkerRequest::RemoveToast { tag } => {
                                remove_toast_on_worker(&tag, &mut retained);
                            }
                            ToastWorkerRequest::QuerySetting { reply } => {
                                let setting = query_notification_setting_on_worker();
                                let _ = reply.send(setting);
                            }
                        }
                    }
                })
                .expect("failed to spawn windows toast worker thread");
            tx
        })
    }

    /// Retracts a tagged toast from the Action Center (fire-and-forget).
    pub fn remove_toast(tag: String) {
        let _ = toast_worker_sender().send(ToastWorkerRequest::RemoveToast { tag });
    }

    pub fn show_toast(app: AppHandle, spec: ToastSpec) -> Result<ToastDispatchReport, String> {
        let (reply_tx, reply_rx) = mpsc::channel();
        let req = ToastWorkerRequest::ShowToast {
            app,
            spec,
            reply: reply_tx,
        };
        toast_worker_sender()
            .send(req)
            .map_err(|e| format!("发送通知到 WinRT 通知线程失败: {e}"))?;
        reply_rx
            .recv_timeout(std::time::Duration::from_secs(5))
            .map_err(|_| "等待 Windows Toast 响应超时".to_string())?
    }

    pub fn open_external_url(url: &str) -> Result<(), String> {
        let target = url.to_string();
        let (reply_tx, reply_rx) = mpsc::channel();
        std::thread::Builder::new()
            .name("agentmux-open-url".to_string())
            .spawn(move || {
                // Run ShellExecuteW on a dedicated STA thread so it never blocks the UI pump
                // or pollutes COM apartment state on shared tokio/worker threads.
                let _com = ComStaGuard::init();
                let operation = wide_null("open");
                let file = wide_null(&target);
                let result = unsafe {
                    ShellExecuteW(
                        None,
                        PCWSTR(operation.as_ptr()),
                        PCWSTR(file.as_ptr()),
                        PCWSTR::null(),
                        PCWSTR::null(),
                        SW_SHOWNORMAL,
                    )
                };
                let code = result.0 as isize;
                let res = if code <= 32 {
                    Err(format!("打开系统默认浏览器失败 (ShellExecuteW 返回 {code})"))
                } else {
                    Ok(())
                };
                let _ = reply_tx.send(res);
            })
            .map_err(|e| format!("启动浏览器打开线程失败: {e}"))?;

        match reply_rx.recv_timeout(std::time::Duration::from_secs(5)) {
            Ok(res) => res,
            Err(_) => Ok(()),
        }
    }

}

#[cfg(target_os = "linux")]
#[path = "linux.rs"]
mod imp;

#[cfg(not(any(windows, target_os = "linux")))]
mod imp {
    use super::{ToastDispatchReport, ToastSpec, AUMID};
    use tauri::AppHandle;

    pub struct SingleInstanceGuard;

    impl SingleInstanceGuard {
        pub fn start_watcher(&mut self, _on_activate: impl Fn() + Send + 'static) {}

        pub fn release(&mut self) {}
    }

    pub fn acquire_single_instance() -> Option<SingleInstanceGuard> {
        Some(SingleInstanceGuard)
    }

    pub fn init_process_aumid() {}

    pub fn query_notification_setting() -> String {
        "non_windows".to_string()
    }

    pub fn configure_webview2(
        _window: &tauri::WebviewWindow,
        _on_load: impl FnMut(String, agentmux_core::shell::MainLoadOutcome) + Send + 'static,
    ) {
    }

    pub fn set_webview_visible(_window: &tauri::WebviewWindow, _visible: bool) {}

    pub fn try_suspend_webview(_window: &tauri::WebviewWindow) {}

    pub fn flash_window(_window: &tauri::WebviewWindow) {}

    pub fn open_external_url(url: &str) -> Result<(), String> {
        #[cfg(target_os = "macos")]
        let mut cmd = std::process::Command::new("open");
        #[cfg(not(target_os = "macos"))]
        let mut cmd = std::process::Command::new("xdg-open");

        cmd.arg(url)
            .spawn()
            .map_err(|e| format!("打开浏览器失败: {e}"))?;
        Ok(())
    }

    pub fn show_toast(_app: AppHandle, _spec: ToastSpec) -> Result<ToastDispatchReport, String> {
        Err(format!(
            "当前非 Windows 平台，无法触发 Windows Toast (AUMID={AUMID})"
        ))
    }

    pub fn remove_toast(_tag: String) {}
}

pub use imp::{
    acquire_single_instance, configure_webview2, flash_window, init_process_aumid,
    open_external_url, query_notification_setting, remove_toast, set_webview_visible, show_toast,
    try_suspend_webview, SingleInstanceGuard,
};
#[cfg(any(windows, target_os = "linux"))]
pub use imp::{read_autostart, write_autostart};
#[cfg(target_os = "linux")]
pub use imp::{
    clear_attention, installed_program, relaunch_after_exit, restorable_size, system_command,
};

#[cfg(all(test, windows))]
mod tests {
    use super::*;
    use windows::Win32::Foundation::{RPC_E_CHANGED_MODE, S_OK};
    use windows::Win32::System::Com::{
        CoInitializeEx, CoUninitialize, COINIT_APARTMENTTHREADED,
    };

    #[test]
    fn query_notification_setting_preserves_caller_thread_sta_compatibility() {
        // Run on a brand-new OS thread so its COM apartment starts uninitialized,
        // matching Tauri's main UI thread before tao creates a window and calls OleInitialize.
        let handle = std::thread::Builder::new()
            .name("test-win-com-sta".to_string())
            .spawn(|| {
                init_process_aumid();
                let first = query_notification_setting();
                assert!(!first.is_empty());

                let hr = unsafe { CoInitializeEx(None, COINIT_APARTMENTTHREADED) };
                assert_ne!(
                    hr, RPC_E_CHANGED_MODE,
                    "caller thread COM apartment was polluted as MTA; OleInitialize would panic"
                );
                assert_eq!(
                    hr, S_OK,
                    "expected caller thread COM apartment to remain uninitialized prior to STA init, got {hr:?}"
                );

                // Subsequent queries from an STA UI thread must also succeed without changing mode.
                let second = query_notification_setting();
                assert!(!second.is_empty());

                unsafe {
                    CoUninitialize();
                }
            })
            .expect("failed to spawn STA regression test thread");

        handle.join().expect("STA regression test thread panicked");
    }

    #[test]
    fn single_instance_blocks_second_acquire_and_signals_primary() {
        use std::sync::mpsc;
        use std::time::{Duration, SystemTime, UNIX_EPOCH};

        let nonce = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_nanos())
            .unwrap_or(0);
        let pid = std::process::id();
        let mutex_name = format!("Local\\com.whrpc.agentmux.test.mutex.{pid}.{nonce}");
        let event_name = format!("Local\\com.whrpc.agentmux.test.event.{pid}.{nonce}");

        let mut primary = imp::acquire_single_instance_named(&mutex_name, &event_name)
            .expect("first instance must acquire single-instance mutex");

        let (tx, rx) = mpsc::channel();
        primary.start_watcher(move || {
            let _ = tx.send(());
        });

        let second = imp::acquire_single_instance_named(&mutex_name, &event_name);
        assert!(
            second.is_none(),
            "second instance must be rejected while primary holds the mutex"
        );

        rx.recv_timeout(Duration::from_secs(2))
            .expect("primary watcher must receive activation signal from second launch");

        primary.release();

        let reacquired = imp::acquire_single_instance_named(&mutex_name, &event_name);
        assert!(
            reacquired.is_some(),
            "after primary releases the mutex, a subsequent launch must acquire it cleanly"
        );
    }

    #[test]
    fn toast_xml_with_illegal_control_chars_loads_in_winrt_xml_document() {
        use windows::core::HSTRING;
        use windows::Data::Xml::Dom::XmlDocument;

        let mut dirty = String::new();
        for cp in 0x00u32..=0x1F {
            dirty.push(char::from_u32(cp).unwrap());
        }
        dirty.push_str("Title <&> \"quoted\" 'apos' 中文🚀\u{FFFE}\u{FFFF}");

        let xml = agentmux_core::build_toast_xml(&dirty, &dirty, &dirty);
        let doc = XmlDocument::new().expect("XmlDocument::new should succeed");
        doc.LoadXml(&HSTRING::from(xml))
            .expect("sanitized Toast XML must be accepted by WinRT XmlDocument::LoadXml");
    }

    #[test]
    fn toast_xml_with_duration_and_audio_loads_and_accepts_tag_and_group() {
        use windows::core::HSTRING;
        use windows::Data::Xml::Dom::XmlDocument;
        use windows::UI::Notifications::ToastNotification;

        let xml = agentmux_core::build_toast_xml_with(
            "tmux:$1:1",
            "等待确认 · <A>",
            "body",
            agentmux_core::ToastXmlOptions {
                long_duration: true,
                silent: true,
            },
        );
        let doc = XmlDocument::new().unwrap();
        doc.LoadXml(&HSTRING::from(xml)).unwrap();
        let toast = ToastNotification::CreateToastNotification(&doc).unwrap();
        let tag = agentmux_core::toast_tag_for_node("tmux:$1:1");
        toast.SetTag(&HSTRING::from(tag.as_str())).unwrap();
        toast.SetGroup(&HSTRING::from(agentmux_core::TOAST_GROUP)).unwrap();
        assert_eq!(toast.Tag().unwrap().to_string(), tag);
    }

    #[test]
    fn ensure_toast_icon_writes_atomically_without_temp_leftovers() {
        use std::time::{SystemTime, UNIX_EPOCH};

        let nonce = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_nanos())
            .unwrap_or(0);
        let base = std::env::temp_dir().join(format!(
            "agentmux-toast-icon-test-{}-{nonce}",
            std::process::id()
        ));

        let icon_path = imp::ensure_toast_icon_in_dir(&base)
            .expect("ensure_toast_icon_in_dir should create icon file");
        assert!(icon_path.exists());
        let written = std::fs::read(&icon_path).expect("icon file should be readable");
        assert!(!written.is_empty());

        // Overwrite with same-length corrupted bytes and verify atomic repair.
        let corrupted = vec![0xFFu8; written.len()];
        std::fs::write(&icon_path, &corrupted).unwrap();
        let repaired_path = imp::ensure_toast_icon_in_dir(&base)
            .expect("ensure_toast_icon_in_dir should repair same-size corrupted icon");
        assert_eq!(std::fs::read(&repaired_path).unwrap(), written);

        let entries: Vec<_> = std::fs::read_dir(icon_path.parent().unwrap())
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
            .collect();
        assert_eq!(entries, vec!["toast-icon.png".to_string()]);

        let _ = std::fs::remove_dir_all(&base);
    }
}
