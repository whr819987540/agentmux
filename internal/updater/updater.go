package updater

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/version"
)

const (
	StateIdle        = "idle"
	StateChecking    = "checking"
	StateAvailable   = "available"
	StateUpToDate    = "up_to_date"
	StateDownloading = "downloading"
	StateInstalling  = "installing"
	StateRestarting  = "restarting"
	StateError       = "error"

	defaultAPIBaseURL    = "https://api.github.com"
	defaultWebBaseURL    = "https://github.com"
	defaultCheckInterval = 6 * time.Hour
	initialCheckDelay    = 5 * time.Second
	maxAPIResponseBytes  = 2 << 20   // 2 MiB
	maxChecksumsBytes    = 256 << 10 // 256 KiB
	maxArchiveBytes      = 128 << 20 // 128 MiB
	maxBinaryBytes       = 128 << 20 // 128 MiB

	// defaultCheckTimeout bounds a whole version check (Check), whatever the
	// caller's context, so a stalled GitHub API can never keep m.checking set
	// (which blocks StartApply with 409 and skips periodic checks).
	defaultCheckTimeout = 20 * time.Second
	// responseHeaderTimeout bounds the wait for response headers of every
	// GitHub request (API, checksums, archive). Body transfer of the archive is
	// bounded by runApply's own deadline instead of a client-wide Timeout.
	responseHeaderTimeout = 30 * time.Second
)

var (
	ErrUpdateInProgress      = errors.New("an update operation is already in progress")
	ErrNoUpdateAvailable     = errors.New("no newer version is currently available")
	ErrVersionMismatch       = errors.New("requested update version does not match detected latest version")
	ErrSelfUpdateUnsupported = errors.New("self-update is not supported in this runtime environment")
	errChecksumsNotFound     = errors.New("SHA256SUMS.txt not found (HTTP 404)")
)

// SemVer represents a parsed semantic version (major.minor.patch[-prerelease]).
type SemVer struct {
	Major      int
	Minor      int
	Patch      int
	PreRelease string
}

// ParseSemVer parses a SemVer tag such as "v0.1.2", "0.1.2", or "v0.2.0-rc.1+build".
func ParseSemVer(raw string) (SemVer, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if s == "" {
		return SemVer{}, errors.New("empty version")
	}

	// Strip build metadata (+...)
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}

	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
		if pre == "" {
			return SemVer{}, fmt.Errorf("invalid prerelease in version %q", raw)
		}
	}

	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return SemVer{}, fmt.Errorf("invalid semver %q", raw)
	}

	nums := make([]int, 3)
	for i := 0; i < len(parts); i++ {
		if parts[i] == "" {
			return SemVer{}, fmt.Errorf("invalid semver segment in %q", raw)
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return SemVer{}, fmt.Errorf("invalid semver number in %q", raw)
		}
		nums[i] = n
	}

	return SemVer{
		Major:      nums[0],
		Minor:      nums[1],
		Patch:      nums[2],
		PreRelease: pre,
	}, nil
}

// CompareSemVer compares two semantic versions according to SemVer 2.0.0 precedence.
// Returns -1 if a < b, 0 if a == b, and 1 if a > b.
func CompareSemVer(a, b SemVer) int {
	if a.Major != b.Major {
		return cmpInt(a.Major, b.Major)
	}
	if a.Minor != b.Minor {
		return cmpInt(a.Minor, b.Minor)
	}
	if a.Patch != b.Patch {
		return cmpInt(a.Patch, b.Patch)
	}
	if a.PreRelease == b.PreRelease {
		return 0
	}
	// Release > prerelease
	if a.PreRelease == "" {
		return 1
	}
	if b.PreRelease == "" {
		return -1
	}

	aIDs := strings.Split(a.PreRelease, ".")
	bIDs := strings.Split(b.PreRelease, ".")
	minLen := len(aIDs)
	if len(bIDs) < minLen {
		minLen = len(bIDs)
	}
	for i := 0; i < minLen; i++ {
		if aIDs[i] == bIDs[i] {
			continue
		}
		aNum, aErr := strconv.Atoi(aIDs[i])
		bNum, bErr := strconv.Atoi(bIDs[i])
		switch {
		case aErr == nil && bErr == nil:
			return cmpInt(aNum, bNum)
		case aErr == nil && bErr != nil:
			return -1
		case aErr != nil && bErr == nil:
			return 1
		default:
			if aIDs[i] < bIDs[i] {
				return -1
			}
			return 1
		}
	}
	return cmpInt(len(aIDs), len(bIDs))
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

// IsNewerVersion returns true iff both versions parse as valid SemVer and latest > current.
func IsNewerVersion(current, latest string) bool {
	cur, err := ParseSemVer(current)
	if err != nil {
		return false
	}
	lat, err := ParseSemVer(latest)
	if err != nil {
		return false
	}
	return CompareSemVer(lat, cur) > 0
}

// NormalizeTag formats a version tag with a leading lowercase "v".
func NormalizeTag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		return "v" + s[1:]
	}
	return "v" + s
}

// ParseSHA256Sums parses a standard sha256sum file into a map[filename]lowercaseHex.
func ParseSHA256Sums(content string) map[string]string {
	out := make(map[string]string)
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		if len(sum) != 64 || !isHexString(sum) {
			continue
		}
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		name = filepath.Base(name)
		if name != "" && name != "." && name != "/" {
			out[name] = sum
		}
	}
	return out
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// Status describes the current update check / install state returned by APIs and SSE.
type Status struct {
	CurrentVersion   string `json:"current_version"`
	LatestVersion    string `json:"latest_version,omitempty"`
	UpdateAvailable  bool   `json:"update_available"`
	State            string `json:"state"`
	ReleaseName      string `json:"release_name,omitempty"`
	ReleaseNotes     string `json:"release_notes,omitempty"`
	ReleaseURL       string `json:"release_url,omitempty"`
	PublishedAt      string `json:"published_at,omitempty"`
	AssetName        string `json:"asset_name,omitempty"`
	AssetSize        int64  `json:"asset_size,omitempty"`
	CanSelfUpdate    bool   `json:"can_self_update"`
	SelfUpdateReason string `json:"self_update_reason,omitempty"`
	DownloadBytes    int64  `json:"download_bytes,omitempty"`
	TotalBytes       int64  `json:"total_bytes,omitempty"`
	CheckedAt        string `json:"checked_at,omitempty"`
	LastError        string `json:"last_error,omitempty"`
	SkippedVersion   string `json:"skipped_version,omitempty"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	Body        string        `json:"body"`
	HTMLURL     string        `json:"html_url"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	PublishedAt string        `json:"published_at"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Options configures a Manager instance.
type Options struct {
	CurrentVersion        string
	Repo                  string
	APIBaseURL            string
	WebBaseURL            string
	HTTPClient            *http.Client
	GOOS                  string
	GOARCH                string
	ExecutablePath        string
	AllowInsecureDownload bool
	CheckInterval         time.Duration
	CheckTimeout          time.Duration
	OnStatusChange        func(Status)
	OnRestart             func(exePath string)
	NowFunc               func() time.Time
	// SupervisorCheck reports whether the process supervisor (systemd) restarts
	// AgentMux safely after an update (R3-M-19). When it returns false, self-update
	// is unavailable and reason (with the fix) is shown in the update status.
	SupervisorCheck func(ctx context.Context) (ok bool, reason string)
}

// Manager handles version discovery, SHA-256 verification, and atomic binary replacement.
type Manager struct {
	opts Options

	mu           sync.Mutex
	status       Status
	assetURL     string
	checksumsURL string
	active       bool
	checking     bool
}

// NewManager creates an update Manager with safe defaults.
func NewManager(opts Options) *Manager {
	if strings.TrimSpace(opts.CurrentVersion) == "" {
		opts.CurrentVersion = version.Normalized()
	} else {
		opts.CurrentVersion = NormalizeTag(opts.CurrentVersion)
	}
	if strings.TrimSpace(opts.Repo) == "" {
		opts.Repo = version.DefaultGitHubRepo
	}
	apiDefaulted := strings.TrimSpace(opts.APIBaseURL) == ""
	if apiDefaulted {
		opts.APIBaseURL = defaultAPIBaseURL
	}
	opts.APIBaseURL = strings.TrimRight(opts.APIBaseURL, "/")
	if strings.TrimSpace(opts.WebBaseURL) == "" {
		if apiDefaulted || strings.EqualFold(opts.APIBaseURL, defaultAPIBaseURL) {
			opts.WebBaseURL = defaultWebBaseURL
		} else {
			opts.WebBaseURL = opts.APIBaseURL
		}
	}
	opts.WebBaseURL = strings.TrimRight(opts.WebBaseURL, "/")
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.CheckInterval <= 0 {
		opts.CheckInterval = defaultCheckInterval
	}
	if opts.CheckTimeout <= 0 {
		opts.CheckTimeout = defaultCheckTimeout
	}
	if opts.NowFunc == nil {
		opts.NowFunc = func() time.Time { return time.Now().UTC() }
	}

	m := &Manager{
		opts: opts,
		status: Status{
			CurrentVersion: opts.CurrentVersion,
			State:          StateIdle,
		},
	}
	if opts.HTTPClient == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = responseHeaderTimeout
		m.opts.HTTPClient = &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				return m.validateDownloadURL(req.URL.String())
			},
		}
	}

	canUpdate, reason, _ := m.evaluateSelfUpdateSupport()
	m.status.CanSelfUpdate = canUpdate
	m.status.SelfUpdateReason = reason
	return m
}

// Status returns a thread-safe snapshot of the current update status.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// StartPeriodic runs automatic background version checks until ctx is cancelled.
func (m *Manager) StartPeriodic(ctx context.Context, isAutoEnabled func(context.Context) bool) {
	go m.RunPeriodic(ctx, isAutoEnabled)
}

// RunPeriodic runs automatic version checks synchronously until ctx is cancelled.
func (m *Manager) RunPeriodic(ctx context.Context, isAutoEnabled func(context.Context) bool) {
	timer := time.NewTimer(initialCheckDelay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	runOnce := func() {
		if isAutoEnabled != nil && !isAutoEnabled(ctx) {
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		if _, err := m.Check(checkCtx); err != nil && !errors.Is(err, ErrUpdateInProgress) {
			log.Printf("updater: periodic version check failed: %v", err)
		}
	}

	runOnce()

	ticker := time.NewTicker(m.opts.CheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}

// Check queries GitHub Releases for the latest release and updates Manager state.
// It never runs longer than Options.CheckTimeout, even if ctx has no deadline.
func (m *Manager) Check(ctx context.Context) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, m.opts.CheckTimeout)
	defer cancel()

	m.mu.Lock()
	if m.active || m.checking {
		st := m.status
		m.mu.Unlock()
		return st, ErrUpdateInProgress
	}
	m.checking = true
	prev := m.status
	m.status.State = StateChecking
	m.status.LastError = ""
	checkingSnap := m.status
	m.mu.Unlock()

	committed := false
	defer func() {
		if !committed {
			m.mu.Lock()
			m.checking = false
			if !m.active && m.status.State == StateChecking {
				m.status = prev
			}
			m.mu.Unlock()
		}
	}()

	m.notify(checkingSnap)

	rel, err := m.fetchLatestRelease(ctx)
	nowStr := m.opts.NowFunc().Format(time.RFC3339)

	if err != nil {
		m.mu.Lock()
		m.checking = false
		committed = true
		if m.active {
			st := m.status
			m.mu.Unlock()
			return st, ErrUpdateInProgress
		}
		// Preserve previously detected update metadata if any, while reporting the check error.
		m.status = prev
		m.status.State = StateError
		m.status.LastError = err.Error()
		m.status.CheckedAt = nowStr
		snap := m.status
		m.mu.Unlock()
		m.notify(snap)
		return snap, err
	}

	latestTag := NormalizeTag(rel.TagName)
	updateAvail := !rel.Draft && !rel.Prerelease && IsNewerVersion(m.opts.CurrentVersion, latestTag)

	asset, checksumsAsset := selectLinuxAssets(rel.Assets, latestTag, m.opts.GOARCH)
	canUpdate, reason, _ := m.evaluateSelfUpdateSupport()
	if updateAvail && canUpdate {
		if asset == nil {
			canUpdate = false
			reason = fmt.Sprintf("release %s does not include a linux/%s archive", latestTag, m.opts.GOARCH)
		} else if checksumsAsset == nil {
			canUpdate = false
			reason = fmt.Sprintf("release %s does not include SHA256SUMS.txt", latestTag)
		} else if err := m.validateDownloadURL(asset.BrowserDownloadURL); err != nil {
			canUpdate = false
			reason = fmt.Sprintf("asset download URL rejected: %v", err)
		} else if err := m.validateDownloadURL(checksumsAsset.BrowserDownloadURL); err != nil {
			canUpdate = false
			reason = fmt.Sprintf("checksums URL rejected: %v", err)
		}
	}

	nextState := StateUpToDate
	if updateAvail {
		nextState = StateAvailable
	}

	next := Status{
		CurrentVersion:   m.opts.CurrentVersion,
		LatestVersion:    latestTag,
		UpdateAvailable:  updateAvail,
		State:            nextState,
		ReleaseName:      strings.TrimSpace(rel.Name),
		ReleaseNotes:     strings.TrimSpace(rel.Body),
		ReleaseURL:       strings.TrimSpace(rel.HTMLURL),
		PublishedAt:      strings.TrimSpace(rel.PublishedAt),
		CanSelfUpdate:    canUpdate,
		SelfUpdateReason: reason,
		CheckedAt:        nowStr,
	}
	if asset != nil {
		next.AssetName = asset.Name
		next.AssetSize = asset.Size
	}

	m.mu.Lock()
	m.checking = false
	committed = true
	if m.active {
		st := m.status
		m.mu.Unlock()
		return st, ErrUpdateInProgress
	}
	m.status = next
	if asset != nil {
		m.assetURL = asset.BrowserDownloadURL
	} else {
		m.assetURL = ""
	}
	if checksumsAsset != nil {
		m.checksumsURL = checksumsAsset.BrowserDownloadURL
	} else {
		m.checksumsURL = ""
	}
	m.mu.Unlock()

	m.notify(next)
	return next, nil
}

// StartApply validates update readiness and begins downloading & installing the update asynchronously.
func (m *Manager) StartApply(targetVersion string) (Status, error) {
	m.mu.Lock()
	if m.active || m.checking {
		st := m.status
		m.mu.Unlock()
		return st, ErrUpdateInProgress
	}
	if !m.status.UpdateAvailable || m.status.LatestVersion == "" {
		st := m.status
		m.mu.Unlock()
		return st, ErrNoUpdateAvailable
	}
	if reqVer := strings.TrimSpace(targetVersion); reqVer != "" {
		if NormalizeTag(reqVer) != m.status.LatestVersion {
			st := m.status
			m.mu.Unlock()
			return st, fmt.Errorf("%w: requested %s, latest %s", ErrVersionMismatch, reqVer, m.status.LatestVersion)
		}
	}

	canUpdate, reason, exePath := m.evaluateSelfUpdateSupport()
	if !canUpdate || !m.status.CanSelfUpdate || m.assetURL == "" || m.checksumsURL == "" {
		if reason == "" {
			reason = m.status.SelfUpdateReason
		}
		if reason == "" {
			reason = "missing release asset or checksum"
		}
		st := m.status
		m.mu.Unlock()
		return st, fmt.Errorf("%w: %s", ErrSelfUpdateUnsupported, reason)
	}

	assetName := m.status.AssetName
	assetURL := m.assetURL
	checksumsURL := m.checksumsURL
	expectedSize := m.status.AssetSize

	m.active = true
	m.status.State = StateDownloading
	m.status.DownloadBytes = 0
	m.status.TotalBytes = expectedSize
	m.status.LastError = ""
	snap := m.status
	m.mu.Unlock()

	m.notify(snap)

	go m.runApply(exePath, assetName, assetURL, checksumsURL)
	return snap, nil
}

// Temporary files of an update in the executable's directory (os.CreateTemp patterns:
// the "*" stands for the random part).
const (
	archiveTempPattern = ".agentmux-update-*.tar.gz"
	stagedTempPattern  = ".agentmux-staged-*"
	// staleTempAge is far beyond the 10 minutes an update may take, so a file this old
	// belongs to no running update, not even to another AgentMux's.
	staleTempAge = time.Hour
)

// removeStaleTemps deletes the temporary files in dir that updates left behind when the
// server was stopped or crashed in the middle of one (R4-server-07).
func removeStaleTemps(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return // the update itself reports an unusable directory
	}
	for _, e := range entries {
		archive, _ := filepath.Match(archiveTempPattern, e.Name())
		staged, _ := filepath.Match(stagedTempPattern, e.Name())
		if !archive && !staged {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) <= staleTempAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			log.Printf("updater: remove leftover %s: %v", e.Name(), err)
		}
	}
}

func (m *Manager) runApply(exePath, assetName, assetURL, checksumsURL string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	removeStaleTemps(filepath.Dir(exePath), time.Now())

	fail := func(err error) {
		m.mu.Lock()
		m.active = false
		m.status.State = StateError
		m.status.LastError = err.Error()
		snap := m.status
		m.mu.Unlock()
		m.notify(snap)
	}

	// 1. Download and parse SHA256SUMS.txt first so we always verify integrity.
	sums, err := m.fetchChecksums(ctx, checksumsURL)
	if err != nil {
		fail(fmt.Errorf("download checksums: %w", err))
		return
	}
	expectedHash, ok := sums[assetName]
	if !ok || expectedHash == "" {
		fail(fmt.Errorf("SHA256SUMS.txt does not contain checksum for %s", assetName))
		return
	}

	// 2. Download tarball to a temporary file inside exePath's directory (same filesystem).
	targetDir := filepath.Dir(exePath)
	archiveFile, err := os.CreateTemp(targetDir, archiveTempPattern)
	if err != nil {
		fail(fmt.Errorf("create temp archive in %s: %w", targetDir, err))
		return
	}
	archivePath := archiveFile.Name()
	defer func() {
		_ = archiveFile.Close()
		_ = os.Remove(archivePath)
	}()

	actualHash, err := m.downloadAndHash(ctx, assetURL, archiveFile)
	if err != nil {
		fail(fmt.Errorf("download release archive: %w", err))
		return
	}
	if err := archiveFile.Sync(); err != nil {
		fail(fmt.Errorf("sync archive: %w", err))
		return
	}
	if err := archiveFile.Close(); err != nil {
		fail(fmt.Errorf("close archive: %w", err))
		return
	}

	if !strings.EqualFold(actualHash, expectedHash) {
		fail(fmt.Errorf("SHA-256 mismatch for %s: got %s, expected %s", assetName, actualHash, expectedHash))
		return
	}

	// 3. Transition to installing, extract binary to temp staging file, verify ELF header, atomically replace.
	m.mu.Lock()
	m.status.State = StateInstalling
	installSnap := m.status
	m.mu.Unlock()
	m.notify(installSnap)

	stagedPath, err := extractAgentMuxBinary(archivePath, targetDir, m.opts.GOOS == "linux")
	if err != nil {
		fail(fmt.Errorf("extract updated binary: %w", err))
		return
	}
	defer func() {
		// Removed only if Rename failed; after Rename succeeds, stagedPath no longer exists.
		_ = os.Remove(stagedPath)
	}()

	if err := os.Chmod(stagedPath, 0o755); err != nil {
		fail(fmt.Errorf("chmod staged binary: %w", err))
		return
	}

	// R3-M-19: keep the running version as <exe>.prev so a new version that does
	// not start can be undone with `agentmux --rollback` (before, the old binary
	// was simply overwritten).
	if err := KeepPrevious(exePath); err != nil {
		fail(fmt.Errorf("keep a copy of the current binary for rollback: %w", err))
		return
	}

	if err := os.Rename(stagedPath, exePath); err != nil {
		fail(fmt.Errorf("replace binary %s: %w", exePath, err))
		return
	}

	// 4. Mark restarting and notify clients before triggering process restart.
	m.mu.Lock()
	m.status.State = StateRestarting
	m.status.LastError = ""
	restartSnap := m.status
	m.mu.Unlock()
	m.notify(restartSnap)

	if m.opts.OnRestart != nil {
		m.opts.OnRestart(exePath)
	}
}

// fetchLatestRelease asks the GitHub API and falls back to github.com. The API gets only
// part of the check's time (8 s of the default 20 s): a connection to it that hangs instead
// of failing must leave enough for the fallback.
func (m *Manager) fetchLatestRelease(ctx context.Context) (*githubRelease, error) {
	apiCtx, cancel := context.WithTimeout(ctx, m.opts.CheckTimeout*2/5)
	rel, apiErr := m.fetchLatestReleaseFromAPI(apiCtx)
	cancel()
	if apiErr == nil {
		return rel, nil
	}
	if ctx.Err() != nil {
		return nil, apiErr
	}
	webRel, webErr := m.fetchLatestReleaseFromWeb(ctx)
	if webErr == nil {
		return webRel, nil
	}
	return nil, apiErr
}

func (m *Manager) fetchLatestReleaseFromAPI(ctx context.Context) (*githubRelease, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", m.opts.APIBaseURL, m.opts.Repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build release check request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "agentmux/"+m.opts.CurrentVersion)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request GitHub releases API: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read GitHub releases response: %w", err)
	}

	if resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		return nil, errors.New("GitHub API rate limit exceeded; please retry later")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub releases API returned HTTP %d", resp.StatusCode)
	}

	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("decode GitHub release payload: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return nil, errors.New("GitHub release response missing tag_name")
	}
	return &rel, nil
}

// fetchLatestReleaseFromWeb resolves the latest release tag via the unauthenticated
// github.com/<repo>/releases/latest 302 redirect (which is not counted against the
// 60 req/hr api.github.com REST rate limit) and discovers release assets from
// SHA256SUMS.txt when a newer version is detected.
func (m *Manager) fetchLatestReleaseFromWeb(ctx context.Context) (*githubRelease, error) {
	latestURL := fmt.Sprintf("%s/%s/releases/latest", m.opts.WebBaseURL, strings.Trim(m.opts.Repo, "/"))
	if err := m.validateDownloadURL(latestURL); err != nil {
		return nil, fmt.Errorf("untrusted releases fallback URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build releases fallback request: %w", err)
	}
	req.Header.Set("User-Agent", "agentmux/"+m.opts.CurrentVersion)

	noRedirectClient := *m.opts.HTTPClient
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	resp, err := noRedirectClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request GitHub releases latest redirect: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return nil, fmt.Errorf("GitHub releases latest redirect returned HTTP %d", resp.StatusCode)
	}
	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if loc == "" {
		return nil, errors.New("GitHub releases latest redirect missing Location header")
	}

	tag, resolvedURL, err := parseReleaseTagFromRedirectLocation(loc, latestURL, m.opts.Repo)
	if err != nil {
		return nil, err
	}
	if err := m.validateDownloadURL(resolvedURL); err != nil {
		return nil, fmt.Errorf("untrusted releases redirect target: %w", err)
	}

	rel := &githubRelease{
		TagName: tag,
		Name:    "AgentMux " + tag,
		HTMLURL: resolvedURL,
	}

	if IsNewerVersion(m.opts.CurrentVersion, tag) {
		downloadBase := fmt.Sprintf("%s/%s/releases/download/%s", m.opts.WebBaseURL, strings.Trim(m.opts.Repo, "/"), tag)
		checksumsURL := downloadBase + "/SHA256SUMS.txt"
		sums, sumsErr := m.fetchChecksums(ctx, checksumsURL)
		if sumsErr != nil && !errors.Is(sumsErr, errChecksumsNotFound) && ctx.Err() == nil {
			select {
			case <-time.After(300 * time.Millisecond):
				sums, sumsErr = m.fetchChecksums(ctx, checksumsURL)
			case <-ctx.Done():
			}
		}
		if sumsErr == nil && len(sums) > 0 {
			names := make([]string, 0, len(sums))
			for name := range sums {
				if name == "" || strings.Contains(name, "/") || strings.Contains(name, `\`) || strings.Contains(name, "..") {
					continue
				}
				names = append(names, name)
			}
			sort.Strings(names)
			assets := make([]githubAsset, 0, len(names)+1)
			assets = append(assets, githubAsset{
				Name:               "SHA256SUMS.txt",
				BrowserDownloadURL: checksumsURL,
			})
			for _, name := range names {
				assets = append(assets, githubAsset{
					Name:               name,
					BrowserDownloadURL: downloadBase + "/" + url.PathEscape(name),
				})
			}
			rel.Assets = assets
		} else if !errors.Is(sumsErr, errChecksumsNotFound) {
			// A transient network error fetching SHA256SUMS.txt must not falsely report
			// "release does not include a linux/<arch> archive". Synthesize the canonical
			// release URLs here; StartApply/runApply still fetches and strictly verifies
			// SHA256SUMS.txt before touching the installed binary.
			log.Printf("updater: web fallback SHA256SUMS.txt fetch failed (%v); using canonical asset URLs for %s", sumsErr, tag)
			if m.opts.GOOS == "linux" && (m.opts.GOARCH == "amd64" || m.opts.GOARCH == "arm64") {
				ver := strings.TrimPrefix(tag, "v")
				canonicalName := fmt.Sprintf("agentmux_%s_linux_%s.tar.gz", ver, m.opts.GOARCH)
				rel.Assets = []githubAsset{
					{
						Name:               "SHA256SUMS.txt",
						BrowserDownloadURL: checksumsURL,
					},
					{
						Name:               canonicalName,
						BrowserDownloadURL: downloadBase + "/" + url.PathEscape(canonicalName),
					},
				}
			}
		}
	}

	return rel, nil
}

func parseReleaseTagFromRedirectLocation(location, baseRaw, repo string) (string, string, error) {
	base, err := url.Parse(baseRaw)
	if err != nil {
		return "", "", fmt.Errorf("parse base URL: %w", err)
	}
	target, err := base.Parse(strings.TrimSpace(location))
	if err != nil {
		return "", "", fmt.Errorf("parse redirect location: %w", err)
	}
	cleanRepo := strings.Trim(repo, "/")
	prefix := "/" + strings.ToLower(cleanRepo) + "/releases/tag/"
	pathLower := strings.ToLower(target.Path)
	if !strings.HasPrefix(pathLower, prefix) {
		return "", "", fmt.Errorf("unexpected redirect path %q", target.Path)
	}
	rawTag := strings.Trim(target.Path[len(prefix):], "/")
	if rawTag == "" || strings.Contains(rawTag, "/") {
		return "", "", fmt.Errorf("invalid release tag in redirect path %q", target.Path)
	}
	if unescaped, err := url.PathUnescape(rawTag); err == nil {
		rawTag = strings.TrimSpace(unescaped)
	}
	if rawTag == "" || strings.Contains(rawTag, "/") {
		return "", "", fmt.Errorf("invalid release tag %q", rawTag)
	}
	tag := NormalizeTag(rawTag)
	if _, err := ParseSemVer(tag); err != nil {
		return "", "", fmt.Errorf("non-semver release tag %q: %w", tag, err)
	}
	target.RawQuery = ""
	target.Fragment = ""
	return tag, target.String(), nil
}

func (m *Manager) fetchChecksums(ctx context.Context, rawURL string) (map[string]string, error) {
	if err := m.validateDownloadURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "agentmux/"+m.opts.CurrentVersion)

	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("HTTP %d fetching SHA256SUMS.txt: %w", resp.StatusCode, errChecksumsNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d fetching SHA256SUMS.txt", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxChecksumsBytes))
	if err != nil {
		return nil, err
	}
	sums := ParseSHA256Sums(string(data))
	if len(sums) == 0 {
		return nil, errors.New("SHA256SUMS.txt contained no valid checksum entries")
	}
	return sums, nil
}

func (m *Manager) downloadAndHash(ctx context.Context, rawURL string, dst io.Writer) (string, error) {
	if err := m.validateDownloadURL(rawURL); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "agentmux/"+m.opts.CurrentVersion)

	resp, err := m.opts.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d downloading archive", resp.StatusCode)
	}
	if resp.ContentLength > maxArchiveBytes {
		return "", fmt.Errorf("archive exceeds max allowed size (%d bytes)", maxArchiveBytes)
	}

	if resp.ContentLength > 0 {
		m.mu.Lock()
		m.status.TotalBytes = resp.ContentLength
		m.mu.Unlock()
	}

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxArchiveBytes+1)
	buf := make([]byte, 32*1024)

	var downloaded int64
	lastBroadcast := time.Now()
	var lastBytes int64

	for {
		n, readErr := limited.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > maxArchiveBytes {
				return "", fmt.Errorf("archive exceeded max allowed size (%d bytes)", maxArchiveBytes)
			}
			chunk := buf[:n]
			if _, err := dst.Write(chunk); err != nil {
				return "", err
			}
			_, _ = hasher.Write(chunk)

			if downloaded-lastBytes >= 256*1024 || time.Since(lastBroadcast) >= 150*time.Millisecond {
				m.mu.Lock()
				m.status.DownloadBytes = downloaded
				snap := m.status
				m.mu.Unlock()
				m.notify(snap)
				lastBytes = downloaded
				lastBroadcast = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", readErr
		}
	}

	m.mu.Lock()
	m.status.DownloadBytes = downloaded
	if m.status.TotalBytes < downloaded {
		m.status.TotalBytes = downloaded
	}
	snap := m.status
	m.mu.Unlock()
	m.notify(snap)

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func (m *Manager) evaluateSelfUpdateSupport() (bool, string, string) {
	if m.opts.GOOS != "linux" {
		return false, fmt.Sprintf("automatic server self-update is supported on linux only (current: %s)", m.opts.GOOS), ""
	}
	if m.opts.GOARCH != "amd64" && m.opts.GOARCH != "arm64" {
		return false, fmt.Sprintf("unsupported architecture %s for automatic server self-update", m.opts.GOARCH), ""
	}

	exePath := strings.TrimSpace(m.opts.ExecutablePath)
	if exePath == "" {
		p, err := os.Executable()
		if err != nil {
			return false, fmt.Sprintf("cannot resolve executable path: %v", err), ""
		}
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		exePath = p
	}

	dir := filepath.Dir(exePath)
	probe, err := os.CreateTemp(dir, ".agentmux-perm-probe-*")
	if err != nil {
		return false, fmt.Sprintf("install directory %s is not writable", dir), exePath
	}
	probeName := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probeName)

	if m.opts.SupervisorCheck != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ok, reason := m.opts.SupervisorCheck(ctx)
		cancel()
		if !ok {
			return false, reason, exePath
		}
	}

	return true, "", exePath
}

func (m *Manager) validateDownloadURL(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if m.opts.AllowInsecureDownload {
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
		}
		return nil
	}
	if u.Scheme != "https" {
		return fmt.Errorf("refusing non-HTTPS URL scheme %q", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "github.com" || host == "api.github.com" || strings.HasSuffix(host, ".githubusercontent.com") {
		return nil
	}
	return fmt.Errorf("untrusted download host %q", host)
}

func (m *Manager) notify(st Status) {
	if m.opts.OnStatusChange != nil {
		m.opts.OnStatusChange(st)
	}
}

func selectLinuxAssets(assets []githubAsset, tag, goarch string) (*githubAsset, *githubAsset) {
	ver := strings.TrimPrefix(NormalizeTag(tag), "v")
	exactName := fmt.Sprintf("agentmux_%s_linux_%s.tar.gz", ver, goarch)
	suffix := fmt.Sprintf("_linux_%s.tar.gz", goarch)

	var binAsset *githubAsset
	var checksumsAsset *githubAsset

	for i := range assets {
		a := &assets[i]
		if a.Name == "SHA256SUMS.txt" {
			checksumsAsset = a
		}
		if a.Name == exactName {
			binAsset = a
		} else if binAsset == nil && strings.HasPrefix(a.Name, "agentmux_") && strings.HasSuffix(a.Name, suffix) {
			binAsset = a
		}
	}
	return binAsset, checksumsAsset
}

func extractAgentMuxBinary(archivePath, targetDir string, verifyELF bool) (string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("open gzip stream: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		cleaned := filepath.ToSlash(filepath.Clean(hdr.Name))
		if strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
			continue
		}
		parts := strings.Split(cleaned, "/")
		if len(parts) > 2 || parts[len(parts)-1] != "agentmux" {
			continue
		}
		if hdr.Size <= 0 || hdr.Size > maxBinaryBytes {
			return "", fmt.Errorf("unexpected agentmux binary size %d", hdr.Size)
		}

		staged, err := os.CreateTemp(targetDir, stagedTempPattern)
		if err != nil {
			return "", fmt.Errorf("create staged binary: %w", err)
		}
		stagedPath := staged.Name()

		written, copyErr := io.Copy(staged, io.LimitReader(tr, maxBinaryBytes+1))
		if copyErr != nil {
			_ = staged.Close()
			_ = os.Remove(stagedPath)
			return "", fmt.Errorf("extract agentmux binary: %w", copyErr)
		}
		if written <= 0 || written > maxBinaryBytes {
			_ = staged.Close()
			_ = os.Remove(stagedPath)
			return "", fmt.Errorf("invalid extracted binary size %d", written)
		}

		if verifyELF {
			var magic [4]byte
			if _, err := staged.ReadAt(magic[:], 0); err != nil {
				_ = staged.Close()
				_ = os.Remove(stagedPath)
				return "", fmt.Errorf("read binary header: %w", err)
			}
			if magic != [4]byte{0x7f, 'E', 'L', 'F'} {
				_ = staged.Close()
				_ = os.Remove(stagedPath)
				return "", errors.New("extracted agentmux binary is not a valid Linux ELF executable")
			}
		}

		if err := staged.Sync(); err != nil {
			_ = staged.Close()
			_ = os.Remove(stagedPath)
			return "", fmt.Errorf("sync staged binary: %w", err)
		}
		if err := staged.Close(); err != nil {
			_ = os.Remove(stagedPath)
			return "", fmt.Errorf("close staged binary: %w", err)
		}
		return stagedPath, nil
	}

	return "", errors.New("agentmux binary not found inside release archive")
}
