//! "测试连接" for the settings page (R3-M-18). The pure classification lives in
//! `agentmux_core::probe`; this module only does the network calls.

use agentmux_core::probe::{
    classify_auth_check, classify_health, classify_transport_error, probe_targets,
    ConnectionTestReport, HttpStep, ProbeVerdict,
};
use agentmux_core::DesktopConfig;
use reqwest::header::{AUTHORIZATION, LOCATION};
use std::net::{IpAddr, ToSocketAddrs};
use std::time::Duration;

use crate::sse_client::{build_http_client, error_chain_text};

const DNS_TIMEOUT: Duration = Duration::from_secs(6);
const REQUEST_TIMEOUT: Duration = Duration::from_secs(8);
const MAX_BODY_BYTES: usize = 16 * 1024;

const STEP_URL: &str = "地址";
const STEP_DNS: &str = "DNS 解析";
const STEP_HEALTH: &str = "连接与证书 (/api/health)";
const STEP_TOKEN: &str = "令牌 (/api/auth/check)";

fn record_http_step(report: &mut ConnectionTestReport, name: &str, step: HttpStep) -> bool {
    match step {
        HttpStep::Ok(detail) => {
            report.pass(name, detail);
            true
        }
        HttpStep::Fail(verdict, detail) => {
            report.fail(name, verdict, detail);
            false
        }
        HttpStep::Redirect { detail, suggestion } => {
            report.suggested_remote_url = suggestion;
            report.fail(name, ProbeVerdict::Redirect, detail);
            false
        }
    }
}

async fn read_body_prefix(resp: reqwest::Response) -> String {
    match tokio::time::timeout(REQUEST_TIMEOUT, resp.bytes()).await {
        Ok(Ok(bytes)) => {
            let end = bytes.len().min(MAX_BODY_BYTES);
            String::from_utf8_lossy(&bytes[..end]).into_owned()
        }
        _ => String::new(),
    }
}

/// Runs the checks against the values currently in the form (they need not be saved).
pub(crate) async fn run(cfg: DesktopConfig) -> ConnectionTestReport {
    let mut report = ConnectionTestReport::new();

    let targets = match probe_targets(&cfg.remote_url) {
        Ok(t) => t,
        Err(e) => {
            report.fail(STEP_URL, ProbeVerdict::InvalidUrl, e.to_string());
            return report.finish();
        }
    };
    report.pass(STEP_URL, targets.base.to_string());

    // 1. DNS, separately: reqwest folds it into a generic "error sending request".
    if targets.host.parse::<IpAddr>().is_ok() {
        report.pass(STEP_DNS, "IP 地址，无需解析");
    } else {
        let host = targets.host.clone();
        let port = targets.port;
        let lookup = tokio::time::timeout(
            DNS_TIMEOUT,
            tauri::async_runtime::spawn_blocking(move || {
                (host.as_str(), port)
                    .to_socket_addrs()
                    .map(|addrs| addrs.map(|a| a.ip().to_string()).collect::<Vec<_>>())
            }),
        )
        .await;
        match lookup {
            Ok(Ok(Ok(addrs))) if !addrs.is_empty() => {
                let mut shown: Vec<String> = addrs.into_iter().take(3).collect();
                shown.dedup();
                report.pass(STEP_DNS, format!("{} → {}", targets.host, shown.join(", ")));
            }
            Ok(Ok(Ok(_))) => {
                report.fail(
                    STEP_DNS,
                    ProbeVerdict::Dns,
                    format!("{} 没有可用地址", targets.host),
                );
                return report.finish();
            }
            Ok(Ok(Err(e))) => {
                report.fail(
                    STEP_DNS,
                    ProbeVerdict::Dns,
                    format!(
                        "无法解析 {}: {e}（Tailscale/内网 DNS 是否已连接？）",
                        targets.host
                    ),
                );
                return report.finish();
            }
            Ok(Err(e)) => {
                report.fail(STEP_DNS, ProbeVerdict::Dns, format!("DNS 任务异常: {e}"));
                return report.finish();
            }
            Err(_) => {
                report.fail(
                    STEP_DNS,
                    ProbeVerdict::Dns,
                    format!("解析 {} 超时（{}s）", targets.host, DNS_TIMEOUT.as_secs()),
                );
                return report.finish();
            }
        }
    }

    // Same client as the notification channel: custom CA, no redirects followed.
    let client = match build_http_client(&cfg) {
        Ok(c) => c,
        Err(e) => {
            report.fail(STEP_HEALTH, ProbeVerdict::Tls, e);
            return report.finish();
        }
    };

    // 2. TCP + TLS + "is this AgentMux" (no auth needed).
    match client
        .get(targets.health.clone())
        .timeout(REQUEST_TIMEOUT)
        .send()
        .await
    {
        Ok(resp) => {
            let status = resp.status().as_u16();
            let location = resp
                .headers()
                .get(LOCATION)
                .and_then(|v| v.to_str().ok())
                .map(str::to_string);
            let request_url = resp.url().clone();
            let body = read_body_prefix(resp).await;
            let step = classify_health(status, location.as_deref(), &request_url, &body);
            if let HttpStep::Ok(version) = &step {
                if !version.is_empty() {
                    report.server_version = Some(version.clone());
                }
            }
            let step = match step {
                HttpStep::Ok(version) if version.is_empty() => {
                    HttpStep::Ok("AgentMux 服务正常".to_string())
                }
                HttpStep::Ok(version) => HttpStep::Ok(format!("AgentMux 服务正常，版本 {version}")),
                other => other,
            };
            if !record_http_step(&mut report, STEP_HEALTH, step) {
                return report.finish();
            }
        }
        Err(e) => {
            let (verdict, detail) = classify_transport_error(&error_chain_text(&e), e.is_timeout());
            report.fail(STEP_HEALTH, verdict, detail);
            return report.finish();
        }
    }

    // 3. The token.
    let token = cfg.auth_token.trim();
    if token.is_empty() {
        report.fail(
            STEP_TOKEN,
            ProbeVerdict::NoToken,
            "请填写访问令牌 (Auth Token)",
        );
        return report.finish();
    }
    match client
        .get(targets.auth_check.clone())
        .header(AUTHORIZATION, format!("Bearer {token}"))
        .timeout(REQUEST_TIMEOUT)
        .send()
        .await
    {
        Ok(resp) => {
            let status = resp.status().as_u16();
            let location = resp
                .headers()
                .get(LOCATION)
                .and_then(|v| v.to_str().ok())
                .map(str::to_string);
            let step = classify_auth_check(status, location.as_deref(), resp.url());
            record_http_step(&mut report, STEP_TOKEN, step);
        }
        Err(e) => {
            let (verdict, detail) = classify_transport_error(&error_chain_text(&e), e.is_timeout());
            report.fail(STEP_TOKEN, verdict, detail);
        }
    }
    report.finish()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{Read, Write};
    use std::net::TcpListener;

    /// Minimal one-response-per-connection HTTP server on 127.0.0.1.
    fn serve(responses: Vec<&'static str>) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        std::thread::spawn(move || {
            for body in responses {
                let Ok((mut stream, _)) = listener.accept() else {
                    return;
                };
                let mut buf = [0u8; 4096];
                let _ = stream.read(&mut buf);
                let _ = stream.write_all(body.as_bytes());
            }
        });
        format!("http://{addr}/")
    }

    fn cfg(url: String, token: &str) -> DesktopConfig {
        DesktopConfig {
            remote_url: url,
            auth_token: token.to_string(),
            ..Default::default()
        }
    }

    #[tokio::test]
    async fn connection_test_passes_against_a_healthy_server() {
        let url = serve(vec![
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 34\r\nConnection: close\r\n\r\n{\"status\":\"ok\",\"version\":\"v0.6.5\"}",
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 22\r\nConnection: close\r\n\r\n{\"authenticated\":true}",
        ]);
        let report = run(cfg(url, "tok")).await;
        assert!(report.ok, "{report:?}");
        assert_eq!(report.server_version.as_deref(), Some("v0.6.5"));
        assert_eq!(report.steps.len(), 4);
    }

    #[tokio::test]
    async fn connection_test_reports_a_rejected_token() {
        let url = serve(vec![
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 34\r\nConnection: close\r\n\r\n{\"status\":\"ok\",\"version\":\"v0.6.5\"}",
            "HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
        ]);
        let report = run(cfg(url, "wrong")).await;
        assert_eq!(report.verdict, ProbeVerdict::Unauthorized);
    }

    #[tokio::test]
    async fn connection_test_reports_a_moved_server_with_a_suggestion() {
        let url = serve(vec![
            "HTTP/1.1 308 Permanent Redirect\r\nLocation: https://agentmux.example/api/health\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
        ]);
        let report = run(cfg(url, "tok")).await;
        assert_eq!(report.verdict, ProbeVerdict::Redirect);
        assert_eq!(
            report.suggested_remote_url.as_deref(),
            Some("https://agentmux.example/")
        );
    }

    #[tokio::test]
    async fn connection_test_reports_a_refused_connection_and_a_missing_token() {
        // Bind and drop: nothing listens on that port any more.
        let port = TcpListener::bind("127.0.0.1:0")
            .unwrap()
            .local_addr()
            .unwrap()
            .port();
        let report = run(cfg(format!("http://127.0.0.1:{port}/"), "tok")).await;
        assert!(
            matches!(
                report.verdict,
                ProbeVerdict::Connect | ProbeVerdict::Timeout
            ),
            "{report:?}"
        );

        let url = serve(vec![
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 34\r\nConnection: close\r\n\r\n{\"status\":\"ok\",\"version\":\"v0.6.5\"}",
        ]);
        let report = run(cfg(url, "  ")).await;
        assert_eq!(report.verdict, ProbeVerdict::NoToken);
    }
}
