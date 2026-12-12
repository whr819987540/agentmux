use serde::{Deserialize, Serialize};
use std::fs;
use std::path::{Path, PathBuf};
use thiserror::Error;
use url::Url;

pub const DEFAULT_REMOTE_URL: &str = "https://av.whrpc/term/";
const MAX_EXTERNAL_URL_BYTES: usize = 4096;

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

    pub fn sse_events_url(&self, include_token_query: bool) -> Result<Url, ConfigError> {
        let token = if include_token_query {
            Some(self.auth_token.as_str())
        } else {
            None
        };
        sse_events_url(&self.remote_url, token)
    }

    pub fn allowed_origin(&self) -> Result<String, ConfigError> {
        allowed_remote_origin(&self.remote_url)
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

pub fn save_to_path(path: &Path, cfg: &DesktopConfig) -> Result<(), ConfigError> {
    let normalized = cfg.clone().normalized()?;
    if let Some(parent) = path.parent() {
        fs::create_dir_all(parent)?;
    }
    let serialized = toml::to_string_pretty(&normalized)?;
    fs::write(path, serialized)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        let perms = fs::Permissions::from_mode(0o600);
        fs::set_permissions(path, perms)?;
    }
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

pub fn sse_events_url(remote_url: &str, token: Option<&str>) -> Result<Url, ConfigError> {
    let base = webview_url(remote_url)?;
    let mut events_url = base
        .join("api/events")
        .map_err(|e| ConfigError::InvalidUrl(e.to_string()))?;

    if let Some(t) = token.map(str::trim).filter(|t| !t.is_empty()) {
        events_url.query_pairs_mut().append_pair("token", t);
    }

    Ok(events_url)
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
/// - Seeds `localStorage['agentmux_token']` when `token` is non-empty.
/// - Defines `window.__agentmuxFocusNode` dispatching `#focus=...` and `agentmux://focus-node`.
/// - Prevents browser default actions on `Ctrl+W`, `Ctrl+T`, `Ctrl+N`, `Ctrl+Tab`, and `Ctrl+P`
///   without interfering with `Alt+N`, `Ctrl+Shift+U`, or web app shortcut listeners.
pub fn build_init_script(token: &str) -> String {
    let token_json = serde_json::to_string(token).unwrap_or_else(|_| "\"\"".to_string());
    format!(
        r#"(function() {{
  try {{
    var tok = {token_json};
    if (tok && tok.length > 0) {{
      localStorage.setItem('agentmux_token', tok);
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
    fn sse_events_url_builds_clean_path_and_optional_token() {
        let no_token = sse_events_url("https://av.whrpc/term", None).unwrap();
        assert_eq!(no_token.as_str(), "https://av.whrpc/term/api/events");

        let with_token = sse_events_url("https://av.whrpc/term/", Some("tok-123")).unwrap();
        assert_eq!(
            with_token.as_str(),
            "https://av.whrpc/term/api/events?token=tok-123"
        );

        let root_url = sse_events_url("http://127.0.0.1:22180", Some("abc")).unwrap();
        assert_eq!(
            root_url.as_str(),
            "http://127.0.0.1:22180/api/events?token=abc"
        );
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
        let script = build_init_script("tok-\"abc\"");
        assert!(script.contains("localStorage.setItem('agentmux_token', tok)"));
        assert!(script.contains("tok-\\\"abc\\\""));
        assert!(script.contains("new CustomEvent('agentmux://focus-node'"));
        assert!(script.contains("key === 'w' || key === 't' || key === 'n' || key === 'tab'"));
        assert!(script.contains("ctrl && !e.altKey && !e.shiftKey && key === 'p'"));
        assert!(script.contains("e.preventDefault()"));
        assert!(!script.contains("key === 'u'"));
        assert!(!script.contains("e.altKey && !ctrl"));
    }
}
