//! "测试连接" in the settings page (R3-M-18): checks DNS, TLS, redirects and the token
//! step by step (`/api/health`, then `/api/auth/check`), so a wrong address, an untrusted
//! certificate, a moved server and a rejected token are told apart before saving.

use crate::config::{normalize_remote_url, remote_url_from_redirect, ConfigError};
use serde::Serialize;
use url::Url;

/// Overall result, the first failing step decides it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum ProbeVerdict {
    Ok,
    InvalidUrl,
    Dns,
    Connect,
    Timeout,
    Tls,
    Redirect,
    NotAgentmux,
    NoToken,
    Unauthorized,
    Http,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ProbeStep {
    pub name: String,
    pub ok: bool,
    pub detail: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ConnectionTestReport {
    pub ok: bool,
    pub verdict: ProbeVerdict,
    pub summary: String,
    pub steps: Vec<ProbeStep>,
    pub server_version: Option<String>,
    /// Where the server moved to, when it answered with a redirect (R3-H-02).
    pub suggested_remote_url: Option<String>,
}

impl ConnectionTestReport {
    pub fn new() -> Self {
        Self {
            ok: true,
            verdict: ProbeVerdict::Ok,
            summary: String::new(),
            steps: Vec::new(),
            server_version: None,
            suggested_remote_url: None,
        }
    }

    pub fn pass(&mut self, name: &str, detail: impl Into<String>) {
        self.steps.push(ProbeStep {
            name: name.to_string(),
            ok: true,
            detail: detail.into(),
        });
    }

    /// Records a failed step; the first failure decides the verdict and the summary.
    pub fn fail(&mut self, name: &str, verdict: ProbeVerdict, detail: impl Into<String>) {
        let detail = detail.into();
        if self.ok {
            self.ok = false;
            self.verdict = verdict;
            self.summary = format!("{}：{}", verdict_label(verdict), detail);
        }
        self.steps.push(ProbeStep {
            name: name.to_string(),
            ok: false,
            detail,
        });
    }

    pub fn finish(mut self) -> Self {
        if self.ok {
            self.summary = match &self.server_version {
                Some(v) => format!("连接正常（服务端版本 {v}），令牌有效"),
                None => "连接正常，令牌有效".to_string(),
            };
        }
        self
    }
}

impl Default for ConnectionTestReport {
    fn default() -> Self {
        Self::new()
    }
}

pub fn verdict_label(verdict: ProbeVerdict) -> &'static str {
    match verdict {
        ProbeVerdict::Ok => "连接正常",
        ProbeVerdict::InvalidUrl => "地址无效",
        ProbeVerdict::Dns => "DNS 解析失败",
        ProbeVerdict::Connect => "无法连接",
        ProbeVerdict::Timeout => "连接超时",
        ProbeVerdict::Tls => "证书校验失败",
        ProbeVerdict::Redirect => "服务端要求跳转",
        ProbeVerdict::NotAgentmux => "不是 AgentMux 服务",
        ProbeVerdict::NoToken => "未填写令牌",
        ProbeVerdict::Unauthorized => "令牌无效",
        ProbeVerdict::Http => "服务端返回异常",
    }
}

/// The URLs probed for `remote_url`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ProbeTargets {
    pub base: Url,
    pub host: String,
    pub port: u16,
    pub health: Url,
    pub auth_check: Url,
}

pub fn probe_targets(remote_url: &str) -> Result<ProbeTargets, ConfigError> {
    let normalized = normalize_remote_url(remote_url)?;
    let base = Url::parse(&normalized).map_err(|e| ConfigError::InvalidUrl(e.to_string()))?;
    let host = base
        .host_str()
        .ok_or_else(|| ConfigError::InvalidUrl("missing host".to_string()))?
        .trim_start_matches('[')
        .trim_end_matches(']')
        .to_string();
    let port = base
        .port_or_known_default()
        .ok_or_else(|| ConfigError::InvalidUrl("missing port".to_string()))?;
    let join = |path: &str| {
        base.join(path)
            .map_err(|e| ConfigError::InvalidUrl(e.to_string()))
    };
    Ok(ProbeTargets {
        health: join("api/health")?,
        auth_check: join("api/auth/check")?,
        base,
        host,
        port,
    })
}

/// Outcome of one HTTP step.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum HttpStep {
    Ok(String),
    Fail(ProbeVerdict, String),
    Redirect {
        detail: String,
        suggestion: Option<String>,
    },
}

fn redirect_step(code: u16, request_url: &Url, location: Option<&str>) -> HttpStep {
    let location = location.unwrap_or("").trim();
    let suggestion = remote_url_from_redirect(request_url, location);
    let detail = match &suggestion {
        Some(new) => format!("HTTP {code} → {location}，服务似乎已迁移到 {new}"),
        None => format!("HTTP {code} → {location}"),
    };
    HttpStep::Redirect { detail, suggestion }
}

/// `GET /api/health` (no auth, no redirects followed).
pub fn classify_health(
    status: u16,
    location: Option<&str>,
    request_url: &Url,
    body: &str,
) -> HttpStep {
    if (300..400).contains(&status) {
        return redirect_step(status, request_url, location);
    }
    if status != 200 {
        return HttpStep::Fail(
            ProbeVerdict::Http,
            format!("/api/health 返回 HTTP {status}"),
        );
    }
    #[derive(serde::Deserialize)]
    struct Health {
        status: Option<String>,
        version: Option<String>,
    }
    match serde_json::from_str::<Health>(body.trim()) {
        Ok(Health {
            status: Some(s),
            version,
        }) if s == "ok" => HttpStep::Ok(version.unwrap_or_default()),
        _ => HttpStep::Fail(
            ProbeVerdict::NotAgentmux,
            "/api/health 的响应不是 AgentMux 的健康检查，请检查地址（含路径前缀）".to_string(),
        ),
    }
}

/// `GET /api/auth/check` with the token as `Authorization: Bearer`.
pub fn classify_auth_check(status: u16, location: Option<&str>, request_url: &Url) -> HttpStep {
    match status {
        200 => HttpStep::Ok("令牌有效".to_string()),
        401 | 403 => HttpStep::Fail(
            ProbeVerdict::Unauthorized,
            format!("服务端拒绝了该令牌 (HTTP {status})，请核对 auth_token"),
        ),
        300..=399 => redirect_step(status, request_url, location),
        other => HttpStep::Fail(
            ProbeVerdict::Http,
            format!("/api/auth/check 返回 HTTP {other}"),
        ),
    }
}

/// How to make the notification channel trust a private CA, appended to its TLS errors
/// (R4-desktop-07: Linux used to get the Windows instructions).
pub fn notification_tls_hint(windows: bool) -> &'static str {
    if windows {
        "请确认局域网根证书已导入 Windows 受信任根证书颁发机构"
    } else {
        "请把局域网根证书（.crt）放入 /usr/local/share/ca-certificates/ 并运行 sudo update-ca-certificates，或在设置中填写自定义根证书 PEM 路径"
    }
}

/// Classifies a transport error from its full text (source chain included).
pub fn classify_transport_error(text: &str, is_timeout: bool) -> (ProbeVerdict, String) {
    let lower = text.to_ascii_lowercase();
    if lower.contains("cert")
        || lower.contains("tls")
        || lower.contains("ssl")
        || lower.contains("schannel")
    {
        (
            ProbeVerdict::Tls,
            if cfg!(windows) {
                format!("{text}（自定义 CA 只用于后台通知和测试连接；工作台由 WebView2 加载，需要把根证书导入 Windows「受信任的根证书颁发机构」）")
            } else {
                format!("{text}（自定义 CA 只用于后台通知和测试连接；工作台由 WebKitGTK 加载，需要把根证书放入 /usr/local/share/ca-certificates/ 并运行 sudo update-ca-certificates）")
            },
        )
    } else if is_timeout || lower.contains("timed out") {
        (ProbeVerdict::Timeout, text.to_string())
    } else if lower.contains("dns") || lower.contains("resolve") {
        (ProbeVerdict::Dns, text.to_string())
    } else {
        (ProbeVerdict::Connect, text.to_string())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn targets_keep_the_path_prefix_and_default_port() {
        let t = probe_targets("https://lan.example/term").unwrap();
        assert_eq!(t.health.as_str(), "https://lan.example/term/api/health");
        assert_eq!(
            t.auth_check.as_str(),
            "https://lan.example/term/api/auth/check"
        );
        assert_eq!((t.host.as_str(), t.port), ("lan.example", 443));
        let local = probe_targets("http://127.0.0.1:22180/").unwrap();
        assert_eq!(local.port, 22180);
        let v6 = probe_targets("http://[::1]:22180/").unwrap();
        assert_eq!(v6.host, "::1");
        assert!(probe_targets("ftp://x/").is_err());
    }

    #[test]
    fn health_step_tells_redirects_foreign_servers_and_errors_apart() {
        let url = Url::parse("https://av.whrpc/term/api/health").unwrap();
        assert_eq!(
            classify_health(200, None, &url, r#"{"status":"ok","version":"v0.6.5"}"#),
            HttpStep::Ok("v0.6.5".to_string())
        );
        match classify_health(308, Some("https://agentmux.whrpc/api/health"), &url, "") {
            HttpStep::Redirect { suggestion, detail } => {
                assert_eq!(suggestion.as_deref(), Some("https://agentmux.whrpc/"));
                assert!(detail.contains("308"));
            }
            other => panic!("{other:?}"),
        }
        assert_eq!(
            classify_health(200, None, &url, "<html>AgentsView</html>"),
            HttpStep::Fail(
                ProbeVerdict::NotAgentmux,
                "/api/health 的响应不是 AgentMux 的健康检查，请检查地址（含路径前缀）".to_string()
            )
        );
        assert!(matches!(
            classify_health(502, None, &url, ""),
            HttpStep::Fail(ProbeVerdict::Http, _)
        ));
    }

    #[test]
    fn notification_tls_hint_matches_the_platform() {
        assert!(notification_tls_hint(true).contains("Windows"));
        let linux = notification_tls_hint(false);
        assert!(linux.contains("update-ca-certificates") && linux.contains("自定义根证书"));
        assert!(!linux.contains("Windows"));
    }

    #[test]
    fn auth_check_step_flags_a_rejected_token() {
        let url = Url::parse("https://agentmux.whrpc/api/auth/check").unwrap();
        assert!(matches!(
            classify_auth_check(200, None, &url),
            HttpStep::Ok(_)
        ));
        assert!(matches!(
            classify_auth_check(401, None, &url),
            HttpStep::Fail(ProbeVerdict::Unauthorized, _)
        ));
        assert!(matches!(
            classify_auth_check(302, Some("/login"), &url),
            HttpStep::Redirect { .. }
        ));
    }

    #[test]
    fn transport_errors_are_classified() {
        assert_eq!(
            classify_transport_error(
                "error sending request: invalid peer certificate: UnknownIssuer",
                false
            )
            .0,
            ProbeVerdict::Tls
        );
        assert_eq!(
            classify_transport_error("operation timed out", false).0,
            ProbeVerdict::Timeout
        );
        assert_eq!(classify_transport_error("x", true).0, ProbeVerdict::Timeout);
        assert_eq!(
            classify_transport_error(
                "error trying to connect: dns error: failed to lookup",
                false
            )
            .0,
            ProbeVerdict::Dns
        );
        assert_eq!(
            classify_transport_error("error trying to connect: connection refused", false).0,
            ProbeVerdict::Connect
        );
    }

    #[test]
    fn report_keeps_the_first_failure_as_verdict() {
        let mut ok = ConnectionTestReport::new();
        ok.server_version = Some("v1".into());
        ok.pass("DNS", "1.2.3.4");
        let ok = ok.finish();
        assert!(ok.ok);
        assert_eq!(ok.summary, "连接正常（服务端版本 v1），令牌有效");

        let mut bad = ConnectionTestReport::new();
        bad.pass("DNS", "1.2.3.4");
        bad.fail("令牌", ProbeVerdict::Unauthorized, "HTTP 401");
        bad.fail("其他", ProbeVerdict::Http, "later");
        let bad = bad.finish();
        assert!(!bad.ok);
        assert_eq!(bad.verdict, ProbeVerdict::Unauthorized);
        assert_eq!(bad.summary, "令牌无效：HTTP 401");
        assert_eq!(bad.steps.len(), 3);
        let json = serde_json::to_value(&bad).unwrap();
        assert_eq!(json["verdict"], "unauthorized");
    }
}
