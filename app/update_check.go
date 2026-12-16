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

	pw := &progressWriter{w: out, total: resp.ContentLength, onProgress: onProgress}
	if _, err := io.Copy(pw, resp.Body); err != nil {
		_ = out.Close()
		return fmt.Errorf("download interrupted: %w", err)
	}
	// Close explicitly and surface its error: a failure flushing to disk
	// (for example a full disk) must not be reported as a good download.
	if err := out.Close(); err != nil {
		return fmt.Errorf("could not save the update to %s: %w", dest, err)
	}
	if onProgress != nil {
		onProgress(pw.downloaded, pw.total)
	}
	return nil
}

// updateTempDirName is the subfolder of the OS temporary folder that holds
// a downloaded update until it is installed and cleaned up.
const updateTempDirName = "daak-update"

// flatpakUpdatePrefix marks a downloaded update in the Downloads folder.
// A Flatpak sandbox's temporary folder is not visible to the host, so the
// bundle has to live in the real Downloads folder (granted in the Flatpak
// manifests); the prefix marks it as Daak's temporary file, distinct from
// a bundle the user downloaded themselves.
const flatpakUpdatePrefix = "daak-update-"

// updateTempDir returns the temporary folder for downloaded updates.
func updateTempDir() string {
	return filepath.Join(os.TempDir(), updateTempDirName)
}

// isUpdateAssetName reports whether name looks like a Daak release asset.
// With allowPart, an in-progress download ("<asset>.part") also matches.
func isUpdateAssetName(name string, allowPart bool) bool {
	if strings.HasSuffix(name, ".part") {
		if !allowPart {
			return false
		}
		name = strings.TrimSuffix(name, ".part")
	}
	if !strings.HasPrefix(name, "Daak-v") {
		return false
	}
	for _, suffix := range []string{".exe", ".dmg", ".tar.gz", ".flatpak"} {
		if strings.HasSuffix(name, suffix) && len(name) > len("Daak-v")+len(suffix) {
			return true
		}
	}
	return false
}

// isFlatpakUpdateName reports whether name is a temporary Flatpak update
// file in Downloads. With allowPart, an in-progress download also matches.
func isFlatpakUpdateName(name string, allowPart bool) bool {
	if strings.HasSuffix(name, ".part") && !allowPart {
		return false
	}
	return strings.HasPrefix(name, flatpakUpdatePrefix) && len(name) > len(flatpakUpdatePrefix)
}

// cleanupStaleUpdateFiles removes temporary update files left by an
// earlier download. It runs on startup and before a new download, never
// straight after opening the file: the installer (or Software, for a
// Flatpak bundle) may still be reading it while Daak stays open, and the
// Windows setup runs from that path. Removal is narrow (only files Daak
// itself would have written) and failure-tolerant: a file still locked by
// a running installer is left for the next launch, and a missing folder
// is fine.
func cleanupStaleUpdateFiles() {
	cleanupUpdateDir(updateTempDir(), func(name string) bool {
		return isUpdateAssetName(name, true)
	})
	if platform.IsFlatpak() {
		if downloadsDir := platform.DownloadsDir(); downloadsDir != "" {
			cleanupUpdateDir(downloadsDir, func(name string) bool {
				return isFlatpakUpdateName(name, true)
			})
		}
	}
}

// cleanupUpdateDir removes the regular files directly in dir whose names
// match, ignoring every error.
func cleanupUpdateDir(dir string, match func(name string) bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !match(entry.Name()) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, entry.Name()))
	}
}

// DownloadUpdate downloads the release asset at downloadURL to a temporary
// location and returns the saved absolute path: a "daak-update" subfolder
// of the OS temporary folder, keeping the asset file name so the installer
// or disk image is recognised as usual. A Flatpak install instead uses the
// real Downloads folder with a "daak-update-" prefix, because the sandbox
// temporary folder is not visible to the host application that installs
// the bundle; the extension is preserved so Software recognises it.
//
// The download lands in "<dest>.part" first and is renamed to dest only
// once it has arrived complete, so a failed or partial download leaves
// nothing that Open file would install. An existing file with the same
// name is overwritten. Progress is reported to the frontend via the
// "update:download-progress" event.
func (a *App) DownloadUpdate(downloadURL string) (string, error) {
	parsed, err := url.Parse(downloadURL)
	if err != nil {
		return "", fmt.Errorf("invalid download URL: %w", err)
	}
	filename := filepath.Base(parsed.Path)
	if filename == "" || filename == "." || filename == ".." || filename == "/" || filename == `\` {
		return "", fmt.Errorf("could not work out a file name from the download URL")
	}
	// Validate the host before any cleanup, so a rejected download never
	// deletes an update downloaded earlier. downloadFile checks again,
	// including every redirect hop.
	if !updateDownloadHosts[parsed.Host] {
		return "", fmt.Errorf("download host %q is not allowed", parsed.Host)
	}

	var destDir, destName string
	if platform.IsFlatpak() {
		destDir = platform.DownloadsDir()
		if destDir == "" {
			return "", fmt.Errorf("could not determine the Downloads folder")
		}
		destName = flatpakUpdatePrefix + filename
	} else {
		destDir = updateTempDir()
		destName = filename
	}

	// Clear temporary files from an earlier download (including an older
	// copy of this asset, which also keeps the rename below working on
	// Windows, where renaming over an existing file fails).
	cleanupStaleUpdateFiles()

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", fmt.Errorf("could not access the temporary folder: %w", err)
	}

	dest := filepath.Join(destDir, destName)
	part := dest + ".part"
	if err := downloadFile(downloadURL, part, a.emitDownloadProgress); err != nil {
		_ = os.Remove(part)
		return "", err
	}
	// Best effort: cleanup above normally removed any previous copy, but
	// a file name outside the cleanup pattern could still be in the way.
	_ = os.Remove(dest)
	if err := os.Rename(part, dest); err != nil {
		_ = os.Remove(part)
		return "", fmt.Errorf("could not save the update to %s: %w", dest, err)
	}
	return dest, nil
}

// resolvePath returns path with symlinks resolved (the macOS temporary
// folder is itself a symlink), falling back to the cleaned absolute path
// when resolution fails, for example because the folder does not exist.
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(abs)
}

// validateDownloadedUpdatePath checks that path is a temporary update file
// Daak itself downloaded: a regular file directly in the temporary update
// folder with a release-asset name, or, for a Flatpak install, a regular
// file directly in Downloads with the temporary prefix. Everything else
// is rejected, including in-progress ".part" files, folders, and paths
// that traverse out of those folders. It returns the resolved path to open.
func validateDownloadedUpdatePath(path string) (string, error) {
	reject := func() (string, error) {
		return "", fmt.Errorf("path %q is not a downloaded Daak update file", path)
	}
	if path == "" {
		return reject()
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return reject()
	}
	absPath = filepath.Clean(absPath)

	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() {
		return reject()
	}
	name := filepath.Base(absPath)
	if strings.HasSuffix(name, ".part") {
		return reject()
	}

	resolvedFile := resolvePath(absPath)
	// The file name must match the location it sits in, and the file must
	// sit directly in that folder (no subfolders, no traversal out).
	if isUpdateAssetName(name, false) && filepath.Dir(resolvedFile) == resolvePath(updateTempDir()) {
		return resolvedFile, nil
	}
	if platform.IsFlatpak() && isFlatpakUpdateName(name, false) {
		if downloadsDir := platform.DownloadsDir(); downloadsDir != "" &&
			filepath.Dir(resolvedFile) == resolvePath(downloadsDir) {
			return resolvedFile, nil
		}
	}
	return reject()
}

// OpenDownloadedFile opens a downloaded update file with the system default
// application, which installs it (the Windows setup, the macOS disk image,
// Software for a Flatpak bundle, or the archive on Linux) while Daak stays
// open; on Windows the installer asks the running Daak to quit when it
// needs to. The installer itself is never executed by Daak, and the
// temporary file is not deleted here, because the installer may still be
// reading it: cleanupStaleUpdateFiles removes it on the next startup or
// before the next download. The path must be a temporary update file Daak
// downloaded (see validateDownloadedUpdatePath).
func (a *App) OpenDownloadedFile(path string) error {
	resolved, err := validateDownloadedUpdatePath(path)
	if err != nil {
		return err
	}
	return a.openFile(resolved)
}
