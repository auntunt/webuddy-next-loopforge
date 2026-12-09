package companion

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"agentflow/internal/runner"
)

// RunnerStatus reports the lifecycle state of the embedded agentflow-runner bridge.
type RunnerStatus struct {
	Running       bool   `json:"running"`
	ServerURL     string `json:"serverUrl,omitempty"`
	Concurrency   int    `json:"concurrency,omitempty"`
	Version       string `json:"version"`
	LastError     string `json:"lastError,omitempty"`
	StartedAt     string `json:"startedAt,omitempty"`
	TokenConfigured bool `json:"tokenConfigured"`
}

// RunnerBridge supervises an optional in-process agentflow-runner daemon.
type RunnerBridge struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	running   bool
	serverURL string
	settings  RunnerSettings
	startedAt time.Time
	lastError string
}

// NewRunnerBridge creates an idle RunnerBridge.
func NewRunnerBridge() *RunnerBridge {
	return &RunnerBridge{}
}

// Start launches the embedded runner daemon asynchronously.
func (b *RunnerBridge) Start(settings RunnerSettings, serverURL string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running {
		return nil
	}
	if serverURL == "" {
		return errors.New("server URL is required to start embedded runner")
	}
	if settings.BootstrapToken == "" {
		return errors.New("runner bootstrap token is required")
	}
	if settings.Concurrency <= 0 {
		settings.Concurrency = defaultConcurrency
	}
	hostName := settings.Name
	if hostName == "" {
		if h, err := os.Hostname(); err == nil {
			hostName = h + "-companion"
		}
	}
	cfg := runner.Config{
		ServerURL:            serverURL,
		BootstrapToken:       settings.BootstrapToken,
		StatePath:            settings.StatePath,
		Name:                 hostName,
		MaxConcurrency:       settings.Concurrency,
		DefaultWorkspaceRoot: settings.WorkspaceRoot,
		HeartbeatInterval:    30 * time.Second,
		LongPollTimeout:      35 * time.Second,
		DisableAutoUpdate:    true,
	}
	daemon, err := runner.New(cfg)
	if err != nil {
		b.lastError = err.Error()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.running = true
	b.serverURL = serverURL
	b.settings = settings
	b.startedAt = time.Now().UTC()
	b.lastError = ""

	go func() {
		err := daemon.Run(ctx)
		b.mu.Lock()
		b.running = false
		b.cancel = nil
		if err != nil && !errors.Is(err, context.Canceled) {
			b.lastError = fmt.Sprintf("runner exited: %v", err)
		}
		b.mu.Unlock()
	}()
	return nil
}

// Stop stops the embedded runner daemon if active.
func (b *RunnerBridge) Stop() {
	b.mu.Lock()
	cancel := b.cancel
	b.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Status returns the current runner status.
func (b *RunnerBridge) Status(settings RunnerSettings) RunnerStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	started := ""
	if !b.startedAt.IsZero() && b.running {
		started = b.startedAt.Format(time.RFC3339)
	}
	conc := settings.Concurrency
	if b.running && b.settings.Concurrency > 0 {
		conc = b.settings.Concurrency
	}
	return RunnerStatus{
		Running:         b.running,
		ServerURL:       b.serverURL,
		Concurrency:     conc,
		Version:         runner.Version(),
		LastError:       b.lastError,
		StartedAt:       started,
		TokenConfigured: settings.BootstrapToken != "",
	}
}
