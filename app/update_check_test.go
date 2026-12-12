package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// allowTestHost adds an httptest server's host to the download allow-list
// for the duration of the test, so downloadFile can be exercised against
// a local server.
func allowTestHost(t *testing.T, serverURL string) {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	updateDownloadHosts[u.Host] = true
	t.Cleanup(func() { delete(updateDownloadHosts, u.Host) })
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.8.5", "0.8.5", 0},
		{"v0.8.5", "0.8.5", 0},
		{"0.8.5", "0.8.6", -1},
		{"0.8.6", "0.8.5", 1},
		// Numeric, not lexical: 10 > 5 even though "10" < "5" as text.
		{"0.8.5", "0.8.10", -1},
		{"0.8.10", "0.8.5", 1},
		{"0.9.0", "0.10.0", -1},
		{"1.0.0", "0.9.9", 1},
		{"0.8.5", "0.8", 1},
		{"0.8", "0.8.0", 0},
		{"0.8.5-rc1", "0.8.5", 0},
		{"0.8.5", "0.8.5.1", -1},
	}
	for _, c := range cases {
		if got := compareSemver(c.a, c.b); got != c.want {
			t.Errorf("compareSemver(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestUpdateAssetName(t *testing.T) {
	cases := []struct {
		goos, goarch string
		flatpak      bool
		version      string
		want         string
	}{
		{"darwin", "amd64", false, "0.8.6", "Daak-v0.8.6-MacOS-intel.dmg"},
		{"darwin", "arm64", false, "0.8.6", "Daak-v0.8.6-MacOS-silicon.dmg"},
		{"windows", "amd64", false, "0.8.6", "Daak-v0.8.6-windows-setup-x64.exe"},
		{"windows", "arm64", false, "0.8.6", "Daak-v0.8.6-windows-setup-arm64.exe"},
		{"linux", "amd64", false, "0.8.6", "Daak-v0.8.6-linux-amd64.tar.gz"},
		{"linux", "amd64", true, "0.8.6", "Daak-v0.8.6-x86_64.flatpak"},
		{"linux", "arm64", false, "0.8.6", "Daak-v0.8.6-linux-arm64.tar.gz"},
		{"linux", "arm64", true, "0.8.6", "Daak-v0.8.6-aarch64.flatpak"},
		// A leading "v" on the version is stripped.
		{"linux", "amd64", false, "v0.8.6", "Daak-v0.8.6-linux-amd64.tar.gz"},
	}
	for _, c := range cases {
		got, err := updateAssetName(c.goos, c.goarch, c.flatpak, c.version)
		if err != nil {
			t.Errorf("updateAssetName(%s, %s, flatpak=%v, %s) error: %v", c.goos, c.goarch, c.flatpak, c.version, err)
			continue
		}
		if got != c.want {
			t.Errorf("updateAssetName(%s, %s, flatpak=%v, %s) = %q, want %q", c.goos, c.goarch, c.flatpak, c.version, got, c.want)
		}
	}

	if _, err := updateAssetName("plan9", "amd64", false, "0.8.6"); err == nil {
		t.Error("updateAssetName(plan9, amd64) = nil error, want an error")
	}
}

// releasePayload builds a fake GitHub latest-release response. assetURL is
// substituted into the linux amd64 asset's download URL; pass "" to omit
// the asset list entirely.
func releasePayload(t *testing.T, tag string, assetURL string) string {
	t.Helper()
	assets := ""
	if assetURL != "" {
		assets = fmt.Sprintf(`, "assets": [
			{"name": "Daak-v%s-MacOS-intel.dmg", "browser_download_url": "https://example.com/intel.dmg"},
			{"name": "Daak-v%s-linux-amd64.tar.gz", "browser_download_url": %q},
			{"name": "Daak-v%s-linux-arm64.tar.gz", "browser_download_url": "https://example.com/arm64.tar.gz"}
		]`, tag, tag, assetURL, tag)
	}
	return fmt.Sprintf(`{"tag_name": "v%s", "html_url": "https://github.com/absonsnet/daak/releases/tag/v%s"%s}`, tag, tag, assets)
}

// withUpdateCheckServer substitutes updateCheckAPIURL with an httptest server
// serving the given payload and status, restoring it when the test ends.
func withUpdateCheckServer(t *testing.T, status int, payload string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "Daak/") {
			t.Errorf("User-Agent = %q, want a Daak/<version> value", ua)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(server.Close)
	old := updateCheckAPIURL
	updateCheckAPIURL = server.URL
	t.Cleanup(func() { updateCheckAPIURL = old })
}

func TestCheckForUpdate_Available(t *testing.T) {
	// 99.0.0 is newer than any real release, so this stays valid as the
	// running Version moves up (a hardcoded near-future version broke
	// once Version passed it).
	withUpdateCheckServer(t, http.StatusOK, releasePayload(t, "99.0.0", "https://example.com/linux.tar.gz"))
	app := &App{}
	info, err := app.CheckForUpdate()
	if err != nil {
		t.Fatalf("CheckForUpdate() error: %v", err)
	}
	if !info.UpdateAvailable {
		t.Error("UpdateAvailable = false, want true for 99.0.0 over the running version")
	}
	if info.CurrentVersion != Version {
		t.Errorf("CurrentVersion = %q, want %q", info.CurrentVersion, Version)
	}
	if info.LatestVersion != "99.0.0" {
		t.Errorf("LatestVersion = %q, want %q", info.LatestVersion, "99.0.0")
	}
	if info.AssetName != "Daak-v99.0.0-linux-amd64.tar.gz" {
		t.Errorf("AssetName = %q, want the linux amd64 tarball", info.AssetName)
	}
	if info.DownloadURL != "https://example.com/linux.tar.gz" {
		t.Errorf("DownloadURL = %q, want the asset URL", info.DownloadURL)
	}
	if info.ReleaseURL != "https://github.com/absonsnet/daak/releases/tag/v99.0.0" {
		t.Errorf("ReleaseURL = %q, unexpected", info.ReleaseURL)
	}
}

func TestCheckForUpdate_UpToDate(t *testing.T) {
	withUpdateCheckServer(t, http.StatusOK, releasePayload(t, Version, ""))
	app := &App{}
	info, err := app.CheckForUpdate()
	if err != nil {
		t.Fatalf("CheckForUpdate() error: %v", err)
	}
	if info.UpdateAvailable {
		t.Error("UpdateAvailable = true, want false when the latest release is the running version")
	}
	if info.LatestVersion != Version {
		t.Errorf("LatestVersion = %q, want %q", info.LatestVersion, Version)
	}
	if info.AssetName != "" || info.DownloadURL != "" {
		t.Errorf("AssetName/DownloadURL = %q/%q, want empty when up to date", info.AssetName, info.DownloadURL)
	}
}

func TestCheckForUpdate_MalformedPayload(t *testing.T) {
	withUpdateCheckServer(t, http.StatusOK, "{not json")
	app := &App{}
	if _, err := app.CheckForUpdate(); err == nil {
		t.Error("CheckForUpdate() = nil error for malformed JSON, want an error")
	}
}

func TestCheckForUpdate_RateLimit(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		withUpdateCheckServer(t, status, `{"message": "API rate limit exceeded"}`)
		app := &App{}
		_, err := app.CheckForUpdate()
		if err == nil {
			t.Fatalf("CheckForUpdate() = nil error for status %d, want an error", status)
		}
		if !strings.Contains(strings.ToLower(err.Error()), "rate limit") {
			t.Errorf("CheckForUpdate() error for status %d = %q, want it to mention the rate limit", status, err)
		}
	}
}

func TestCheckForUpdate_NoMatchingAsset(t *testing.T) {
	// A newer release whose asset list has no linux amd64 build.
	payload := `{"tag_name": "v99.0.0", "html_url": "https://github.com/absonsnet/daak/releases/tag/v99.0.0",
		"assets": [{"name": "Daak-v99.0.0-MacOS-intel.dmg", "browser_download_url": "https://example.com/intel.dmg"}]}`
	withUpdateCheckServer(t, http.StatusOK, payload)
	app := &App{}
	if _, err := app.CheckForUpdate(); err == nil {
		t.Error("CheckForUpdate() = nil error when no asset matches this platform, want an error")
	}
}

func TestDownloadFile_BytesAndProgress(t *testing.T) {
	body := strings.Repeat("daak-update-bytes-", 1000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	allowTestHost(t, server.URL)

	dest := filepath.Join(t.TempDir(), "Daak-v0.8.6-linux-amd64.tar.gz")
	var events [][2]int64
	err := downloadFile(server.URL+"/Daak-v0.8.6-linux-amd64.tar.gz", dest, func(downloaded, total int64) {
		events = append(events, [2]int64{downloaded, total})
	})
	if err != nil {
		t.Fatalf("downloadFile() error: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("os.ReadFile(dest) error: %v", err)
	}
	if string(got) != body {
		t.Errorf("downloaded %d bytes, want %d", len(got), len(body))
	}
	if len(events) == 0 {
		t.Fatal("no progress events fired")
	}
	last := events[len(events)-1]
	if last[0] != int64(len(body)) {
		t.Errorf("last progress downloaded = %d, want %d", last[0], len(body))
	}
	if last[1] != int64(len(body)) {
		t.Errorf("last progress total = %d, want %d", last[1], len(body))
	}
}

func TestDownloadFile_UnknownTotal(t *testing.T) {
	// Chunked response with no Content-Length: percent must stay unknown (-1).
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("ResponseWriter does not flush")
		}
		_, _ = w.Write([]byte("chunk-one-"))
		flusher.Flush()
		_, _ = w.Write([]byte("chunk-two"))
	}))
	t.Cleanup(server.Close)
	allowTestHost(t, server.URL)

	dest := filepath.Join(t.TempDir(), "update.bin")
	var sawUnknownTotal bool
	err := downloadFile(server.URL+"/update.bin", dest, func(downloaded, total int64) {
		if total == -1 {
			sawUnknownTotal = true
		}
	})
	if err != nil {
		t.Fatalf("downloadFile() error: %v", err)
	}
	if !sawUnknownTotal {
		t.Error("no progress event reported total -1 for a chunked response")
	}
}

func TestDownloadFile_DisallowedHost(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "update.bin")
	if err := downloadFile("https://evil.example.com/update.bin", dest, nil); err == nil {
		t.Error("downloadFile() = nil error for a non-allow-listed host, want an error")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("downloadFile() created the destination file for a disallowed host")
	}
}

// TestUpdateDownloadHosts_AllowList pins the production allow-list: the
// github.com asset URL plus both object-store hosts GitHub redirects to.
// Regression guard for the v0.8.6/v0.8.7 bug where every update download
// failed because release-assets.githubusercontent.com was missing.
func TestUpdateDownloadHosts_AllowList(t *testing.T) {
	want := map[string]bool{
		"github.com":                           true,
		"release-assets.githubusercontent.com": true,
		"objects.githubusercontent.com":        true,
	}
	if len(updateDownloadHosts) != len(want) {
		t.Errorf("updateDownloadHosts has %d hosts %v, want exactly %v", len(updateDownloadHosts), updateDownloadHosts, want)
	}
	for host := range want {
		if !updateDownloadHosts[host] {
			t.Errorf("updateDownloadHosts is missing %q", host)
		}
	}
}

// TestDownloadFile_RedirectToAssetHost exercises the real download shape:
// the github.com asset URL answers 302 to the object store, which serves
// the bytes. Local servers stand in for both hosts (allow-listed for the
// test); TestUpdateDownloadHosts_AllowList pins the production hosts.
func TestDownloadFile_RedirectToAssetHost(t *testing.T) {
	body := strings.Repeat("daak-update-bytes-", 1000)
	assetStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(assetStore.Close)
	allowTestHost(t, assetStore.URL)

	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, assetStore.URL+"/Daak-v0.8.8-MacOS-intel.dmg?sig=test", http.StatusFound)
	}))
	t.Cleanup(github.Close)
	allowTestHost(t, github.URL)

	dest := filepath.Join(t.TempDir(), "Daak-v0.8.8-MacOS-intel.dmg")
	var events [][2]int64
	err := downloadFile(github.URL+"/releases/download/v0.8.8/Daak-v0.8.8-MacOS-intel.dmg", dest, func(downloaded, total int64) {
		events = append(events, [2]int64{downloaded, total})
	})
	if err != nil {
		t.Fatalf("downloadFile() through redirect error: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("os.ReadFile(dest) error: %v", err)
	}
	if string(got) != body {
		t.Errorf("downloaded %d bytes through redirect, want %d", len(got), len(body))
	}
	if len(events) == 0 {
		t.Fatal("no progress events fired through redirect")
	}
	last := events[len(events)-1]
	if last[0] != int64(len(body)) || last[1] != int64(len(body)) {
		t.Errorf("last progress = %v, want [%d %d]", last, len(body), len(body))
	}
}

// TestDownloadFile_RedirectToDisallowedHost proves the redirect check still
// refuses a hop outside the allow-list, before any connection is made.
func TestDownloadFile_RedirectToDisallowedHost(t *testing.T) {
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/update.bin", http.StatusFound)
	}))
	t.Cleanup(github.Close)
	allowTestHost(t, github.URL)

	dest := filepath.Join(t.TempDir(), "update.bin")
	err := downloadFile(github.URL+"/update.bin", dest, nil)
	if err == nil {
		t.Fatal("downloadFile() = nil error for a redirect to a non-allow-listed host, want an error")
	}
	if !strings.Contains(err.Error(), `redirect to host "evil.example.com" is not allowed`) {
		t.Errorf("downloadFile() error = %q, want it to name the refused redirect host", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("downloadFile() created the destination file for a disallowed redirect")
	}
}

func TestDownloadUpdate_SavesToDownloads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	downloads := filepath.Join(home, "Downloads")

	body := "fake release bytes"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	allowTestHost(t, server.URL)

	app := &App{}
	saved, err := app.DownloadUpdate(server.URL + "/Daak-v0.8.6-linux-amd64.tar.gz")
	if err != nil {
		t.Fatalf("DownloadUpdate() error: %v", err)
	}
	want := filepath.Join(downloads, "Daak-v0.8.6-linux-amd64.tar.gz")
	if saved != want {
		t.Errorf("DownloadUpdate() = %q, want %q", saved, want)
	}
	got, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("os.ReadFile(saved) error: %v", err)
	}
	if string(got) != body {
		t.Errorf("saved file holds %q, want %q", got, body)
	}

	// A second download overwrites the same file.
	saved2, err := app.DownloadUpdate(server.URL + "/Daak-v0.8.6-linux-amd64.tar.gz")
	if err != nil {
		t.Fatalf("second DownloadUpdate() error: %v", err)
	}
	if saved2 != want {
		t.Errorf("second DownloadUpdate() = %q, want %q", saved2, want)
	}

	// A host outside the allow-list is rejected and nothing is written.
	if _, err := app.DownloadUpdate("https://evil.example.com/Daak-v0.8.6-linux-amd64.tar.gz"); err == nil {
		t.Error("DownloadUpdate() = nil error for a non-allow-listed host, want an error")
	}
	if _, err := os.Stat(filepath.Join(downloads, "Daak-v0.8.6-linux-amd64.tar.gz")); err != nil {
		t.Errorf("expected the downloaded file to still exist: %v", err)
	}

	// A URL with no usable file name is rejected before any download.
	if _, err := app.DownloadUpdate("https://github.com/"); err == nil {
		t.Error("DownloadUpdate() = nil error for a URL with no file name, want an error")
	}
}

func TestOpenDownloadedFile_OutsideDownloads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "Downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, "secret.txt")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	app := &App{}
	if err := app.OpenDownloadedFile(outside); err == nil {
		t.Error("OpenDownloadedFile() = nil error for a path outside Downloads, want an error")
	}
	// A path inside Downloads passes validation and reaches openFile (which
	// runs xdg-open here; a missing handler is an openFile error, not a
	// validation error, so any error must not mention the Downloads folder).
	inside := filepath.Join(home, "Downloads", "Daak-v0.8.6-linux-amd64.tar.gz")
	if err := os.WriteFile(inside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.OpenDownloadedFile(inside); err != nil && strings.Contains(err.Error(), "outside the Downloads folder") {
		t.Errorf("OpenDownloadedFile() rejected an in-Downloads path: %v", err)
	}
}
