use agentmux_core::{
    detect_install_kind, evaluate_release, is_allowed_download_url, is_allowed_release_page_url,
    normalize_tag, parse_sha256_sums, sha256_file_hex, should_prompt_user, GitHubRelease,
    InstallKind, SelectedWindowsAssets, UpdatePhase, UpdateStatusSnapshot,
    DEFAULT_GITHUB_API_BASE, DEFAULT_UPDATE_REPO,
};
use futures_util::StreamExt;
use reqwest::header::{ACCEPT, USER_AGENT};
use std::fs::{self, File};
use std::io::{BufWriter, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, RwLock};
use std::time::{Duration, Instant};
use tauri::{AppHandle, Emitter, Manager};

use crate::{open_update_window, AppState};

const UPDATE_EVENT_NAME: &str = "agentmux://update-status";
const INITIAL_AUTO_CHECK_DELAY_SECS: u64 = 4;
const PERIODIC_CHECK_INTERVAL_SECS: u64 = 6 * 60 * 60;
const MAX_DOWNLOAD_BYTES: u64 = 160 * 1024 * 1024; // 160 MiB safety cap
const MAX_API_BYTES: usize = 2 * 1024 * 1024; // 2 MiB
const MAX_CHECKSUMS_BYTES: usize = 256 * 1024; // 256 KiB

struct BusyGuard(Arc<AtomicBool>);

impl Drop for BusyGuard {
    fn drop(&mut self) {
        self.0.store(false, Ordering::SeqCst);
    }
}

pub struct DesktopUpdater {
    status: RwLock<UpdateStatusSnapshot>,
    selected: RwLock<Option<SelectedWindowsAssets>>,
    session_dismissed: RwLock<Option<String>>,
    checking: Arc<AtomicBool>,
    busy: Arc<AtomicBool>,
}

impl DesktopUpdater {
    pub fn new(current_version: &str, skipped_version: Option<String>) -> Self {
        let install_kind = detect_current_install_kind();
        Self {
            status: RwLock::new(UpdateStatusSnapshot::idle(
                current_version,
                install_kind,
                skipped_version,
            )),
            selected: RwLock::new(None),
            session_dismissed: RwLock::new(None),
            checking: Arc::new(AtomicBool::new(false)),
            busy: Arc::new(AtomicBool::new(false)),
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
        .connect_timeout(Duration::from_secs(15))
        .redirect(policy)
        .build()
        .map_err(|e| format!("创建 HTTP 客户端失败: {e}"))
}

pub fn spawn_auto_update_checker(app: AppHandle) {
    tauri::async_runtime::spawn(async move {
        tokio::time::sleep(Duration::from_secs(INITIAL_AUTO_CHECK_DELAY_SECS)).await;

        loop {
            let (auto_enabled, skipped) = {
                let state = app.state::<AppState>();
                match state.config.read() {
                    Ok(cfg) => (cfg.auto_check_updates, cfg.skipped_update_version.clone()),
                    Err(_) => (true, None),
                }
            };

            if auto_enabled {
                if let Ok(snapshot) = check_for_updates_impl(&app, false).await {
                    let dismissed = app
                        .state::<AppState>()
                        .updater
                        .session_dismissed_version();
                    if should_prompt_user(&snapshot, skipped.as_deref(), dismissed.as_deref()) {
                        let _ = open_update_window(&app);
                    }
                }
            }

            tokio::time::sleep(Duration::from_secs(PERIODIC_CHECK_INTERVAL_SECS)).await;
        }
    });
}

pub async fn check_for_updates_impl(
    app: &AppHandle,
    open_dialog_if_available: bool,
) -> Result<UpdateStatusSnapshot, String> {
    let updater = app.state::<AppState>().updater.clone();
    if updater.busy.load(Ordering::SeqCst) {
        return Ok(updater.snapshot());
    }
    if updater
        .checking
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Ok(updater.snapshot());
    }
    let _check_guard = BusyGuard(updater.checking.clone());

    let current_version = current_app_version(app);
    let install_kind = detect_current_install_kind();
    let skipped = app
        .state::<AppState>()
        .config
        .read()
        .ok()
        .and_then(|c| c.skipped_update_version.clone());

    let prev = updater.snapshot();
    let mut checking = prev.clone();
    checking.current_version = current_version.clone();
    checking.install_kind = install_kind;
    checking.skipped_version = skipped.clone();
    checking.phase = UpdatePhase::Checking;
    checking.last_error = None;
    updater.set_status_and_emit(app, checking);

    let client = build_github_client()?;
    let endpoint = format!(
        "{DEFAULT_GITHUB_API_BASE}/repos/{DEFAULT_UPDATE_REPO}/releases/latest"
    );

    let resp = match client
        .get(&endpoint)
        .timeout(Duration::from_secs(20))
        .header(ACCEPT, "application/vnd.github+json")
        .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
        .header("X-GitHub-Api-Version", "2022-11-28")
        .send()
        .await
    {
        Ok(r) => r,
        Err(err) => {
            let msg = format!("连接 GitHub Releases 失败: {err}");
            let mut err_snap = prev;
            err_snap.current_version = current_version;
            err_snap.install_kind = install_kind;
            err_snap.skipped_version = skipped;
            err_snap.phase = UpdatePhase::Error;
            err_snap.last_error = Some(msg.clone());
            updater.set_status_and_emit(app, err_snap);
            return Err(msg);
        }
    };

    if resp.status() == reqwest::StatusCode::FORBIDDEN
        && resp
            .headers()
            .get("x-ratelimit-remaining")
            .and_then(|v| v.to_str().ok())
            == Some("0")
    {
        let msg = "GitHub API 访问频率受限，请稍后再试".to_string();
        let mut err_snap = prev;
        err_snap.phase = UpdatePhase::Error;
        err_snap.last_error = Some(msg.clone());
        updater.set_status_and_emit(app, err_snap);
        return Err(msg);
    }

    if !resp.status().is_success() {
        let msg = format!("GitHub Releases API 返回 HTTP {}", resp.status().as_u16());
        let mut err_snap = prev;
        err_snap.phase = UpdatePhase::Error;
        err_snap.last_error = Some(msg.clone());
        updater.set_status_and_emit(app, err_snap);
        return Err(msg);
    }

    let bytes = resp
        .bytes()
        .await
        .map_err(|e| format!("读取 GitHub Releases 响应失败: {e}"))?;
    if bytes.len() > MAX_API_BYTES {
        return Err("GitHub Releases 响应过大".to_string());
    }

    let release: GitHubRelease =
        serde_json::from_slice(&bytes).map_err(|e| format!("解析发布信息失败: {e}"))?;

    let evaluated = evaluate_release(&current_version, &release, install_kind, skipped);
    if let Ok(mut sel_guard) = updater.selected.write() {
        *sel_guard = evaluated.selected;
    }
    updater.set_status_and_emit(app, evaluated.snapshot.clone());

    if open_dialog_if_available && evaluated.snapshot.update_available {
        let _ = open_update_window(app);
    }

    Ok(evaluated.snapshot)
}

pub fn start_install_impl(app: AppHandle) -> Result<(), String> {
    let updater = app.state::<AppState>().updater.clone();
    if updater
        .busy
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Err("更新正在进行中，请稍候".to_string());
    }

    let selected = updater
        .selected
        .read()
        .ok()
        .and_then(|g| g.clone());
    let Some(selected) = selected else {
        updater.busy.store(false, Ordering::SeqCst);
        return Err("当前没有可自动安装的更新包".to_string());
    };

    let current_snap = updater.snapshot();
    if !current_snap.update_available || !current_snap.can_auto_install {
        updater.busy.store(false, Ordering::SeqCst);
        return Err(current_snap
            .auto_install_reason
            .unwrap_or_else(|| "当前没有可用的自动更新".to_string()));
    }

    let busy_guard = BusyGuard(updater.busy.clone());
    tauri::async_runtime::spawn(async move {
        let _guard = busy_guard;
        if let Err(err) = run_install_task(&app, &updater, selected).await {
            let mut fail_snap = updater.snapshot();
            fail_snap.phase = UpdatePhase::Error;
            fail_snap.last_error = Some(err);
            updater.set_status_and_emit(&app, fail_snap);
        }
    });

    Ok(())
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
    let mut dl_snap = updater.snapshot();
    dl_snap.phase = UpdatePhase::Downloading;
    dl_snap.downloaded_bytes = 0;
    dl_snap.total_bytes = selected.asset.size;
    dl_snap.last_error = None;
    updater.set_status_and_emit(app, dl_snap);

    let sums_resp = client
        .get(&selected.checksums.browser_download_url)
        .timeout(Duration::from_secs(30))
        .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
        .send()
        .await
        .map_err(|e| format!("下载 SHA256SUMS.txt 失败: {e}"))?;

    if !sums_resp.status().is_success() {
        return Err(format!(
            "下载 SHA256SUMS.txt 返回 HTTP {}",
            sums_resp.status().as_u16()
        ));
    }
    let sums_bytes = sums_resp
        .bytes()
        .await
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

    // 3. Stream download asset
    let asset_resp = client
        .get(&selected.asset.browser_download_url)
        .header(USER_AGENT, format!("agentmux-desktop/{current_version}"))
        .send()
        .await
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

    let file = File::create(&dest_path)
        .map_err(|e| format!("无法写入更新临时文件 ({}): {e}", dest_path.display()))?;
    let mut writer = BufWriter::new(file);

    let mut stream = asset_resp.bytes_stream();
    let mut downloaded: u64 = 0;
    let mut last_emit = Instant::now();
    let mut last_bytes: u64 = 0;

    while let Some(chunk_res) = stream.next().await {
        let chunk = match chunk_res {
            Ok(c) => c,
            Err(e) => {
                drop(writer);
                let _ = fs::remove_file(&dest_path);
                return Err(format!("下载中断: {e}"));
            }
        };
        downloaded = downloaded.saturating_add(chunk.len() as u64);
        if downloaded > MAX_DOWNLOAD_BYTES {
            drop(writer);
            let _ = fs::remove_file(&dest_path);
            return Err("更新包体积超出安全上限".to_string());
        }
        if let Err(e) = writer.write_all(&chunk) {
            drop(writer);
            let _ = fs::remove_file(&dest_path);
            return Err(format!("写入更新包失败: {e}"));
        }

        if downloaded.saturating_sub(last_bytes) >= 256 * 1024
            || last_emit.elapsed() >= Duration::from_millis(150)
        {
            let mut prog = updater.snapshot();
            prog.phase = UpdatePhase::Downloading;
            prog.downloaded_bytes = downloaded;
            prog.total_bytes = total_bytes.max(downloaded);
            updater.set_status_and_emit(app, prog);
            last_bytes = downloaded;
            last_emit = Instant::now();
        }
    }

    if let Err(e) = writer.flush() {
        drop(writer);
        let _ = fs::remove_file(&dest_path);
        return Err(format!("落盘更新包失败: {e}"));
    }
    drop(writer);

    // 4. Verify SHA-256
    let mut verifying = updater.snapshot();
    verifying.phase = UpdatePhase::Verifying;
    verifying.downloaded_bytes = downloaded;
    verifying.total_bytes = total_bytes.max(downloaded);
    updater.set_status_and_emit(app, verifying);

    let actual_sha = sha256_file_hex(&dest_path).map_err(|e| {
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

    apply_verified_package(
        app,
        selected.effective_kind,
        &dest_path,
        current_exe_opt.as_deref(),
    )?;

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
    use agentmux_core::build_portable_replace_ps1;
    use std::os::windows::process::CommandExt;
    use std::process::Command;

    const CREATE_NO_WINDOW: u32 = 0x0800_0000;

    match kind {
        InstallKind::Nsis => {
            Command::new(downloaded_path)
                .spawn()
                .map_err(|e| format!("启动 NSIS 安装程序失败: {e}"))?;
            app.exit(0);
            Ok(())
        }
        InstallKind::Msi => {
            Command::new("msiexec.exe")
                .arg("/i")
                .arg(downloaded_path)
                .spawn()
                .map_err(|e| format!("启动 MSI 安装程序失败: {e}"))?;
            app.exit(0);
            Ok(())
        }
        InstallKind::Portable => {
            let target_exe = current_exe.ok_or_else(|| "缺少当前程序路径".to_string())?;
            let pid = std::process::id();
            let ps_script = build_portable_replace_ps1(pid, target_exe, downloaded_path);

            let script_path =
                std::env::temp_dir().join(format!("agentmux-apply-update-{pid}.ps1"));
            let mut file = File::create(&script_path)
                .map_err(|e| format!("创建更新替换脚本失败: {e}"))?;
            // Write UTF-8 BOM so Windows PowerShell 5.1 reads Unicode/Chinese paths safely.
            file.write_all(&[0xEF, 0xBB, 0xBF])
                .and_then(|_| file.write_all(ps_script.as_bytes()))
                .map_err(|e| format!("写入更新替换脚本失败: {e}"))?;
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
                .map_err(|e| format!("启动便携版替换脚本失败: {e}"))?;

            app.exit(0);
            Ok(())
        }
    }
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

    #[cfg(windows)]
    {
        std::process::Command::new("rundll32.exe")
            .args(["url.dll,FileProtocolHandler", trimmed])
            .spawn()
            .map_err(|e| format!("打开浏览器失败: {e}"))?;
        Ok(())
    }

    #[cfg(not(windows))]
    {
        std::process::Command::new("xdg-open")
            .arg(trimmed)
            .spawn()
            .map_err(|e| format!("打开浏览器失败: {e}"))?;
        Ok(())
    }
}
