package companion

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// BuildVersion and BuildCommit may be injected at link time via -ldflags.
var (
	BuildVersion = ""
	BuildCommit  = ""
)

// ErrUpdateReady signals Serve's caller to re-exec the newly installed binary.
var ErrUpdateReady = errors.New("companion update ready")

const (
	maxCompanionBinarySize    = 512 << 20
	defaultUpdateInitialDelay = 25 * time.Second
	defaultUpdateInterval     = 5 * time.Minute
	defaultUpdateBusyRetry    = 15 * time.Second
	defaultUpdateMaxBackoff   = 1 * time.Hour
	updateTempPrefix          = ".webuddy-companion-update-"
)

// UpdateStatus describes the latest state of the Companion self-updater.
type UpdateStatus struct {
	Enabled       bool   `json:"enabled"`
	State         string `json:"state"` // disabled | idle | checking | up_to_date | downloading | waiting_idle | ready | error
	CurrentSHA256 string `json:"currentSha256,omitempty"`
	RemoteSHA256  string `json:"remoteSha256,omitempty"`
	RemoteVersion string `json:"remoteVersion,omitempty"`
	RemoteCommit  string `json:"remoteCommit,omitempty"`
	LastCheckedAt string `json:"lastCheckedAt,omitempty"`
	LastError     string `json:"lastError,omitempty"`
	BusyReason    string `json:"busyReason,omitempty"`
}

type companionBinaryMetadata struct {
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// SelfUpdater periodically checks the connected Webuddy server for a newer
// webuddy-companion binary, verifies SHA256 and executable header, stages it
// beside the running executable, and swaps it atomically once idle.
type SelfUpdater struct {
	svc          *Service
	httpClient   *http.Client
	initialDelay time.Duration
	interval     time.Duration
	busyRetry    time.Duration
	maxBackoff   time.Duration

	// Overridable hooks for deterministic tests.
	binaryPathFn func() (string, bool, error) // returns (path, ephemeral, err)
	busyReasonFn func() string
	targetOS     string
	targetArch   string

	runMu sync.Mutex

	mu            sync.Mutex
	status        UpdateStatus
	stagedPath    string
	stagedSHA256  string
	failedSHA256  string
	installedPath string

	ready     atomic.Bool
	readyOnce sync.Once
	readyCh   chan struct{}
}

func newSelfUpdater(svc *Service) *SelfUpdater {
	client := &http.Client{
		Transport: apiTransport,
		Timeout:   5 * time.Minute,
		// Never follow redirects to an external SSO login host or silently swap auth headers.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	u := &SelfUpdater{
		svc:          svc,
		httpClient:   client,
		initialDelay: defaultUpdateInitialDelay,
		interval:     defaultUpdateInterval,
		busyRetry:    defaultUpdateBusyRetry,
		maxBackoff:   defaultUpdateMaxBackoff,
		targetOS:     runtime.GOOS,
		targetArch:   runtime.GOARCH,
		readyCh:      make(chan struct{}),
		status:       UpdateStatus{State: "idle"},
	}
	u.binaryPathFn = currentCompanionExecutable
	u.busyReasonFn = svc.updateBusyReason
	return u
}

// Ready returns a channel closed once a verified update has been installed on
// disk and the daemon should shut down and re-exec.
func (u *SelfUpdater) Ready() <-chan struct{} {
	return u.readyCh
}

// IsReady reports whether an update has already been swapped in on disk.
func (u *SelfUpdater) IsReady() bool {
	return u != nil && u.ready.Load()
}

// InstalledPath returns the resolved target executable path replaced by the
// updater (captured prior to replacement so Linux /proc/self/exe "(deleted)"
// suffixes are never passed to execve).
func (u *SelfUpdater) InstalledPath() string {
	if u == nil {
		return ""
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.installedPath
}

// Status returns a snapshot of the updater's current state.
func (u *SelfUpdater) Status() UpdateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.status
	st.Enabled = u.enabled() && st.BusyReason != "macos_app_bundle"
	if !st.Enabled && !u.ready.Load() {
		st.State = "disabled"
	}
	return st
}

func (u *SelfUpdater) enabled() bool {
	if raw := strings.TrimSpace(strings.ToLower(os.Getenv("WEBUDDY_COMPANION_AUTO_UPDATE"))); raw != "" {
		switch raw {
		case "0", "false", "off", "no":
			return false
		case "1", "true", "on", "yes":
			return true
		}
	}
	cfg := u.svc.Config()
	if cfg.AutoUpdate != nil {
		return *cfg.AutoUpdate
	}
	return true
}

func (s *Service) updateBusyReason() string {
	if s.Loops != nil && s.Loops.ActiveCount() > 0 {
		return "active_loops"
	}
	if s.Outbox != nil && s.Outbox.PendingCount("") > 0 {
		return "pending_sync"
	}
	if s.PTYs != nil {
		for _, sess := range s.PTYs.List() {
			if sess.State != "exited" {
				return "active_pty_sessions"
			}
		}
	}
	return ""
}

// Start launches the periodic background update loop until ctx is cancelled or
// an update is installed.
func (u *SelfUpdater) Start(ctx context.Context) {
	if bin, ephemeral, err := u.binaryPathFn(); err == nil && !ephemeral && !isMacAppBundleExecutable(bin) && bin != "" {
		cleanupStaleUpdateFiles(bin)
	}
	go func() {
		defer u.cleanupStagedIfNotReady()
		if !sleepCtx(ctx, u.initialDelay) {
			return
		}
		backoff := time.Duration(0)
		for {
			if u.IsReady() {
				return
			}
			st, err := u.CheckAndApply(ctx)
			if u.IsReady() || ctx.Err() != nil {
				return
			}
			wait := u.interval
			if st.State == "waiting_idle" {
				wait = u.busyRetry
				backoff = 0
			} else if err != nil {
				if backoff == 0 {
					backoff = time.Minute
				} else {
					backoff = min(backoff*2, u.maxBackoff)
				}
				wait = backoff
			} else {
				backoff = 0
			}
			if !sleepCtx(ctx, wait) {
				return
			}
		}
	}()
}

// CheckAndApply checks once against the connected Webuddy server and swaps the
// binary if a newer valid version is available and the daemon is idle.
func (u *SelfUpdater) CheckAndApply(ctx context.Context) (UpdateStatus, error) {
	if u.IsReady() {
		return u.Status(), nil
	}
	if !u.enabled() {
		u.setStatus(func(st *UpdateStatus) {
			st.Enabled = false
			st.State = "disabled"
			st.LastError = ""
			st.BusyReason = ""
		})
		return u.Status(), nil
	}
	if !u.svc.canContactCollabServer() {
		return u.Status(), nil
	}
	bin, ephemeral, err := u.binaryPathFn()
	if err != nil {
		return u.fail(fmt.Errorf("locate executable: %w", err))
	}
	if ephemeral {
		u.setStatus(func(st *UpdateStatus) {
			st.Enabled = true
			st.State = "disabled"
			st.LastError = ""
			st.BusyReason = "ephemeral_binary"
		})
		return u.Status(), nil
	}
	if isMacAppBundleExecutable(bin) {
		u.setStatus(func(st *UpdateStatus) {
			st.Enabled = false
			st.State = "disabled"
			st.LastError = ""
			st.BusyReason = "macos_app_bundle"
		})
		return u.Status(), nil
	}
	if !u.runMu.TryLock() {
		return u.Status(), nil
	}
	defer u.runMu.Unlock()
	if u.IsReady() {
		return u.Status(), nil
	}

	u.setStatus(func(st *UpdateStatus) {
		st.Enabled = true
		st.State = "checking"
		st.LastCheckedAt = time.Now().UTC().Format(time.RFC3339)
		st.LastError = ""
		st.BusyReason = ""
	})

	localHash, err := sha256File(bin)
	if err != nil {
		return u.fail(fmt.Errorf("hash current executable: %w", err))
	}
	u.setStatus(func(st *UpdateStatus) { st.CurrentSHA256 = localHash })

	endpoint := u.endpoint()
	meta, notFound, err := u.fetchMetadata(ctx, endpoint)
	if notFound {
		u.clearStaged()
		u.setStatus(func(st *UpdateStatus) {
			st.State = "up_to_date"
			st.RemoteSHA256 = ""
			st.RemoteVersion = ""
			st.RemoteCommit = ""
			st.LastError = ""
		})
		return u.Status(), nil
	}
	if err != nil {
		return u.fail(err)
	}
	u.setStatus(func(st *UpdateStatus) {
		st.RemoteSHA256 = meta.SHA256
		st.RemoteVersion = meta.Version
		st.RemoteCommit = meta.Commit
	})
	if strings.EqualFold(localHash, meta.SHA256) {
		u.clearStaged()
		u.setStatus(func(st *UpdateStatus) {
			st.State = "up_to_date"
			st.LastError = ""
		})
		return u.Status(), nil
	}

	staged, err := u.ensureStaged(ctx, endpoint, bin, meta.SHA256)
	if err != nil {
		return u.fail(err)
	}

	if reason := u.busyReasonFn(); reason != "" {
		u.setStatus(func(st *UpdateStatus) {
			st.State = "waiting_idle"
			st.BusyReason = reason
			st.LastError = ""
		})
		log.Printf("companion update %s staged; waiting for %s", shortSHA(meta.SHA256), reason)
		return u.Status(), nil
	}
	if ctx.Err() != nil {
		return u.Status(), ctx.Err()
	}

	currentHash, err := sha256File(bin)
	if err != nil {
		return u.fail(fmt.Errorf("re-check executable before swap: %w", err))
	}
	if !strings.EqualFold(currentHash, localHash) {
		u.clearStaged()
		return u.fail(errors.New("executable changed externally during update"))
	}

	if err := replaceExecutable(staged, bin); err != nil {
		return u.fail(fmt.Errorf("replace executable: %w", err))
	}
	u.mu.Lock()
	u.stagedPath = ""
	u.stagedSHA256 = ""
	u.failedSHA256 = ""
	u.installedPath = bin
	u.status.State = "ready"
	u.status.BusyReason = ""
	u.status.LastError = ""
	u.mu.Unlock()

	u.ready.Store(true)
	log.Printf("companion update installed (%s -> %s); restarting", shortSHA(localHash), shortSHA(meta.SHA256))
	u.readyOnce.Do(func() { close(u.readyCh) })
	return u.Status(), nil
}

func (u *SelfUpdater) endpoint() string {
	cfg := u.svc.Config()
	base := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	path := "/runners/webuddy-companion"
	if cfg.HasAPIToken() {
		// Authenticated /api/collab/* path passes through SSO-fronting reverse proxies
		// (e.g. nginx auth_request gateways that redirect non-/api/ paths to SSO login).
		path = "/api/collab/companion/binary"
	}
	return fmt.Sprintf("%s%s?os=%s&arch=%s", base, path, u.targetOS, u.targetArch)
}

func (u *SelfUpdater) newRequest(ctx context.Context, method, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if tok := strings.TrimSpace(u.svc.Config().APIToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return req, nil
}

func (u *SelfUpdater) fetchMetadata(ctx context.Context, endpoint string) (companionBinaryMetadata, bool, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := u.newRequest(reqCtx, http.MethodGet, endpoint+"&metadata=1")
	if err != nil {
		return companionBinaryMetadata{}, false, err
	}
	resp, err := u.httpClient.Do(req)
	if err != nil {
		return companionBinaryMetadata{}, false, fmt.Errorf("check companion update: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return companionBinaryMetadata{}, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return companionBinaryMetadata{}, false, fmt.Errorf("companion update metadata: HTTP %d", resp.StatusCode)
	}
	var meta companionBinaryMetadata
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta); err != nil {
		return companionBinaryMetadata{}, false, fmt.Errorf("decode companion update metadata: %w", err)
	}
	meta.SHA256 = strings.ToLower(strings.TrimSpace(meta.SHA256))
	if len(meta.SHA256) != 64 {
		return companionBinaryMetadata{}, false, errors.New("invalid companion update checksum")
	}
	if _, err := hex.DecodeString(meta.SHA256); err != nil {
		return companionBinaryMetadata{}, false, fmt.Errorf("invalid companion update checksum: %w", err)
	}
	return meta, false, nil
}

func (u *SelfUpdater) ensureStaged(ctx context.Context, endpoint, bin, expectedSHA string) (string, error) {
	u.mu.Lock()
	prevPath := u.stagedPath
	prevSHA := u.stagedSHA256
	failedSHA := u.failedSHA256
	u.mu.Unlock()

	if prevPath != "" && strings.EqualFold(prevSHA, expectedSHA) {
		if h, err := sha256File(prevPath); err == nil && strings.EqualFold(h, expectedSHA) {
			return prevPath, nil
		}
		u.clearStaged()
	} else if prevPath != "" {
		u.clearStaged()
	}
	if strings.EqualFold(failedSHA, expectedSHA) {
		return "", fmt.Errorf("skipping previously failed update %s until server publishes a new build", shortSHA(expectedSHA))
	}

	u.setStatus(func(st *UpdateStatus) { st.State = "downloading" })
	tmp, err := u.downloadBinary(ctx, endpoint, bin, expectedSHA)
	if err != nil {
		var badArtifact errInvalidArtifact
		if errors.As(err, &badArtifact) {
			u.mu.Lock()
			u.failedSHA256 = expectedSHA
			u.mu.Unlock()
		}
		return "", err
	}
	u.mu.Lock()
	u.stagedPath = tmp
	u.stagedSHA256 = expectedSHA
	u.mu.Unlock()
	return tmp, nil
}

type errInvalidArtifact struct{ err error }

func (e errInvalidArtifact) Error() string { return e.err.Error() }
func (e errInvalidArtifact) Unwrap() error { return e.err }

func (u *SelfUpdater) downloadBinary(ctx context.Context, endpoint, bin, expectedSHA string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := u.newRequest(reqCtx, http.MethodGet, endpoint)
	if err != nil {
		return "", err
	}
	resp, err := u.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download companion update: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download companion update: HTTP %d", resp.StatusCode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(bin), updateTempPrefix+"*")
	if err != nil {
		return "", fmt.Errorf("create staged update file: %w", err)
	}
	tmpPath := tmp.Name()
	keep := false
	defer func() {
		_ = tmp.Close()
		if !keep {
			_ = os.Remove(tmpPath)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxCompanionBinarySize+1))
	if err != nil {
		return "", fmt.Errorf("stream companion update: %w", err)
	}
	if n == 0 || n > maxCompanionBinarySize {
		return "", errInvalidArtifact{errors.New("companion update binary is empty or exceeds size limit")}
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, expectedSHA) {
		return "", fmt.Errorf("companion update checksum mismatch: expected %s got %s", shortSHA(expectedSHA), shortSHA(gotSHA))
	}
	if err := tmp.Chmod(0o755); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := validateExecutableForOS(tmpPath, u.targetOS); err != nil {
		return "", errInvalidArtifact{err}
	}
	keep = true
	return tmpPath, nil
}

func validateExecutableForOS(path, targetOS string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr [4]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return fmt.Errorf("downloaded binary truncated: %w", err)
	}
	switch targetOS {
	case "darwin":
		magic := binary.LittleEndian.Uint32(hdr[:])
		switch magic {
		case 0xfeedface, 0xcefaedfe, 0xfeedfacf, 0xcffaedfe, 0xcafebabe, 0xbebafeca:
			return nil
		default:
			return fmt.Errorf("expected Mach-O executable for darwin, got header %x", hdr)
		}
	case "linux":
		if hdr == [4]byte{0x7f, 'E', 'L', 'F'} {
			return nil
		}
		return fmt.Errorf("expected ELF executable for linux, got header %x", hdr)
	case "windows":
		if hdr[0] == 'M' && hdr[1] == 'Z' {
			return nil
		}
		return fmt.Errorf("expected PE executable for windows, got header %x", hdr)
	default:
		return fmt.Errorf("unsupported target OS %q", targetOS)
	}
}

func currentCompanionExecutable() (string, bool, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", false, err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, isEphemeralExecutable(exe), nil
}

func isEphemeralExecutable(path string) bool {
	clean := filepath.Clean(path)
	base := filepath.Base(clean)
	if strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") {
		return true
	}
	if strings.Contains(clean, string(filepath.Separator)+"go-build") {
		return true
	}
	rawTmp := filepath.Clean(os.TempDir())
	candidates := []string{rawTmp, "/tmp", "/private/tmp"}
	if resolved, err := filepath.EvalSymlinks(rawTmp); err == nil {
		candidates = append(candidates, filepath.Clean(resolved))
	}
	for _, tmp := range candidates {
		if tmp != "" && tmp != "." && strings.HasPrefix(clean, tmp+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// isMacAppBundleExecutable reports whether path resides inside a macOS .app
// bundle (e.g. /Applications/Webuddy Companion.app/Contents/MacOS/...).
// Modifying or adding files (such as .prev or staged downloads) inside a signed
// .app bundle invalidates its _CodeSignature seal and causes macOS Gatekeeper
// to report the app as damaged.
func isMacAppBundleExecutable(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
	return strings.Contains(norm, ".app/contents/")
}

func cleanupStaleUpdateFiles(binary string) {
	dir := filepath.Dir(binary)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), updateTempPrefix) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	_ = os.Remove(binary + ".old")
}

func (u *SelfUpdater) clearStaged() {
	u.mu.Lock()
	p := u.stagedPath
	u.stagedPath = ""
	u.stagedSHA256 = ""
	u.mu.Unlock()
	if p != "" {
		_ = os.Remove(p)
	}
}

func (u *SelfUpdater) cleanupStagedIfNotReady() {
	if !u.IsReady() {
		u.clearStaged()
	}
}

func (u *SelfUpdater) setStatus(fn func(*UpdateStatus)) {
	u.mu.Lock()
	fn(&u.status)
	u.mu.Unlock()
}

func (u *SelfUpdater) fail(err error) (UpdateStatus, error) {
	u.setStatus(func(st *UpdateStatus) {
		st.State = "error"
		st.LastError = err.Error()
	})
	log.Printf("companion self-update: %v", err)
	return u.Status(), err
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
