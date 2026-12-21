package app

import (
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	githubAPIBase   = "https://api.github.com/repos/MetaCubeX/mihomo"
	maximumDownload = 160 << 20
)

type githubRelease struct {
	TagName    string        `json:"tag_name"`
	Name       string        `json:"name"`
	Draft      bool          `json:"draft"`
	Prerelease bool          `json:"prerelease"`
	Published  string        `json:"published_at"`
	Assets     []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name       string `json:"name"`
	URL        string `json:"browser_download_url"`
	Size       int64  `json:"size"`
	Digest     string `json:"digest"`
	Downloaded int64  `json:"download_count"`
}

type releaseView struct {
	Tag        string `json:"tag"`
	Name       string `json:"name"`
	Published  string `json:"publishedAt"`
	Prerelease bool   `json:"prerelease"`
	Asset      string `json:"asset"`
	Available  bool   `json:"available"`
}

var mihomoReleaseCache struct {
	sync.Mutex
	releases []githubRelease
	expires  time.Time
	fetching chan struct{}
}

func cachedMihomoReleases(ctx context.Context) ([]githubRelease, error) {
	for {
		mihomoReleaseCache.Lock()
		if time.Now().Before(mihomoReleaseCache.expires) {
			releases := mihomoReleaseCache.releases
			mihomoReleaseCache.Unlock()
			return releases, nil
		}
		if fetching := mihomoReleaseCache.fetching; fetching != nil {
			mihomoReleaseCache.Unlock()
			select {
			case <-fetching:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		fetching := make(chan struct{})
		mihomoReleaseCache.fetching = fetching
		mihomoReleaseCache.Unlock()

		releases, err := fetchReleases(ctx)
		mihomoReleaseCache.Lock()
		if err == nil {
			mihomoReleaseCache.releases = releases
			mihomoReleaseCache.expires = time.Now().Add(5 * time.Minute)
		}
		mihomoReleaseCache.fetching = nil
		close(fetching)
		mihomoReleaseCache.Unlock()
		return releases, err
	}
}

func (a *App) handleConfigDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	config, err := a.manager.actualConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Message: a.tr(err.Error())})
		return
	}
	w.Header().Set("Content-Type", "application/x-yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="config.yaml"`)
	_, _ = w.Write(config)
}

func (a *App) handleLogsDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	a.manager.mu.Lock()
	logs := append([]string(nil), a.manager.logs...)
	a.manager.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="mihomo.log"`)
	_, _ = io.WriteString(w, strings.Join(translateLogs(logs, a.lang()), "\n")+"\n")
}

func (a *App) handleCoreReleases(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	releases, err := cachedMihomoReleases(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiResponse{Message: a.tr(err.Error())})
		return
	}
	views := make([]releaseView, 0, len(releases))
	for _, release := range releases {
		if release.Draft || release.Prerelease {
			continue
		}
		asset, ok := selectReleaseAsset(release)
		views = append(views, releaseView{Tag: release.TagName, Name: release.Name, Published: release.Published, Prerelease: release.Prerelease, Asset: asset.Name, Available: ok})
		if len(views) >= 15 {
			break
		}
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Data: views})
}

func (a *App) handleCoreInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	var input struct {
		Tag string `json:"tag"`
	}
	if err := decodeJSON(r, &input); err != nil || input.Tag == "" || strings.ContainsAny(input.Tag, "/\\") {
		writeJSON(w, http.StatusBadRequest, apiResponse{Message: a.tr("版本标签无效")})
		return
	}
	version, err := a.manager.installCore(r.Context(), input.Tag)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiResponse{Message: a.tr(err.Error())})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Message: a.tr("Mihomo 已切换到 " + version)})
}

func (a *App) handleGeofileUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, apiResponse{Message: "method not allowed"})
		return
	}
	if err := a.manager.updateGeofiles(r.Context()); err != nil {
		writeJSON(w, http.StatusBadGateway, apiResponse{Message: a.tr(err.Error())})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{OK: true, Message: a.tr("Geofile 更新完成")})
}

func fetchReleases(ctx context.Context) ([]githubRelease, error) {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, githubAPIBase+"/releases?per_page=30", nil)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "UnifiedProxy/"+appVersion)
	response, err := (&http.Client{Timeout: 20 * time.Second}).Do(request)
	if err != nil {
		return nil, fmt.Errorf("无法连接 GitHub: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub 返回状态 %d", response.StatusCode)
	}
	var releases []githubRelease
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&releases); err != nil {
		return nil, err
	}
	return releases, nil
}

func fetchRelease(ctx context.Context, tag string) (githubRelease, error) {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, githubAPIBase+"/releases/tags/"+url.PathEscape(tag), nil)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "UnifiedProxy/"+appVersion)
	response, err := (&http.Client{Timeout: 20 * time.Second}).Do(request)
	if err != nil {
		return githubRelease{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return githubRelease{}, fmt.Errorf("GitHub 找不到版本 %s", tag)
	}
	var release githubRelease
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&release); err != nil {
		return githubRelease{}, err
	}
	return release, nil
}

func selectReleaseAsset(release githubRelease) (githubAsset, bool) {
	extension := ".gz"
	if runtime.GOOS == "windows" {
		extension = ".zip"
	}
	prefixes := []string{}
	switch runtime.GOARCH {
	case "amd64":
		prefixes = []string{
			fmt.Sprintf("mihomo-%s-amd64-v1-%s%s", runtime.GOOS, release.TagName, extension),
			fmt.Sprintf("mihomo-%s-amd64-compatible-%s%s", runtime.GOOS, release.TagName, extension),
			fmt.Sprintf("mihomo-%s-amd64-%s%s", runtime.GOOS, release.TagName, extension),
		}
	default:
		prefixes = []string{fmt.Sprintf("mihomo-%s-%s-%s%s", runtime.GOOS, runtime.GOARCH, release.TagName, extension)}
	}
	for _, expected := range prefixes {
		for _, asset := range release.Assets {
			if asset.Name == expected && asset.URL != "" && asset.Size > 0 && asset.Size <= maximumDownload {
				return asset, true
			}
		}
	}
	return githubAsset{}, false
}

func (m *CoreManager) installCore(ctx context.Context, tag string) (string, error) {
	m.maintenanceMu.Lock()
	defer m.maintenanceMu.Unlock()
	release, err := fetchRelease(ctx, tag)
	if err != nil {
		return "", err
	}
	asset, ok := selectReleaseAsset(release)
	if !ok {
		return "", fmt.Errorf("版本 %s 没有适合 %s/%s 的兼容构建", tag, runtime.GOOS, runtime.GOARCH)
	}
	m.mu.Lock()
	corePath := strings.TrimSpace(m.state.Settings.CorePath)
	m.mu.Unlock()
	if corePath == "" {
		return "", fmt.Errorf("未配置 Mihomo 核心路径")
	}
	// Download, verify and test-run the new core while the old one keeps serving.
	// The core used to be stopped first, so a failed or cancelled download (closing
	// the browser tab cancels the request context) left the proxy down for good.
	temporaryDirectory, err := os.MkdirTemp(m.dataDir, "core-update-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temporaryDirectory)
	archivePath := filepath.Join(temporaryDirectory, asset.Name)
	if err := downloadOfficialFile(ctx, asset.URL, archivePath, maximumDownload); err != nil {
		return "", err
	}
	if asset.Digest != "" && strings.HasPrefix(asset.Digest, "sha256:") {
		digest, err := fileSHA256(archivePath)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(digest, strings.TrimPrefix(asset.Digest, "sha256:")) {
			return "", fmt.Errorf("下载文件 SHA-256 校验失败")
		}
	}
	newCorePath := corePath + ".new"
	if err := unpackCoreArchive(archivePath, newCorePath); err != nil {
		return "", err
	}
	_ = os.Chmod(newCorePath, 0755)
	versionOutput, err := exec.Command(newCorePath, "-v").CombinedOutput()
	if err != nil {
		_ = os.Remove(newCorePath)
		return "", fmt.Errorf("新核心无法运行: %s", strings.TrimSpace(string(versionOutput)))
	}
	version := strings.TrimSpace(string(versionOutput))
	if newline := strings.IndexByte(version, '\n'); newline >= 0 {
		version = strings.TrimSpace(version[:newline])
	}
	if err := m.switchCoreBinary(ctx, newCorePath, corePath); err != nil {
		return "", err
	}
	m.mu.Lock()
	m.addLogLocked("Mihomo 核心已切换: " + version)
	m.mu.Unlock()
	return version, nil
}

// A successful download is not a successful rollout: validate the existing
// configuration and require runtime health before committing the switch.
func (m *CoreManager) switchCoreBinary(ctx context.Context, newCorePath, corePath string) error {
	configPath := filepath.Join(m.dataDir, "config.yaml")
	check, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(check, newCorePath, "-d", m.dataDir, "-t", "-f", configPath)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Run(); err != nil {
		_ = os.Remove(newCorePath)
		return fmt.Errorf("candidate rejected current configuration: %w", err)
	}
	// Only now take the core down, for the few milliseconds of the swap.
	m.mu.Lock()
	wasRunning := m.runningLocked()
	m.mu.Unlock()
	if wasRunning {
		if err := m.stopCore(); err != nil {
			_ = os.Remove(newCorePath)
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
	restart := func() error {
		if !wasRunning {
			return nil
		}
		return m.startCore()
	}
	backupPath := corePath + ".backup-" + time.Now().Format("20060102-150405.000000000")
	_, statErr := os.Stat(corePath)
	hasPrevious := !errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && hasPrevious {
		_ = restart()
		return statErr
	}
	if err := os.Rename(corePath, backupPath); hasPrevious && err != nil {
		_ = os.Remove(newCorePath)
		_ = restart()
		return fmt.Errorf("备份旧核心失败: %w", err)
	}
	if err := os.Rename(newCorePath, corePath); err != nil {
		_ = os.Rename(backupPath, corePath)
		_ = restart()
		return fmt.Errorf("替换核心失败: %w", err)
	}
	m.mu.Lock()
	m.versionCache = ""
	m.versionCorePath = ""
	m.mu.Unlock()
	healthErr := restart()
	if healthErr == nil && wasRunning {
		healthErr = (&nodeRuntime{manager: m}).healthy(check)
	}
	if healthErr != nil {
		_ = m.stopCore()
		_ = os.Rename(corePath, corePath+".failed")
		if err := os.Rename(backupPath, corePath); err != nil {
			return fmt.Errorf("candidate: %v; restore binary: %w", healthErr, err)
		}
		if err := restart(); err != nil {
			return fmt.Errorf("candidate: %v; restart previous core: %w", healthErr, err)
		}
		rollback, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if wasRunning {
			if err := (&nodeRuntime{manager: m}).healthy(rollback); err != nil {
				return fmt.Errorf("candidate: %v; previous core unhealthy: %w", healthErr, err)
			}
		}
		return fmt.Errorf("candidate failed health check; previous core restored: %w", healthErr)
	}
	pruneCoreBackups(corePath, coreBackupsKept)
	return nil
}

// Every core switch keeps the replaced binary (about 60 MB) as
// <core>.backup-<YYYYMMDD-HHMMSS>; without pruning they piled up forever.
const coreBackupsKept = 2

func pruneCoreBackups(corePath string, keep int) {
	backups, err := filepath.Glob(corePath + ".backup-*")
	if err != nil || len(backups) <= keep {
		return
	}
	// The timestamp suffix sorts chronologically as a string.
	sort.Strings(backups)
	for _, old := range backups[:len(backups)-keep] {
		_ = os.Remove(old)
	}
}

func unpackCoreArchive(archivePath, destination string) error {
	if strings.HasSuffix(strings.ToLower(archivePath), ".zip") {
		archive, err := zip.OpenReader(archivePath)
		if err != nil {
			return err
		}
		defer archive.Close()
		for _, file := range archive.File {
			if file.FileInfo().IsDir() || file.UncompressedSize64 > maximumDownload {
				continue
			}
			stream, err := file.Open()
			if err != nil {
				return err
			}
			err = writeStreamAtomically(destination, io.LimitReader(stream, maximumDownload+1), 0755, maximumDownload)
			_ = stream.Close()
			return err
		}
		return fmt.Errorf("ZIP 中没有 Mihomo 可执行文件")
	}
	archive, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer archive.Close()
	stream, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer stream.Close()
	return writeStreamAtomically(destination, io.LimitReader(stream, maximumDownload+1), 0755, maximumDownload)
}

func (m *CoreManager) updateGeofiles(ctx context.Context) error {
	m.maintenanceMu.Lock()
	defer m.maintenanceMu.Unlock()
	files := []struct {
		Name string
		URLs []string
	}{
		{"GeoIP.dat", []string{"https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geoip.dat", "https://fastly.jsdelivr.net/gh/MetaCubeX/meta-rules-dat@release/geoip.dat"}},
		{"GeoSite.dat", []string{"https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geosite.dat", "https://fastly.jsdelivr.net/gh/MetaCubeX/meta-rules-dat@release/geosite.dat"}},
		{"geoip.metadb", []string{"https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest/geoip.metadb", "https://fastly.jsdelivr.net/gh/MetaCubeX/meta-rules-dat@release/geoip.metadb"}},
	}
	// Download all three first while Mihomo keeps running; the core is only stopped
	// for the swap, and a failed download no longer leaves it stopped or leaves a mix
	// of new and old files behind.
	downloaded := make([]string, 0, len(files))
	defer func() {
		for _, path := range downloaded {
			_ = os.Remove(path)
		}
	}()
	for _, file := range files {
		temporary := filepath.Join(m.dataDir, file.Name+".download")
		var downloadErr error
		for index, sourceURL := range file.URLs {
			downloadErr = downloadOfficialFile(ctx, sourceURL, temporary, maximumDownload)
			if downloadErr == nil {
				downloadErr = verifyGeofileChecksum(ctx, sourceURL, temporary)
			}
			if downloadErr == nil {
				if index > 0 {
					m.mu.Lock()
					m.addLogLocked(file.Name + " 已通过 jsDelivr 备用线路下载")
					m.mu.Unlock()
				}
				break
			}
			m.mu.Lock()
			m.addLogLocked(fmt.Sprintf("下载 %s 线路 %d 失败: %v", file.Name, index+1, downloadErr))
			m.mu.Unlock()
		}
		if downloadErr != nil {
			_ = os.Remove(temporary)
			return fmt.Errorf("下载 %s 失败：GitHub 与 jsDelivr 均不可用，请检查网络或 HTTPS_PROXY", file.Name)
		}
		downloaded = append(downloaded, temporary)
	}

	m.mu.Lock()
	wasRunning := m.runningLocked()
	m.mu.Unlock()
	if wasRunning {
		if err := m.stopCore(); err != nil {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
	var swapErr error
	replaced := make([]string, 0, len(files))
	for _, file := range files {
		target := filepath.Join(m.dataDir, file.Name)
		backup := target + ".backup"
		_ = os.Remove(backup)
		if _, err := os.Stat(target); err == nil {
			if err := os.Rename(target, backup); err != nil {
				swapErr = err
				break
			}
		}
		if err := os.Rename(filepath.Join(m.dataDir, file.Name+".download"), target); err != nil {
			_ = os.Rename(backup, target)
			swapErr = err
			break
		}
		replaced = append(replaced, file.Name)
	}
	rollback := func() error {
		// Put the previous set back so the core never starts on a mixed set.
		for _, name := range replaced {
			target := filepath.Join(m.dataDir, name)
			_ = os.Remove(target)
			if _, err := os.Stat(target + ".backup"); err == nil {
				if err = os.Rename(target+".backup", target); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if swapErr == nil {
		swapErr = (&nodeRuntime{manager: m}).validate(ctx, filepath.Join(m.dataDir, "config.yaml"))
	}
	if swapErr != nil {
		if err := rollback(); err != nil {
			return fmt.Errorf("geofile update: %v; restore: %w", swapErr, err)
		}
	}
	var startErr error
	if wasRunning {
		startErr = m.startCore()
		if startErr == nil {
			startErr = (&nodeRuntime{manager: m}).healthy(ctx)
		}
	}
	if startErr != nil && swapErr == nil {
		_ = m.stopCore()
		if err := rollback(); err != nil {
			return fmt.Errorf("geofile health: %v; restore: %w", startErr, err)
		}
		if err := m.startCore(); err != nil {
			return fmt.Errorf("geofile health: %v; restart previous core: %w", startErr, err)
		}
		return fmt.Errorf("geofile health failed; previous files restored: %w", startErr)
	}
	if swapErr != nil {
		return swapErr
	}
	m.mu.Lock()
	m.addLogLocked("GeoIP.dat、GeoSite.dat 与 geoip.metadb 已更新")
	m.mu.Unlock()
	return startErr
}

// verifyGeofileChecksum checks a downloaded geo file against the "<file>.sha256sum"
// that meta-rules-dat publishes next to it (on GitHub and on the jsDelivr mirror).
// It catches truncated or mismatched files, such as a mirror serving a stale copy;
// a mirror without a usable checksum counts as failed so the next one is tried.
func verifyGeofileChecksum(ctx context.Context, sourceURL, path string) error {
	sumPath := path + ".sha256sum"
	defer os.Remove(sumPath)
	if err := downloadOfficialFile(ctx, sourceURL+".sha256sum", sumPath, 4<<10); err != nil {
		return fmt.Errorf("无法获取校验文件: %w", err)
	}
	raw, err := os.ReadFile(sumPath)
	if err != nil {
		return err
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return fmt.Errorf("校验文件格式无效")
	}
	digest, err := fileSHA256(path)
	if err != nil {
		return err
	}
	if !strings.EqualFold(digest, fields[0]) {
		return fmt.Errorf("SHA-256 校验失败")
	}
	return nil
}

func downloadOfficialFile(ctx context.Context, sourceURL, destination string, maximum int64) error {
	parsed, err := url.Parse(sourceURL)
	if err != nil || parsed.Scheme != "https" || !isApprovedDownloadHost(parsed.Hostname()) {
		return fmt.Errorf("拒绝未授权的下载地址")
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	request.Header.Set("User-Agent", "UnifiedProxy/"+appVersion)
	client := &http.Client{Timeout: 15 * time.Minute, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) > 8 {
			return errors.New("too many redirects")
		}
		if request.URL.Scheme != "https" {
			return errors.New("insecure redirect")
		}
		if !isApprovedDownloadHost(request.URL.Hostname()) {
			return errors.New("redirected outside approved hosts")
		}
		return nil
	}}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("下载服务器返回状态 %d", response.StatusCode)
	}
	if response.ContentLength > maximum {
		return fmt.Errorf("下载文件超过大小限制")
	}
	return writeStreamAtomically(destination, io.LimitReader(response.Body, maximum+1), 0600, maximum)
}

func isApprovedDownloadHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "github.com" || host == "api.github.com" || host == "objects.githubusercontent.com" || host == "release-assets.githubusercontent.com" || strings.HasSuffix(host, ".githubusercontent.com") || host == "fastly.jsdelivr.net" || host == "cdn.jsdelivr.net" || strings.HasSuffix(host, ".jsdelivr.net")
}

func writeStreamAtomically(destination string, source io.Reader, mode os.FileMode, maximum int64) error {
	temporary := destination + ".tmp"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(file, source)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(temporary)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(temporary)
		return closeErr
	}
	if written > maximum {
		_ = os.Remove(temporary)
		return fmt.Errorf("文件超过大小限制")
	}
	_ = os.Remove(destination)
	return os.Rename(temporary, destination)
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
