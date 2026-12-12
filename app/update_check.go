package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/absonsnet/daak/internal/platform"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// ============================================================================
// In-App Update Check - Exposed to frontend via Wails bindings
// ============================================================================

// updateCheckAPIURL is the GitHub API endpoint for the latest Daak release.
// A package-level variable so tests can substitute an httptest server.
var updateCheckAPIURL = "https://api.github.com/repos/absonsnet/daak/releases/latest"

// updateCheckTimeout bounds how long the release lookup may take.
const updateCheckTimeout = 10 * time.Second

// updateDownloadHosts are the only hosts a release download may come from:
// the release asset URL itself (github.com, which redirects) and the
// object stores GitHub redirects to (release-assets.githubusercontent.com
// today; objects.githubusercontent.com was used before and may return).
var updateDownloadHosts = map[string]bool{
	"github.com":                           true,
	"release-assets.githubusercontent.com": true,
	"objects.githubusercontent.com":        true,
}

// UpdateInfo describes the result of an update check.
type UpdateInfo struct {
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion"`
	UpdateAvailable bool   `json:"updateAvailable"`
	AssetName       string `json:"assetName"`
	DownloadURL     string `json:"downloadUrl"`
	ReleaseURL      string `json:"releaseUrl"`
}

// githubRelease mirrors the subset of the GitHub release API response we use.
type githubRelease struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

// compareSemver compares two dotted version strings numerically and returns
// -1, 0 or 1. A leading "v" is ignored, missing segments count as 0, and a
// non-numeric tail on a segment (e.g. "5-rc1") is ignored, so 0.8.5 sorts
// below 0.8.10 where a plain string compare would get it backwards.
func compareSemver(a, b string) int {
	parse := func(v string) []int {
		v = strings.TrimPrefix(v, "v")
		parts := strings.Split(v, ".")
		nums := make([]int, len(parts))
		for i, p := range parts {
			nums[i] = leadingInt(p)
		}
		return nums
	}
	na, nb := parse(a), parse(b)
	for i := 0; i < len(na) || i < len(nb); i++ {
		var va, vb int
		if i < len(na) {
			va = na[i]
		}
		if i < len(nb) {
			vb = nb[i]
		}
		if va < vb {
			return -1
		}
		if va > vb {
			return 1
		}
	}
	return 0
}

// leadingInt parses the leading decimal digits of s, or 0 if there are none.
func leadingInt(s string) int {
	digits := ""
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		digits += string(r)
	}
	if digits == "" {
		return 0
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0
	}
	return n
}

// updateAssetName maps a platform to the release asset name for the given
// version. Flatpak installs take the .flatpak bundle instead of the tarball.
func updateAssetName(goos, goarch string, flatpak bool, version string) (string, error) {
	ver := strings.TrimPrefix(version, "v")
	switch goos + "/" + goarch {
	case "darwin/amd64":
		return fmt.Sprintf("Daak-v%s-MacOS-intel.dmg", ver), nil
	case "darwin/arm64":
		return fmt.Sprintf("Daak-v%s-MacOS-silicon.dmg", ver), nil
	case "windows/amd64":
		return fmt.Sprintf("Daak-v%s-windows-setup-x64.exe", ver), nil
	case "windows/arm64":
		return fmt.Sprintf("Daak-v%s-windows-setup-arm64.exe", ver), nil
	case "linux/amd64":
		if flatpak {
			return fmt.Sprintf("Daak-v%s-x86_64.flatpak", ver), nil
		}
		return fmt.Sprintf("Daak-v%s-linux-amd64.tar.gz", ver), nil
	case "linux/arm64":
		if flatpak {
			return fmt.Sprintf("Daak-v%s-aarch64.flatpak", ver), nil
		}
		return fmt.Sprintf("Daak-v%s-linux-arm64.tar.gz", ver), nil
	default:
		return "", fmt.Errorf("no Daak download is available for %s/%s", goos, goarch)
	}
}

// CheckForUpdate asks GitHub for the latest Daak release and reports whether
// it is newer than the running version, with the matching download for this
// platform when one is available.
func (a *App) CheckForUpdate() (UpdateInfo, error) {
	info := UpdateInfo{CurrentVersion: Version}

	client := &http.Client{Timeout: updateCheckTimeout}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, updateCheckAPIURL, nil)
	if err != nil {
		return info, fmt.Errorf("could not check for updates: %w", err)
	}
	req.Header.Set("User-Agent", "Daak/"+Version)

	resp, err := client.Do(req)
	if err != nil {
		return info, fmt.Errorf("could not check for updates: are you offline? (%v)", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return info, fmt.Errorf("could not check for updates: the GitHub rate limit was hit, please try again later (status %d)", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return info, fmt.Errorf("could not check for updates: GitHub returned status %d", resp.StatusCode)
	}

	var release githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return info, fmt.Errorf("could not check for updates: GitHub returned an unexpected response (%v)", err)
	}

	latest := strings.TrimPrefix(release.TagName, "v")
	info.LatestVersion = latest
	info.ReleaseURL = release.HTMLURL

	if compareSemver(latest, Version) <= 0 {
		return info, nil
	}

	assetName, err := updateAssetName(runtime.GOOS, runtime.GOARCH, platform.IsFlatpak(), latest)
	if err != nil {
		return info, err
	}
	for _, asset := range release.Assets {
		if asset.Name == assetName {
			info.UpdateAvailable = true
			info.AssetName = asset.Name
			info.DownloadURL = asset.BrowserDownloadURL
			return info, nil
		}
	}
	return info, fmt.Errorf("no Daak download is available for this platform in release %s", release.TagName)
}

// emitDownloadProgress reports download progress to the frontend. It is a
// no-op outside a Wails runtime context: EventsEmit would terminate the
// process if the context carries no events handler, so the guard below is
// load-bearing for tests and for any non-UI caller.
func (a *App) emitDownloadProgress(downloaded, total int64) {
	if a == nil || a.ctx == nil || a.ctx.Value("events") == nil {
		return
	}
	percent := int64(-1)
	if total > 0 {
		percent = downloaded * 100 / total
	}
	wailsRuntime.EventsEmit(a.ctx, "update:download-progress", map[string]interface{}{
		"downloadedBytes": downloaded,
		"totalBytes":      total,
		"percent":         percent,
	})
}

// progressWriter counts the bytes written through it and reports progress
// after each write.
type progressWriter struct {
	w          io.Writer
	downloaded int64
	total      int64
	onProgress func(downloaded, total int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	p.downloaded += int64(n)
	if p.onProgress != nil {
		p.onProgress(p.downloaded, p.total)
	}
	return n, err
}

// downloadFile streams url to dest, following redirects only within the
// allow-listed hosts, and calls onProgress as bytes arrive. The destination
// file is created or overwritten.
func downloadFile(downloadURL, dest string, onProgress func(downloaded, total int64)) error {
	parsed, err := url.Parse(downloadURL)
	if err != nil {
		return fmt.Errorf("invalid download URL: %w", err)
	}
	if !updateDownloadHosts[parsed.Host] {
		return fmt.Errorf("download host %q is not allowed", parsed.Host)
	}

	client := &http.Client{
		Timeout: 0, // downloads of release builds may take a while; no total cap
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			if !updateDownloadHosts[req.URL.Host] {
				return fmt.Errorf("redirect to host %q is not allowed", req.URL.Host)
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, downloadURL, nil)
	if err != nil {
		return fmt.Errorf("could not download the update: %w", err)
	}
	req.Header.Set("User-Agent", "Daak/"+Version)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not download the update: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("could not download the update: server returned status %d", resp.StatusCode)
	}

	out, err := os.Create(dest)
	if err != nil {
		return fmt.Errorf("could not save the update to %s: %w", dest, err)
	}
	defer out.Close()

	pw := &progressWriter{w: out, total: resp.ContentLength, onProgress: onProgress}
	if _, err := io.Copy(pw, resp.Body); err != nil {
		return fmt.Errorf("download interrupted: %w", err)
	}
	if onProgress != nil {
		onProgress(pw.downloaded, pw.total)
	}
	return nil
}

// DownloadUpdate downloads the release asset at downloadURL into the user's
// Downloads folder and returns the saved absolute path. An existing file
// with the same name is overwritten. Progress is reported to the frontend
// via the "update:download-progress" event.
func (a *App) DownloadUpdate(downloadURL string) (string, error) {
	parsed, err := url.Parse(downloadURL)
	if err != nil {
		return "", fmt.Errorf("invalid download URL: %w", err)
	}
	filename := filepath.Base(parsed.Path)
	if filename == "" || filename == "." || filename == "/" {
		return "", fmt.Errorf("could not work out a file name from the download URL")
	}

	downloadsDir := platform.DownloadsDir()
	if downloadsDir == "" {
		return "", fmt.Errorf("could not determine the Downloads folder")
	}
	if err := os.MkdirAll(downloadsDir, 0o755); err != nil {
		return "", fmt.Errorf("could not access the Downloads folder: %w", err)
	}

	dest := filepath.Join(downloadsDir, filename)
	if err := downloadFile(downloadURL, dest, a.emitDownloadProgress); err != nil {
		return "", err
	}
	return dest, nil
}

// OpenDownloadedFile opens a downloaded update file with the system default
// application (which runs the installer on Windows/macOS, or opens the
// archive on Linux). The path must be inside the Downloads folder; the
// installer itself is never executed by Daak.
func (a *App) OpenDownloadedFile(path string) error {
	downloadsDir := platform.DownloadsDir()
	if downloadsDir == "" {
		return fmt.Errorf("could not determine the Downloads folder")
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("invalid path: %w", err)
	}
	absPath = filepath.Clean(absPath)

	cleanDownloads := filepath.Clean(downloadsDir)
	if absPath != cleanDownloads && !strings.HasPrefix(absPath, cleanDownloads+string(filepath.Separator)) {
		return fmt.Errorf("path %q is outside the Downloads folder", path)
	}

	return a.openFile(absPath)
}
