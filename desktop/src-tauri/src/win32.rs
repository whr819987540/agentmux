#[cfg(windows)]
mod imp {
    use std::sync::Once;
    use tauri::AppHandle;
    use webview2_com::Microsoft::Web::WebView2::Win32::ICoreWebView2Settings3;
    use windows::core::{Interface, HSTRING};
    use windows::Data::Xml::Dom::XmlDocument;
    use windows::Foundation::TypedEventHandler;
    use windows::UI::Notifications::{ToastNotification, ToastNotificationManager};
    use windows::Win32::Foundation::ERROR_SUCCESS;
    use windows::Win32::System::Com::{CoInitializeEx, COINIT_MULTITHREADED};
    use windows::Win32::System::Registry::{
        RegCloseKey, RegCreateKeyExW, RegSetValueExW, HKEY, HKEY_CURRENT_USER, KEY_WRITE,
        REG_OPTION_NON_VOLATILE, REG_SZ,
    };
    use windows::Win32::UI::WindowsAndMessaging::{
        FlashWindowEx, FLASHWINFO, FLASHW_ALL, FLASHW_TIMERNOFG,
    };

    const AUMID: &str = "com.whrpc.agentmux";
    static AUMID_INIT: Once = Once::new();

    fn ensure_aumid_registered() {
        AUMID_INIT.call_once(|| unsafe {
            let subkey: Vec<u16> = format!("Software\\Classes\\AppUserModelId\\{AUMID}\0")
                .encode_utf16()
                .collect();
            let mut hkey = HKEY::default();
            let rc = RegCreateKeyExW(
                HKEY_CURRENT_USER,
                windows::core::PCWSTR(subkey.as_ptr()),
                None,
                None,
                REG_OPTION_NON_VOLATILE,
                KEY_WRITE,
                None,
                &mut hkey,
                None,
            );
            if rc == ERROR_SUCCESS {
                let value_name: Vec<u16> = "DisplayName\0".encode_utf16().collect();
                let display_name: Vec<u16> = "AgentMux\0".encode_utf16().collect();
                let bytes = std::slice::from_raw_parts(
                    display_name.as_ptr() as *const u8,
                    display_name.len() * 2,
                );
                let _ = RegSetValueExW(
                    hkey,
                    windows::core::PCWSTR(value_name.as_ptr()),
                    None,
                    REG_SZ,
                    Some(bytes),
                );
                let _ = RegCloseKey(hkey);
            }
        });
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

    pub fn show_toast_with_click(
        app: AppHandle,
        title: String,
        body: String,
        node_key: String,
    ) {
        ensure_aumid_registered();
        unsafe {
            let _ = CoInitializeEx(None, COINIT_MULTITHREADED);
        }

        let xml = format!(
            "<toast activationType=\"foreground\" launch=\"{}\"><visual><binding template=\"ToastGeneric\"><text>{}</text><text>{}</text></binding></visual></toast>",
            xml_escape(&node_key),
            xml_escape(&title),
            xml_escape(&body)
        );

        let Ok(doc) = XmlDocument::new() else {
            return;
        };
        if doc.LoadXml(&HSTRING::from(xml)).is_err() {
            return;
        }
        let Ok(toast) = ToastNotification::CreateToastNotification(&doc) else {
            return;
        };

        let app_for_click = app.clone();
        let node_for_click = node_key.clone();
        let handler = TypedEventHandler::new(move |_sender, _args| {
            crate::focus_main_and_select_node(&app_for_click, &node_for_click);
            Ok(())
        });
        let _ = toast.Activated(&handler);

        if let Ok(notifier) =
            ToastNotificationManager::CreateToastNotifierWithId(&HSTRING::from(AUMID))
        {
            let _ = notifier.Show(&toast);
        }
    }
}

#[cfg(not(windows))]
mod imp {
    use tauri::AppHandle;

    pub fn configure_webview2(_window: &tauri::WebviewWindow) {}

    pub fn flash_window(_window: &tauri::WebviewWindow) {}

    pub fn show_toast_with_click(
        _app: AppHandle,
        _title: String,
        _body: String,
        _node_key: String,
    ) {
    }
}

pub use imp::{configure_webview2, flash_window, show_toast_with_click};
