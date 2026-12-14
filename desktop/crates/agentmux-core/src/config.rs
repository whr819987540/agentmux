use serde::{Deserialize, Serialize};
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use thiserror::Error;
use url::Url;

static ATOMIC_TMP_COUNTER: AtomicU64 = AtomicU64::new(0);

pub const DEFAULT_REMOTE_URL: &str = "https://av.whrpc/term/";
const MAX_EXTERNAL_URL_BYTES: usize = 4096;

/// Origins (ASCII serialization, identical to JS `location.origin`) that are statically
/// trusted for the `"main"` window. Must stay in sync with the `remote.urls` patterns of
/// `desktop/src-tauri/capabilities/remote-main.json` (each pattern is `<origin>/*`).
pub const STATIC_TRUSTED_ORIGINS: &[&str] = &[
    "https://av.whrpc",
    "http://127.0.0.1:22180",
    "http://localhost:22180",
];

#[derive(Debug, Error)]
pub enum ConfigError {
    #[error("could not determine user config directory")]
    NoConfigDir,
    #[error("invalid remote_url: {0}")]
    InvalidUrl(String),
    #[error("I/O error: {0}")]
    Io(#[from] std::io::Error),
    #[error("TOML parse error: {0}")]
    TomlDe(#[from] toml::de::Error),
    #[error("TOML serialize error: {0}")]
    TomlSer(#[from] toml::ser::Error),
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(default)]
pub struct DesktopConfig {
    pub remote_url: String,
    pub auth_token: String,
    pub ca_cert_path: Option<String>,
    pub notify_on_waiting: bool,
    pub notify_on_done: bool,
    pub flash_taskbar: bool,
    pub close_to_tray: bool,
    pub auto_check_updates: bool,
    pub skipped_update_version: Option<String>,
}

impl Default for DesktopConfig {
    fn default() -> Self {
        Self {
            remote_url: DEFAULT_REMOTE_URL.to_string(),
            auth_token: String::new(),
            ca_cert_path: None,
            notify_on_waiting: true,
            notify_on_done: true,
            flash_taskbar: true,
            close_to_tray: true,
            auto_check_updates: true,
            skipped_update_version: None,
        }
    }
}

impl DesktopConfig {
    pub fn normalized(mut self) -> Result<Self, ConfigError> {
        self.remote_url = normalize_remote_url(&self.remote_url)?;
        self.auth_token = self.auth_token.trim().to_string();
        self.ca_cert_path = self
            .ca_cert_path
            .map(|p| p.trim().to_string())
            .filter(|p| !p.is_empty());
        self.skipped_update_version = self
            .skipped_update_version
            .map(|v| crate::update::normalize_tag(&v))
            .filter(|v| !v.is_empty());
        Ok(self)
    }

    pub fn webview_url(&self) -> Result<Url, ConfigError> {
        webview_url(&self.remote_url)
    }

    pub fn webview_url_with_focus(&self, focus_node_key: Option<&str>) -> Result<Url, ConfigError> {
        webview_url_with_focus(&self.remote_url, focus_node_key)
    }

    /// The SSE endpoint. The token travels in the `Authorization` header, never in the URL.
    pub fn sse_events_url(&self) -> Result<Url, ConfigError> {
        sse_events_url(&self.remote_url)
    }

    pub fn allowed_origin(&self) -> Result<String, ConfigError> {
        allowed_remote_origin(&self.remote_url)
    }

    /// Origin of `remote_url` in `location.origin` form (`scheme://host[:port]`).
    pub fn remote_origin(&self) -> Result<String, ConfigError> {
        remote_origin(&self.remote_url)
    }

    /// Origins the `"main"` window may navigate to: the configured remote origin first,
    /// followed by [`STATIC_TRUSTED_ORIGINS`].
    pub fn trusted_main_origins(&self) -> Result<Vec<String>, ConfigError> {
        trusted_main_origins(&self.remote_url)
    }

    /// Returns `true` when fields baked into the `"main"` webview at build time
    /// (URL, navigation allow-list and injected token) differ, i.e. the window must be rebuilt.
    pub fn main_window_changed(&self, other: &DesktopConfig) -> bool {
        self.remote_url != other.remote_url || self.auth_token != other.auth_token
    }

    /// Returns `true` when fields the SSE connection depends on differ, i.e. the
    /// subscription must be torn down and re-established. Notification toggles and
    /// updater preferences are read live and never require a reconnect.
    pub fn sse_connection_changed(&self, other: &DesktopConfig) -> bool {
        self.remote_url != other.remote_url
            || self.auth_token != other.auth_token
            || self.ca_cert_path != other.ca_cert_path
    }

    /// Merges user-editable settings from `incoming` onto `self` while preserving
    /// backend-managed internal fields (`skipped_update_version`) that the settings
    /// form does not directly edit.
    pub fn merge_user_settings(&self, incoming: DesktopConfig) -> Result<Self, ConfigError> {
        let mut merged = incoming.normalized()?;
        merged.skipped_update_version = self.skipped_update_version.clone();
        Ok(merged)
    }
}

pub fn config_file_path() -> Result<PathBuf, ConfigError> {
    let dir = dirs::config_dir().ok_or(ConfigError::NoConfigDir)?;
    Ok(dir.join("agentmux").join("desktop.toml"))
}

pub fn load() -> Result<DesktopConfig, ConfigError> {
    let path = config_file_path()?;
    load_from_path(&path)
}

pub fn save(cfg: &DesktopConfig) -> Result<(), ConfigError> {
    let path = config_file_path()?;
    save_to_path(&path, cfg)
}

pub fn load_from_path(path: &Path) -> Result<DesktopConfig, ConfigError> {
    if !path.exists() {
        return Ok(DesktopConfig::default());
    }
    let raw = fs::read_to_string(path)?;
    let parsed: DesktopConfig = toml::from_str(&raw)?;
    parsed.normalized()
}

/// Returns `true` when `err` represents a transient Windows file-sharing or lock
/// contention error during atomic rename (e.g. antivirus or Shell Notification Host
/// briefly holding the destination file open).
///
/// Win32 codes: `5` (`ERROR_ACCESS_DENIED`), `32` (`ERROR_SHARING_VIOLATION`),
/// `33` (`ERROR_LOCK_VIOLATION`).
pub(crate) fn is_transient_windows_rename_error(err: &std::io::Error) -> bool {
    err.kind() == std::io::ErrorKind::PermissionDenied
        || matches!(err.raw_os_error(), Some(5 | 32 | 33))
}

/// Atomically writes `data` to `path` by creating a unique temporary file in the
/// same directory, flushing and syncing it to disk, and renaming it into place.
///
/// When `restrict_permissions` is `true`, the temporary file is created with mode
/// `0600` on Unix so sensitive contents (such as auth tokens) are never exposed
/// with broader permissions even transiently.
pub fn atomic_write_file(
    path: &Path,
    data: &[u8],
    #[cfg_attr(not(unix), allow(unused_variables))] restrict_permissions: bool,
) -> std::io::Result<()> {
    let parent = match path.parent() {
        Some(p) if !p.as_os_str().is_empty() => p,
        _ => Path::new("."),
    };
    fs::create_dir_all(parent)?;

    let file_name = path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("agentmux");
    let pid = std::process::id();

    let (tmp_path, mut file) = {
        let mut created = None;
        for _ in 0..64 {
            let seq = ATOMIC_TMP_COUNTER.fetch_add(1, Ordering::Relaxed);
            let candidate = parent.join(format!(".{file_name}.tmp.{pid}.{seq}"));
            let mut opts = OpenOptions::new();
            opts.write(true).create_new(true);
            #[cfg(unix)]
            if restrict_permissions {
                use std::os::unix::fs::OpenOptionsExt;
                opts.mode(0o600);
            }
            match opts.open(&candidate) {
                Ok(f) => {
                    created = Some((candidate, f));
                    break;
                }
                Err(err) if err.kind() == std::io::ErrorKind::AlreadyExists => continue,
                Err(err) => return Err(err),
            }
        }
        created.ok_or_else(|| {
            std::io::Error::new(
                std::io::ErrorKind::AlreadyExists,
                "failed to allocate unique temporary file for atomic write",
            )
        })?
    };

    let write_res = (|| -> std::io::Result<()> {
        file.write_all(data)?;
        file.sync_all()?;
        Ok(())
    })();

    // Ensure the handle is closed before renaming (required on Windows).
    drop(file);

    if let Err(err) = write_res {
        let _ = fs::remove_file(&tmp_path);
        return Err(err);
    }

    #[cfg(unix)]
    if restrict_permissions {
        use std::os::unix::fs::PermissionsExt;
        if let Err(err) = fs::set_permissions(&tmp_path, fs::Permissions::from_mode(0o600)) {
            let _ = fs::remove_file(&tmp_path);
            return Err(err);
        }
    }

    let rename_res = {
        let mut last_err = None;
        let max_attempts = if cfg!(windows) { 6 } else { 1 };
        for attempt in 0..max_attempts {
            match fs::rename(&tmp_path, path) {
                Ok(()) => {
                    last_err = None;
                    break;
                }
                Err(err)
                    if cfg!(windows)
                        && is_transient_windows_rename_error(&err)
                        && attempt + 1 < max_attempts =>
                {
                    last_err = Some(err);
                    let backoff_ms = 15u64 * (attempt as u64 + 1);
                    std::thread::sleep(std::time::Duration::from_millis(backoff_ms));
                }
                Err(err) => {
                    last_err = Some(err);
                    break;
                }
            }
        }
        match last_err {
            None => Ok(()),
            Some(err) => Err(err),
        }
    };

    if let Err(err) = rename_res {
        let _ = fs::remove_file(&tmp_path);
        return Err(err);
    }

    Ok(())
}

pub fn save_to_path(path: &Path, cfg: &DesktopConfig) -> Result<(), ConfigError> {
    let normalized = cfg.clone().normalized()?;
    let serialized = toml::to_string_pretty(&normalized)?;
    atomic_write_file(path, serialized.as_bytes(), true)?;
    Ok(())
}

/// Normalize `remote_url` so it is a valid http/https URL ending with `/`,
/// stripping any stray query/fragment and never doubling path segments like `/term`.
pub fn normalize_remote_url(raw: &str) -> Result<String, ConfigError> {
    let trimmed = raw.trim();
    let candidate = if trimmed.is_empty() {
        DEFAULT_REMOTE_URL
    } else {
        trimmed
    };

    let mut url =
        Url::parse(candidate).map_err(|e| ConfigError::InvalidUrl(format!("{candidate}: {e}")))?;

    match url.scheme() {
        "http" | "https" => {}
        other => {
            return Err(ConfigError::InvalidUrl(format!(
                "unsupported scheme '{other}'"
            )));
        }
    }

    if url.host_str().is_none() {
        return Err(ConfigError::InvalidUrl("missing host".to_string()));
    }

    url.set_query(None);
    url.set_fragment(None);

    let mut path = url.path().to_string();
    if path.is_empty() {
        path = "/".to_string();
    } else if !path.ends_with('/') {
        path.push('/');
    }
    url.set_path(&path);

    Ok(url.into())
}

pub fn webview_url(remote_url: &str) -> Result<Url, ConfigError> {
    let norm = normalize_remote_url(remote_url)?;
    Url::parse(&norm).map_err(|e| ConfigError::InvalidUrl(e.to_string()))
}

/// Percent-encodes a UTF-8 string using JavaScript `encodeURIComponent` semantics
/// so the Web frontend's `decodeURIComponent(hash.slice('focus='.length))` decodes
/// spaces (`%20`), colons (`%3A`), non-ASCII characters, and `#`/`&` identically.
fn percent_encode_uri_component(raw: &str) -> String {
    const HEX: &[u8; 16] = b"0123456789ABCDEF";
    let mut out = String::with_capacity(raw.len());
    for &b in raw.as_bytes() {
        let unreserved = b.is_ascii_alphanumeric()
            || matches!(b, b'-' | b'_' | b'.' | b'!' | b'~' | b'*' | b'\'' | b'(' | b')');
        if unreserved {
            out.push(b as char);
        } else {
            out.push('%');
            out.push(HEX[(b >> 4) as usize] as char);
            out.push(HEX[(b & 0x0F) as usize] as char);
        }
    }
    out
}

pub fn webview_url_with_focus(
    remote_url: &str,
    focus_node_key: Option<&str>,
) -> Result<Url, ConfigError> {
    let mut url = webview_url(remote_url)?;
    if let Some(key) = focus_node_key.map(str::trim).filter(|k| !k.is_empty()) {
        let frag = format!("focus={}", percent_encode_uri_component(key));
        url.set_fragment(Some(&frag));
    }
    Ok(url)
}

pub fn sse_events_url(remote_url: &str) -> Result<Url, ConfigError> {
    webview_url(remote_url)?
        .join("api/events")
        .map_err(|e| ConfigError::InvalidUrl(e.to_string()))
}

pub fn allowed_remote_origin(remote_url: &str) -> Result<String, ConfigError> {
    let url = webview_url(remote_url)?;
    let host = url
        .host_str()
        .ok_or_else(|| ConfigError::InvalidUrl("missing host".to_string()))?;
    match url.port() {
        Some(port) => Ok(format!("{}://{}:{port}/*", url.scheme(), host)),
        None => Ok(format!("{}://{}/*", url.scheme(), host)),
    }
}

/// Returns the ASCII origin (`scheme://host[:port]`, default port omitted — the same string
/// JS exposes as `location.origin`) for URLs with a tuple origin. `blob:` URLs resolve to the
/// origin of their inner URL; `data:`, `about:`, `file:` etc. have opaque origins and yield `None`.
fn tuple_origin(url: &Url) -> Option<String> {
    let origin = url.origin();
    origin.is_tuple().then(|| origin.ascii_serialization())
}

/// Origin of the configured remote URL in `location.origin` form.
pub fn remote_origin(remote_url: &str) -> Result<String, ConfigError> {
    let url = webview_url(remote_url)?;
    tuple_origin(&url)
        .ok_or_else(|| ConfigError::InvalidUrl("remote_url has no origin".to_string()))
}

/// Configured remote origin first, then the statically trusted origins (deduplicated).
pub fn trusted_main_origins(remote_url: &str) -> Result<Vec<String>, ConfigError> {
    let mut origins = vec![remote_origin(remote_url)?];
    for raw in STATIC_TRUSTED_ORIGINS {
        let origin = Url::parse(raw)
            .ok()
            .as_ref()
            .and_then(tuple_origin)
            .unwrap_or_else(|| (*raw).to_string());
        if !origins.contains(&origin) {
            origins.push(origin);
        }
    }
    Ok(origins)
}

/// What the `"main"` window should do with a top-level navigation request.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum MainNavigationDecision {
    /// Target is on a trusted origin: let the webview navigate.
    Allow,
    /// Untrusted but valid `http(s)` link: cancel in-webview navigation and open it in the
    /// OS default browser instead (same behaviour as `window.open`/`target=_blank`).
    OpenExternally(String),
    /// Anything else (`file:`, `data:`, `javascript:`, malformed, ...): cancel silently.
    Deny,
}

/// Decides whether the `"main"` window may navigate to `url`. Only origins in
/// `trusted_origins` (see [`trusted_main_origins`]) are loaded inside the webview, so an
/// external page (e.g. a link dragged into the window) can never receive the desktop
/// bridge capabilities or the auth token hand-over.
pub fn decide_main_navigation(url: &Url, trusted_origins: &[String]) -> MainNavigationDecision {
    if let Some(origin) = tuple_origin(url) {
        if trusted_origins.iter().any(|trusted| trusted == &origin) {
            return MainNavigationDecision::Allow;
        }
    }
    match normalize_external_http_url(url.as_str()) {
        Ok(validated) => MainNavigationDecision::OpenExternally(validated),
        Err(_) => MainNavigationDecision::Deny,
    }
}

/// Validates and normalizes an external `http://` or `https://` URL before handing it
/// off to the OS default browser. Rejects non-HTTP(S) schemes, missing hosts, embedded
/// credentials, control characters, and excessively long strings.
pub fn normalize_external_http_url(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return Err("外部链接不能为空".to_string());
    }
    if trimmed.len() > MAX_EXTERNAL_URL_BYTES {
        return Err("外部链接过长".to_string());
    }
    if trimmed.chars().any(char::is_control) {
        return Err("外部链接包含非法控制字符".to_string());
    }

    let parsed = Url::parse(trimmed).map_err(|e| format!("无效的外部链接: {e}"))?;
    if !matches!(parsed.scheme(), "http" | "https") {
        return Err(format!(
            "仅允许打开 http/https 链接（不支持 {}）",
            parsed.scheme()
        ));
    }
    if parsed.host_str().map(str::is_empty).unwrap_or(true) {
        return Err("外部链接缺少主机名".to_string());
    }
    if !parsed.username().is_empty() || parsed.password().is_some() {
        return Err("不允许打开包含认证凭据的外部链接".to_string());
    }

    Ok(parsed.into())
}

/// Builds the Tauri WebView initialization script injected into the remote cockpit page.
///
/// - Hands the auth token over to the web UI (R2-M-02) when `token` is non-empty **and** the
///   page's `location.origin` equals `token_origin` (the configured remote origin, see
///   [`DesktopConfig::remote_origin`]). The script runs on every main-frame document, so
///   without this check any page the window ends up on would receive the token. The token is
///   only reachable through a one-shot `window.__agentmuxTakeDesktopToken()`, which the web UI
///   calls once at startup to exchange it for an HttpOnly session cookie: the function forgets
///   the token and removes itself on the first call. The token is never written to
///   `localStorage` (builds up to v0.5.3 did, and the web UI still migrates such leftovers).
/// - Defines `window.__agentmuxFocusNode` dispatching `#focus=...` and `agentmux://focus-node`.
/// - Prevents browser default actions on `Ctrl+W`, `Ctrl+T`, `Ctrl+N`, `Ctrl+Tab`, and `Ctrl+P`
///   without interfering with `Alt+N`, `Ctrl+Shift+U`, or web app shortcut listeners.
pub fn build_init_script(token: &str, token_origin: &str) -> String {
    let token_json = serde_json::to_string(token).unwrap_or_else(|_| "\"\"".to_string());
    let origin_json = serde_json::to_string(token_origin).unwrap_or_else(|_| "\"\"".to_string());
    format!(
        r#"(function() {{
  try {{
    var tok = {token_json};
    var tokOrigin = {origin_json};
    if (tok && tok.length > 0 && tokOrigin && window.location.origin === tokOrigin) {{
      Object.defineProperty(window, '__agentmuxTakeDesktopToken', {{
        configurable: true,
        enumerable: false,
        writable: false,
        value: function() {{
          var t = tok;
          tok = '';
          try {{ delete window.__agentmuxTakeDesktopToken; }} catch (_) {{}}
          return t;
        }}
      }});
    }} else {{
      tok = '';
    }}
  }} catch (_) {{}}

  window.__agentmuxFocusNode = function(nodeKey) {{
    try {{
      if (typeof nodeKey === 'string' && nodeKey.length > 0) {{
        window.location.hash = 'focus=' + encodeURIComponent(nodeKey);
        window.dispatchEvent(new CustomEvent('agentmux://focus-node', {{
          detail: {{ node_key: nodeKey }}
        }}));
      }}
    }} catch (_) {{}}
  }};

  window.addEventListener('keydown', function(e) {{
    if (!e) return;
    var key = (e.key || '').toLowerCase();
    var ctrl = e.ctrlKey && !e.metaKey;
    if (ctrl && !e.altKey && (key === 'w' || key === 't' || key === 'n' || key === 'tab')) {{
      e.preventDefault();
      return;
    }}
    if (ctrl && !e.altKey && !e.shiftKey && key === 'p') {{
      e.preventDefault();
      return;
    }}
  }}, {{ capture: true }});
}})();"#
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use tempfile::tempdir;

    #[test]
    fn normalize_url_appends_trailing_slash_without_doubling_term() {
        assert_eq!(
            normalize_remote_url("https://av.whrpc/term").unwrap(),
            "https://av.whrpc/term/"
        );
        assert_eq!(
            normalize_remote_url("https://av.whrpc/term/").unwrap(),
            "https://av.whrpc/term/"
        );
        assert_eq!(
            normalize_remote_url("  http://127.0.0.1:22180  ").unwrap(),
            "http://127.0.0.1:22180/"
        );
        assert_eq!(
            normalize_remote_url("https://av.whrpc/term?token=abc#frag").unwrap(),
            "https://av.whrpc/term/"
        );
        assert_eq!(
            normalize_remote_url("https://av.whrpc/term/subpath?foo=1&bar=2#sec").unwrap(),
            "https://av.whrpc/term/subpath/"
        );
        assert_eq!(
            normalize_remote_url("").unwrap(),
            "https://av.whrpc/term/"
        );
    }

    #[test]
    fn normalize_url_rejects_invalid_schemes() {
        assert!(normalize_remote_url("ftp://av.whrpc/term").is_err());
        assert!(normalize_remote_url("not-a-url").is_err());
        assert!(normalize_remote_url("javascript:alert(1)").is_err());
    }

    #[test]
    fn sse_events_url_builds_clean_path_without_token() {
        let url = sse_events_url("https://av.whrpc/term").unwrap();
        assert_eq!(url.as_str(), "https://av.whrpc/term/api/events");

        let root_url = sse_events_url("http://127.0.0.1:22180/?token=abc").unwrap();
        assert_eq!(root_url.as_str(), "http://127.0.0.1:22180/api/events");

        let cfg = DesktopConfig {
            remote_url: "https://agentmux.whrpc/".to_string(),
            auth_token: "tok-123".to_string(),
            ..DesktopConfig::default()
        };
        let from_cfg = cfg.sse_events_url().unwrap();
        assert_eq!(from_cfg.as_str(), "https://agentmux.whrpc/api/events");
        assert!(!from_cfg.as_str().contains("tok-123"));
    }

    #[test]
    fn allowed_origin_formats_wildcard_pattern() {
        assert_eq!(
            allowed_remote_origin("https://av.whrpc/term/").unwrap(),
            "https://av.whrpc/*"
        );
        assert_eq!(
            allowed_remote_origin("http://127.0.0.1:22180").unwrap(),
            "http://127.0.0.1:22180/*"
        );
    }

    #[test]
    fn config_roundtrip_persists_and_normalizes() {
        let dir = tempdir().unwrap();
        let path = dir.path().join("agentmux").join("desktop.toml");

        // Missing file yields defaults.
        let initial = load_from_path(&path).unwrap();
        assert_eq!(initial, DesktopConfig::default());

        let cfg = DesktopConfig {
            remote_url: "https://av.whrpc/term".to_string(),
            auth_token: "  secret-token  ".to_string(),
            ca_cert_path: Some("  /etc/ssl/lan.crt  ".to_string()),
            notify_on_waiting: true,
            notify_on_done: false,
            flash_taskbar: true,
            close_to_tray: false,
            auto_check_updates: false,
            skipped_update_version: Some("  0.1.3 ".to_string()),
        };
        save_to_path(&path, &cfg).unwrap();

        let loaded = load_from_path(&path).unwrap();
        assert_eq!(loaded.remote_url, "https://av.whrpc/term/");
        assert_eq!(loaded.auth_token, "secret-token");
        assert_eq!(loaded.ca_cert_path.as_deref(), Some("/etc/ssl/lan.crt"));
        assert!(!loaded.notify_on_done);
        assert!(!loaded.close_to_tray);
        assert!(!loaded.auto_check_updates);
        assert_eq!(loaded.skipped_update_version.as_deref(), Some("v0.1.3"));
    }

    #[test]
    fn legacy_config_without_update_fields_defaults_auto_check_true() {
        let dir = tempdir().unwrap();
        let path = dir.path().join("desktop.toml");
        fs::write(
            &path,
            r#"
remote_url = "https://av.whrpc/term/"
auth_token = "tok"
notify_on_waiting = true
notify_on_done = true
flash_taskbar = true
close_to_tray = true
"#,
        )
        .unwrap();

        let loaded = load_from_path(&path).unwrap();
        assert!(loaded.auto_check_updates);
        assert_eq!(loaded.skipped_update_version, None);
    }

    #[test]
    fn normalize_external_http_url_accepts_valid_http_and_https_links() {
        assert_eq!(
            normalize_external_http_url(
                "  https://av.whrpc/sessions/antigravity-cli/cf1d4e9e-5d73-490a-afb3-5caa8f54edba  "
            )
            .unwrap(),
            "https://av.whrpc/sessions/antigravity-cli/cf1d4e9e-5d73-490a-afb3-5caa8f54edba"
        );
        assert_eq!(
            normalize_external_http_url("https://av.whrpc/sessions/antigravity-cli%3Aabc-123")
                .unwrap(),
            "https://av.whrpc/sessions/antigravity-cli%3Aabc-123"
        );
        assert_eq!(
            normalize_external_http_url("http://127.0.0.1:22000/sessions/abc?msg=3#top").unwrap(),
            "http://127.0.0.1:22000/sessions/abc?msg=3#top"
        );
    }

    #[test]
    fn normalize_external_http_url_rejects_unsafe_or_malformed_inputs() {
        for bad in [
            "",
            "   ",
            "javascript:alert(1)",
            "file:///C:/Windows/System32/calc.exe",
            "ms-msdt:/id",
            "ftp://av.whrpc/sessions/1",
            "C:\\Windows\\System32\\calc.exe",
            "\\\\server\\share\\file.exe",
            "https://user:pass@av.whrpc/sessions/1",
            "https://user@av.whrpc/sessions/1",
            "https://av.whrpc/sessions/1\r\nInjected",
            "https://av.whrpc/sessions/1\0",
            "http://",
            "http://:8080/path",
            "not-a-url",
        ] {
            assert!(
                normalize_external_http_url(bad).is_err(),
                "expected external URL validator to reject {bad:?}"
            );
        }

        let too_long = format!("https://av.whrpc/sessions/{}", "a".repeat(5000));
        assert!(normalize_external_http_url(&too_long).is_err());
    }

    #[test]
    fn init_script_intercepts_browser_shortcuts_without_blocking_jump_shortcuts() {
        let script = build_init_script("tok-\"abc\"", "https://av.whrpc");
        assert!(script.contains("tok-\\\"abc\\\""));
        assert!(script.contains("new CustomEvent('agentmux://focus-node'"));
        assert!(script.contains("key === 'w' || key === 't' || key === 'n' || key === 'tab'"));
        assert!(script.contains("ctrl && !e.altKey && !e.shiftKey && key === 'p'"));
        assert!(script.contains("e.preventDefault()"));
        assert!(!script.contains("key === 'u'"));
        assert!(!script.contains("e.altKey && !ctrl"));
    }

    #[test]
    fn init_script_hands_token_over_once_and_only_for_configured_origin() {
        let script = build_init_script("tok-1", "https://lan.example:8443");
        let guard = "if (tok && tok.length > 0 && tokOrigin && window.location.origin === tokOrigin) {\n      Object.defineProperty(window, '__agentmuxTakeDesktopToken', {";
        assert!(
            script.contains(guard),
            "token hand-over must be guarded by an exact location.origin check:\n{script}"
        );
        assert!(script.contains("var tokOrigin = \"https://lan.example:8443\";"));
        assert_eq!(
            script.matches("__agentmuxTakeDesktopToken").count(),
            2,
            "the hook is defined once (guarded) and deletes itself, nothing else exposes it"
        );

        // R2-M-02: the token never goes to storage page script could read later, and the
        // one-shot getter forgets it and removes itself on first use.
        assert!(!script.contains("localStorage"));
        assert!(!script.contains("sessionStorage"));
        assert!(!script.contains("document.cookie"));
        assert!(script.contains("var t = tok;\n          tok = '';"));
        assert!(script.contains("delete window.__agentmuxTakeDesktopToken;"));
        assert!(script.contains("enumerable: false"));
        assert!(script.contains("writable: false"));
        // Other origins drop the token right away.
        assert!(script.contains("} else {\n      tok = '';\n    }"));

        // Origin is JSON-escaped, so a hostile value cannot break out of the string literal.
        let hostile = build_init_script("tok", "\";alert(1);//");
        assert!(hostile.contains("var tokOrigin = \"\\\";alert(1);//\";"));

        // Empty origin disables the hand-over entirely (`tokOrigin` is falsy).
        let none = build_init_script("tok", "");
        assert!(none.contains("var tokOrigin = \"\";"));
    }

    #[test]
    fn remote_origin_matches_js_location_origin_serialization() {
        assert_eq!(
            remote_origin("https://av.whrpc/term/").unwrap(),
            "https://av.whrpc"
        );
        assert_eq!(
            remote_origin("HTTPS://AV.whrpc:443/term").unwrap(),
            "https://av.whrpc"
        );
        assert_eq!(
            remote_origin("http://127.0.0.1:22180").unwrap(),
            "http://127.0.0.1:22180"
        );
        assert_eq!(
            remote_origin("https://lan.example.local:8443/term/").unwrap(),
            "https://lan.example.local:8443"
        );
        assert_eq!(
            remote_origin("http://[::1]:22180/").unwrap(),
            "http://[::1]:22180"
        );
        assert!(remote_origin("ftp://av.whrpc/").is_err());
    }

    #[test]
    fn trusted_main_origins_put_configured_origin_first_without_duplicates() {
        assert_eq!(
            trusted_main_origins("https://av.whrpc/term/").unwrap(),
            vec![
                "https://av.whrpc".to_string(),
                "http://127.0.0.1:22180".to_string(),
                "http://localhost:22180".to_string(),
            ]
        );
        assert_eq!(
            trusted_main_origins("https://lan.example:8443/term/").unwrap(),
            vec![
                "https://lan.example:8443".to_string(),
                "https://av.whrpc".to_string(),
                "http://127.0.0.1:22180".to_string(),
                "http://localhost:22180".to_string(),
            ]
        );
        for raw in STATIC_TRUSTED_ORIGINS {
            assert_eq!(
                remote_origin(raw).unwrap(),
                *raw,
                "STATIC_TRUSTED_ORIGINS entries must already be in canonical origin form"
            );
        }
    }

    #[test]
    fn main_navigation_allows_only_trusted_origins_and_externalizes_other_http_links() {
        let trusted = trusted_main_origins("https://lan.example:8443/term/").unwrap();
        let decide = |raw: &str| decide_main_navigation(&Url::parse(raw).unwrap(), &trusted);

        for allowed in [
            "https://lan.example:8443/term/",
            "https://lan.example:8443/term/?token=abc#focus=x",
            "https://LAN.example:8443/other",
            "https://av.whrpc/term/",
            "http://127.0.0.1:22180/",
            "http://localhost:22180/term/",
            "blob:https://lan.example:8443/1c0a-uuid",
        ] {
            assert_eq!(decide(allowed), MainNavigationDecision::Allow, "{allowed}");
        }

        // Same host but different scheme/port is a different origin.
        for external in [
            "https://evil.example.com/phish",
            "http://lan.example:8443/term/",
            "https://lan.example/term/",
            "https://av.whrpc.evil.example/",
            "http://127.0.0.1:22181/",
        ] {
            assert_eq!(
                decide(external),
                MainNavigationDecision::OpenExternally(external.to_string()),
                "{external}"
            );
        }

        for denied in [
            "file:///C:/Windows/System32/calc.exe",
            "data:text/html,<script>alert(1)</script>",
            "javascript:alert(1)",
            "about:blank",
            "blob:https://evil.example.com/1c0a-uuid",
            "https://user:pass@evil.example.com/",
            "ms-settings:notifications",
        ] {
            assert_eq!(decide(denied), MainNavigationDecision::Deny, "{denied}");
        }
    }

    #[test]
    fn main_window_and_sse_change_detection_only_tracks_relevant_fields() {
        let base = DesktopConfig {
            auth_token: "tok".to_string(),
            ..Default::default()
        };

        let toggles_only = DesktopConfig {
            notify_on_waiting: !base.notify_on_waiting,
            notify_on_done: !base.notify_on_done,
            flash_taskbar: !base.flash_taskbar,
            close_to_tray: !base.close_to_tray,
            auto_check_updates: !base.auto_check_updates,
            skipped_update_version: Some("v9.9.9".to_string()),
            ..base.clone()
        };
        assert!(!base.sse_connection_changed(&toggles_only));
        assert!(!base.main_window_changed(&toggles_only));

        let url = DesktopConfig {
            remote_url: "http://127.0.0.1:22180/".to_string(),
            ..base.clone()
        };
        assert!(base.sse_connection_changed(&url));
        assert!(base.main_window_changed(&url));

        let token = DesktopConfig {
            auth_token: "tok-2".to_string(),
            ..base.clone()
        };
        assert!(base.sse_connection_changed(&token));
        assert!(base.main_window_changed(&token));

        let ca = DesktopConfig {
            ca_cert_path: Some("C:/certs/lan.pem".to_string()),
            ..base.clone()
        };
        assert!(base.sse_connection_changed(&ca));
        assert!(
            !base.main_window_changed(&ca),
            "CA path is only used by the SSE client; WebView2 uses the Windows trust store"
        );
    }

    #[test]
    fn save_to_path_writes_atomically_without_leaking_temp_files() {
        let dir = tempdir().unwrap();
        let parent = dir.path().join("nested");
        let path = parent.join("desktop.toml");

        let first = DesktopConfig {
            remote_url: "https://av.whrpc/term".to_string(),
            auth_token: "token-1".to_string(),
            ..Default::default()
        };
        save_to_path(&path, &first).unwrap();

        let second = DesktopConfig {
            remote_url: "http://127.0.0.1:22180".to_string(),
            auth_token: "token-2".to_string(),
            close_to_tray: false,
            ..Default::default()
        };
        save_to_path(&path, &second).unwrap();

        let loaded = load_from_path(&path).unwrap();
        assert_eq!(loaded.remote_url, "http://127.0.0.1:22180/");
        assert_eq!(loaded.auth_token, "token-2");
        assert!(!loaded.close_to_tray);

        // Invalid config must fail before modifying the existing valid file.
        let bad = DesktopConfig {
            remote_url: "ftp://invalid.example/".to_string(),
            ..Default::default()
        };
        assert!(save_to_path(&path, &bad).is_err());
        let still_valid = load_from_path(&path).unwrap();
        assert_eq!(still_valid.auth_token, "token-2");

        // Ensure no stray .tmp files were left behind.
        let entries: Vec<_> = fs::read_dir(&parent)
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
            .collect();
        assert_eq!(entries, vec!["desktop.toml".to_string()]);

        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            let mode = fs::metadata(&path).unwrap().permissions().mode() & 0o777;
            assert_eq!(mode, 0o600);
        }
    }

    #[test]
    fn atomic_write_file_handles_concurrent_writers_cleanly() {
        let dir = tempdir().unwrap();
        let path = dir.path().join("toast-icon.png");
        let payloads: Vec<Vec<u8>> = (0..6).map(|i| vec![0xA0 + i as u8; 4096]).collect();

        std::thread::scope(|scope| {
            for payload in &payloads {
                let target = path.clone();
                scope.spawn(move || {
                    for _ in 0..8 {
                        atomic_write_file(&target, payload, false).unwrap();
                    }
                });
            }
        });

        let final_bytes = fs::read(&path).unwrap();
        assert!(
            payloads.iter().any(|p| p == &final_bytes),
            "final file contents must match one complete payload without truncation or tearing"
        );

        let entries: Vec<_> = fs::read_dir(dir.path())
            .unwrap()
            .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
            .collect();
        assert_eq!(entries, vec!["toast-icon.png".to_string()]);
    }

    #[test]
    fn merge_user_settings_preserves_skipped_update_version() {
        let existing = DesktopConfig {
            remote_url: "https://av.whrpc/term/".to_string(),
            auth_token: "old-tok".to_string(),
            close_to_tray: true,
            skipped_update_version: Some("v0.3.0".to_string()),
            ..Default::default()
        };

        // Simulate a stale hidden settings window submitting skipped_update_version = None.
        let stale_form = DesktopConfig {
            remote_url: "https://av.whrpc/term".to_string(),
            auth_token: " new-tok ".to_string(),
            close_to_tray: false,
            notify_on_done: false,
            skipped_update_version: None,
            ..Default::default()
        };

        let merged = existing.merge_user_settings(stale_form).unwrap();
        assert_eq!(merged.remote_url, "https://av.whrpc/term/");
        assert_eq!(merged.auth_token, "new-tok");
        assert!(!merged.close_to_tray);
        assert!(!merged.notify_on_done);
        assert_eq!(
            merged.skipped_update_version.as_deref(),
            Some("v0.3.0"),
            "backend-managed skipped_update_version must not be clobbered by settings save"
        );
    }

    #[test]
    fn transient_windows_rename_error_classifies_sharing_and_lock_violations() {
        assert!(is_transient_windows_rename_error(&std::io::Error::new(
            std::io::ErrorKind::PermissionDenied,
            "access denied",
        )));
        assert!(is_transient_windows_rename_error(
            &std::io::Error::from_raw_os_error(5)
        ));
        assert!(is_transient_windows_rename_error(
            &std::io::Error::from_raw_os_error(32)
        ));
        assert!(is_transient_windows_rename_error(
            &std::io::Error::from_raw_os_error(33)
        ));
        assert!(!is_transient_windows_rename_error(&std::io::Error::new(
            std::io::ErrorKind::NotFound,
            "missing",
        )));
    }

    #[test]
    fn webview_url_with_focus_encodes_fragment_for_decode_uri_component() {
        let plain = webview_url_with_focus("https://av.whrpc/term", None).unwrap();
        assert_eq!(plain.as_str(), "https://av.whrpc/term/");

        let empty = webview_url_with_focus("https://av.whrpc/term/", Some("   ")).unwrap();
        assert_eq!(empty.as_str(), "https://av.whrpc/term/");

        let focused = webview_url_with_focus(
            "https://av.whrpc/term",
            Some("tmux:$12:1700000000"),
        )
        .unwrap();
        assert_eq!(
            focused.as_str(),
            "https://av.whrpc/term/#focus=tmux%3A%2412%3A1700000000"
        );

        let special = webview_url_with_focus(
            "https://av.whrpc/term/",
            Some("a b#c&d%20中"),
        )
        .unwrap();
        assert_eq!(
            special.as_str(),
            "https://av.whrpc/term/#focus=a%20b%23c%26d%2520%E4%B8%AD"
        );
    }
}
