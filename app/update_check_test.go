package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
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

// setUpdateTestEnv points HOME and TMPDIR at fresh folders and clears
// FLATPAK_ID, returning the home and temporary folders. The folders are
// created before TMPDIR is set so they are not nested inside each other.
func setUpdateTestEnv(t *testing.T) (home, tmp string) {
	t.Helper()
	home = t.TempDir()
	tmp = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", tmp)
	t.Setenv("FLATPAK_ID", "")
	return home, tmp
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("expected %s to exist: %v", path, err)
	}
}

func assertNotExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("expected %s not to exist (stat error: %v)", path, err)
	}
}

func TestDownloadUpdate_SavesToTemporaryLocation(t *testing.T) {
	home, tmp := setUpdateTestEnv(t)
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
	want := filepath.Join(tmp, "daak-update", "Daak-v0.8.6-linux-amd64.tar.gz")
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
	// Nothing lands in Downloads, and no in-progress file is left behind.
	assertNotExists(t, downloads)
	assertNotExists(t, saved+".part")

	// A second download overwrites the same file.
	body = "newer fake release bytes"
	saved2, err := app.DownloadUpdate(server.URL + "/Daak-v0.8.6-linux-amd64.tar.gz")
	if err != nil {
		t.Fatalf("second DownloadUpdate() error: %v", err)
	}
	if saved2 != want {
		t.Errorf("second DownloadUpdate() = %q, want %q", saved2, want)
	}
	got, err = os.ReadFile(saved2)
	if err != nil {
		t.Fatalf("os.ReadFile(saved2) error: %v", err)
	}
	if string(got) != body {
		t.Errorf("overwritten file holds %q, want %q", got, body)
	}
	assertNotExists(t, saved2+".part")

	// A host outside the allow-list is rejected before any cleanup, so
	// the update downloaded above is still there.
	if _, err := app.DownloadUpdate("https://evil.example.com/Daak-v0.8.6-linux-amd64.tar.gz"); err == nil {
		t.Error("DownloadUpdate() = nil error for a non-allow-listed host, want an error")
	}
	assertExists(t, want)

	// A URL with no usable file name is rejected before any download,
	// and likewise leaves the downloaded update in place.
	if _, err := app.DownloadUpdate("https://github.com/"); err == nil {
		t.Error("DownloadUpdate() = nil error for a URL with no file name, want an error")
	}
	assertExists(t, want)
}

func TestDownloadUpdate_FlatpakSavesToDownloadsWithPrefix(t *testing.T) {
	home, tmp := setUpdateTestEnv(t)
	t.Setenv("FLATPAK_ID", "net.absons.daak")

	body := "fake flatpak bundle bytes"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	allowTestHost(t, server.URL)

	app := &App{}
	saved, err := app.DownloadUpdate(server.URL + "/Daak-v0.8.6-x86_64.flatpak")
	if err != nil {
		t.Fatalf("DownloadUpdate() error: %v", err)
	}
	// The sandbox temporary folder is not host-visible, so the bundle goes
	// to the real Downloads folder with a temporary prefix, extension kept.
	want := filepath.Join(home, "Downloads", "daak-update-Daak-v0.8.6-x86_64.flatpak")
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
	assertNotExists(t, saved+".part")
	assertNotExists(t, filepath.Join(tmp, "daak-update"))
}

func TestDownloadUpdate_PartialDownloadLeavesNothing(t *testing.T) {
	_, tmp := setUpdateTestEnv(t)

	// The server declares more bytes than it sends, then closes.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("ResponseWriter does not hijack")
			return
		}
		conn, buf, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("Hijack() error: %v", err)
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nshort")
		_ = buf.Flush()
	}))
	t.Cleanup(server.Close)
	allowTestHost(t, server.URL)

	app := &App{}
	if _, err := app.DownloadUpdate(server.URL + "/Daak-v0.8.6-linux-amd64.tar.gz"); err == nil {
		t.Fatal("DownloadUpdate() = nil error for a truncated download, want an error")
	}
	dest := filepath.Join(tmp, "daak-update", "Daak-v0.8.6-linux-amd64.tar.gz")
	assertNotExists(t, dest)
	assertNotExists(t, dest+".part")
}

func TestCleanupStaleUpdateFiles(t *testing.T) {
	home, tmp := setUpdateTestEnv(t)
	t.Setenv("FLATPAK_ID", "net.absons.daak")
	tempUpdate := filepath.Join(tmp, "daak-update")
	downloads := filepath.Join(home, "Downloads")

	// Stale temporary files Daak itself would have written.
	writeTestFile(t, filepath.Join(tempUpdate, "Daak-v0.8.6-windows-setup-x64.exe"), "x")
	writeTestFile(t, filepath.Join(tempUpdate, "Daak-v0.8.7-linux-amd64.tar.gz.part"), "x")
	writeTestFile(t, filepath.Join(downloads, "daak-update-Daak-v0.8.6-x86_64.flatpak"), "x")
	writeTestFile(t, filepath.Join(downloads, "daak-update-Daak-v0.8.7-x86_64.flatpak.part"), "x")
	// Everything else must be left alone, including an unprefixed bundle
	// the user may have downloaded themselves, and folders whose names
	// happen to match.
	writeTestFile(t, filepath.Join(tempUpdate, "keep.txt"), "x")
	writeTestFile(t, filepath.Join(downloads, "Daak-v0.8.6-x86_64.flatpak"), "x")
	writeTestFile(t, filepath.Join(downloads, "other.txt"), "x")
	if err := os.MkdirAll(filepath.Join(tempUpdate, "Daak-v0.8.6-x86_64.flatpak"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(downloads, "daak-update-folder"), 0o755); err != nil {
		t.Fatal(err)
	}

	cleanupStaleUpdateFiles()

	assertNotExists(t, filepath.Join(tempUpdate, "Daak-v0.8.6-windows-setup-x64.exe"))
	assertNotExists(t, filepath.Join(tempUpdate, "Daak-v0.8.7-linux-amd64.tar.gz.part"))
	assertNotExists(t, filepath.Join(downloads, "daak-update-Daak-v0.8.6-x86_64.flatpak"))
	assertNotExists(t, filepath.Join(downloads, "daak-update-Daak-v0.8.7-x86_64.flatpak.part"))
	assertExists(t, filepath.Join(tempUpdate, "keep.txt"))
	assertExists(t, filepath.Join(tempUpdate, "Daak-v0.8.6-x86_64.flatpak"))
	assertExists(t, filepath.Join(downloads, "Daak-v0.8.6-x86_64.flatpak"))
	assertExists(t, filepath.Join(downloads, "other.txt"))
	assertExists(t, filepath.Join(downloads, "daak-update-folder"))
}

func TestCleanupStaleUpdateFiles_NonFlatpakLeavesDownloads(t *testing.T) {
	home, tmp := setUpdateTestEnv(t)
	tempUpdate := filepath.Join(tmp, "daak-update")
	downloads := filepath.Join(home, "Downloads")

	writeTestFile(t, filepath.Join(tempUpdate, "Daak-v0.8.6-linux-amd64.tar.gz"), "x")
	writeTestFile(t, filepath.Join(downloads, "daak-update-Daak-v0.8.6-x86_64.flatpak"), "x")

	cleanupStaleUpdateFiles()

	assertNotExists(t, filepath.Join(tempUpdate, "Daak-v0.8.6-linux-amd64.tar.gz"))
	// Outside Flatpak, Downloads is never touched.
	assertExists(t, filepath.Join(downloads, "daak-update-Daak-v0.8.6-x86_64.flatpak"))
}

func TestCleanupStaleUpdateFiles_MissingFolders(t *testing.T) {
	setUpdateTestEnv(t)
	t.Setenv("FLATPAK_ID", "net.absons.daak")
	// Neither the temporary update folder nor Downloads exists: cleanup
	// must simply do nothing.
	cleanupStaleUpdateFiles()
}

func TestCleanupStaleUpdateFiles_UndeletableFileTolerated(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("read-only folder permissions do not block deletion on Windows")
	}
	_, tmp := setUpdateTestEnv(t)
	tempUpdate := filepath.Join(tmp, "daak-update")
	stale := filepath.Join(tempUpdate, "Daak-v0.8.6-linux-amd64.tar.gz")
	writeTestFile(t, stale, "x")
	if err := os.Chmod(tempUpdate, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tempUpdate, 0o700) })

	// A privileged test process can delete from a read-only folder
	// anyway; probe for that so the existence check below stays honest.
	probe := filepath.Join(tempUpdate, "probe.txt")
	canDelete := false
	if err := os.WriteFile(probe, []byte("x"), 0o644); err == nil {
		canDelete = true
		_ = os.Remove(probe)
	}

	// Must not panic or otherwise fail startup; the file is retried on
	// the next launch.
	cleanupStaleUpdateFiles()
	if !canDelete {
		assertExists(t, stale)
	}
}

func TestOpenDownloadedFile_Validation(t *testing.T) {
	home, tmp := setUpdateTestEnv(t)
	tempUpdate := filepath.Join(tmp, "daak-update")
	downloads := filepath.Join(home, "Downloads")
	asset := "Daak-v0.8.6-linux-amd64.tar.gz"

	insideTemp := filepath.Join(tempUpdate, asset)
	writeTestFile(t, insideTemp, "x")
	flatpakTemp := filepath.Join(downloads, "daak-update-Daak-v0.8.6-x86_64.flatpak")
	writeTestFile(t, flatpakTemp, "x")

	app := &App{}
	const validationError = "is not a downloaded Daak update file"

	// A path in the temporary update folder passes validation and reaches
	// openFile (which runs xdg-open here; a missing handler is an
	// openFile error, not a validation error).
	if _, err := validateDownloadedUpdatePath(insideTemp); err != nil {
		t.Errorf("validateDownloadedUpdatePath(insideTemp) error: %v", err)
	}
	if err := app.OpenDownloadedFile(insideTemp); err != nil && strings.Contains(err.Error(), validationError) {
		t.Errorf("OpenDownloadedFile() rejected a temporary update path: %v", err)
	}

	// The same file reached through a symlinked temporary folder (the
	// macOS shape) also passes.
	link := filepath.Join(home, "tmp-link")
	if err := os.Symlink(tmp, link); err == nil {
		viaLink := filepath.Join(link, "daak-update", asset)
		if _, err := validateDownloadedUpdatePath(viaLink); err != nil {
			t.Errorf("validateDownloadedUpdatePath(viaLink) error: %v", err)
		}
	}

	rejected := map[string]string{}
	// Outside the temporary folders altogether.
	outside := filepath.Join(home, "secret.txt")
	writeTestFile(t, outside, "x")
	rejected["outside"] = outside
	// An unprefixed asset in Downloads may be the user's own download.
	unprefixed := filepath.Join(downloads, "Daak-v0.8.6-x86_64.flatpak")
	writeTestFile(t, unprefixed, "x")
	rejected["unprefixed in Downloads"] = unprefixed
	// Outside Flatpak, even a prefixed file in Downloads is not accepted.
	rejected["prefixed in Downloads, not Flatpak"] = flatpakTemp
	// An in-progress download must never be opened.
	part := insideTemp + ".part"
	writeTestFile(t, part, "x")
	rejected["part file"] = part
	// A non-asset name in the temporary folder.
	keep := filepath.Join(tempUpdate, "keep.txt")
	writeTestFile(t, keep, "x")
	rejected["non-asset in temporary folder"] = keep
	// A subfolder of the temporary folder, and a folder with an asset name.
	nested := filepath.Join(tempUpdate, "sub", asset)
	writeTestFile(t, nested, "x")
	rejected["nested in temporary folder"] = nested
	assetFolder := filepath.Join(tempUpdate, "Daak-v0.8.7-linux-amd64.tar.gz")
	if err := os.MkdirAll(assetFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	rejected["folder with asset name"] = assetFolder
	// Traversal out of the temporary folder (built by hand, since
	// filepath.Join would clean the ".." away before the call).
	traversalTarget := filepath.Join(tmp, asset)
	writeTestFile(t, traversalTarget, "x")
	rejected["traversal"] = tempUpdate + string(filepath.Separator) + ".." + string(filepath.Separator) + asset
	// A file that does not exist.
	rejected["missing"] = filepath.Join(tempUpdate, "Daak-v9.9.9-linux-amd64.tar.gz")

	for name, path := range rejected {
		if err := app.OpenDownloadedFile(path); err == nil || !strings.Contains(err.Error(), validationError) {
			t.Errorf("OpenDownloadedFile(%s) error = %v, want a validation error", name, err)
		}
	}

	// For a Flatpak install, the prefixed bundle in Downloads passes
	// validation and reaches openFile (the portal here; an unavailable
	// portal is an openFile error, not a validation error), while the
	// unprefixed bundle is still rejected.
	t.Setenv("FLATPAK_ID", "net.absons.daak")
	if _, err := validateDownloadedUpdatePath(flatpakTemp); err != nil {
		t.Errorf("validateDownloadedUpdatePath(flatpakTemp) error: %v", err)
	}
	if err := app.OpenDownloadedFile(flatpakTemp); err != nil && strings.Contains(err.Error(), validationError) {
		t.Errorf("OpenDownloadedFile() rejected a Flatpak temporary path: %v", err)
	}
	if err := app.OpenDownloadedFile(unprefixed); err == nil || !strings.Contains(err.Error(), validationError) {
		t.Errorf("OpenDownloadedFile(unprefixed, Flatpak) error = %v, want a validation error", err)
	}
	flatpakPart := flatpakTemp + ".part"
	writeTestFile(t, flatpakPart, "x")
	if err := app.OpenDownloadedFile(flatpakPart); err == nil || !strings.Contains(err.Error(), validationError) {
		t.Errorf("OpenDownloadedFile(flatpak part) error = %v, want a validation error", err)
	}
}
