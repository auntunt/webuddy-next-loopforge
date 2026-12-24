package companion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func sampleExecutableBytes(tag string) []byte {
	switch runtime.GOOS {
	case "darwin":
		return append([]byte{0xcf, 0xfa, 0xed, 0xfe}, []byte(tag)...)
	case "linux":
		return append([]byte{0x7f, 'E', 'L', 'F'}, []byte(tag)...)
	case "windows":
		return append([]byte{'M', 'Z', 0x90, 0x00}, []byte(tag)...)
	default:
		return append([]byte{0x7f, 'E', 'L', 'F'}, []byte(tag)...)
	}
}

func sumHex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestSelfUpdaterStagesWhileBusyAndSwapsWhenIdle(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_AUTO_UPDATE", "1")
	dir := t.TempDir()
	bin := filepath.Join(dir, "webuddy-companion")
	v1 := sampleExecutableBytes("v1")
	v2 := sampleExecutableBytes("v2-updated")
	if err := os.WriteFile(bin, v1, 0o755); err != nil {
		t.Fatal(err)
	}

	var (
		mu        sync.Mutex
		served    = v1
		metaSHA   = sumHex(v1)
		downloads atomic.Int32
		busy      atomic.Bool
	)
	busy.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/collab/companion/binary" || r.Header.Get("Authorization") != "Bearer tok-test" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		data, sha := served, metaSHA
		mu.Unlock()
		if r.URL.Query().Get("metadata") == "1" {
			_ = json.NewEncoder(w).Encode(map[string]any{"sha256": sha, "version": "v0.1.0-collab", "commit": "deadbeef"})
			return
		}
		downloads.Add(1)
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	svc, err := NewService(Config{ServerURL: srv.URL, APIToken: "tok-test"})
	if err != nil {
		t.Fatal(err)
	}
	u := newSelfUpdater(svc)
	u.binaryPathFn = func() (string, bool, error) { return bin, false, nil }
	u.busyReasonFn = func() string {
		if busy.Load() {
			return "active_loops"
		}
		return ""
	}

	// 1. Same SHA -> up_to_date, 0 downloads.
	st, err := u.CheckAndApply(context.Background())
	if err != nil || st.State != "up_to_date" || downloads.Load() != 0 {
		t.Fatalf("step 1 failed: st=%+v err=%v dl=%d", st, err, downloads.Load())
	}

	// 2. Publish v2 while busy -> downloads once, enters waiting_idle, binary still v1.
	mu.Lock()
	served, metaSHA = v2, sumHex(v2)
	mu.Unlock()
	st, err = u.CheckAndApply(context.Background())
	if err != nil || st.State != "waiting_idle" || st.BusyReason != "active_loops" || downloads.Load() != 1 {
		t.Fatalf("step 2 failed: st=%+v err=%v dl=%d", st, err, downloads.Load())
	}
	got, _ := os.ReadFile(bin)
	if string(got) != string(v1) {
		t.Fatalf("binary swapped while busy")
	}

	// 3. Still busy -> reuses staged file, does NOT re-download.
	st, err = u.CheckAndApply(context.Background())
	if err != nil || st.State != "waiting_idle" || downloads.Load() != 1 {
		t.Fatalf("step 3 failed: st=%+v err=%v dl=%d", st, err, downloads.Load())
	}

	// 4. Become idle -> swaps atomically without re-downloading, closes Ready().
	busy.Store(false)
	st, err = u.CheckAndApply(context.Background())
	if err != nil || st.State != "ready" || !u.IsReady() || downloads.Load() != 1 {
		t.Fatalf("step 4 failed: st=%+v err=%v dl=%d", st, err, downloads.Load())
	}
	if u.InstalledPath() != bin {
		t.Fatalf("installedPath=%q want %q", u.InstalledPath(), bin)
	}
	select {
	case <-u.Ready():
	default:
		t.Fatalf("Ready() channel not closed")
	}
	got, _ = os.ReadFile(bin)
	if string(got) != string(v2) {
		t.Fatalf("binary not updated: got %q", got)
	}
}

func TestSelfUpdaterRejectsBadChecksumAndBadHeaderAndNotFound(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_AUTO_UPDATE", "1")
	dir := t.TempDir()
	bin := filepath.Join(dir, "webuddy-companion")
	v1 := sampleExecutableBytes("v1")
	_ = os.WriteFile(bin, v1, 0o755)

	var (
		mode      atomic.Int32 // 0=404, 1=bad_sha, 2=bad_header
		downloads atomic.Int32
	)
	badHTML := []byte("<html>not a binary</html>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mode.Load()
		if m == 0 {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("metadata") == "1" {
			sha := sumHex(badHTML)
			if m == 1 {
				sha = sumHex(sampleExecutableBytes("different"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha256": sha})
			return
		}
		downloads.Add(1)
		_, _ = w.Write(badHTML)
	}))
	defer srv.Close()

	svc, _ := NewService(Config{ServerURL: srv.URL, APIToken: "tok-test"})
	u := newSelfUpdater(svc)
	u.binaryPathFn = func() (string, bool, error) { return bin, false, nil }
	u.busyReasonFn = func() string { return "" }

	// 404 is treated quietly as up_to_date.
	st, err := u.CheckAndApply(context.Background())
	if err != nil || st.State != "up_to_date" {
		t.Fatalf("404 mode: st=%+v err=%v", st, err)
	}

	// Checksum mismatch rejected.
	mode.Store(1)
	st, err = u.CheckAndApply(context.Background())
	if err == nil || st.State != "error" || u.IsReady() {
		t.Fatalf("bad sha should fail: st=%+v err=%v", st, err)
	}

	// Matching checksum but invalid executable header rejected and deduplicated on retry.
	mode.Store(2)
	before := downloads.Load()
	st, err = u.CheckAndApply(context.Background())
	if err == nil || st.State != "error" || u.IsReady() || downloads.Load() != before+1 {
		t.Fatalf("bad header should fail once: st=%+v err=%v dl=%d", st, err, downloads.Load()-before)
	}
	_, err = u.CheckAndApply(context.Background())
	if err == nil || downloads.Load() != before+1 {
		t.Fatalf("bad header should not re-download same sha: err=%v dl=%d", err, downloads.Load()-before)
	}

	// Env opt-out disables updater.
	t.Setenv("WEBUDDY_COMPANION_AUTO_UPDATE", "0")
	st, err = u.CheckAndApply(context.Background())
	if err != nil || st.State != "disabled" {
		t.Fatalf("opt-out failed: st=%+v err=%v", st, err)
	}
	if !isEphemeralExecutable(filepath.Join(os.TempDir(), "webuddy-companion")) {
		t.Fatalf("expected temp executable to be treated as ephemeral")
	}
}

func TestSelfUpdaterNeverMutatesMacAppBundle(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_AUTO_UPDATE", "1")

	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/Applications/Webuddy Companion.app/Contents/MacOS/webuddy-companion", true},
		{"/Users/alice/Downloads/Webuddy Companion 5.app/Contents/Resources/webuddy-companion", true},
		{"/Users/cloudwaveai/webuddy-server/bin/webuddy-companion", false},
		{"/usr/local/bin/webuddy-companion", false},
		{`C:\Webuddy\webuddy-companion.exe`, false},
	} {
		if got := isMacAppBundleExecutable(tc.path); got != tc.want {
			t.Fatalf("isMacAppBundleExecutable(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}

	root := t.TempDir()
	macosDir := filepath.Join(root, "Webuddy Companion.app", "Contents", "MacOS")
	if err := os.MkdirAll(macosDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(macosDir, "webuddy-companion")
	v1 := sampleExecutableBytes("signed-app-v1")
	if err := os.WriteFile(bin, v1, 0o755); err != nil {
		t.Fatal(err)
	}

	var hits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be contacted for macOS app bundle", http.StatusInternalServerError)
	}))
	defer remote.Close()

	svc, err := NewService(Config{ServerURL: remote.URL, APIToken: "tok-test"})
	if err != nil {
		t.Fatal(err)
	}
	u := newSelfUpdater(svc)
	u.binaryPathFn = func() (string, bool, error) { return bin, false, nil }
	u.busyReasonFn = func() string { return "" }

	st, err := u.CheckAndApply(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if st.Enabled || st.State != "disabled" || st.BusyReason != "macos_app_bundle" || u.IsReady() {
		t.Fatalf("expected disabled macos_app_bundle status, got %+v", st)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 remote update requests for macOS .app bundle, got %d", hits.Load())
	}

	// Verify bundle binary is untouched and NO .prev or temp files were created inside Contents/MacOS.
	gotBytes, err := os.ReadFile(bin)
	if err != nil || string(gotBytes) != string(v1) {
		t.Fatalf("bundle binary was mutated: err=%v len=%d", err, len(gotBytes))
	}
	entries, err := os.ReadDir(macosDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "webuddy-companion" {
		t.Fatalf("unexpected files created inside .app/Contents/MacOS: %+v", entries)
	}
}

func TestServeReturnsErrUpdateReadyOnManualCheck(t *testing.T) {
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_AUTO_UPDATE", "1")
	dir := t.TempDir()
	bin := filepath.Join(dir, "webuddy-companion")
	v1 := sampleExecutableBytes("serve-v1")
	v2 := sampleExecutableBytes("serve-v2")
	_ = os.WriteFile(bin, v1, 0o755)

	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/collab/companion/binary" && r.Header.Get("Authorization") == "Bearer tok-test" {
			if r.URL.Query().Get("metadata") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{"sha256": sumHex(v2)})
				return
			}
			_, _ = w.Write(v2)
			return
		}
		http.NotFound(w, r)
	}))
	defer remote.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	svc, err := NewService(Config{ServerURL: remote.URL, APIToken: "tok-test"})
	if err != nil {
		t.Fatal(err)
	}
	svc.Updater.initialDelay = time.Hour
	svc.Updater.binaryPathFn = func() (string, bool, error) { return bin, false, nil }
	svc.Updater.busyReasonFn = func() string { return "" }

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, svc, addr) }()

	base := "http://" + addr
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(base + "/api/health"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	resp, err := http.Post(base+"/api/system/check-update", "application/json", nil)
	if err != nil {
		t.Fatalf("POST check-update: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("check-update status=%d", resp.StatusCode)
	}
	var out struct {
		OK     bool         `json:"ok"`
		Update UpdateStatus `json:"update"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || !out.OK || out.Update.State != "ready" {
		t.Fatalf("unexpected check-update body: %+v err=%v", out, err)
	}

	select {
	case err := <-done:
		if !errors.Is(err, ErrUpdateReady) {
			t.Fatalf("Serve returned %v, want ErrUpdateReady", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Serve did not exit with ErrUpdateReady")
	}
}
