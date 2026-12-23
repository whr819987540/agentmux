use agentmux_core::{
    build_canonical_fallback_release, build_fallback_release_from_checksums,
    evaluate_release,
    is_allowed_download_url, is_allowed_release_page_url, is_newer_version, normalize_tag,
    parse_release_tag_from_redirect_location, parse_sha256_sums, sha256_file_hex,
    should_prompt_user, GitHubRelease, InstallKind, SelectedAssets, UpdatePhase,
    UpdateStatusSnapshot, DEFAULT_GITHUB_API_BASE, DEFAULT_GITHUB_WEB_BASE, DEFAULT_UPDATE_REPO,
};
use futures_util::{Stream, StreamExt};
use reqwest::header::{ACCEPT, LOCATION, USER_AGENT};
use std::fs::{self, File};
use std::io::{BufWriter, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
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

#[derive(Debug, Clone)]
enum UpdaterOp {
    Idle,
    Checking,
    Preparing {
        apply_when_ready: bool,
        cancel: Arc<AtomicBool>,
    },
    Installing,
}

impl UpdaterOp {
    fn is_idle(&self) -> bool {
        matches!(self, Self::Idle)
    }
}

#[derive(Debug, Clone)]
struct PreparedPackage {
    version: String,
    asset_name: String,
    effective_kind: InstallKind,
    downloaded_path: PathBuf,
    current_exe: Option<PathBuf>,
    expected_sha256: String,
}

impl PreparedPackage {
    fn matches(&self, selected: &SelectedAssets, latest_version: Option<&str>) -> bool {
        let target_ver = latest_version.map(normalize_tag).unwrap_or_default();
        !target_ver.is_empty()
            && self.version == target_ver
            && self.asset_name == selected.asset.name
            && self.effective_kind == selected.effective_kind
    }
}

#[derive(Debug)]
enum BeginPrepareOutcome {
    AlreadyReady(UpdateStatusSnapshot),
    AlreadyInProgress(UpdateStatusSnapshot),
    StartDownload {
        guard: OpGuard,
        selected: SelectedAssets,
        snap: UpdateStatusSnapshot,
        cancel: Arc<AtomicBool>,
    },
}

#[derive(Debug)]
enum BeginInstallOutcome {
    PromotedInFlight(UpdateStatusSnapshot),
    ApplyPrepared {
        guard: OpGuard,
        selected: SelectedAssets,
        prepared: PreparedPackage,
        snap: UpdateStatusSnapshot,
    },
    StartDownload {
        guard: OpGuard,
        selected: SelectedAssets,
        snap: UpdateStatusSnapshot,
    },
}

#[derive(Debug)]
enum PrepareCompletion {
    Cancelled(UpdateStatusSnapshot),
    Ready(UpdateStatusSnapshot),
    ApplyNow(UpdateStatusSnapshot),
}

#[derive(Debug)]
enum DownloadStageError {
    Cancelled,
    Failed(String),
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
    selected: RwLock<Option<SelectedAssets>>,
    prepared: RwLock<Option<PreparedPackage>>,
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
            prepared: RwLock::new(None),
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
        if !op_guard.is_idle() {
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
        selected: Option<SelectedAssets>,
        mut snapshot: UpdateStatusSnapshot,
    ) -> UpdateStatusSnapshot {
        let keep_ready = {
            let mut prep_guard = self
                .prepared
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            let still_valid = match (prep_guard.as_ref(), selected.as_ref()) {
                (Some(pkg), Some(sel))
                    if snapshot.update_available
                        && snapshot.can_auto_install
                        && pkg.matches(sel, snapshot.latest_version.as_deref())
                        && pkg.downloaded_path.exists() =>
                {
                    true
                }
                _ => false,
            };
            if !still_valid {
                if let Some(stale) = prep_guard.take() {
                    let _ = fs::remove_file(&stale.downloaded_path);
                }
            }
            still_valid
        };
        if keep_ready {
            snapshot.phase = UpdatePhase::ReadyToInstall;
            let sz = snapshot.asset_size.unwrap_or(snapshot.total_bytes);
            snapshot.downloaded_bytes = sz;
            snapshot.total_bytes = sz;
        }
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

    /// Atomically begins pre-downloading and verifying the update package without exiting
    /// the app (`Idle` -> `Preparing`). Idempotent when the same asset is already downloading
    /// or `ReadyToInstall`.
    fn try_begin_prepare(&self) -> Result<BeginPrepareOutcome, String> {
        let mut op_guard = self
            .op
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let already_preparing = match &*op_guard {
            UpdaterOp::Checking => {
                return Err("正在检查更新，请稍候完成后再安装".to_string());
            }
            UpdaterOp::Installing => {
                return Err("更新正在进行中，请稍候".to_string());
            }
            UpdaterOp::Preparing { cancel, .. } => {
                if cancel.load(Ordering::SeqCst) {
                    return Err("正在取消预下载，请稍候重试".to_string());
                }
                true
            }
            UpdaterOp::Idle => false,
        };
        if already_preparing {
            drop(op_guard);
            return Ok(BeginPrepareOutcome::AlreadyInProgress(self.snapshot()));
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

        let latest_ver = status_guard.latest_version.clone();
        {
            let mut prep_guard = self
                .prepared
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            if let Some(pkg) = prep_guard.as_ref() {
                if pkg.matches(&selected, latest_ver.as_deref()) && pkg.downloaded_path.exists() {
                    status_guard.phase = UpdatePhase::ReadyToInstall;
                    status_guard.last_error = None;
                    let sz = status_guard.asset_size.unwrap_or(status_guard.total_bytes);
                    if status_guard.downloaded_bytes == 0 {
                        status_guard.downloaded_bytes = sz;
                    }
                    status_guard.total_bytes = status_guard.total_bytes.max(status_guard.downloaded_bytes);
                    return Ok(BeginPrepareOutcome::AlreadyReady(status_guard.clone()));
                }
                if let Some(stale) = prep_guard.take() {
                    let _ = fs::remove_file(&stale.downloaded_path);
                }
            }
        }

        let mut dl_snap = status_guard.clone();
        dl_snap.phase = UpdatePhase::Downloading;
        dl_snap.downloaded_bytes = 0;
        dl_snap.total_bytes = selected.asset.size;
        dl_snap.last_error = None;
        *status_guard = dl_snap.clone();

        let cancel = Arc::new(AtomicBool::new(false));
        *op_guard = UpdaterOp::Preparing {
            apply_when_ready: false,
            cancel: cancel.clone(),
        };

        Ok(BeginPrepareOutcome::StartDownload {
            guard: OpGuard {
                op: self.op.clone(),
                status: self.status.clone(),
                app: None,
                completed: false,
            },
            selected,
            snap: dl_snap,
            cancel,
        })
    }

    /// Atomically transitions from `Idle` -> `Installing`, fast-paths a verified prepared
    /// package (`ReadyToInstall`), or promotes an in-flight `Preparing` download so it installs
    /// immediately upon verification without downloading twice.
    fn try_begin_install(&self) -> Result<BeginInstallOutcome, String> {
        let mut op_guard = self
            .op
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let promoted = match &mut *op_guard {
            UpdaterOp::Checking => {
                return Err("正在检查更新，请稍候完成后再安装".to_string());
            }
            UpdaterOp::Installing => {
                return Err("更新正在进行中，请稍候".to_string());
            }
            UpdaterOp::Preparing {
                apply_when_ready,
                cancel,
            } => {
                if cancel.load(Ordering::SeqCst) {
                    return Err("正在取消预下载，请稍候重试".to_string());
                }
                *apply_when_ready = true;
                true
            }
            UpdaterOp::Idle => false,
        };
        if promoted {
            drop(op_guard);
            return Ok(BeginInstallOutcome::PromotedInFlight(self.snapshot()));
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

        let latest_ver = status_guard.latest_version.clone();
        let ready_pkg = {
            let mut prep_guard = self
                .prepared
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            let matches = prep_guard
                .as_ref()
                .is_some_and(|p| p.matches(&selected, latest_ver.as_deref()) && p.downloaded_path.exists());
            if matches {
                prep_guard.take()
            } else {
                if let Some(stale) = prep_guard.take() {
                    let _ = fs::remove_file(&stale.downloaded_path);
                }
                None
            }
        };

        if let Some(prepared) = ready_pkg {
            let mut ver_snap = status_guard.clone();
            ver_snap.phase = UpdatePhase::Verifying;
            ver_snap.last_error = None;
            *status_guard = ver_snap.clone();
            *op_guard = UpdaterOp::Installing;

            return Ok(BeginInstallOutcome::ApplyPrepared {
                guard: OpGuard {
                    op: self.op.clone(),
                    status: self.status.clone(),
                    app: None,
                    completed: false,
                },
                selected,
                prepared,
                snap: ver_snap,
            });
        }

        let mut dl_snap = status_guard.clone();
        dl_snap.phase = UpdatePhase::Downloading;
        dl_snap.downloaded_bytes = 0;
        dl_snap.total_bytes = selected.asset.size;
        dl_snap.last_error = None;
        *status_guard = dl_snap.clone();
        *op_guard = UpdaterOp::Installing;

        Ok(BeginInstallOutcome::StartDownload {
            guard: OpGuard {
                op: self.op.clone(),
                status: self.status.clone(),
                app: None,
                completed: false,
            },
            selected,
            snap: dl_snap,
        })
    }

    /// Atomically decides what to do once `prepare_desktop_update` finishes downloading and
    /// verifying: discard if cancelled, install immediately if promoted by `start_desktop_update`,
    /// or stage as `ReadyToInstall`.
    fn complete_prepare_or_promote(
        &self,
        prepared: PreparedPackage,
        downloaded_bytes: u64,
        total_bytes: u64,
    ) -> PrepareCompletion {
        let mut op_guard = self
            .op
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        let mut status_guard = self
            .status
            .write()
            .unwrap_or_else(|poisoned| poisoned.into_inner());

        let (is_preparing, apply_now, is_cancelled) = match &*op_guard {
            UpdaterOp::Preparing {
                apply_when_ready,
                cancel,
            } => (true, *apply_when_ready, cancel.load(Ordering::SeqCst)),
            _ => (false, false, false),
        };
        if !is_preparing {
            let _ = fs::remove_file(&prepared.downloaded_path);
            return PrepareCompletion::Cancelled(status_guard.clone());
        }
        if is_cancelled {
            let _ = fs::remove_file(&prepared.downloaded_path);
            status_guard.phase = if status_guard.update_available {
                UpdatePhase::Available
            } else {
                UpdatePhase::Idle
            };
            status_guard.downloaded_bytes = 0;
            status_guard.last_error = None;
            return PrepareCompletion::Cancelled(status_guard.clone());
        }
        if apply_now {
            *op_guard = UpdaterOp::Installing;
            status_guard.phase = UpdatePhase::Installing;
            status_guard.downloaded_bytes = downloaded_bytes;
            status_guard.total_bytes = total_bytes.max(downloaded_bytes);
            status_guard.last_error = None;
            return PrepareCompletion::ApplyNow(status_guard.clone());
        }
        {
            let mut prep_guard = self
                .prepared
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            if let Some(old) = prep_guard.replace(prepared) {
                let _ = fs::remove_file(&old.downloaded_path);
            }
        }
        status_guard.phase = UpdatePhase::ReadyToInstall;
        status_guard.downloaded_bytes = downloaded_bytes;
        status_guard.total_bytes = total_bytes.max(downloaded_bytes);
        status_guard.last_error = None;
        PrepareCompletion::Ready(status_guard.clone())
    }

    /// Cancels an in-flight `Preparing` download (unless already promoted to install) or
    /// discards a staged `ReadyToInstall` package and deletes its file from disk.
    fn cancel_prepared(&self) -> Option<UpdateStatusSnapshot> {
        let op_guard = self
            .op
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        match &*op_guard {
            UpdaterOp::Preparing {
                apply_when_ready,
                cancel,
            } => {
                if !*apply_when_ready {
                    cancel.store(true, Ordering::SeqCst);
                }
                None
            }
            UpdaterOp::Idle => {
                let removed = {
                    let mut prep_guard = self
                        .prepared
                        .write()
                        .unwrap_or_else(|poisoned| poisoned.into_inner());
                    prep_guard.take()
                };
                if let Some(pkg) = removed {
                    let _ = fs::remove_file(&pkg.downloaded_path);
                    let mut status_guard = self
                        .status
                        .write()
                        .unwrap_or_else(|poisoned| poisoned.into_inner());
                    if status_guard.phase == UpdatePhase::ReadyToInstall {
                        status_guard.phase = if status_guard.update_available {
                            UpdatePhase::Available
                        } else {
                            UpdatePhase::Idle
                        };
                        status_guard.downloaded_bytes = 0;
                        status_guard.last_error = None;
                        return Some(status_guard.clone());
                    }
                }
                None
            }
            UpdaterOp::Checking | UpdaterOp::Installing => None,
        }
    }

    fn finish_prepare_cancelled(&self, app: &AppHandle) {
        let next = {
            let mut status_guard = self
                .status
                .write()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            status_guard.phase = if status_guard.update_available {
                UpdatePhase::Available
            } else {
                UpdatePhase::Idle
            };
            status_guard.downloaded_bytes = 0;
            status_guard.last_error = None;
            status_guard.clone()
        };
        let _ = app.emit(UPDATE_EVENT_NAME, &next);
    }
}

pub fn current_app_version(app: &AppHandle) -> String {
    normalize_tag(&app.package_info().version.to_string())
}

#[cfg(target_os = "linux")]
pub fn detect_current_install_kind() -> InstallKind {
    crate::win32::installed_program().map_or(InstallKind::Unmanaged, |(kind, _)| kind)
}

#[cfg(not(target_os = "linux"))]
pub fn detect_current_install_kind() -> InstallKind {
    match std::env::current_exe() {
        Ok(exe) => {
            let has_uninstaller = exe
                .parent()
                .map(|dir| dir.join("uninstall.exe").exists())
                .unwrap_or(false);
            agentmux_core::detect_install_kind(&exe, has_uninstaller)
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

fn build_github_no_redirect_client() -> Result<reqwest::Client, String> {
    reqwest::Client::builder()
        .connect_timeout(GITHUB_CONNECT_TIMEOUT)
        .tcp_keepalive(Some(GITHUB_TCP_KEEPALIVE))
        .redirect(reqwest::redirect::Policy::none())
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
    match fetch_latest_release_from_api(current_version).await {
        Ok(rel) => Ok(rel),
        Err(api_err) => match fetch_latest_release_from_web(current_version).await {
            Ok(web_rel) => Ok(web_rel),
            Err(_) => Err(api_err),
        },
    }
}

async fn fetch_latest_release_from_api(current_version: &str) -> Result<GitHubRelease, String> {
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

enum ChecksumsFetchOutcome {
    Loaded(String),
    NotFound,
    TransientError,
}

async fn fetch_checksums_once(
    client: &reqwest::Client,
    checksums_url: &str,
    current_version: &str,
) -> ChecksumsFetchOutcome {
    let Ok(Ok(sums_resp)) = tokio::time::timeout(
        CHECKSUMS_REQUEST_TIMEOUT,
        client
            .get(checksums_url)
            .timeout(CHECKSUMS_REQUEST_TIMEOUT)
            .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
            .send(),
    )
    .await
    else {
        return ChecksumsFetchOutcome::TransientError;
    };

    if sums_resp.status() == reqwest::StatusCode::NOT_FOUND {
        return ChecksumsFetchOutcome::NotFound;
    }
    let len_ok = sums_resp
        .content_length()
        .is_none_or(|len| len <= MAX_CHECKSUMS_BYTES as u64);
    if !sums_resp.status().is_success() || !len_ok {
        return ChecksumsFetchOutcome::TransientError;
    }
    let Ok(Ok(bytes)) =
        tokio::time::timeout(CHECKSUMS_REQUEST_TIMEOUT, sums_resp.bytes()).await
    else {
        return ChecksumsFetchOutcome::TransientError;
    };
    if bytes.len() > MAX_CHECKSUMS_BYTES {
        return ChecksumsFetchOutcome::TransientError;
    }
    let text = String::from_utf8_lossy(&bytes).into_owned();
    if parse_sha256_sums(&text).is_empty() {
        return ChecksumsFetchOutcome::TransientError;
    }
    ChecksumsFetchOutcome::Loaded(text)
}

/// Fallback version check via `https://github.com/<repo>/releases/latest` 302 redirect,
/// which is not subject to the unauthenticated `api.github.com` 60 req/hr rate limit.
async fn fetch_latest_release_from_web(current_version: &str) -> Result<GitHubRelease, String> {
    let latest_url = format!("{DEFAULT_GITHUB_WEB_BASE}/{DEFAULT_UPDATE_REPO}/releases/latest");
    let no_redirect_client = build_github_no_redirect_client()?;

    let resp = tokio::time::timeout(
        API_REQUEST_TIMEOUT,
        no_redirect_client
            .get(&latest_url)
            .timeout(API_REQUEST_TIMEOUT)
            .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
            .send(),
    )
    .await
    .map_err(|_| "连接 GitHub Releases 跳转页超时".to_string())?
    .map_err(|err| format!("连接 GitHub Releases 跳转页失败: {err}"))?;

    if !resp.status().is_redirection() {
        return Err(format!(
            "GitHub Releases 跳转页返回 HTTP {}",
            resp.status().as_u16()
        ));
    }
    let location = resp
        .headers()
        .get(LOCATION)
        .and_then(|v| v.to_str().ok())
        .ok_or_else(|| "GitHub Releases 跳转页缺少 Location 响应头".to_string())?;

    let (tag, release_url) =
        parse_release_tag_from_redirect_location(location, &latest_url, DEFAULT_UPDATE_REPO)?;
    if !is_allowed_download_url(&release_url) {
        return Err("GitHub Releases 跳转目标不在受信任域名内".to_string());
    }

    if is_newer_version(current_version, &tag) {
        let checksums_url = format!(
            "{DEFAULT_GITHUB_WEB_BASE}/{DEFAULT_UPDATE_REPO}/releases/download/{tag}/SHA256SUMS.txt"
        );
        let outcome = if is_allowed_download_url(&checksums_url) {
            if let Ok(client) = build_github_client() {
                match fetch_checksums_once(&client, &checksums_url, current_version).await {
                    ChecksumsFetchOutcome::TransientError => {
                        tokio::time::sleep(Duration::from_millis(300)).await;
                        fetch_checksums_once(&client, &checksums_url, current_version).await
                    }
                    other => other,
                }
            } else {
                ChecksumsFetchOutcome::TransientError
            }
        } else {
            ChecksumsFetchOutcome::NotFound
        };

        return match outcome {
            ChecksumsFetchOutcome::Loaded(text) => Ok(build_fallback_release_from_checksums(
                DEFAULT_GITHUB_WEB_BASE,
                DEFAULT_UPDATE_REPO,
                &tag,
                &release_url,
                Some(&text),
            )),
            ChecksumsFetchOutcome::NotFound => Ok(build_fallback_release_from_checksums(
                DEFAULT_GITHUB_WEB_BASE,
                DEFAULT_UPDATE_REPO,
                &tag,
                &release_url,
                None,
            )),
            ChecksumsFetchOutcome::TransientError => {
                Ok(build_canonical_fallback_release(
                    DEFAULT_GITHUB_WEB_BASE,
                    DEFAULT_UPDATE_REPO,
                    &tag,
                    &release_url,
                ))
            }
        };
    }

    Ok(build_fallback_release_from_checksums(
        DEFAULT_GITHUB_WEB_BASE,
        DEFAULT_UPDATE_REPO,
        &tag,
        &release_url,
        None,
    ))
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

pub fn start_prepare_impl(app: AppHandle) -> Result<(), String> {
    let updater = app.state::<AppState>().updater.clone();
    match updater.try_begin_prepare()? {
        BeginPrepareOutcome::AlreadyReady(snap) | BeginPrepareOutcome::AlreadyInProgress(snap) => {
            let _ = app.emit(UPDATE_EVENT_NAME, &snap);
            Ok(())
        }
        BeginPrepareOutcome::StartDownload {
            mut guard,
            selected,
            snap,
            cancel,
        } => {
            guard.attach_app(app.clone());
            let _ = app.emit(UPDATE_EVENT_NAME, &snap);

            tauri::async_runtime::spawn(async move {
                let mut guard = guard;
                match download_and_verify_package(&app, &updater, &selected, Some(&cancel)).await {
                    Ok((prepared, downloaded, total)) => {
                        match updater.complete_prepare_or_promote(
                            prepared.clone(),
                            downloaded,
                            total,
                        ) {
                            PrepareCompletion::Cancelled(snap)
                            | PrepareCompletion::Ready(snap) => {
                                let _ = app.emit(UPDATE_EVENT_NAME, &snap);
                                guard.mark_completed();
                            }
                            PrepareCompletion::ApplyNow(snap) => {
                                let _ = app.emit(UPDATE_EVENT_NAME, &snap);
                                if let Err(err) = apply_verified_package(
                                    &app,
                                    prepared.effective_kind,
                                    &prepared.downloaded_path,
                                    prepared.current_exe.as_deref(),
                                ) {
                                    let _ = fs::remove_file(&prepared.downloaded_path);
                                    let mut fail_snap = updater.snapshot();
                                    fail_snap.phase = UpdatePhase::Error;
                                    fail_snap.last_error = Some(err);
                                    updater.set_status_and_emit(&app, fail_snap);
                                }
                                guard.mark_completed();
                            }
                        }
                    }
                    Err(DownloadStageError::Cancelled) => {
                        updater.finish_prepare_cancelled(&app);
                        guard.mark_completed();
                    }
                    Err(DownloadStageError::Failed(err)) => {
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
    }
}

pub fn cancel_prepared_impl(app: AppHandle) -> Result<(), String> {
    let updater = app.state::<AppState>().updater.clone();
    if let Some(snap) = updater.cancel_prepared() {
        let _ = app.emit(UPDATE_EVENT_NAME, &snap);
    }
    Ok(())
}

pub fn start_install_impl(app: AppHandle) -> Result<(), String> {
    let updater = app.state::<AppState>().updater.clone();
    match updater.try_begin_install()? {
        BeginInstallOutcome::PromotedInFlight(snap) => {
            let _ = app.emit(UPDATE_EVENT_NAME, &snap);
            Ok(())
        }
        BeginInstallOutcome::ApplyPrepared {
            mut guard,
            selected,
            prepared,
            snap,
        } => {
            guard.attach_app(app.clone());
            let _ = app.emit(UPDATE_EVENT_NAME, &snap);

            tauri::async_runtime::spawn(async move {
                let mut guard = guard;
                let res = run_apply_prepared_or_fallback(&app, &updater, selected, prepared).await;
                if let Err(err) = res {
                    let mut fail_snap = updater.snapshot();
                    fail_snap.phase = UpdatePhase::Error;
                    fail_snap.last_error = Some(err);
                    updater.set_status_and_emit(&app, fail_snap);
                }
                guard.mark_completed();
            });
            Ok(())
        }
        BeginInstallOutcome::StartDownload {
            mut guard,
            selected,
            snap,
        } => {
            guard.attach_app(app.clone());
            let _ = app.emit(UPDATE_EVENT_NAME, &snap);

            tauri::async_runtime::spawn(async move {
                let mut guard = guard;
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
    }
}

async fn download_stream_to_file_cancellable<S, B, E, F>(
    stream: S,
    dest_path: &Path,
    max_bytes: u64,
    chunk_idle_timeout: Duration,
    total_timeout: Duration,
    cancel: Option<&AtomicBool>,
    mut on_progress: F,
) -> Result<u64, DownloadStageError>
where
    S: Stream<Item = Result<B, E>>,
    B: AsRef<[u8]>,
    E: std::fmt::Display,
    F: FnMut(u64),
{
    let is_cancelled = || cancel.is_some_and(|c| c.load(Ordering::SeqCst));
    if is_cancelled() {
        return Err(DownloadStageError::Cancelled);
    }

    let file = File::create(dest_path).map_err(|e| {
        DownloadStageError::Failed(format!("无法写入更新临时文件 ({}): {e}", dest_path.display()))
    })?;
    let mut writer = BufWriter::new(file);

    let mut stream = std::pin::pin!(stream);
    let mut downloaded: u64 = 0;
    let start = tokio::time::Instant::now();
    let total_deadline = start + total_timeout;
    let mut idle_deadline = start + chunk_idle_timeout;

    let res: Result<(), DownloadStageError> = loop {
        if is_cancelled() {
            break Err(DownloadStageError::Cancelled);
        }
        let now = tokio::time::Instant::now();
        if now >= total_deadline {
            break Err(DownloadStageError::Failed(format!(
                "下载更新包超时（超过 {} 秒未完成），请检查网络后重试",
                total_timeout.as_secs()
            )));
        }
        if now >= idle_deadline {
            break Err(DownloadStageError::Failed(format!(
                "下载更新包超时（{} 秒未收到数据），请检查网络后重试",
                chunk_idle_timeout.as_secs()
            )));
        }
        let step_deadline = if cancel.is_some() {
            idle_deadline
                .min(total_deadline)
                .min(now + Duration::from_millis(250))
        } else {
            idle_deadline.min(total_deadline)
        };

        let next_item = match tokio::time::timeout_at(step_deadline, stream.next()).await {
            Ok(item) => item,
            Err(_) => {
                if is_cancelled() {
                    break Err(DownloadStageError::Cancelled);
                }
                let now_after = tokio::time::Instant::now();
                if now_after >= total_deadline {
                    break Err(DownloadStageError::Failed(format!(
                        "下载更新包超时（超过 {} 秒未完成），请检查网络后重试",
                        total_timeout.as_secs()
                    )));
                }
                if now_after >= idle_deadline {
                    break Err(DownloadStageError::Failed(format!(
                        "下载更新包超时（{} 秒未收到数据），请检查网络后重试",
                        chunk_idle_timeout.as_secs()
                    )));
                }
                continue;
            }
        };

        let Some(chunk_res) = next_item else {
            break Ok(());
        };

        let chunk = match chunk_res {
            Ok(c) => c,
            Err(e) => break Err(DownloadStageError::Failed(format!("下载中断: {e}"))),
        };
        let bytes = chunk.as_ref();
        if bytes.is_empty() {
            continue;
        }
        idle_deadline = tokio::time::Instant::now() + chunk_idle_timeout;
        downloaded = downloaded.saturating_add(bytes.len() as u64);
        if downloaded > max_bytes {
            break Err(DownloadStageError::Failed("更新包体积超出安全上限".to_string()));
        }
        if let Err(e) = writer.write_all(bytes) {
            break Err(DownloadStageError::Failed(format!("写入更新包失败: {e}")));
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
        return Err(DownloadStageError::Failed(format!("落盘更新包失败: {e}")));
    }
    drop(writer);

    Ok(downloaded)
}

#[cfg(test)]
async fn download_stream_to_file<S, B, E, F>(
    stream: S,
    dest_path: &Path,
    max_bytes: u64,
    chunk_idle_timeout: Duration,
    total_timeout: Duration,
    on_progress: F,
) -> Result<u64, String>
where
    S: Stream<Item = Result<B, E>>,
    B: AsRef<[u8]>,
    E: std::fmt::Display,
    F: FnMut(u64),
{
    download_stream_to_file_cancellable(
        stream,
        dest_path,
        max_bytes,
        chunk_idle_timeout,
        total_timeout,
        None,
        on_progress,
    )
    .await
    .map_err(|err| match err {
        DownloadStageError::Cancelled => "下载已取消".to_string(),
        DownloadStageError::Failed(msg) => msg,
    })
}

async fn download_and_verify_package(
    app: &AppHandle,
    updater: &DesktopUpdater,
    selected: &SelectedAssets,
    cancel: Option<&AtomicBool>,
) -> Result<(PreparedPackage, u64, u64), DownloadStageError> {
    let is_cancelled = || cancel.is_some_and(|c| c.load(Ordering::SeqCst));
    if is_cancelled() {
        return Err(DownloadStageError::Cancelled);
    }

    if !is_allowed_download_url(&selected.asset.browser_download_url)
        || !is_allowed_download_url(&selected.checksums.browser_download_url)
    {
        return Err(DownloadStageError::Failed(
            "更新下载地址不在受信任的 GitHub 域名范围内".to_string(),
        ));
    }

    let current_version = current_app_version(app);
    let client = build_github_client().map_err(DownloadStageError::Failed)?;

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
        DownloadStageError::Failed(format!(
            "下载 SHA256SUMS.txt 超时（{} 秒未收到响应）",
            CHECKSUMS_REQUEST_TIMEOUT.as_secs()
        ))
    })?
    .map_err(|e| DownloadStageError::Failed(format!("下载 SHA256SUMS.txt 失败: {e}")))?;

    if is_cancelled() {
        return Err(DownloadStageError::Cancelled);
    }
    if !sums_resp.status().is_success() {
        return Err(DownloadStageError::Failed(format!(
            "下载 SHA256SUMS.txt 返回 HTTP {}",
            sums_resp.status().as_u16()
        )));
    }
    if let Some(len) = sums_resp.content_length() {
        if len > MAX_CHECKSUMS_BYTES as u64 {
            return Err(DownloadStageError::Failed(
                "SHA256SUMS.txt 文件异常过大".to_string(),
            ));
        }
    }
    let sums_bytes = tokio::time::timeout(CHECKSUMS_REQUEST_TIMEOUT, sums_resp.bytes())
        .await
        .map_err(|_| {
            DownloadStageError::Failed(format!(
                "读取 SHA256SUMS.txt 超时（{} 秒未完成）",
                CHECKSUMS_REQUEST_TIMEOUT.as_secs()
            ))
        })?
        .map_err(|e| DownloadStageError::Failed(format!("读取 SHA256SUMS.txt 失败: {e}")))?;
    if is_cancelled() {
        return Err(DownloadStageError::Cancelled);
    }
    if sums_bytes.len() > MAX_CHECKSUMS_BYTES {
        return Err(DownloadStageError::Failed(
            "SHA256SUMS.txt 文件异常过大".to_string(),
        ));
    }
    let sums_text = String::from_utf8_lossy(&sums_bytes);
    let sums = parse_sha256_sums(&sums_text);
    let expected_sha = sums.get(&selected.asset.name).cloned().ok_or_else(|| {
        DownloadStageError::Failed(format!(
            "SHA256SUMS.txt 中未找到 {} 的校验值",
            selected.asset.name
        ))
    })?;

    // 2. Prepare destination file path
    let (dest_path, current_exe_opt) =
        prepare_download_path(selected).map_err(DownloadStageError::Failed)?;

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
        DownloadStageError::Failed(format!(
            "下载更新包超时（{} 秒未收到服务端响应），请检查网络后重试",
            ASSET_RESPONSE_TIMEOUT.as_secs()
        ))
    })?
    .map_err(|e| DownloadStageError::Failed(format!("下载更新包失败: {e}")))?;

    if is_cancelled() {
        return Err(DownloadStageError::Cancelled);
    }
    if !asset_resp.status().is_success() {
        return Err(DownloadStageError::Failed(format!(
            "下载更新包返回 HTTP {}",
            asset_resp.status().as_u16()
        )));
    }
    let total_bytes = asset_resp.content_length().unwrap_or(selected.asset.size);
    if total_bytes > MAX_DOWNLOAD_BYTES {
        return Err(DownloadStageError::Failed(
            "更新包体积超出安全上限".to_string(),
        ));
    }

    let mut last_emit = Instant::now();
    let mut last_bytes: u64 = 0;
    let downloaded = download_stream_to_file_cancellable(
        asset_resp.bytes_stream(),
        &dest_path,
        MAX_DOWNLOAD_BYTES,
        ASSET_CHUNK_IDLE_TIMEOUT,
        ASSET_TOTAL_DOWNLOAD_TIMEOUT,
        cancel,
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

    if is_cancelled() {
        let _ = fs::remove_file(&dest_path);
        return Err(DownloadStageError::Cancelled);
    }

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
            DownloadStageError::Failed(format!("校验更新包 SHA-256 任务异常: {e}"))
        })?
        .map_err(|e| {
            let _ = fs::remove_file(&dest_path);
            DownloadStageError::Failed(format!("计算更新包 SHA-256 失败: {e}"))
        })?;
    if !actual_sha.eq_ignore_ascii_case(&expected_sha) {
        let _ = fs::remove_file(&dest_path);
        return Err(DownloadStageError::Failed(format!(
            "SHA-256 校验失败（已中止安装）: 实际 {actual_sha}, 预期 {expected_sha}"
        )));
    }
    if is_cancelled() {
        let _ = fs::remove_file(&dest_path);
        return Err(DownloadStageError::Cancelled);
    }

    let version = updater
        .snapshot()
        .latest_version
        .map(|v| normalize_tag(&v))
        .unwrap_or_default();

    Ok((
        PreparedPackage {
            version,
            asset_name: selected.asset.name.clone(),
            effective_kind: selected.effective_kind,
            downloaded_path: dest_path,
            current_exe: current_exe_opt,
            expected_sha256: expected_sha,
        },
        downloaded,
        total_bytes.max(downloaded),
    ))
}

async fn run_install_task(
    app: &AppHandle,
    updater: &DesktopUpdater,
    selected: SelectedAssets,
) -> Result<(), String> {
    let (prepared, _, _) = download_and_verify_package(app, updater, &selected, None)
        .await
        .map_err(|err| match err {
            DownloadStageError::Cancelled => "更新已取消".to_string(),
            DownloadStageError::Failed(msg) => msg,
        })?;

    // 5. Launch installer or swap portable binary
    let mut installing = updater.snapshot();
    installing.phase = UpdatePhase::Installing;
    updater.set_status_and_emit(app, installing);

    if let Err(err) = apply_verified_package(
        app,
        prepared.effective_kind,
        &prepared.downloaded_path,
        prepared.current_exe.as_deref(),
    ) {
        let _ = fs::remove_file(&prepared.downloaded_path);
        return Err(err);
    }

    Ok(())
}

async fn run_apply_prepared_or_fallback(
    app: &AppHandle,
    updater: &DesktopUpdater,
    selected: SelectedAssets,
    prepared: PreparedPackage,
) -> Result<(), String> {
    let hash_path = prepared.downloaded_path.clone();
    let verified = tauri::async_runtime::spawn_blocking(move || sha256_file_hex(&hash_path))
        .await
        .ok()
        .and_then(Result::ok)
        .is_some_and(|actual| actual.eq_ignore_ascii_case(&prepared.expected_sha256));

    if !verified {
        let _ = fs::remove_file(&prepared.downloaded_path);
        let mut redownload = updater.snapshot();
        redownload.phase = UpdatePhase::Downloading;
        redownload.downloaded_bytes = 0;
        redownload.total_bytes = selected.asset.size;
        redownload.last_error = None;
        updater.set_status_and_emit(app, redownload);
        return run_install_task(app, updater, selected).await;
    }

    let mut installing = updater.snapshot();
    installing.phase = UpdatePhase::Installing;
    updater.set_status_and_emit(app, installing);

    if let Err(err) = apply_verified_package(
        app,
        prepared.effective_kind,
        &prepared.downloaded_path,
        prepared.current_exe.as_deref(),
    ) {
        let _ = fs::remove_file(&prepared.downloaded_path);
        return Err(err);
    }

    Ok(())
}

fn prepare_download_path(
    selected: &SelectedAssets,
) -> Result<(PathBuf, Option<PathBuf>), String> {
    // Both are replaced in place, so the download is staged next to the running file.
    if matches!(
        selected.effective_kind,
        InstallKind::Portable | InstallKind::AppImage
    ) {
        #[cfg(target_os = "linux")]
        let (_, current_exe) = crate::win32::installed_program()?;
        #[cfg(not(target_os = "linux"))]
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

    // /tmp is shared between users on Linux: a package that is installed as root must not be
    // staged where someone else could swap it after the checksum check.
    #[cfg(target_os = "linux")]
    let update_dir = gtk::glib::user_cache_dir().join("agentmux").join("update");
    #[cfg(not(target_os = "linux"))]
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
        InstallKind::AppImage | InstallKind::Deb | InstallKind::Unmanaged => {
            return Err("更新包不适用于 Windows".to_string())
        }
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

/// Installs the package in this process (replacing a running program is fine on Linux) and
/// starts the new version once this one has exited.
#[cfg(target_os = "linux")]
fn apply_verified_package(
    app: &AppHandle,
    kind: InstallKind,
    downloaded_path: &Path,
    _current_exe: Option<&Path>,
) -> Result<(), String> {
    // Before installing: afterwards /proc/self/exe points to a deleted file.
    let (_, program) = crate::win32::installed_program()?;
    match kind {
        InstallKind::AppImage => replace_appimage(downloaded_path, &program)?,
        // Waits for the password dialog, so tell the runtime this thread is blocked.
        InstallKind::Deb => {
            tokio::task::block_in_place(|| install_deb(downloaded_path))?;
            let _ = fs::remove_file(downloaded_path);
        }
        _ => return Err("当前安装方式不支持自动更新，请前往 GitHub 手动下载".to_string()),
    }

    if let Some(marker_path) = update_result_marker_path() {
        let marker = agentmux_core::UpdateResultMarker {
            status: "ok".to_string(),
            code: Some(0),
            kind: String::new(),
            message: String::new(),
        };
        let _ = fs::write(marker_path, marker.to_file_text());
    }
    crate::win32::relaunch_after_exit(&program)
        .map_err(|e| format!("新版本已安装，请手动重新启动 AgentMux（{e}）"))?;
    crate::release_single_instance(app);
    app.exit(0);
    Ok(())
}

/// Swaps the AppImage at `target` for the verified download staged in the same directory.
/// The running instance keeps using the old file until it exits.
#[cfg(target_os = "linux")]
fn replace_appimage(staged: &Path, target: &Path) -> Result<(), String> {
    use std::os::unix::fs::PermissionsExt;

    let mode = fs::metadata(target).map_or(0o755, |m| m.permissions().mode() | 0o100);
    fs::set_permissions(staged, fs::Permissions::from_mode(mode))
        .and_then(|()| fs::rename(staged, target))
        .map_err(|e| format!("替换 AppImage 失败 ({}): {e}", target.display()))
}

/// Installs the `.deb` with administrator rights (the desktop shows its password dialog).
#[cfg(target_os = "linux")]
fn install_deb(package: &Path) -> Result<(), String> {
    let output = crate::win32::system_command("pkexec")
        .args(["/usr/bin/apt-get", "install", "-y", "--only-upgrade"])
        .arg(package)
        .stdin(std::process::Stdio::null())
        .output()
        .map_err(|e| format!("无法请求管理员权限（pkexec）: {e}"))?;
    match output.status.code() {
        Some(0) => Ok(()),
        Some(126) => Err("更新已取消（未授予管理员权限）".to_string()),
        Some(127) => Err(
            "无法获得管理员权限（没有可用的 polkit 认证窗口），请前往 GitHub 下载 .deb 后用 sudo apt install 安装"
                .to_string(),
        ),
        code => {
            let stderr = String::from_utf8_lossy(&output.stderr);
            let detail = stderr.lines().rev().find(|l| !l.trim().is_empty()).unwrap_or("");
            Err(format!(
                "安装 deb 失败（退出码 {}）: {}",
                code.map_or("未知".to_string(), |c| c.to_string()),
                detail.trim()
            ))
        }
    }
}

#[cfg(not(any(windows, target_os = "linux")))]
fn apply_verified_package(
    _app: &AppHandle,
    _kind: InstallKind,
    _downloaded_path: &Path,
    _current_exe: Option<&Path>,
) -> Result<(), String> {
    Err("当前平台不支持自动安装".to_string())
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

    fn sample_selected_and_available() -> (SelectedAssets, UpdateStatusSnapshot) {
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
            SelectedAssets {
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
        let BeginInstallOutcome::StartDownload {
            guard: mut install_guard,
            snap: dl_snap,
            ..
        } = updater
            .try_begin_install()
            .expect("install must succeed once check guard is consumed")
        else {
            panic!("expected StartDownload when nothing was prepared");
        };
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

    #[test]
    fn prepare_stages_ready_to_install_and_fast_paths_subsequent_install() {
        let updater = DesktopUpdater::new("v0.2.8", None);
        let (selected, avail_snap) = sample_selected_and_available();
        let (init_guard, _, _) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .unwrap();
        updater.finish_check_success(init_guard, Some(selected.clone()), avail_snap);

        let BeginPrepareOutcome::StartDownload {
            mut guard,
            snap,
            ..
        } = updater.try_begin_prepare().unwrap()
        else {
            panic!("expected StartDownload for first prepare");
        };
        assert_eq!(snap.phase, UpdatePhase::Downloading);

        // Idempotent second prepare while downloading.
        assert!(matches!(
            updater.try_begin_prepare().unwrap(),
            BeginPrepareOutcome::AlreadyInProgress(_)
        ));

        let staged_file = unique_temp_file("prepared-fastpath");
        fs::write(&staged_file, b"verified-installer").unwrap();
        let pkg = PreparedPackage {
            version: "v0.2.9".to_string(),
            asset_name: selected.asset.name.clone(),
            effective_kind: selected.effective_kind,
            downloaded_path: staged_file.clone(),
            current_exe: None,
            expected_sha256: "deadbeef".to_string(),
        };
        let PrepareCompletion::Ready(ready_snap) =
            updater.complete_prepare_or_promote(pkg, 1024, 1024)
        else {
            panic!("expected Ready completion");
        };
        assert_eq!(ready_snap.phase, UpdatePhase::ReadyToInstall);
        guard.mark_completed();
        drop(guard);

        // Subsequent prepare is a no-op returning AlreadyReady.
        assert!(matches!(
            updater.try_begin_prepare().unwrap(),
            BeginPrepareOutcome::AlreadyReady(s) if s.phase == UpdatePhase::ReadyToInstall
        ));

        // Subsequent install fast-paths using the prepared package.
        let BeginInstallOutcome::ApplyPrepared {
            guard: mut install_guard,
            prepared,
            snap: ver_snap,
            ..
        } = updater.try_begin_install().unwrap()
        else {
            panic!("expected ApplyPrepared fast path");
        };
        assert_eq!(ver_snap.phase, UpdatePhase::Verifying);
        assert_eq!(prepared.downloaded_path, staged_file);
        install_guard.mark_completed();
        drop(install_guard);
        let _ = fs::remove_file(&staged_file);
    }

    #[test]
    fn install_during_prepare_promotes_in_flight_task_without_redownload() {
        let updater = DesktopUpdater::new("v0.2.8", None);
        let (selected, avail_snap) = sample_selected_and_available();
        let (init_guard, _, _) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .unwrap();
        updater.finish_check_success(init_guard, Some(selected.clone()), avail_snap);

        let BeginPrepareOutcome::StartDownload {
            mut guard, ..
        } = updater.try_begin_prepare().unwrap()
        else {
            panic!("expected StartDownload");
        };

        // Server finished first and triggered start_desktop_update while prepare is in flight.
        assert!(matches!(
            updater.try_begin_install().unwrap(),
            BeginInstallOutcome::PromotedInFlight(_)
        ));

        // Cancelling after promotion must be ignored so the promoted install completes.
        assert!(updater.cancel_prepared().is_none());

        let staged_file = unique_temp_file("prepared-promoted");
        fs::write(&staged_file, b"verified-installer").unwrap();
        let pkg = PreparedPackage {
            version: "v0.2.9".to_string(),
            asset_name: selected.asset.name.clone(),
            effective_kind: selected.effective_kind,
            downloaded_path: staged_file.clone(),
            current_exe: None,
            expected_sha256: "deadbeef".to_string(),
        };
        let PrepareCompletion::ApplyNow(install_snap) =
            updater.complete_prepare_or_promote(pkg, 1024, 1024)
        else {
            panic!("expected promoted prepare to return ApplyNow");
        };
        assert_eq!(install_snap.phase, UpdatePhase::Installing);
        guard.mark_completed();
        drop(guard);
        let _ = fs::remove_file(&staged_file);
    }

    #[test]
    fn cancel_prepared_aborts_ready_and_in_flight_prepares() {
        let updater = DesktopUpdater::new("v0.2.8", None);
        let (selected, avail_snap) = sample_selected_and_available();
        let (init_guard, _, _) = updater
            .try_begin_check("v0.2.8", InstallKind::Portable, None)
            .unwrap();
        updater.finish_check_success(init_guard, Some(selected.clone()), avail_snap);

        // 1. Cancel an in-flight prepare
        let BeginPrepareOutcome::StartDownload {
            mut guard,
            cancel,
            ..
        } = updater.try_begin_prepare().unwrap()
        else {
            panic!("expected StartDownload");
        };
        assert!(!cancel.load(Ordering::SeqCst));
        assert!(updater.cancel_prepared().is_none());
        assert!(cancel.load(Ordering::SeqCst));

        let staged1 = unique_temp_file("cancel-inflight");
        fs::write(&staged1, b"tmp").unwrap();
        let pkg1 = PreparedPackage {
            version: "v0.2.9".to_string(),
            asset_name: selected.asset.name.clone(),
            effective_kind: selected.effective_kind,
            downloaded_path: staged1.clone(),
            current_exe: None,
            expected_sha256: "deadbeef".to_string(),
        };
        let PrepareCompletion::Cancelled(cancelled_snap) =
            updater.complete_prepare_or_promote(pkg1, 1024, 1024)
        else {
            panic!("expected Cancelled completion");
        };
        assert_eq!(cancelled_snap.phase, UpdatePhase::Available);
        assert!(!staged1.exists(), "cancelled staged file must be removed");
        guard.mark_completed();
        drop(guard);

        // 2. Cancel a ReadyToInstall package
        let BeginPrepareOutcome::StartDownload {
            guard: mut guard2, ..
        } = updater.try_begin_prepare().unwrap()
        else {
            panic!("expected StartDownload");
        };
        let staged2 = unique_temp_file("cancel-ready");
        fs::write(&staged2, b"ready").unwrap();
        let pkg2 = PreparedPackage {
            version: "v0.2.9".to_string(),
            asset_name: selected.asset.name.clone(),
            effective_kind: selected.effective_kind,
            downloaded_path: staged2.clone(),
            current_exe: None,
            expected_sha256: "deadbeef".to_string(),
        };
        assert!(matches!(
            updater.complete_prepare_or_promote(pkg2, 1024, 1024),
            PrepareCompletion::Ready(_)
        ));
        guard2.mark_completed();
        drop(guard2);

        let reverted = updater
            .cancel_prepared()
            .expect("cancelling ReadyToInstall must emit Available snapshot");
        assert_eq!(reverted.phase, UpdatePhase::Available);
        assert_eq!(reverted.downloaded_bytes, 0);
        assert!(!staged2.exists(), "discarded ready file must be deleted");
    }

    #[tokio::test]
    async fn download_stream_to_file_cancellable_aborts_and_cleans_up() {
        let dest = unique_temp_file("cancellable");
        let cancel = Arc::new(AtomicBool::new(false));
        let cancel_clone = cancel.clone();
        let s = stream::unfold(0u8, move |step| {
            let cancel_inner = cancel_clone.clone();
            async move {
                match step {
                    0 => Some((Ok::<Vec<u8>, &'static str>(b"chunk1".to_vec()), 1)),
                    _ => {
                        cancel_inner.store(true, Ordering::SeqCst);
                        tokio::time::sleep(Duration::from_secs(5)).await;
                        None
                    }
                }
            }
        });

        let err = download_stream_to_file_cancellable(
            s,
            &dest,
            1024,
            Duration::from_secs(5),
            Duration::from_secs(10),
            Some(&cancel),
            |_| {},
        )
        .await
        .expect_err("cancelled stream must return Cancelled");
        assert!(matches!(err, DownloadStageError::Cancelled));
        assert!(!dest.exists(), "partial file must be removed on cancel");
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn replace_appimage_swaps_the_file_and_keeps_it_executable() {
        use std::os::unix::fs::PermissionsExt;

        let target = unique_temp_file("appimage");
        let staged = unique_temp_file("appimage-new");
        fs::write(&target, b"old").unwrap();
        fs::set_permissions(&target, fs::Permissions::from_mode(0o750)).unwrap();
        fs::write(&staged, b"new").unwrap();
        fs::set_permissions(&staged, fs::Permissions::from_mode(0o644)).unwrap();

        replace_appimage(&staged, &target).unwrap();
        assert_eq!(fs::read(&target).unwrap(), b"new");
        assert_eq!(
            fs::metadata(&target).unwrap().permissions().mode() & 0o777,
            0o750
        );
        assert!(!staged.exists());
        assert!(replace_appimage(&staged, &target).is_err());
        assert_eq!(fs::read(&target).unwrap(), b"new", "a failed swap keeps the program");
        let _ = fs::remove_file(&target);
    }
}
