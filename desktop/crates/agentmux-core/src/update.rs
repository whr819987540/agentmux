use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::cmp::Ordering;
use std::collections::HashMap;
use std::fs::File;
use std::io::{self, Read};
use std::path::{Path, PathBuf};
use url::Url;

pub const DEFAULT_UPDATE_REPO: &str = "whr819987540/agentmux";
pub const DEFAULT_GITHUB_API_BASE: &str = "https://api.github.com";
pub const DEFAULT_GITHUB_WEB_BASE: &str = "https://github.com";
/// Architecture in the Linux package names; only x86_64 desktop packages are published.
const LINUX_PACKAGE_ARCH: &str = "amd64";

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SemVer {
    pub major: u64,
    pub minor: u64,
    pub patch: u64,
    pub prerelease: Option<String>,
}

impl Ord for SemVer {
    fn cmp(&self, other: &Self) -> Ordering {
        self.major
            .cmp(&other.major)
            .then_with(|| self.minor.cmp(&other.minor))
            .then_with(|| self.patch.cmp(&other.patch))
            .then_with(|| match (&self.prerelease, &other.prerelease) {
                (None, None) => Ordering::Equal,
                (None, Some(_)) => Ordering::Greater,
                (Some(_), None) => Ordering::Less,
                (Some(a), Some(b)) => compare_prerelease(a, b),
            })
    }
}

impl PartialOrd for SemVer {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

fn compare_prerelease(a: &str, b: &str) -> Ordering {
    let a_parts: Vec<&str> = a.split('.').collect();
    let b_parts: Vec<&str> = b.split('.').collect();
    let min_len = a_parts.len().min(b_parts.len());

    for i in 0..min_len {
        let ap = a_parts[i];
        let bp = b_parts[i];
        if ap == bp {
            continue;
        }
        match (ap.parse::<u64>(), bp.parse::<u64>()) {
            (Ok(an), Ok(bn)) => return an.cmp(&bn),
            (Ok(_), Err(_)) => return Ordering::Less,
            (Err(_), Ok(_)) => return Ordering::Greater,
            (Err(_), Err(_)) => return ap.cmp(bp),
        }
    }
    a_parts.len().cmp(&b_parts.len())
}

pub fn normalize_tag(raw: &str) -> String {
    let trimmed = raw.trim();
    if trimmed.is_empty() {
        return String::new();
    }
    if let Some(rest) = trimmed.strip_prefix('v').or_else(|| trimmed.strip_prefix('V')) {
        if rest.is_empty() {
            String::new()
        } else {
            format!("v{rest}")
        }
    } else {
        format!("v{trimmed}")
    }
}

pub fn parse_semver(raw: &str) -> Option<SemVer> {
    let trimmed = raw.trim();
    let stripped = trimmed
        .strip_prefix('v')
        .or_else(|| trimmed.strip_prefix('V'))
        .unwrap_or(trimmed);
    if stripped.is_empty() {
        return None;
    }

    let without_build = stripped.split('+').next().unwrap_or(stripped);
    let (core, prerelease) = match without_build.split_once('-') {
        Some((c, pre)) => {
            if pre.is_empty() {
                return None;
            }
            (c, Some(pre.to_string()))
        }
        None => (without_build, None),
    };

    let parts: Vec<&str> = core.split('.').collect();
    if parts.len() < 2 || parts.len() > 3 {
        return None;
    }

    let major = parts[0].parse::<u64>().ok()?;
    let minor = parts[1].parse::<u64>().ok()?;
    let patch = if parts.len() == 3 {
        parts[2].parse::<u64>().ok()?
    } else {
        0
    };

    Some(SemVer {
        major,
        minor,
        patch,
        prerelease,
    })
}

pub fn is_newer_version(current: &str, latest: &str) -> bool {
    let (Some(cur), Some(lat)) = (parse_semver(current), parse_semver(latest)) else {
        return false;
    };
    lat > cur
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum InstallKind {
    Portable,
    Nsis,
    Msi,
    /// Linux AppImage, replaced in place.
    #[serde(rename = "appimage")]
    AppImage,
    /// Linux `.deb` installed under `/usr`, updated through `pkexec apt-get`.
    Deb,
    /// Any other Linux binary (e.g. a local `cargo build`): never updated automatically.
    Unmanaged,
}

impl InstallKind {
    pub fn display_label(self) -> &'static str {
        match self {
            InstallKind::Portable => "绿色便携版",
            InstallKind::Nsis => "NSIS 安装版",
            InstallKind::Msi => "MSI 安装版",
            InstallKind::AppImage => "AppImage 便携版",
            InstallKind::Deb => "deb 安装版",
            InstallKind::Unmanaged => "自行构建版",
        }
    }
}

/// How the running Linux client was installed. `appimage` / `appdir` are the `APPIMAGE` and
/// `APPDIR` variables of the AppImage runtime. They only count when `exe` really runs from
/// that mount: a terminal that is itself an AppImage leaks both to everything started in it,
/// and an update would then overwrite *that* application.
pub fn detect_linux_install_kind(
    exe: &Path,
    appimage: Option<&Path>,
    appdir: Option<&Path>,
) -> InstallKind {
    if own_appimage(exe, appimage, appdir).is_some() {
        InstallKind::AppImage
    } else if exe.starts_with("/usr/bin") || exe.starts_with("/usr/lib") {
        InstallKind::Deb
    } else {
        InstallKind::Unmanaged
    }
}

/// The AppImage file `exe` runs from, if any (see [`detect_linux_install_kind`]).
pub fn own_appimage<'a>(
    exe: &Path,
    appimage: Option<&'a Path>,
    appdir: Option<&Path>,
) -> Option<&'a Path> {
    let appdir = appdir.filter(|dir| dir.is_absolute() && dir.parent().is_some())?;
    appimage.filter(|file| file.is_absolute() && exe.starts_with(appdir))
}

pub fn detect_install_kind(exe_path: &Path, has_uninstaller: bool) -> InstallKind {
    if has_uninstaller {
        return InstallKind::Nsis;
    }
    let file_name = exe_path
        .file_name()
        .and_then(|n| n.to_str())
        .unwrap_or("")
        .to_ascii_lowercase();
    if file_name.contains("portable") {
        return InstallKind::Portable;
    }
    let full_lower = exe_path.to_string_lossy().to_ascii_lowercase();
    if full_lower.contains("\\program files\\")
        || full_lower.contains("\\program files (x86)\\")
        || full_lower.contains("/program files/")
    {
        return InstallKind::Msi;
    }
    InstallKind::Portable
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct GitHubAsset {
    pub name: String,
    pub size: u64,
    pub browser_download_url: String,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct GitHubRelease {
    pub tag_name: String,
    #[serde(default)]
    pub name: Option<String>,
    #[serde(default)]
    pub body: Option<String>,
    #[serde(default)]
    pub html_url: Option<String>,
    #[serde(default)]
    pub draft: bool,
    #[serde(default)]
    pub prerelease: bool,
    #[serde(default)]
    pub published_at: Option<String>,
    #[serde(default)]
    pub assets: Vec<GitHubAsset>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum UpdatePhase {
    Idle,
    Checking,
    Available,
    UpToDate,
    Downloading,
    Verifying,
    ReadyToInstall,
    Installing,
    Error,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct UpdateStatusSnapshot {
    pub current_version: String,
    pub latest_version: Option<String>,
    pub update_available: bool,
    pub phase: UpdatePhase,
    pub install_kind: InstallKind,
    pub release_name: Option<String>,
    pub release_notes: Option<String>,
    pub release_url: Option<String>,
    pub published_at: Option<String>,
    pub asset_name: Option<String>,
    pub asset_size: Option<u64>,
    pub can_auto_install: bool,
    pub auto_install_reason: Option<String>,
    pub downloaded_bytes: u64,
    pub total_bytes: u64,
    pub skipped_version: Option<String>,
    pub last_error: Option<String>,
}

impl UpdateStatusSnapshot {
    pub fn idle(
        current_version: &str,
        install_kind: InstallKind,
        skipped_version: Option<String>,
    ) -> Self {
        Self {
            current_version: normalize_tag(current_version),
            latest_version: None,
            update_available: false,
            phase: UpdatePhase::Idle,
            install_kind,
            release_name: None,
            release_notes: None,
            release_url: None,
            published_at: None,
            asset_name: None,
            asset_size: None,
            can_auto_install: true,
            auto_install_reason: None,
            downloaded_bytes: 0,
            total_bytes: 0,
            skipped_version,
            last_error: None,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SelectedAssets {
    pub asset: GitHubAsset,
    pub checksums: GitHubAsset,
    pub effective_kind: InstallKind,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EvaluatedRelease {
    pub snapshot: UpdateStatusSnapshot,
    pub selected: Option<SelectedAssets>,
}

pub fn select_release_assets(
    assets: &[GitHubAsset],
    tag: &str,
    preferred_kind: InstallKind,
) -> Option<SelectedAssets> {
    let checksums = assets.iter().find(|a| a.name == "SHA256SUMS.txt")?.clone();
    let ver = normalize_tag(tag);
    let ver_no_v = ver.strip_prefix('v').unwrap_or(&ver);

    let find_portable = || {
        let exact = format!("AgentMux_{ver_no_v}_x64_portable.exe");
        assets
            .iter()
            .find(|a| a.name == exact)
            .or_else(|| {
                assets
                    .iter()
                    .find(|a| a.name.to_ascii_lowercase().ends_with("_portable.exe"))
            })
            .cloned()
    };

    let find_nsis = || {
        let exact = format!("AgentMux_{ver_no_v}_x64-setup.exe");
        assets
            .iter()
            .find(|a| a.name == exact)
            .or_else(|| {
                assets
                    .iter()
                    .find(|a| a.name.to_ascii_lowercase().ends_with("-setup.exe"))
            })
            .cloned()
    };

    let find_msi = || {
        let exact = format!("AgentMux_{ver_no_v}_x64_en-US.msi");
        assets
            .iter()
            .find(|a| a.name == exact)
            .or_else(|| {
                assets
                    .iter()
                    .find(|a| a.name.to_ascii_lowercase().ends_with(".msi"))
            })
            .cloned()
    };

    // Names given by the Tauri bundler: `AgentMux_<version>_amd64.deb` / `.AppImage`.
    let find_linux = |ext: &str| {
        let exact = format!("AgentMux_{ver_no_v}_{LINUX_PACKAGE_ARCH}.{ext}");
        assets.iter().find(|a| a.name == exact).cloned()
    };

    let (asset, effective_kind) = match preferred_kind {
        InstallKind::Portable => find_portable()
            .map(|a| (a, InstallKind::Portable))
            .or_else(|| find_nsis().map(|a| (a, InstallKind::Nsis)))?,
        InstallKind::Nsis => find_nsis()
            .map(|a| (a, InstallKind::Nsis))
            .or_else(|| find_msi().map(|a| (a, InstallKind::Msi)))?,
        InstallKind::Msi => find_msi()
            .map(|a| (a, InstallKind::Msi))
            .or_else(|| find_nsis().map(|a| (a, InstallKind::Nsis)))?,
        // No cross-over between the Linux packages: an AppImage cannot replace files owned
        // by dpkg and the other way round.
        InstallKind::AppImage => (find_linux("AppImage")?, InstallKind::AppImage),
        InstallKind::Deb => (find_linux("deb")?, InstallKind::Deb),
        InstallKind::Unmanaged => return None,
    };

    Some(SelectedAssets {
        asset,
        checksums,
        effective_kind,
    })
}

pub fn is_allowed_download_url(raw: &str) -> bool {
    let Ok(url) = Url::parse(raw) else {
        return false;
    };
    if url.scheme() != "https" {
        return false;
    }
    let Some(host) = url.host_str().map(str::to_ascii_lowercase) else {
        return false;
    };
    host == "github.com" || host == "api.github.com" || host.ends_with(".githubusercontent.com")
}

pub fn is_allowed_release_page_url(raw: &str, repo: &str) -> bool {
    let Ok(url) = Url::parse(raw) else {
        return false;
    };
    if url.scheme() != "https" {
        return false;
    }
    if url.host_str().map(str::to_ascii_lowercase).as_deref() != Some("github.com") {
        return false;
    }
    let prefix = format!("/{}/", repo.trim_matches('/'));
    url.path().starts_with(&prefix)
        && !raw.chars().any(|c| c.is_control() || c.is_whitespace())
}

pub fn evaluate_release(
    current_version: &str,
    release: &GitHubRelease,
    install_kind: InstallKind,
    skipped_version: Option<String>,
) -> EvaluatedRelease {
    let cur = normalize_tag(current_version);
    let latest = normalize_tag(&release.tag_name);
    let update_available =
        !release.draft && !release.prerelease && !latest.is_empty() && is_newer_version(&cur, &latest);

    let mut selected = if update_available {
        select_release_assets(&release.assets, &latest, install_kind)
    } else {
        None
    };

    let mut can_auto_install = true;
    let mut auto_install_reason = None;

    if update_available {
        match &selected {
            None => {
                can_auto_install = false;
                auto_install_reason = Some(if install_kind == InstallKind::Unmanaged {
                    "当前程序不是通过 AppImage 或 deb 安装的，无法自动更新".to_string()
                } else {
                    format!("发布版本 {latest} 缺少匹配的安装包或 SHA256SUMS.txt")
                });
            }
            Some(sel) => {
                if !is_allowed_download_url(&sel.asset.browser_download_url)
                    || !is_allowed_download_url(&sel.checksums.browser_download_url)
                {
                    can_auto_install = false;
                    auto_install_reason = Some("下载地址不在受信任的 GitHub 域名白名单内".to_string());
                    selected = None;
                }
            }
        }
    }

    let phase = if update_available {
        UpdatePhase::Available
    } else {
        UpdatePhase::UpToDate
    };

    let (asset_name, asset_size, effective_kind) = match &selected {
        Some(sel) => (Some(sel.asset.name.clone()), Some(sel.asset.size), sel.effective_kind),
        None => (None, None, install_kind),
    };

    let snapshot = UpdateStatusSnapshot {
        current_version: cur,
        latest_version: if latest.is_empty() { None } else { Some(latest) },
        update_available,
        phase,
        install_kind: effective_kind,
        release_name: release
            .name
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToOwned::to_owned),
        release_notes: release
            .body
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToOwned::to_owned),
        release_url: release
            .html_url
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToOwned::to_owned),
        published_at: release
            .published_at
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(ToOwned::to_owned),
        asset_name,
        asset_size,
        can_auto_install,
        auto_install_reason,
        downloaded_bytes: 0,
        total_bytes: asset_size.unwrap_or(0),
        skipped_version,
        last_error: None,
    };

    EvaluatedRelease { snapshot, selected }
}

pub fn should_prompt_user(
    snapshot: &UpdateStatusSnapshot,
    skipped_version: Option<&str>,
    session_dismissed_version: Option<&str>,
) -> bool {
    if !snapshot.update_available {
        return false;
    }
    let Some(latest) = snapshot.latest_version.as_deref() else {
        return false;
    };
    if let Some(skip) = skipped_version {
        if normalize_tag(skip) == normalize_tag(latest) {
            return false;
        }
    }
    if let Some(dismissed) = session_dismissed_version {
        if normalize_tag(dismissed) == normalize_tag(latest) {
            return false;
        }
    }
    true
}

pub fn parse_sha256_sums(content: &str) -> HashMap<String, String> {
    let mut map = HashMap::new();
    for line in content.lines() {
        let trimmed = line.trim();
        if trimmed.is_empty() || trimmed.starts_with('#') {
            continue;
        }
        let mut parts = trimmed.split_whitespace();
        let Some(hash_raw) = parts.next() else {
            continue;
        };
        let Some(name_raw) = parts.next() else {
            continue;
        };
        let hash = hash_raw.to_ascii_lowercase();
        if hash.len() != 64 || !hash.bytes().all(|b| b.is_ascii_hexdigit()) {
            continue;
        }
        let cleaned = name_raw.trim_start_matches('*');
        let file_name = cleaned
            .rsplit(['/', '\\'])
            .next()
            .unwrap_or(cleaned)
            .trim();
        if !file_name.is_empty() {
            map.insert(file_name.to_string(), hash);
        }
    }
    map
}

/// Parses the latest release tag and normalized release URL from a
/// `github.com/<repo>/releases/latest` HTTP redirect `Location` header.
pub fn parse_release_tag_from_redirect_location(
    location: &str,
    base_url: &str,
    repo: &str,
) -> Result<(String, String), String> {
    let base = Url::parse(base_url).map_err(|e| format!("解析发布基础地址失败: {e}"))?;
    let mut target = base
        .join(location.trim())
        .map_err(|e| format!("解析发布跳转地址失败: {e}"))?;

    let clean_repo = repo.trim_matches('/');
    let prefix = format!("/{}/releases/tag/", clean_repo.to_ascii_lowercase());
    let path_lower = target.path().to_ascii_lowercase();
    if !path_lower.starts_with(&prefix) {
        return Err(format!("发布跳转路径不符合预期: {}", target.path()));
    }
    let raw_tag = target.path()[prefix.len()..].trim_matches('/');
    if raw_tag.is_empty() || raw_tag.contains('/') {
        return Err(format!("发布跳转路径中缺少有效版本标签: {}", target.path()));
    }
    let tag = normalize_tag(raw_tag);
    if parse_semver(&tag).is_none() {
        return Err(format!("发布跳转版本标签不是有效的 SemVer: {tag}"));
    }

    target.set_query(None);
    target.set_fragment(None);
    Ok((tag, target.to_string()))
}

/// Builds a synthetic `GitHubRelease` from the `github.com/<repo>/releases/latest`
/// redirect tag and the release's `SHA256SUMS.txt` contents (used when `api.github.com`
/// is rate-limited or unavailable).
pub fn build_fallback_release_from_checksums(
    web_base: &str,
    repo: &str,
    tag: &str,
    release_url: &str,
    checksums_text: Option<&str>,
) -> GitHubRelease {
    let norm_tag = normalize_tag(tag);
    let clean_base = web_base.trim_end_matches('/');
    let clean_repo = repo.trim_matches('/');
    let download_base = format!("{clean_base}/{clean_repo}/releases/download/{norm_tag}");

    let mut assets = Vec::new();
    if let Some(text) = checksums_text {
        let sums = parse_sha256_sums(text);
        if !sums.is_empty() {
            assets.push(GitHubAsset {
                name: "SHA256SUMS.txt".to_string(),
                size: 0,
                browser_download_url: format!("{download_base}/SHA256SUMS.txt"),
            });
            let mut names: Vec<String> = sums
                .into_keys()
                .filter(|name| {
                    !name.is_empty()
                        && !name.contains('/')
                        && !name.contains('\\')
                        && !name.contains("..")
                })
                .collect();
            names.sort();
            for name in names {
                assets.push(GitHubAsset {
                    browser_download_url: format!("{download_base}/{name}"),
                    name,
                    size: 0,
                });
            }
        }
    }

    GitHubRelease {
        tag_name: norm_tag.clone(),
        name: Some(format!("AgentMux {norm_tag}")),
        body: None,
        html_url: Some(release_url.to_string()),
        draft: false,
        prerelease: false,
        published_at: None,
        assets,
    }
}

/// Builds a synthetic `GitHubRelease` with the canonical desktop asset URLs when
/// `SHA256SUMS.txt` suffered a transient network error during the web fallback check.
/// The actual install step still downloads and strictly verifies `SHA256SUMS.txt`.
pub fn build_canonical_fallback_release(
    web_base: &str,
    repo: &str,
    tag: &str,
    release_url: &str,
) -> GitHubRelease {
    let norm_tag = normalize_tag(tag);
    let ver_no_v = norm_tag.strip_prefix('v').unwrap_or(&norm_tag);
    let clean_base = web_base.trim_end_matches('/');
    let clean_repo = repo.trim_matches('/');
    let download_base = format!("{clean_base}/{clean_repo}/releases/download/{norm_tag}");

    let names = [
        "SHA256SUMS.txt".to_string(),
        format!("AgentMux_{ver_no_v}_x64_portable.exe"),
        format!("AgentMux_{ver_no_v}_x64-setup.exe"),
        format!("AgentMux_{ver_no_v}_x64_en-US.msi"),
        format!("AgentMux_{ver_no_v}_{LINUX_PACKAGE_ARCH}.AppImage"),
        format!("AgentMux_{ver_no_v}_{LINUX_PACKAGE_ARCH}.deb"),
    ];
    let assets = names
        .into_iter()
        .map(|name| GitHubAsset {
            browser_download_url: format!("{download_base}/{name}"),
            name,
            size: 0,
        })
        .collect();

    GitHubRelease {
        tag_name: norm_tag.clone(),
        name: Some(format!("AgentMux {norm_tag}")),
        body: None,
        html_url: Some(release_url.to_string()),
        draft: false,
        prerelease: false,
        published_at: None,
        assets,
    }
}

pub fn sha256_hex(data: &[u8]) -> String {
    let mut hasher = Sha256::new();
    hasher.update(data);
    hex::encode(hasher.finalize())
}

pub fn sha256_file_hex(path: &Path) -> io::Result<String> {
    let mut file = File::open(path)?;
    let mut hasher = Sha256::new();
    let mut buf = [0u8; 32 * 1024];
    loop {
        let n = file.read(&mut buf)?;
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
    }
    Ok(hex::encode(hasher.finalize()))
}

fn ps_single_quote(raw: &str) -> String {
    format!("'{}'", raw.replace('\'', "''"))
}

/// PowerShell function writing the update result marker (see [`UpdateResultMarker`]) as
/// UTF-8 without BOM. Never throws.
fn ps_write_marker_fn(marker_q: &str, kind: &str) -> String {
    format!(
        r#"$markerPath = {marker_q}
function Write-UpdateMarker([string]$status, $code, [string]$message) {{
    try {{
        $dir = Split-Path -Parent $markerPath
        if ($dir -and -not (Test-Path -LiteralPath $dir)) {{
            New-Item -ItemType Directory -Path $dir -Force | Out-Null
        }}
        $clean = ($message -replace "[`r`n]+", ' ')
        $text = "status=$status`ncode=$code`nkind={kind}`nmessage=$clean`n"
        [System.IO.File]::WriteAllText($markerPath, $text, (New-Object System.Text.UTF8Encoding($false)))
    }} catch {{}}
}}
"#
    )
}

/// Builds a Unicode-safe Windows PowerShell script (intended to be written with UTF-8 BOM)
/// that waits for the current process to exit, atomically swaps the staged portable exe
/// with rollback protection, relaunches the binary, and cleans up temporary files.
///
/// R3-L-06: the app is relaunched whether or not the swap worked (before, a failed swap
/// rolled back and left the user with no running app), and the outcome is written to
/// `marker_path` so the next start can report it.
pub fn build_portable_replace_ps1(
    pid: u32,
    current_exe: &Path,
    staged_exe: &Path,
    marker_path: &Path,
) -> String {
    let target_str = current_exe.to_string_lossy();
    let staged_str = staged_exe.to_string_lossy();
    let backup_str = format!("{target_str}.old");

    let target_q = ps_single_quote(&target_str);
    let staged_q = ps_single_quote(&staged_str);
    let backup_q = ps_single_quote(&backup_str);
    let marker_fn = ps_write_marker_fn(&ps_single_quote(&marker_path.to_string_lossy()), "portable");

    format!(
        r#"$ErrorActionPreference = 'Stop'
$targetPid = {pid}
$targetExe = {target_q}
$stagedExe = {staged_q}
$backupExe = {backup_q}
$selfScript = $MyInvocation.MyCommand.Path
{marker_fn}
for ($i = 0; $i -lt 60; $i++) {{
    if (-not (Get-Process -Id $targetPid -ErrorAction SilentlyContinue)) {{
        break
    }}
    Start-Sleep -Milliseconds 500
}}

$replaced = $false
$lastError = ''
for ($attempt = 0; $attempt -lt 10; $attempt++) {{
    try {{
        if (Test-Path -LiteralPath $backupExe) {{
            Remove-Item -LiteralPath $backupExe -Force -ErrorAction SilentlyContinue
        }}
        if (Test-Path -LiteralPath $targetExe) {{
            Move-Item -LiteralPath $targetExe -Destination $backupExe -Force
        }}
        Move-Item -LiteralPath $stagedExe -Destination $targetExe -Force
        $replaced = $true
        break
    }} catch {{
        $lastError = $_.Exception.Message
        if ((-not (Test-Path -LiteralPath $targetExe)) -and (Test-Path -LiteralPath $backupExe)) {{
            Move-Item -LiteralPath $backupExe -Destination $targetExe -Force -ErrorAction SilentlyContinue
        }}
        Start-Sleep -Milliseconds 500
    }}
}}

if ($replaced) {{
    if (Test-Path -LiteralPath $backupExe) {{
        Remove-Item -LiteralPath $backupExe -Force -ErrorAction SilentlyContinue
    }}
    Write-UpdateMarker 'ok' 0 ''
}} else {{
    Write-UpdateMarker 'failed' '' ("替换程序文件失败: " + $lastError)
}}
if (Test-Path -LiteralPath $targetExe) {{
    Start-Process -FilePath $targetExe
}}

if ($selfScript -and (Test-Path -LiteralPath $selfScript)) {{
    Remove-Item -LiteralPath $selfScript -Force -ErrorAction SilentlyContinue
}}
"#
    )
}

/// How to launch a verified installer package so that updating needs no clicks and no
/// manual uninstall of the previous version. Mirrors what `tauri-plugin-updater` does in
/// its default `passive` install mode (the program is meant for `ShellExecuteW("open")`,
/// so an installer that needs elevation still gets its UAC prompt).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct InstallerLaunch {
    pub program: PathBuf,
    pub parameters: String,
}

/// Builds the passive-update launch for an installer package (`None` for portable builds,
/// which swap the exe in place instead):
///
/// - NSIS: `<setup.exe> /P /UPDATE /R`. `/P` (passive) only shows a progress bar and skips
///   every page, including the "uninstall the existing version first?" reinstall page;
///   `/UPDATE` installs over the existing copy without running its uninstaller (shortcuts
///   and settings stay); `/R` relaunches the app once installation succeeds.
/// - MSI: `msiexec.exe /i "<pkg.msi>" /passive /promptrestart AUTOLAUNCHAPP=True`. The
///   package's `MajorUpgrade` removes the old version; `AUTOLAUNCHAPP` relaunches the app.
///
/// `system_root` is `%SYSTEMROOT%`, used to run the real `msiexec.exe` instead of
/// whatever `msiexec.exe` comes first on the search path.
pub fn installer_launch(
    kind: InstallKind,
    package: &Path,
    system_root: Option<&str>,
) -> Option<InstallerLaunch> {
    match kind {
        InstallKind::Portable
        | InstallKind::AppImage
        | InstallKind::Deb
        | InstallKind::Unmanaged => None,
        InstallKind::Nsis => Some(InstallerLaunch {
            program: package.to_path_buf(),
            parameters: "/P /UPDATE /R".to_string(),
        }),
        InstallKind::Msi => {
            let program = match system_root.map(str::trim).filter(|s| !s.is_empty()) {
                Some(root) => PathBuf::from(format!(
                    "{}\\System32\\msiexec.exe",
                    root.trim_end_matches(['\\', '/'])
                )),
                None => PathBuf::from("msiexec.exe"),
            };
            Some(InstallerLaunch {
                program,
                // Windows paths cannot contain `"`, so quoting is enough for spaces.
                parameters: format!(
                    "/i \"{}\" /passive /promptrestart AUTOLAUNCHAPP=True",
                    package.display()
                ),
            })
        }
    }
}

/// Exit codes meaning "installed" / "the user cancelled" for each installer kind.
fn installer_exit_codes(kind: InstallKind) -> (&'static [i64], &'static [i64]) {
    match kind {
        // NSIS: 1 = cancelled by the user, 2 = aborted by the script.
        InstallKind::Nsis => (&[0], &[1]),
        // MSI: 3010 / 1641 = success, reboot required / initiated; 1602 = user cancelled.
        InstallKind::Msi => (&[0, 3010, 1641], &[1602]),
        InstallKind::Portable
        | InstallKind::AppImage
        | InstallKind::Deb
        | InstallKind::Unmanaged => (&[0], &[]),
    }
}

fn ps_int_array(codes: &[i64]) -> String {
    let items: Vec<String> = codes.iter().map(i64::to_string).collect();
    format!("@({})", items.join(", "))
}

/// Builds the PowerShell helper that runs an installer update (R3-L-06). Before, the app
/// started the installer and quit at once: a declined UAC prompt (MSI `/passive` asks only
/// after `ShellExecuteW` already returned) or a failed install left no AgentMux running.
///
/// The helper waits for the app (`pid`) to exit, starts the installer and waits for it,
/// writes the outcome to `marker_path` and starts `app_exe` again unless the installer
/// succeeded (the installers relaunch the updated app themselves; as a fallback the helper
/// starts it if nothing runs a few seconds later).
pub fn build_installer_update_ps1(
    pid: u32,
    kind: InstallKind,
    launch: &InstallerLaunch,
    app_exe: &Path,
    marker_path: &Path,
) -> String {
    let program_q = ps_single_quote(&launch.program.to_string_lossy());
    let args_q = ps_single_quote(&launch.parameters);
    let app_q = ps_single_quote(&app_exe.to_string_lossy());
    let kind_label = match kind {
        InstallKind::Nsis => "nsis",
        InstallKind::Msi => "msi",
        InstallKind::Portable => "portable",
        InstallKind::AppImage => "appimage",
        InstallKind::Deb => "deb",
        InstallKind::Unmanaged => "unmanaged",
    };
    let marker_fn = ps_write_marker_fn(&ps_single_quote(&marker_path.to_string_lossy()), kind_label);
    let (ok_codes, cancel_codes) = installer_exit_codes(kind);
    let ok_codes = ps_int_array(ok_codes);
    let cancel_codes = ps_int_array(cancel_codes);

    format!(
        r#"$ErrorActionPreference = 'Stop'
$targetPid = {pid}
$installer = {program_q}
$installerArgs = {args_q}
$appExe = {app_q}
$selfScript = $MyInvocation.MyCommand.Path
{marker_fn}
for ($i = 0; $i -lt 60; $i++) {{
    if (-not (Get-Process -Id $targetPid -ErrorAction SilentlyContinue)) {{
        break
    }}
    Start-Sleep -Milliseconds 500
}}

$code = $null
$message = ''
try {{
    $proc = Start-Process -FilePath $installer -ArgumentList $installerArgs -PassThru -Wait
    $code = [int]$proc.ExitCode
}} catch {{
    # A declined UAC prompt lands here ("The operation was canceled by the user").
    $message = $_.Exception.Message
}}

if (($null -ne $code) -and ({ok_codes} -contains $code)) {{
    # No marker on success: the installer relaunches the app right away, which could read
    # the marker before it is written and report it one start late.
    Start-Sleep -Seconds 5
    $running = Get-Process -ErrorAction SilentlyContinue | Where-Object {{ $_.Path -eq $appExe }}
    if ((-not $running) -and (Test-Path -LiteralPath $appExe)) {{
        Start-Process -FilePath $appExe
    }}
}} else {{
    if (($null -eq $code) -or ({cancel_codes} -contains $code)) {{
        Write-UpdateMarker 'cancelled' $code $message
    }} else {{
        Write-UpdateMarker 'failed' $code $message
    }}
    if (Test-Path -LiteralPath $appExe) {{
        Start-Process -FilePath $appExe
    }}
}}

if ($selfScript -and (Test-Path -LiteralPath $selfScript)) {{
    Remove-Item -LiteralPath $selfScript -Force -ErrorAction SilentlyContinue
}}
"#
    )
}

/// Outcome of the last update as written by the update helper scripts (R3-L-06).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct UpdateResultMarker {
    /// `ok`, `cancelled` or `failed`.
    pub status: String,
    pub code: Option<i64>,
    pub kind: String,
    pub message: String,
}

pub const UPDATE_RESULT_MARKER_FILE: &str = "update-result.txt";

/// Parses the `key=value` marker (a UTF-8 BOM is tolerated). `None` without a status.
pub fn parse_update_result_marker(raw: &str) -> Option<UpdateResultMarker> {
    let mut status = None;
    let mut code = None;
    let mut kind = String::new();
    let mut message = String::new();
    for line in raw.trim_start_matches('\u{feff}').lines() {
        let Some((key, value)) = line.split_once('=') else {
            continue;
        };
        let value = value.trim();
        match key.trim() {
            "status" if !value.is_empty() => status = Some(value.to_ascii_lowercase()),
            "code" => code = value.parse::<i64>().ok(),
            "kind" => kind = value.to_string(),
            "message" => message = value.to_string(),
            _ => {}
        }
    }
    Some(UpdateResultMarker {
        status: status?,
        code,
        kind,
        message,
    })
}

impl UpdateResultMarker {
    /// The `key=value` text read back by [`parse_update_result_marker`].
    pub fn to_file_text(&self) -> String {
        let code = self.code.map(|c| c.to_string()).unwrap_or_default();
        let message = self.message.replace(['\r', '\n'], " ");
        format!(
            "status={}\ncode={code}\nkind={}\nmessage={message}\n",
            self.status, self.kind
        )
    }

    pub fn is_success(&self) -> bool {
        self.status == "ok"
    }

    /// Title and body of the notice shown at the next start.
    pub fn notice(&self, current_version: &str) -> (String, String) {
        if self.is_success() {
            return (
                "AgentMux 已更新".to_string(),
                format!("当前版本 {}", normalize_tag(current_version)),
            );
        }
        let code = self
            .code
            .map(|c| format!("（退出码 {c}）"))
            .unwrap_or_default();
        let what = if self.status == "cancelled" {
            "更新已取消"
        } else {
            "更新未完成"
        };
        let detail = if self.message.trim().is_empty() {
            String::new()
        } else {
            format!("：{}", self.message.trim())
        };
        (
            format!("AgentMux {what}"),
            format!(
                "仍在运行 {}{code}{detail}。可在托盘菜单“检查更新...”中重试。",
                normalize_tag(current_version)
            ),
        )
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tempfile::tempdir;

    #[test]
    fn nsis_update_runs_passive_over_existing_install_and_relaunches() {
        let pkg = Path::new(r"C:\Users\me\AppData\Local\Temp\agentmux-update\AgentMux_0.6.3_x64-setup.exe");
        let launch = installer_launch(InstallKind::Nsis, pkg, Some(r"C:\Windows")).unwrap();
        assert_eq!(launch.program, pkg);
        assert_eq!(launch.parameters, "/P /UPDATE /R");
    }

    #[test]
    fn msi_update_uses_system_msiexec_passive_with_relaunch() {
        let pkg = Path::new(r"C:\Users\Jane Doe\AppData\Local\Temp\agentmux-update\AgentMux_0.6.3_x64_en-US.msi");
        let launch = installer_launch(InstallKind::Msi, pkg, Some("C:\\Windows\\")).unwrap();
        assert_eq!(
            launch.program,
            PathBuf::from(r"C:\Windows\System32\msiexec.exe")
        );
        assert_eq!(
            launch.parameters,
            format!(
                "/i \"{}\" /passive /promptrestart AUTOLAUNCHAPP=True",
                pkg.display()
            )
        );

        for missing in [None, Some(""), Some("  ")] {
            let fallback = installer_launch(InstallKind::Msi, pkg, missing).unwrap();
            assert_eq!(fallback.program, PathBuf::from("msiexec.exe"));
        }
    }

    #[test]
    fn portable_has_no_installer_launch() {
        assert_eq!(
            installer_launch(InstallKind::Portable, Path::new("AgentMux.exe.new"), None),
            None
        );
    }

    #[test]
    fn semver_ordering_and_validation() {
        assert!(is_newer_version("v0.1.2", "v0.1.3"));
        assert!(is_newer_version("0.1.2", "v0.1.10"));
        assert!(is_newer_version("v0.1.2-rc.1", "v0.1.2"));
        assert!(is_newer_version("v0.1.2-rc.1", "v0.1.2-rc.2"));
        assert!(!is_newer_version("v0.1.2", "v0.1.2"));
        assert!(!is_newer_version("v0.1.2", "v0.1.2-rc.1"));
        assert!(!is_newer_version("v0.1.3", "v0.1.2"));
        assert!(!is_newer_version("v0.1.2", "bad"));
        assert!(!is_newer_version("bad", "v0.1.3"));
    }

    #[test]
    fn detect_install_kind_distinguishes_nsis_msi_and_portable() {
        assert_eq!(
            detect_install_kind(Path::new(r"C:\Users\me\AppData\Local\AgentMux\agentmux-desktop.exe"), true),
            InstallKind::Nsis
        );
        assert_eq!(
            detect_install_kind(Path::new(r"C:\Program Files\AgentMux\agentmux-desktop.exe"), false),
            InstallKind::Msi
        );
        assert_eq!(
            detect_install_kind(Path::new(r"D:\Tools\AgentMux_0.1.2_x64_portable.exe"), false),
            InstallKind::Portable
        );
        assert_eq!(
            detect_install_kind(Path::new(r"C:\Users\me\Desktop\AgentMux.exe"), false),
            InstallKind::Portable
        );
    }

    #[test]
    fn evaluate_release_selects_matching_windows_asset_and_validates_urls() {
        let rel = GitHubRelease {
            tag_name: "v0.1.3".to_string(),
            name: Some("AgentMux v0.1.3".to_string()),
            body: Some("New features".to_string()),
            html_url: Some("https://github.com/whr819987540/agentmux/releases/tag/v0.1.3".to_string()),
            draft: false,
            prerelease: false,
            published_at: Some("2026-12-12T15:00:00Z".to_string()),
            assets: vec![
                GitHubAsset {
                    name: "AgentMux_0.1.3_x64_portable.exe".to_string(),
                    size: 15_000_000,
                    browser_download_url: "https://github.com/whr819987540/agentmux/releases/download/v0.1.3/AgentMux_0.1.3_x64_portable.exe".to_string(),
                },
                GitHubAsset {
                    name: "AgentMux_0.1.3_x64-setup.exe".to_string(),
                    size: 3_200_000,
                    browser_download_url: "https://github.com/whr819987540/agentmux/releases/download/v0.1.3/AgentMux_0.1.3_x64-setup.exe".to_string(),
                },
                GitHubAsset {
                    name: "AgentMux_0.1.3_x64_en-US.msi".to_string(),
                    size: 4_800_000,
                    browser_download_url: "https://github.com/whr819987540/agentmux/releases/download/v0.1.3/AgentMux_0.1.3_x64_en-US.msi".to_string(),
                },
                GitHubAsset {
                    name: "SHA256SUMS.txt".to_string(),
                    size: 488,
                    browser_download_url: "https://github.com/whr819987540/agentmux/releases/download/v0.1.3/SHA256SUMS.txt".to_string(),
                },
            ],
        };

        let eval_portable = evaluate_release("v0.1.2", &rel, InstallKind::Portable, None);
        assert!(eval_portable.snapshot.update_available);
        assert!(eval_portable.snapshot.can_auto_install);
        assert_eq!(
            eval_portable.snapshot.asset_name.as_deref(),
            Some("AgentMux_0.1.3_x64_portable.exe")
        );

        let eval_nsis = evaluate_release("v0.1.2", &rel, InstallKind::Nsis, None);
        assert_eq!(
            eval_nsis.snapshot.asset_name.as_deref(),
            Some("AgentMux_0.1.3_x64-setup.exe")
        );

        let eval_msi = evaluate_release("v0.1.2", &rel, InstallKind::Msi, None);
        assert_eq!(
            eval_msi.snapshot.asset_name.as_deref(),
            Some("AgentMux_0.1.3_x64_en-US.msi")
        );

        // Same version is up_to_date
        let eval_same = evaluate_release("v0.1.3", &rel, InstallKind::Portable, None);
        assert!(!eval_same.snapshot.update_available);
        assert_eq!(eval_same.snapshot.phase, UpdatePhase::UpToDate);
        assert!(eval_same.selected.is_none());
    }

    // Unix paths are not absolute on Windows.
    #[cfg(unix)]
    #[test]
    fn detect_linux_install_kind_only_trusts_our_own_appimage_mount() {
        let appimage = Path::new("/home/me/Apps/AgentMux.AppImage");
        let mount = Path::new("/tmp/.mount_AgentMabc");
        let inside = Path::new("/tmp/.mount_AgentMabc/usr/bin/agentmux-desktop");
        assert_eq!(
            detect_linux_install_kind(inside, Some(appimage), Some(mount)),
            InstallKind::AppImage
        );
        assert_eq!(own_appimage(inside, Some(appimage), Some(mount)), Some(appimage));

        // Started from a terminal that is an AppImage itself: APPIMAGE names the terminal.
        let installed = Path::new("/usr/bin/agentmux-desktop");
        let terminal = Path::new("/home/me/Apps/SomeTerminal.AppImage");
        let terminal_mount = Path::new("/tmp/.mount_SomeTxyz");
        assert_eq!(
            detect_linux_install_kind(installed, Some(terminal), Some(terminal_mount)),
            InstallKind::Deb
        );
        assert_eq!(own_appimage(installed, Some(terminal), Some(terminal_mount)), None);
        assert_eq!(own_appimage(installed, Some(terminal), Some(Path::new("/"))), None);

        assert_eq!(
            detect_linux_install_kind(Path::new("/src/target/release/agentmux-desktop"), None, None),
            InstallKind::Unmanaged
        );
    }

    #[test]
    fn linux_kinds_only_select_their_own_package() {
        let release = build_canonical_fallback_release(
            DEFAULT_GITHUB_WEB_BASE,
            DEFAULT_UPDATE_REPO,
            "v1.2.0",
            "https://github.com/whr819987540/agentmux/releases/tag/v1.2.0",
        );
        let pick = |kind| evaluate_release("v1.1.0", &release, kind, None);

        let appimage = pick(InstallKind::AppImage);
        assert!(appimage.snapshot.can_auto_install);
        assert_eq!(
            appimage.snapshot.asset_name.as_deref(),
            Some("AgentMux_1.2.0_amd64.AppImage")
        );
        let deb = pick(InstallKind::Deb);
        assert_eq!(deb.snapshot.asset_name.as_deref(), Some("AgentMux_1.2.0_amd64.deb"));
        assert_eq!(deb.snapshot.install_kind, InstallKind::Deb);

        let unmanaged = pick(InstallKind::Unmanaged);
        assert!(unmanaged.snapshot.update_available && !unmanaged.snapshot.can_auto_install);
        assert!(unmanaged.selected.is_none());

        // A release from before the Linux client existed offers nothing to install.
        let mut windows_only = release.clone();
        windows_only
            .assets
            .retain(|a| !a.name.ends_with(".deb") && !a.name.ends_with(".AppImage"));
        let none = evaluate_release("v1.1.0", &windows_only, InstallKind::Deb, None);
        assert!(!none.snapshot.can_auto_install && none.selected.is_none());
        let windows = evaluate_release("v1.1.0", &release, InstallKind::Nsis, None);
        assert_eq!(
            windows.snapshot.asset_name.as_deref(),
            Some("AgentMux_1.2.0_x64-setup.exe")
        );
        assert_eq!(
            serde_json::to_string(&InstallKind::AppImage).unwrap(),
            "\"appimage\""
        );
    }

    #[test]
    fn update_result_marker_text_round_trips() {
        let marker = UpdateResultMarker {
            status: "failed".to_string(),
            code: Some(100),
            kind: "deb".to_string(),
            message: "line one\nline two".to_string(),
        };
        let parsed = parse_update_result_marker(&marker.to_file_text()).unwrap();
        assert_eq!(parsed.message, "line one line two");
        assert_eq!((parsed.status, parsed.code, parsed.kind), (marker.status, marker.code, marker.kind));
    }

    #[test]
    fn evaluate_release_rejects_untrusted_download_host() {
        let rel = GitHubRelease {
            tag_name: "v0.1.3".to_string(),
            name: None,
            body: None,
            html_url: None,
            draft: false,
            prerelease: false,
            published_at: None,
            assets: vec![
                GitHubAsset {
                    name: "AgentMux_0.1.3_x64_portable.exe".to_string(),
                    size: 100,
                    browser_download_url: "https://evil.example.com/payload.exe".to_string(),
                },
                GitHubAsset {
                    name: "SHA256SUMS.txt".to_string(),
                    size: 100,
                    browser_download_url: "https://github.com/whr819987540/agentmux/releases/download/v0.1.3/SHA256SUMS.txt".to_string(),
                },
            ],
        };

        let eval = evaluate_release("v0.1.2", &rel, InstallKind::Portable, None);
        assert!(eval.snapshot.update_available);
        assert!(!eval.snapshot.can_auto_install);
        assert!(eval.selected.is_none());
    }

    #[test]
    fn should_prompt_respects_skip_and_session_dismissal() {
        let mut snap = UpdateStatusSnapshot::idle("v0.1.2", InstallKind::Portable, None);
        snap.update_available = true;
        snap.latest_version = Some("v0.1.3".to_string());
        snap.phase = UpdatePhase::Available;

        assert!(should_prompt_user(&snap, None, None));
        assert!(!should_prompt_user(&snap, Some("v0.1.3"), None));
        assert!(!should_prompt_user(&snap, Some("0.1.3"), None));
        assert!(!should_prompt_user(&snap, None, Some("v0.1.3")));
        assert!(should_prompt_user(&snap, Some("v0.1.2"), None));
    }

    #[test]
    fn ready_to_install_phase_roundtrips_as_snake_case() {
        let encoded = serde_json::to_string(&UpdatePhase::ReadyToInstall).unwrap();
        assert_eq!(encoded, "\"ready_to_install\"");
        let decoded: UpdatePhase = serde_json::from_str(&encoded).unwrap();
        assert_eq!(decoded, UpdatePhase::ReadyToInstall);
    }

    #[test]
    fn parse_redirect_and_build_fallback_release_evaluates_windows_assets() {
        let (tag, url) = parse_release_tag_from_redirect_location(
            "https://github.com/whr819987540/agentmux/releases/tag/v1.0.2?foo=1",
            "https://github.com/whr819987540/agentmux/releases/latest",
            DEFAULT_UPDATE_REPO,
        )
        .unwrap();
        assert_eq!(tag, "v1.0.2");
        assert_eq!(
            url,
            "https://github.com/whr819987540/agentmux/releases/tag/v1.0.2"
        );

        let (rel_tag, rel_url) = parse_release_tag_from_redirect_location(
            "/whr819987540/agentmux/releases/tag/v1.0.2",
            "https://github.com/whr819987540/agentmux/releases/latest",
            DEFAULT_UPDATE_REPO,
        )
        .unwrap();
        assert_eq!(rel_tag, "v1.0.2");
        assert_eq!(rel_url, url);

        assert!(parse_release_tag_from_redirect_location(
            "https://github.com/other/repo/releases/tag/v1.0.2",
            "https://github.com/whr819987540/agentmux/releases/latest",
            DEFAULT_UPDATE_REPO,
        )
        .is_err());

        let sha = "a".repeat(64);
        let sums = format!(
            "{sha}  AgentMux_1.0.2_x64_portable.exe\n{sha}  AgentMux_1.0.2_x64-setup.exe\n{sha}  ..evil.exe\n"
        );
        let release = build_fallback_release_from_checksums(
            DEFAULT_GITHUB_WEB_BASE,
            DEFAULT_UPDATE_REPO,
            &tag,
            &url,
            Some(&sums),
        );
        let eval = evaluate_release("v1.0.1", &release, InstallKind::Portable, None);
        assert!(eval.snapshot.update_available);
        assert!(eval.snapshot.can_auto_install);
        assert_eq!(eval.snapshot.latest_version.as_deref(), Some("v1.0.2"));
        assert_eq!(
            eval.selected.as_ref().map(|s| s.asset.name.as_str()),
            Some("AgentMux_1.0.2_x64_portable.exe")
        );
        assert_eq!(
            eval.selected
                .as_ref()
                .map(|s| s.asset.browser_download_url.as_str()),
            Some("https://github.com/whr819987540/agentmux/releases/download/v1.0.2/AgentMux_1.0.2_x64_portable.exe")
        );
        assert!(!release.assets.iter().any(|a| a.name.contains("evil")));

        let canonical = build_canonical_fallback_release(
            DEFAULT_GITHUB_WEB_BASE,
            DEFAULT_UPDATE_REPO,
            "v1.0.5",
            "https://github.com/whr819987540/agentmux/releases/tag/v1.0.5",
        );
        let eval_nsis = evaluate_release("v1.0.4", &canonical, InstallKind::Nsis, None);
        assert!(eval_nsis.snapshot.update_available);
        assert!(eval_nsis.snapshot.can_auto_install);
        assert_eq!(
            eval_nsis.selected.as_ref().map(|s| s.asset.name.as_str()),
            Some("AgentMux_1.0.5_x64-setup.exe")
        );
    }

    #[test]
    fn parse_and_hash_sha256_sums() {
        let dir = tempdir().unwrap();
        let file_path = dir.path().join("test.bin");
        std::fs::write(&file_path, b"agentmux-update-test").unwrap();

        let digest = sha256_file_hex(&file_path).unwrap();
        assert_eq!(digest, sha256_hex(b"agentmux-update-test"));

        let sums_text = format!(
            "{}  AgentMux_0.1.3_x64_portable.exe\n# comment\ninvalid line\n",
            digest.to_uppercase()
        );
        let parsed = parse_sha256_sums(&sums_text);
        assert_eq!(
            parsed.get("AgentMux_0.1.3_x64_portable.exe").map(String::as_str),
            Some(digest.as_str())
        );
    }

    #[test]
    fn portable_replace_script_quotes_spaces_unicode_and_apostrophes() {
        let current = PathBuf::from(r"C:\Users\O'Brien\测试 目录\AgentMux.exe");
        let staged = PathBuf::from(r"C:\Users\O'Brien\测试 目录\AgentMux.exe.new");
        let marker = PathBuf::from(r"C:\Users\O'Brien\AppData\Roaming\agentmux\update-result.txt");
        let script = build_portable_replace_ps1(4242, &current, &staged, &marker);
        assert!(script.contains("$targetPid = 4242"));
        assert!(script.contains(r"'C:\Users\O''Brien\测试 目录\AgentMux.exe'"));
        assert!(script.contains(r"'C:\Users\O''Brien\测试 目录\AgentMux.exe.new'"));
        assert!(script.contains(r"$markerPath = 'C:\Users\O''Brien\AppData\Roaming\agentmux\update-result.txt'"));
        assert!(script.contains("Move-Item -LiteralPath"));
        assert!(script.contains("Start-Process -FilePath $targetExe"));
    }

    #[test]
    fn portable_replace_relaunches_even_when_the_swap_fails() {
        // R3-L-06: the relaunch used to sit inside `if ($replaced)`, so a failed swap (exe
        // still locked, AV interference) rolled back and left nothing running.
        let script = build_portable_replace_ps1(
            1,
            Path::new(r"C:\a\AgentMux.exe"),
            Path::new(r"C:\a\AgentMux.exe.new"),
            Path::new(r"C:\m\update-result.txt"),
        );
        let fail_branch = script.find("Write-UpdateMarker 'failed'").expect("failure marker");
        let relaunch = script.rfind("Start-Process -FilePath $targetExe").unwrap();
        assert!(relaunch > fail_branch, "relaunch comes after both branches:\n{script}");
        assert!(script.contains("Write-UpdateMarker 'ok' 0 ''"));
        assert_eq!(script.matches("Start-Process").count(), 1);
    }

    #[test]
    fn installer_helper_waits_for_the_installer_and_relaunches_on_failure() {
        let pkg = Path::new(r"C:\Temp\agentmux-update\AgentMux_0.7.0_x64_en-US.msi");
        let launch = installer_launch(InstallKind::Msi, pkg, Some(r"C:\Windows")).unwrap();
        let app = Path::new(r"C:\Program Files\AgentMux\AgentMux.exe");
        let marker = Path::new(r"C:\m\update-result.txt");
        let script = build_installer_update_ps1(77, InstallKind::Msi, &launch, app, marker);
        assert!(script.contains("$targetPid = 77"));
        assert!(script.contains(r"$installer = 'C:\Windows\System32\msiexec.exe'"));
        assert!(script.contains("-PassThru -Wait"));
        assert!(script.contains("@(0, 3010, 1641) -contains $code"));
        assert!(script.contains("@(1602) -contains $code"));
        assert!(script.contains("kind=msi"));
        assert!(script.contains(r"$appExe = 'C:\Program Files\AgentMux\AgentMux.exe'"));
        // The old version is started again when the install did not succeed.
        let else_branch = script.find("Write-UpdateMarker 'failed'").unwrap();
        assert!(script[else_branch..].contains("Start-Process -FilePath $appExe"));

        let nsis_pkg = Path::new(r"C:\Temp\AgentMux_0.7.0_x64-setup.exe");
        let nsis = installer_launch(InstallKind::Nsis, nsis_pkg, None).unwrap();
        let script = build_installer_update_ps1(1, InstallKind::Nsis, &nsis, app, marker);
        assert!(script.contains("@(0) -contains $code"));
        assert!(script.contains("@(1) -contains $code"));
        assert!(script.contains("$installerArgs = '/P /UPDATE /R'"));
    }

    #[test]
    fn update_result_marker_parses_and_describes_the_outcome() {
        let failed = parse_update_result_marker(
            "\u{feff}status=failed\ncode=1603\nkind=msi\nmessage=\n",
        )
        .unwrap();
        assert_eq!(failed.code, Some(1603));
        assert!(!failed.is_success());
        let (title, body) = failed.notice("0.6.5");
        assert_eq!(title, "AgentMux 更新未完成");
        assert!(body.contains("v0.6.5") && body.contains("1603"), "{body}");

        let cancelled = parse_update_result_marker(
            "status=cancelled\ncode=\nkind=nsis\nmessage=The operation was canceled by the user.\n",
        )
        .unwrap();
        assert_eq!(cancelled.code, None);
        let (title, body) = cancelled.notice("v0.6.5");
        assert_eq!(title, "AgentMux 更新已取消");
        assert!(body.contains("canceled by the user"));

        let ok = parse_update_result_marker("status=ok\ncode=0\nkind=portable\n").unwrap();
        assert!(ok.is_success());
        assert_eq!(ok.notice("0.7.0").1, "当前版本 v0.7.0");

        assert_eq!(parse_update_result_marker(""), None);
        assert_eq!(parse_update_result_marker("garbage"), None);
    }

    #[test]
    fn release_page_url_allowlist_checks_repo() {
        assert!(is_allowed_release_page_url(
            "https://github.com/whr819987540/agentmux/releases/tag/v0.1.3",
            DEFAULT_UPDATE_REPO
        ));
        assert!(!is_allowed_release_page_url(
            "https://github.com/other/repo/releases/tag/v0.1.3",
            DEFAULT_UPDATE_REPO
        ));
        assert!(!is_allowed_release_page_url(
            "javascript:alert(1)",
            DEFAULT_UPDATE_REPO
        ));
    }
}
