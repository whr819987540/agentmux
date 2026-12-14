use agentmux_core::{
    detect_install_kind, evaluate_release, is_allowed_download_url, is_allowed_release_page_url,
    normalize_tag, parse_sha256_sums, sha256_file_hex, should_prompt_user, GitHubRelease,
    InstallKind, SelectedWindowsAssets, UpdatePhase, UpdateStatusSnapshot,
    DEFAULT_GITHUB_API_BASE, DEFAULT_UPDATE_REPO,
};
use futures_util::{Stream, StreamExt};
use reqwest::header::{ACCEPT, USER_AGENT};
use std::fs::{self, File};
use std::io::{BufWriter, Write};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, Instant};
use tauri::{AppHandle, Emitter, Manager};

use crate::{open_update_window_async, open_update_window_with_focus_async, AppState};

const UPDATE_EVENT_NAME: &str = "agentmux://update-status";
const INITIAL_AUTO_CHECK_DELAY_SECS: u64 = 4;
const PERIODIC_CHECK_INTERVAL_SECS: u64 = 6 * 60 * 60;
const MAX_DOWNLOAD_BYTES: u64 = 160 * 1024 * 1024; // 160 MiB safety cap
const MAX_API_BYTES: usize = 2 * 1024 * 1024; // 2 MiB
const MAX_CHECKSUMS_BYTES: usize = 256 * 1024; // 256 KiB

const GITHUB_CONNECT_TIMEOUT: Duration = Duration::from_secs(15);
const GITHUB_TCP_KEEPALIVE: Duration = Duration::from_secs(30);
const API_REQUEST_TIMEOUT: Duration = Duration::from_secs(20);
const CHECKSUMS_REQUEST_TIMEOUT: Duration = Duration::from_secs(30);
const ASSET_RESPONSE_TIMEOUT: Duration = Duration::from_secs(30);
const ASSET_CHUNK_IDLE_TIMEOUT: Duration = Duration::from_secs(60);
const ASSET_TOTAL_DOWNLOAD_TIMEOUT: Duration = Duration::from_secs(15 * 60);

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum UpdaterOp {
    Idle,
    Checking,
    Installing,
}

#[derive(Debug)]
struct OpGuard {
    op: Arc<Mutex<UpdaterOp>>,
    status: Arc<RwLock<UpdateStatusSnapshot>>,
    app: Option<AppHandle>,
    completed: bool,
}

impl OpGuard {
    fn attach_app(&mut self, app: AppHandle) {
        self.app = Some(app);
    }

    fn mark_completed(&mut self) {
        self.completed = true;
    }
}

impl Drop for OpGuard {
    fn drop(&mut self) {
        let mut op_guard = self
            .op
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let aborted_snap = if !self.completed {
            let mut status_guard = self
                .status
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            if matches!(
                status_guard.phase,
                UpdatePhase::Checking
                    | UpdatePhase::Downloading
                    | UpdatePhase::Verifying
                    | UpdatePhase::Installing
            ) {
                status_guard.phase = UpdatePhase::Error;
                status_guard.last_error = Some("更新操作意外中断，请重试".to_string());
                Some(status_guard.clone())
            } else {
                None
            }
        } else {
            None
        };
        *op_guard = UpdaterOp::Idle;
        drop(op_guard);

        if let (Some(app), Some(snap)) = (self.app.as_ref(), aborted_snap) {
            let _ = app.emit(UPDATE_EVENT_NAME, &snap);
        }
    }
}

pub struct DesktopUpdater {
    status: Arc<RwLock<UpdateStatusSnapshot>>,
    selected: RwLock<Option<SelectedWindowsAssets>>,
    session_dismissed: RwLock<Option<String>>,
    op: Arc<Mutex<UpdaterOp>>,
}

impl DesktopUpdater {
    pub fn new(current_version: &str, skipped_version: Option<String>) -> Self {
        let install_kind = detect_current_install_kind();
        Self {
            status: Arc::new(RwLock::new(UpdateStatusSnapshot::idle(
                current_version,
                install_kind,
                skipped_version,
            ))),
            selected: RwLock::new(None),
            session_dismissed: RwLock::new(None),
            op: Arc::new(Mutex::new(UpdaterOp::Idle)),
        }
    }

    pub fn snapshot(&self) -> UpdateStatusSnapshot {
        self.status
            .read()
            .map(|g| g.clone())
            .unwrap_or_else(|_| {
                UpdateStatusSnapshot::idle(
                    concat!("v", env!("CARGO_PKG_VERSION")),
                    InstallKind::Portable,
                    None,
                )
            })
    }

    pub fn set_skipped_version(&self, skipped: Option<String>) {
        if let Ok(mut guard) = self.status.write() {
            guard.skipped_version = skipped;
        }
    }

    pub fn mark_session_dismissed(&self) {
        let latest = self
            .status
            .read()
            .ok()
            .and_then(|g| g.latest_version.clone());
        if let Some(ver) = latest {
            if let Ok(mut dismissed) = self.session_dismissed.write() {
                *dismissed = Some(ver);
            }
        }
    }

    pub fn session_dismissed_version(&self) -> Option<String> {
        self.session_dismissed.read().ok().and_then(|g| g.clone())
    }

    fn set_status_and_emit(&self, app: &AppHandle, next: UpdateStatusSnapshot) {
        if let Ok(mut guard) = self.status.write() {
            *guard = next.clone();
        }
        let _ = app.emit(UPDATE_EVENT_NAME, &next);
    }

    /// Atomically transitions from `Idle` -> `Checking` and updates `status.phase` to
    /// `UpdatePhase::Checking` before releasing the operation lock so concurrent callers
    /// never observe a stale pre-check snapshot or race with `try_begin_install`.
    fn try_begin_check(
        &self,
        current_version: &str,
        install_kind: InstallKind,
        skipped: Option<String>,
    ) -> Result<(OpGuard, UpdateStatusSnapshot, UpdateStatusSnapshot), UpdateStatusSnapshot> {
        let mut op_guard = self
            .op
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if *op_guard != UpdaterOp::Idle {
            drop(op_guard);
            return Err(self.snapshot());
        }

        let mut status_guard = self
            .status
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let prev = status_guard.clone();
        let mut checking = prev.clone();
        checking.current_version = current_version.to_string();
        checking.install_kind = install_kind;
        checking.skipped_version = skipped;
        checking.phase = UpdatePhase::Checking;
        checking.last_error = None;
        *status_guard = checking.clone();
        *op_guard = UpdaterOp::Checking;

        Ok((
            OpGuard {
                op: self.op.clone(),
                status: self.status.clone(),
                app: None,
                completed: false,
            },
            prev,
            checking,
        ))
    }

    fn finish_check_success(
        &self,
        mut op_guard: OpGuard,
        selected: Option<SelectedWindowsAssets>,
        snapshot: UpdateStatusSnapshot,
    ) -> UpdateStatusSnapshot {
        {
            let mut sel_guard = self
                .selected
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            *sel_guard = selected;
        }
        {
            let mut status_guard = self
                .status
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            *status_guard = snapshot.clone();
        }
        op_guard.mark_completed();
        drop(op_guard);
        snapshot
    }

    fn finish_check_error(
        &self,
        mut op_guard: OpGuard,
        mut prev: UpdateStatusSnapshot,
        current_version: String,
        install_kind: InstallKind,
        skipped: Option<String>,
        err_msg: String,
    ) -> UpdateStatusSnapshot {
        prev.current_version = current_version;
        prev.install_kind = install_kind;
        prev.skipped_version = skipped;
        prev.phase = UpdatePhase::Error;
        prev.last_error = Some(err_msg);
        {
            let mut status_guard = self
                .status
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            *status_guard = prev.clone();
        }
        op_guard.mark_completed();
        drop(op_guard);
        prev
    }

    /// Atomically transitions from `Idle` -> `Installing` while validating that a
    /// verified asset is selected and auto-installable. Rejects overlapping checks
    /// or installs to eliminate check/install TOCTOU races.
    fn try_begin_install(
        &self,
    ) -> Result<(OpGuard, SelectedWindowsAssets, UpdateStatusSnapshot), String> {
        let mut op_guard = self
            .op
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        match *op_guard {
            UpdaterOp::Checking => {
                return Err("正在检查更新，请稍候完成后再安装".to_string());
            }
            UpdaterOp::Installing => {
                return Err("更新正在进行中，请稍候".to_string());
            }
            UpdaterOp::Idle => {}
        }

        let selected = self
            .selected
            .read()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
            .clone();
        let Some(selected) = selected else {
            return Err("当前没有可自动安装的更新包".to_string());
        };

        let mut status_guard = self
            .status
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if !status_guard.update_available || !status_guard.can_auto_install {
            return Err(status_guard
                .auto_install_reason
                .clone()
                .unwrap_or_else(|| "当前没有可用的自动更新".to_string()));
        }

        let mut dl_snap = status_guard.clone();
        dl_snap.phase = UpdatePhase::Downloading;
        dl_snap.downloaded_bytes = 0;
        dl_snap.total_bytes = selected.asset.size;
        dl_snap.last_error = None;
        *status_guard = dl_snap.clone();
        *op_guard = UpdaterOp::Installing;

        Ok((
            OpGuard {
                op: self.op.clone(),
                status: self.status.clone(),
                app: None,
                completed: false,
            },
            selected,
            dl_snap,
        ))
    }
}

pub fn current_app_version(app: &AppHandle) -> String {
    normalize_tag(&app.package_info().version.to_string())
}

pub fn detect_current_install_kind() -> InstallKind {
    match std::env::current_exe() {
        Ok(exe) => {
            let has_uninstaller = exe
                .parent()
                .map(|dir| dir.join("uninstall.exe").exists())
                .unwrap_or(false);
            detect_install_kind(&exe, has_uninstaller)
        }
        Err(_) => InstallKind::Portable,
    }
}

fn build_github_client() -> Result<reqwest::Client, String> {
    let policy = reqwest::redirect::Policy::custom(|attempt| {
        if attempt.previous().len() >= 10 {
            attempt.error("too many redirects")
        } else if is_allowed_download_url(attempt.url().as_str()) {
            attempt.follow()
        } else {
            attempt.error("redirect target not in trusted GitHub domains")
        }
    });

    reqwest::Client::builder()
        .connect_timeout(GITHUB_CONNECT_TIMEOUT)
        .tcp_keepalive(Some(GITHUB_TCP_KEEPALIVE))
        .redirect(policy)
        .build()
        .map_err(|e| format!("创建 HTTP 客户端失败: {e}"))
}

pub fn spawn_auto_update_checker(app: AppHandle) {
    tauri::async_runtime::spawn(async move {
        tokio::time::sleep(Duration::from_secs(INITIAL_AUTO_CHECK_DELAY_SECS)).await;

        loop {
            let (auto_enabled, skipped) = app
                .state::<AppState>()
                .config
                .read()
                .map(|cfg| (cfg.auto_check_updates, cfg.skipped_update_version.clone()))
                .unwrap_or((true, None));

            if auto_enabled {
                if let Ok(snapshot) = check_for_updates_impl(&app, false).await {
                    let dismissed = app
                        .state::<AppState>()
                        .updater
                        .session_dismissed_version();
                    if should_prompt_user(&snapshot, skipped.as_deref(), dismissed.as_deref()) {
                        // R3-L-06: an automatic prompt must not steal the keyboard focus
                        // from whatever the user is typing into.
                        let _ = open_update_window_with_focus_async(app.clone(), false).await;
                    }
                }
            }

            tokio::time::sleep(Duration::from_secs(PERIODIC_CHECK_INTERVAL_SECS)).await;
        }
    });
}

async fn fetch_latest_release(current_version: &str) -> Result<GitHubRelease, String> {
    let client = build_github_client()?;
    let endpoint = format!(
        "{DEFAULT_GITHUB_API_BASE}/repos/{DEFAULT_UPDATE_REPO}/releases/latest"
    );

    let resp = tokio::time::timeout(
        API_REQUEST_TIMEOUT,
        client
            .get(&endpoint)
            .timeout(API_REQUEST_TIMEOUT)
            .header(ACCEPT, "application/vnd.github+json")
            .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
            .header("X-GitHub-Api-Version", "2022-11-28")
            .send(),
    )
    .await
    .map_err(|_| {
        format!(
            "连接 GitHub Releases 超时（{} 秒未收到响应）",
            API_REQUEST_TIMEOUT.as_secs()
        )
    })?
    .map_err(|err| format!("连接 GitHub Releases 失败: {err}"))?;

    if resp.status() == reqwest::StatusCode::FORBIDDEN
        && resp
            .headers()
            .get("x-ratelimit-remaining")
            .and_then(|v| v.to_str().ok())
            == Some("0")
    {
        return Err("GitHub API 访问频率受限，请稍后再试".to_string());
    }

    if !resp.status().is_success() {
        return Err(format!(
            "GitHub Releases API 返回 HTTP {}",
            resp.status().as_u16()
        ));
    }

    if let Some(len) = resp.content_length() {
        if len > MAX_API_BYTES as u64 {
            return Err("GitHub Releases 响应过大".to_string());
        }
    }

    let bytes = tokio::time::timeout(API_REQUEST_TIMEOUT, resp.bytes())
        .await
        .map_err(|_| {
            format!(
                "读取 GitHub Releases 响应超时（{} 秒未完成）",
                API_REQUEST_TIMEOUT.as_secs()
            )
        })?
        .map_err(|e| format!("读取 GitHub Releases 响应失败: {e}"))?;
    if bytes.len() > MAX_API_BYTES {
        return Err("GitHub Releases 响应过大".to_string());
    }

    serde_json::from_slice(&bytes).map_err(|e| format!("解析发布信息失败: {e}"))
}

pub async fn check_for_updates_impl(
    app: &AppHandle,
    open_dialog_if_available: bool,
) -> Result<UpdateStatusSnapshot, String> {
    let updater = app.state::<AppState>().updater.clone();
    let current_version = current_app_version(app);
    let install_kind = detect_current_install_kind();
    let skipped = app
        .state::<AppState>()
        .config
        .read()
        .ok()
        .and_then(|c| c.skipped_update_version.clone());

    let (mut op_guard, prev, checking_snap) =
        match updater.try_begin_check(&current_version, install_kind, skipped.clone()) {
            Ok(started) => started,
            Err(active_snap) => return Ok(active_snap),
        };
    op_guard.attach_app(app.clone());
    let _ = app.emit(UPDATE_EVENT_NAME, &checking_snap);

    let fetch_res = fetch_latest_release(&current_version).await;
    // Re-read skipped_update_version after the network call so concurrent skip actions
    // taken while the check was in flight are never overwritten by a stale snapshot.
    let latest_skipped = app
        .state::<AppState>()
        .config
        .read()
        .ok()
        .and_then(|c| c.skipped_update_version.clone());

    match fetch_res {
        Ok(release) => {
            let evaluated =
                evaluate_release(&current_version, &release, install_kind, latest_skipped);
            // Consumes and drops `op_guard` (releasing `UpdaterOp::Checking` -> `Idle`)
            // before opening the update dialog so an immediate "Install" click is never rejected.
            let snapshot =
                updater.finish_check_success(op_guard, evaluated.selected, evaluated.snapshot);
            let _ = app.emit(UPDATE_EVENT_NAME, &snapshot);

            if open_dialog_if_available && snapshot.update_available {
                let _ = open_update_window_async(app.clone()).await;
            }
            Ok(snapshot)
        }
        Err(msg) => {
            let err_snap = updater.finish_check_error(
                op_guard,
                prev,
                current_version,
                install_kind,
                latest_skipped,
                msg.clone(),
            );
            let _ = app.emit(UPDATE_EVENT_NAME, &err_snap);
            Err(msg)
        }
    }
}

pub fn start_install_impl(app: AppHandle) -> Result<(), String> {
    let updater = app.state::<AppState>().updater.clone();
    let (mut op_guard, selected, dl_snap) = updater.try_begin_install()?;
    op_guard.attach_app(app.clone());
    let _ = app.emit(UPDATE_EVENT_NAME, &dl_snap);

    tauri::async_runtime::spawn(async move {
        let mut guard = op_guard;
        match run_install_task(&app, &updater, selected).await {
            Ok(()) => {
                guard.mark_completed();
            }
            Err(err) => {
                let mut fail_snap = updater.snapshot();
                fail_snap.phase = UpdatePhase::Error;
                fail_snap.last_error = Some(err);
                updater.set_status_and_emit(&app, fail_snap);
                guard.mark_completed();
            }
        }
    });

    Ok(())
}

async fn download_stream_to_file<S, B, E, F>(
    stream: S,
    dest_path: &Path,
    max_bytes: u64,
    chunk_idle_timeout: Duration,
    total_timeout: Duration,
    mut on_progress: F,
) -> Result<u64, String>
where
    S: Stream<Item = Result<B, E>>,
    B: AsRef<[u8]>,
    E: std::fmt::Display,
    F: FnMut(u64),
{
    let file = File::create(dest_path)
        .map_err(|e| format!("无法写入更新临时文件 ({}): {e}", dest_path.display()))?;
    let mut writer = BufWriter::new(file);

    let mut stream = std::pin::pin!(stream);
    let mut downloaded: u64 = 0;
    let start = tokio::time::Instant::now();
    let total_deadline = start + total_timeout;
    let mut idle_deadline = start + chunk_idle_timeout;

    let res: Result<(), String> = loop {
        let now = tokio::time::Instant::now();
        if now >= total_deadline {
            break Err(format!(
                "下载更新包超时（超过 {} 秒未完成），请检查网络后重试",
                total_timeout.as_secs()
            ));
        }
        if now >= idle_deadline {
            break Err(format!(
                "下载更新包超时（{} 秒未收到数据），请检查网络后重试",
                chunk_idle_timeout.as_secs()
            ));
        }
        let step_deadline = idle_deadline.min(total_deadline);

        let next_item = match tokio::time::timeout_at(step_deadline, stream.next()).await {
            Ok(item) => item,
            Err(_) => {
                if tokio::time::Instant::now() >= total_deadline {
                    break Err(format!(
                        "下载更新包超时（超过 {} 秒未完成），请检查网络后重试",
                        total_timeout.as_secs()
                    ));
                }
                break Err(format!(
                    "下载更新包超时（{} 秒未收到数据），请检查网络后重试",
                    chunk_idle_timeout.as_secs()
                ));
            }
        };

        let Some(chunk_res) = next_item else {
            break Ok(());
        };

        let chunk = match chunk_res {
            Ok(c) => c,
            Err(e) => break Err(format!("下载中断: {e}")),
        };
        let bytes = chunk.as_ref();
        if bytes.is_empty() {
            continue;
        }
        idle_deadline = tokio::time::Instant::now() + chunk_idle_timeout;
        downloaded = downloaded.saturating_add(bytes.len() as u64);
        if downloaded > max_bytes {
            break Err("更新包体积超出安全上限".to_string());
        }
        if let Err(e) = writer.write_all(bytes) {
            break Err(format!("写入更新包失败: {e}"));
        }
        on_progress(downloaded);
    };

    if let Err(err) = res {
        drop(writer);
        let _ = fs::remove_file(dest_path);
        return Err(err);
    }

    if let Err(e) = writer.flush() {
        drop(writer);
        let _ = fs::remove_file(dest_path);
        return Err(format!("落盘更新包失败: {e}"));
    }
    drop(writer);

    Ok(downloaded)
}

async fn run_install_task(
    app: &AppHandle,
    updater: &DesktopUpdater,
    selected: SelectedWindowsAssets,
) -> Result<(), String> {
    if !is_allowed_download_url(&selected.asset.browser_download_url)
        || !is_allowed_download_url(&selected.checksums.browser_download_url)
    {
        return Err("更新下载地址不在受信任的 GitHub 域名范围内".to_string());
    }

    let current_version = current_app_version(app);
    let client = build_github_client()?;

    // 1. Download SHA256SUMS.txt first
    let sums_resp = tokio::time::timeout(
        CHECKSUMS_REQUEST_TIMEOUT,
        client
            .get(&selected.checksums.browser_download_url)
            .timeout(CHECKSUMS_REQUEST_TIMEOUT)
            .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
            .send(),
    )
    .await
    .map_err(|_| {
        format!(
            "下载 SHA256SUMS.txt 超时（{} 秒未收到响应）",
            CHECKSUMS_REQUEST_TIMEOUT.as_secs()
        )
    })?
    .map_err(|e| format!("下载 SHA256SUMS.txt 失败: {e}"))?;

    if !sums_resp.status().is_success() {
        return Err(format!(
            "下载 SHA256SUMS.txt 返回 HTTP {}",
            sums_resp.status().as_u16()
        ));
    }
    if let Some(len) = sums_resp.content_length() {
        if len > MAX_CHECKSUMS_BYTES as u64 {
            return Err("SHA256SUMS.txt 文件异常过大".to_string());
        }
    }
    let sums_bytes = tokio::time::timeout(CHECKSUMS_REQUEST_TIMEOUT, sums_resp.bytes())
        .await
        .map_err(|_| {
            format!(
                "读取 SHA256SUMS.txt 超时（{} 秒未完成）",
                CHECKSUMS_REQUEST_TIMEOUT.as_secs()
            )
        })?
        .map_err(|e| format!("读取 SHA256SUMS.txt 失败: {e}"))?;
    if sums_bytes.len() > MAX_CHECKSUMS_BYTES {
        return Err("SHA256SUMS.txt 文件异常过大".to_string());
    }
    let sums_text = String::from_utf8_lossy(&sums_bytes);
    let sums = parse_sha256_sums(&sums_text);
    let expected_sha = sums
        .get(&selected.asset.name)
        .cloned()
        .ok_or_else(|| format!("SHA256SUMS.txt 中未找到 {} 的校验值", selected.asset.name))?;

    // 2. Prepare destination file path
    let (dest_path, current_exe_opt) = prepare_download_path(&selected)?;

    // 3. Stream download asset with response, per-chunk idle, and total duration timeouts
    let asset_resp = tokio::time::timeout(
        ASSET_RESPONSE_TIMEOUT,
        client
            .get(&selected.asset.browser_download_url)
            .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
            .send(),
    )
    .await
    .map_err(|_| {
        format!(
            "下载更新包超时（{} 秒未收到服务端响应），请检查网络后重试",
            ASSET_RESPONSE_TIMEOUT.as_secs()
        )
    })?
    .map_err(|e| format!("下载更新包失败: {e}"))?;

    if !asset_resp.status().is_success() {
        return Err(format!(
            "下载更新包返回 HTTP {}",
            asset_resp.status().as_u16()
        ));
    }
    let total_bytes = asset_resp.content_length().unwrap_or(selected.asset.size);
    if total_bytes > MAX_DOWNLOAD_BYTES {
        return Err("更新包体积超出安全上限".to_string());
    }

    let mut last_emit = Instant::now();
    let mut last_bytes: u64 = 0;
    let downloaded = download_stream_to_file(
        asset_resp.bytes_stream(),
        &dest_path,
        MAX_DOWNLOAD_BYTES,
        ASSET_CHUNK_IDLE_TIMEOUT,
        ASSET_TOTAL_DOWNLOAD_TIMEOUT,
        |bytes_done| {
            if bytes_done.saturating_sub(last_bytes) >= 256 * 1024
                || last_emit.elapsed() >= Duration::from_millis(150)
            {
                let mut prog = updater.snapshot();
                prog.phase = UpdatePhase::Downloading;
                prog.downloaded_bytes = bytes_done;
                prog.total_bytes = total_bytes.max(bytes_done);
                updater.set_status_and_emit(app, prog);
                last_bytes = bytes_done;
                last_emit = Instant::now();
            }
        },
    )
    .await?;

    // 4. Verify SHA-256
    let mut verifying = updater.snapshot();
    verifying.phase = UpdatePhase::Verifying;
    verifying.downloaded_bytes = downloaded;
    verifying.total_bytes = total_bytes.max(downloaded);
    updater.set_status_and_emit(app, verifying);

    let hash_path = dest_path.clone();
    let actual_sha = tauri::async_runtime::spawn_blocking(move || sha256_file_hex(&hash_path))
        .await
        .map_err(|e| {
            let _ = fs::remove_file(&dest_path);
            format!("校验更新包 SHA-256 任务异常: {e}")
        })?
        .map_err(|e| {
            let _ = fs::remove_file(&dest_path);
            format!("计算更新包 SHA-256 失败: {e}")
        })?;
    if !actual_sha.eq_ignore_ascii_case(&expected_sha) {
        let _ = fs::remove_file(&dest_path);
        return Err(format!(
            "SHA-256 校验失败（已中止安装）: 实际 {actual_sha}, 预期 {expected_sha}"
        ));
    }

    // 5. Launch installer or swap portable binary
    let mut installing = updater.snapshot();
    installing.phase = UpdatePhase::Installing;
    updater.set_status_and_emit(app, installing);

    if let Err(err) = apply_verified_package(
        app,
        selected.effective_kind,
        &dest_path,
        current_exe_opt.as_deref(),
    ) {
        let _ = fs::remove_file(&dest_path);
        return Err(err);
    }

    Ok(())
}

fn prepare_download_path(
    selected: &SelectedWindowsAssets,
) -> Result<(PathBuf, Option<PathBuf>), String> {
    if selected.effective_kind == InstallKind::Portable {
        let current_exe =
            std::env::current_exe().map_err(|e| format!("无法获取当前程序路径: {e}"))?;
        let parent = current_exe
            .parent()
            .ok_or_else(|| "无法解析当前程序所在目录".to_string())?;
        let file_name = current_exe
            .file_name()
            .and_then(|n| n.to_str())
            .unwrap_or("AgentMux.exe");
        let staged_path = parent.join(format!("{file_name}.new"));
        // Verify target directory is writable before downloading.
        File::create(&staged_path).map_err(|e| {
            format!(
                "当前程序目录 ({}) 不可写，无法原地替换便携版: {e}。请前往 GitHub 手动下载更新。",
                parent.display()
            )
        })?;
        let _ = fs::remove_file(&staged_path);
        return Ok((staged_path, Some(current_exe)));
    }

    let update_dir = std::env::temp_dir().join("agentmux-update");
    fs::create_dir_all(&update_dir)
        .map_err(|e| format!("创建临时更新目录失败: {e}"))?;
    let safe_name = Path::new(&selected.asset.name)
        .file_name()
        .and_then(|n| n.to_str())
        .ok_or_else(|| "更新包文件名无效".to_string())?;
    Ok((update_dir.join(safe_name), None))
}

#[cfg(windows)]
fn apply_verified_package(
    app: &AppHandle,
    kind: InstallKind,
    downloaded_path: &Path,
    current_exe: Option<&Path>,
) -> Result<(), String> {
    use agentmux_core::{build_installer_update_ps1, build_portable_replace_ps1, installer_launch};
    use std::os::windows::process::CommandExt;
    use std::process::Command;

    const CREATE_NO_WINDOW: u32 = 0x0800_0000;

    let marker_path =
        update_result_marker_path().ok_or_else(|| "无法确定配置目录".to_string())?;
    let pid = std::process::id();
    let app_exe = match current_exe {
        Some(path) => path.to_path_buf(),
        None => std::env::current_exe().map_err(|e| format!("缺少当前程序路径: {e}"))?,
    };
    // A stale marker from an earlier attempt must not be reported for this one.
    let _ = fs::remove_file(&marker_path);

    let (ps_script, script_name, label) = match kind {
        InstallKind::Nsis | InstallKind::Msi => {
            // Passive update, same as tauri-plugin-updater: progress bar only, installs over
            // the existing version (no "uninstall first" page, no clicks) and relaunches the
            // app when done. See `installer_launch` for the exact arguments. R3-L-06: a
            // helper runs it after this process exits, waits for its exit code and starts
            // this version again when the install failed or UAC was declined.
            let system_root = std::env::var("SYSTEMROOT").ok();
            let launch = installer_launch(kind, downloaded_path, system_root.as_deref())
                .ok_or_else(|| "无法确定安装程序的启动方式".to_string())?;
            (
                build_installer_update_ps1(pid, kind, &launch, &app_exe, &marker_path),
                format!("agentmux-run-installer-{pid}.ps1"),
                if kind == InstallKind::Nsis { "NSIS 安装" } else { "MSI 安装" },
            )
        }
        InstallKind::Portable => (
            build_portable_replace_ps1(pid, &app_exe, downloaded_path, &marker_path),
            format!("agentmux-apply-update-{pid}.ps1"),
            "便携版替换",
        ),
    };

    let script_path = std::env::temp_dir().join(script_name);
    let mut file =
        File::create(&script_path).map_err(|e| format!("创建{label}脚本失败: {e}"))?;
    // Write UTF-8 BOM so Windows PowerShell 5.1 reads Unicode/Chinese paths safely.
    file.write_all(&[0xEF, 0xBB, 0xBF])
        .and_then(|_| file.write_all(ps_script.as_bytes()))
        .map_err(|e| format!("写入{label}脚本失败: {e}"))?;
    drop(file);

    Command::new("powershell.exe")
        .args([
            "-NoProfile",
            "-NonInteractive",
            "-ExecutionPolicy",
            "Bypass",
            "-WindowStyle",
            "Hidden",
            "-File",
        ])
        .arg(&script_path)
        .creation_flags(CREATE_NO_WINDOW)
        .spawn()
        .map_err(|e| format!("启动{label}脚本失败: {e}"))?;

    // The helper waits for this process to exit before touching any file.
    crate::release_single_instance(app);
    app.exit(0);
    Ok(())
}

/// Where the update helper scripts record the outcome (R3-L-06).
pub(crate) fn update_result_marker_path() -> Option<PathBuf> {
    let config = agentmux_core::config::config_file_path().ok()?;
    Some(
        config
            .parent()?
            .join(agentmux_core::UPDATE_RESULT_MARKER_FILE),
    )
}

/// Reads and removes the outcome of the previous update, if any (R3-L-06).
pub(crate) fn take_update_result_marker() -> Option<agentmux_core::UpdateResultMarker> {
    let path = update_result_marker_path()?;
    let raw = fs::read_to_string(&path).ok()?;
    let _ = fs::remove_file(&path);
    agentmux_core::parse_update_result_marker(&raw)
}

#[cfg(not(windows))]
fn apply_verified_package(
    _app: &AppHandle,
    _kind: InstallKind,
    _downloaded_path: &Path,
    _current_exe: Option<&Path>,
) -> Result<(), String> {
    Err("桌面端自动安装仅支持 Windows 客户端".to_string())
}

pub fn open_release_page_url(raw_url: &str) -> Result<(), String> {
    let trimmed = raw_url.trim();
    if !is_allowed_release_page_url(trimmed, DEFAULT_UPDATE_REPO) {
        return Err("仅允许打开 AgentMux 官方 GitHub 发布页面".to_string());
    }
    let validated = agentmux_core::normalize_external_http_url(trimmed)?;
    crate::win32::open_external_url(&validated)
}

#[cfg(test)]
mod tests {
    use super::*;
    use agentmux_core::GitHubAsset;
    use futures_util::stream;
    use std::time::{SystemTime, UNIX_EPOCH};

    fn unique_temp_file(label: &str) -> PathBuf {
        let nonce = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_nanos())
            .unwrap_or(0);
        std::env::temp_dir().join(format!(
            "agentmux-updater-test-{label}-{}-{nonce}.bin",
            std::process::id()
        ))
    }

    fn sample_selected_and_available() -> (SelectedWindowsAssets, UpdateStatusSnapshot) {
        let asset = GitHubAsset {
            name: "AgentMux_0.2.9_x64_portable.exe".to_string(),
            size: 1024,
            browser_download_url:
                "https://github.com/whr819987540/agentmux/releases/download/v0.2.9/AgentMux_0.2.9_x64_portable.exe"
                    .to_string(),
        };
        let checksums = GitHubAsset {
            name: "SHA256SUMS.txt".to_string(),
            size: 128,
            browser_download_url:
                "https://github.com/whr819987540/agentmux/releases/download/v0.2.9/SHA256SUMS.txt"
                    .to_string(),
        };
        let mut snap = UpdateStatusSnapshot::idle("v0.2.8", InstallKind::Portable, None);
        snap.latest_version = Some("v0.2.9".to_string());
        snap.update_available = true;
        snap.phase = UpdatePhase::Available;
        snap.can_auto_install = true;
        snap.asset_name = Some(asset.name.clone());
        snap.asset_size = Some(asset.size);
        (
            SelectedWindowsAssets {
                asset,
                checksums,
                effective_kind: InstallKind::Portable,
            },
            snap,
        )
    }

    #[test]
    fn updater_prevents_check_and_install_toctou_overlap() {
        let updater = DesktopUpdater::new("v0.2.8", None);
        let (selected, avail_snap) = sample_selected_and_available();
        let (init_guard, _, _) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .expect("initial check must acquire op lock");
        updater.finish_check_success(init_guard, Some(selected), avail_snap);

        // Start a check: concurrent check and concurrent install must both be blocked.
        let (check_guard, prev, checking_snap) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .expect("first check must acquire op lock");
        assert_eq!(checking_snap.phase, UpdatePhase::Checking);

        let concurrent_check = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .expect_err("concurrent check must return active Checking snapshot");
        assert_eq!(concurrent_check.phase, UpdatePhase::Checking);

        let install_during_check = updater
            .try_begin_install()
            .expect_err("install must be rejected while check is in flight");
        assert!(install_during_check.contains("检查更新"));

        // Simulating a check error must transition phase out of Checking into Error
        // and immediately release the operation lock.
        let err_snap = updater.finish_check_error(
            check_guard,
            prev,
            "v0.2.8".to_string(),
            InstallKind::Portable,
            None,
            "network timeout".to_string(),
        );
        assert_eq!(err_snap.phase, UpdatePhase::Error);
        assert_eq!(err_snap.last_error.as_deref(), Some("network timeout"));

        // Now start install: concurrent check must see Downloading and must not mutate state.
        let (mut install_guard, _sel, dl_snap) = updater
            .try_begin_install()
            .expect("install must succeed once check guard is consumed");
        assert_eq!(dl_snap.phase, UpdatePhase::Downloading);

        let check_during_install = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .expect_err("check during install must be rejected with active Downloading snapshot");
        assert_eq!(check_during_install.phase, UpdatePhase::Downloading);

        let double_install = updater
            .try_begin_install()
            .expect_err("duplicate install must be rejected");
        assert!(double_install.contains("进行中"));

        install_guard.mark_completed();
        drop(install_guard);

        // After install finishes/drops, a subsequent check can acquire cleanly.
        let (mut next_check, _, next_snap) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .expect("check must succeed after install guard drops");
        assert_eq!(next_snap.phase, UpdatePhase::Checking);
        next_check.mark_completed();
        drop(next_check);
    }

    #[test]
    fn updater_op_guard_abnormal_drop_recovers_from_checking_to_error() {
        let updater = DesktopUpdater::new("v0.2.8", None);
        let (check_guard, _, checking_snap) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .expect("check must acquire op lock");
        assert_eq!(checking_snap.phase, UpdatePhase::Checking);

        // Dropping without finish/mark_completed simulates task cancellation or panic.
        drop(check_guard);

        let recovered = updater.snapshot();
        assert_eq!(recovered.phase, UpdatePhase::Error);
        assert!(
            recovered.last_error.as_deref().is_some_and(|e| !e.is_empty()),
            "abnormal drop must record an error message"
        );

        // Lock must be released so subsequent checks can proceed.
        let (mut retry_guard, _, retry_snap) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .expect("check must be re-acquirable after abnormal drop");
        assert_eq!(retry_snap.phase, UpdatePhase::Checking);
        retry_guard.mark_completed();
    }

    #[tokio::test]
    async fn download_stream_to_file_writes_all_chunks_and_reports_progress() {
        let dest = unique_temp_file("ok");
        let s = stream::iter(vec![
            Ok::<Vec<u8>, &'static str>(b"hello ".to_vec()),
            Ok(Vec::new()),
            Ok(b"agentmux".to_vec()),
        ]);
        let mut progress = Vec::new();
        let total = download_stream_to_file(
            s,
            &dest,
            1024,
            Duration::from_secs(1),
            Duration::from_secs(5),
            |done| progress.push(done),
        )
        .await
        .expect("download should succeed");

        assert_eq!(total, 14);
        assert_eq!(progress, vec![6, 14]);
        assert_eq!(fs::read(&dest).unwrap(), b"hello agentmux");
        let _ = fs::remove_file(&dest);
    }

    #[tokio::test]
    async fn download_stream_to_file_aborts_on_chunk_idle_timeout_and_removes_partial_file() {
        let dest = unique_temp_file("idle-timeout");
        let s = stream::unfold(0u8, |step| async move {
            match step {
                0 => Some((Ok::<Vec<u8>, &'static str>(b"partial".to_vec()), 1)),
                _ => {
                    tokio::time::sleep(Duration::from_secs(5)).await;
                    None
                }
            }
        });

        let err = download_stream_to_file(
            s,
            &dest,
            1024,
            Duration::from_millis(50),
            Duration::from_secs(5),
            |_| {},
        )
        .await
        .expect_err("stalled download must fail on chunk idle timeout");

        assert!(err.contains("未收到数据"), "unexpected error: {err}");
        assert!(!dest.exists(), "partial file must be cleaned up on idle timeout");
    }

    #[tokio::test]
    async fn download_stream_to_file_does_not_reset_idle_timeout_on_empty_chunks() {
        let dest = unique_temp_file("empty-chunks-idle");
        let s = stream::unfold(0u8, |step| async move {
            if step == 0 {
                return Some((Ok::<Vec<u8>, &'static str>(b"hdr".to_vec()), 1));
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
            Some((Ok::<Vec<u8>, &'static str>(Vec::new()), step.saturating_add(1)))
        });

        let err = download_stream_to_file(
            s,
            &dest,
            1024,
            Duration::from_millis(65),
            Duration::from_secs(5),
            |_| {},
        )
        .await
        .expect_err("empty chunks must not prevent chunk idle timeout");

        assert!(err.contains("未收到数据"), "unexpected error: {err}");
        assert!(!dest.exists(), "partial file must be cleaned up on empty-chunk idle timeout");
    }

    #[tokio::test]
    async fn download_stream_to_file_aborts_on_total_timeout_under_slow_drip() {
        let dest = unique_temp_file("total-timeout");
        let s = stream::unfold(0u32, |step| async move {
            tokio::time::sleep(Duration::from_millis(20)).await;
            Some((Ok::<Vec<u8>, &'static str>(vec![b'x']), step + 1))
        });

        let err = download_stream_to_file(
            s,
            &dest,
            1024,
            Duration::from_millis(500),
            Duration::from_millis(75),
            |_| {},
        )
        .await
        .expect_err("slow-drip download must fail on total duration timeout");

        assert!(err.contains("超时"), "unexpected error: {err}");
        assert!(!dest.exists(), "partial file must be cleaned up on total timeout");
    }

    #[tokio::test]
    async fn download_stream_to_file_rejects_oversize_and_stream_errors() {
        let dest_big = unique_temp_file("oversize");
        let s_big = stream::iter(vec![
            Ok::<Vec<u8>, &'static str>(vec![1u8; 8]),
            Ok(vec![2u8; 8]),
        ]);
        let err = download_stream_to_file(
            s_big,
            &dest_big,
            10,
            Duration::from_secs(1),
            Duration::from_secs(5),
            |_| {},
        )
        .await
        .expect_err("oversize payload must be rejected");
        assert!(err.contains("安全上限"));
        assert!(!dest_big.exists());

        let dest_err = unique_temp_file("stream-err");
        let s_err = stream::iter(vec![
            Ok::<Vec<u8>, &'static str>(b"abc".to_vec()),
            Err("reset by peer"),
        ]);
        let err = download_stream_to_file(
            s_err,
            &dest_err,
            1024,
            Duration::from_secs(1),
            Duration::from_secs(5),
            |_| {},
        )
        .await
        .expect_err("stream error must abort download");
        assert!(err.contains("reset by peer"));
        assert!(!dest_err.exists());
    }
}
