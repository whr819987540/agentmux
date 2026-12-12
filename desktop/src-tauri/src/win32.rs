pub const AUMID: &str = "com.whrpc.agentmux";

#[derive(Debug, Clone)]
pub struct ToastDispatchReport {
    pub aumid: String,
    pub windows_setting: String,
}

#[cfg(windows)]
mod imp {
    use super::{ToastDispatchReport, AUMID};
    use std::collections::VecDeque;
    use std::path::PathBuf;
    use std::sync::{mpsc, Once, OnceLock};
    use tauri::AppHandle;
    use webview2_com::Microsoft::Web::WebView2::Win32::ICoreWebView2Settings3;
    use windows::core::{Interface, HSTRING, PCWSTR};
    use windows::Data::Xml::Dom::XmlDocument;
    use windows::Foundation::TypedEventHandler;
    use windows::UI::Notifications::{
        NotificationSetting, ToastFailedEventArgs, ToastNotification, ToastNotificationManager,
    };
    use windows::Win32::Foundation::ERROR_SUCCESS;
    use windows::Win32::System::Com::{
        CoInitializeEx, CoUninitialize, COINIT_APARTMENTTHREADED, COINIT_DISABLE_OLE1DDE,
        COINIT_MULTITHREADED,
    };
    use windows::Win32::System::Registry::{
        RegCloseKey, RegCreateKeyExW, RegSetValueExW, HKEY, HKEY_CURRENT_USER, KEY_WRITE,
        REG_DWORD, REG_OPTION_NON_VOLATILE, REG_SZ,
    };
    use windows::Win32::UI::Shell::{SetCurrentProcessExplicitAppUserModelID, ShellExecuteW};
    use windows::Win32::UI::WindowsAndMessaging::{
        FlashWindowEx, FLASHWINFO, FLASHW_ALL, FLASHW_TIMERNOFG, SW_SHOWNORMAL,
    };

    const MAX_RETAINED_TOASTS: usize = 32;
    const TOAST_ICON_PNG: &[u8] = include_bytes!("../icons/128x128.png");

    static AUMID_INIT: Once = Once::new();
    static TOAST_WORKER: OnceLock<mpsc::Sender<ToastWorkerRequest>> = OnceLock::new();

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
            title: String,
            body: String,
            node_key: String,
            reply: mpsc::Sender<Result<ToastDispatchReport, String>>,
        },
        QuerySetting {
            reply: mpsc::Sender<String>,
        },
    }

    fn wide_null(s: &str) -> Vec<u16> {
        s.encode_utf16().chain(std::iter::once(0)).collect()
    }

    fn ensure_toast_icon_file() -> Option<PathBuf> {
        let base = std::env::var_os("LOCALAPPDATA")
            .map(PathBuf::from)
            .unwrap_or_else(std::env::temp_dir);
        let dir = base.join("agentmux");
        std::fs::create_dir_all(&dir).ok()?;
        let icon_path = dir.join("toast-icon.png");
        let needs_write = match std::fs::metadata(&icon_path) {
            Ok(meta) => meta.len() != TOAST_ICON_PNG.len() as u64,
            Err(_) => true,
        };
        if needs_write {
            std::fs::write(&icon_path, TOAST_ICON_PNG).ok()?;
        }
        Some(icon_path)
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

    pub fn configure_webview2(window: &tauri::WebviewWindow) {
        let _ = window.with_webview(|webview| unsafe {
            let controller = webview.controller();
            if let Ok(core) = controller.CoreWebView2() {
                if let Ok(settings) = core.Settings() {
                    if let Ok(settings3) = settings.cast::<ICoreWebView2Settings3>() {
                        let _ = settings3.SetAreBrowserAcceleratorKeysEnabled(false);
                    }
                }
            }
        });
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

    fn xml_escape(raw: &str) -> String {
        let mut out = String::with_capacity(raw.len());
        for ch in raw.chars() {
            match ch {
                '&' => out.push_str("&amp;"),
                '<' => out.push_str("&lt;"),
                '>' => out.push_str("&gt;"),
                '"' => out.push_str("&quot;"),
                '\'' => out.push_str("&apos;"),
                _ => out.push(ch),
            }
        }
        out
    }

    fn dispatch_toast_on_worker(
        app: &AppHandle,
        title: &str,
        body: &str,
        node_key: &str,
        active_toasts: &mut VecDeque<ToastNotification>,
    ) -> Result<ToastDispatchReport, String> {
        init_process_aumid();

        let launch_arg = if node_key.is_empty() {
            "agentmux:test"
        } else {
            node_key
        };
        let xml = format!(
            "<toast activationType=\"foreground\" launch=\"{}\"><visual><binding template=\"ToastGeneric\"><text>{}</text><text>{}</text></binding></visual></toast>",
            xml_escape(launch_arg),
            xml_escape(title),
            xml_escape(body)
        );

        let doc = XmlDocument::new().map_err(|e| format!("创建 Toast XML 文档失败: {e}"))?;
        doc.LoadXml(&HSTRING::from(xml))
            .map_err(|e| format!("解析 Toast XML 失败: {e}"))?;
        let toast = ToastNotification::CreateToastNotification(&doc)
            .map_err(|e| format!("创建 ToastNotification 对象失败: {e}"))?;

        let app_for_click = app.clone();
        let node_for_click = node_key.to_string();
        let activated_handler = TypedEventHandler::new(move |_sender, _args| {
            if node_for_click.is_empty() {
                crate::focus_main_window(&app_for_click);
            } else {
                crate::focus_main_and_select_node(&app_for_click, &node_for_click);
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
        active_toasts.push_back(toast);
        while active_toasts.len() > MAX_RETAINED_TOASTS {
            active_toasts.pop_front();
        }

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
                    let mut active_toasts: VecDeque<ToastNotification> = VecDeque::new();
                    while let Ok(req) = rx.recv() {
                        match req {
                            ToastWorkerRequest::ShowToast {
                                app,
                                title,
                                body,
                                node_key,
                                reply,
                            } => {
                                let res = dispatch_toast_on_worker(
                                    &app,
                                    &title,
                                    &body,
                                    &node_key,
                                    &mut active_toasts,
                                );
                                let _ = reply.send(res);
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

    pub fn show_toast_with_click(
        app: AppHandle,
        title: String,
        body: String,
        node_key: String,
    ) -> Result<ToastDispatchReport, String> {
        let (reply_tx, reply_rx) = mpsc::channel();
        let req = ToastWorkerRequest::ShowToast {
            app,
            title,
            body,
            node_key,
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

#[cfg(not(windows))]
mod imp {
    use super::{ToastDispatchReport, AUMID};
    use tauri::AppHandle;

    pub fn init_process_aumid() {}

    pub fn query_notification_setting() -> String {
        "non_windows".to_string()
    }

    pub fn configure_webview2(_window: &tauri::WebviewWindow) {}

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

    pub fn show_toast_with_click(
        _app: AppHandle,
        _title: String,
        _body: String,
        _node_key: String,
    ) -> Result<ToastDispatchReport, String> {
        Err(format!(
            "当前非 Windows 平台，无法触发 Windows Toast (AUMID={AUMID})"
        ))
    }
}

pub use imp::{
    configure_webview2, flash_window, init_process_aumid, open_external_url,
    query_notification_setting, show_toast_with_click,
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
}
