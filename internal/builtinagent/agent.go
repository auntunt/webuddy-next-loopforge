package builtinagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentflow/internal/envprobe"
)

type CustomConfig struct {
	BaseURL string `json:"baseUrl"`
	APIKey  string `json:"apiKey,omitempty"`
	Model   string `json:"model"`
}

type PublicStatus struct {
	Ready         bool            `json:"ready"`
	Mode          string          `json:"mode"` // "custom" | "openrouter_free" | "local_gateway" | "unconfigured"
	ModeLabel     string          `json:"modeLabel"`
	ActiveModel   string          `json:"activeModel,omitempty"`
	FreeModels    []FreeModelInfo `json:"freeModels,omitempty"`
	HasOpenRouter bool            `json:"hasOpenRouter"`
	Custom        CustomConfig    `json:"custom"`
	CustomHasKey  bool            `json:"customHasKey"`
}

type CompletionRequest struct {
	SystemPrompt string
	UserPrompt   string
	MaxTokens    int
	Temperature  float64
	Timeout      time.Duration
}

type CompletionResult struct {
	Text        string   `json:"text"`
	Model       string   `json:"model"`
	Provider    string   `json:"provider"` // "custom" | "openrouter_free" | "local_gateway" | "codex_cli"
	LatencyMs   int64    `json:"latencyMs"`
	TriedModels []string `json:"triedModels,omitempty"`
	ErrorCode   string   `json:"errorCode,omitempty"`
	Error       string   `json:"error,omitempty"`
}

type Manager struct {
	catalog    *OpenRouterCatalog
	configPath string
	mu         sync.RWMutex
	custom     CustomConfig
	cooldown   map[string]time.Time
}

var (
	defaultOnce sync.Once
	defaultMgr  *Manager
)

func Default() *Manager {
	defaultOnce.Do(func() {
		home, _ := os.UserHomeDir()
		cfgPath := ""
		if home != "" {
			cfgPath = filepath.Join(home, ".webuddy-builtin-llm.json")
		}
		defaultMgr = NewManager(cfgPath)
	})
	return defaultMgr
}

func NewManager(configPath string) *Manager {
	m := &Manager{
		catalog:    NewOpenRouterCatalog(),
		cooldown:   make(map[string]time.Time),
		configPath: configPath,
	}
	m.loadCustomFromDisk()
	return m
}

func (m *Manager) loadCustomFromDisk() {
	if m.configPath == "" {
		return
	}
	raw, err := os.ReadFile(m.configPath)
	if err != nil {
		return
	}
	var cfg CustomConfig
	if json.Unmarshal(raw, &cfg) == nil {
		m.mu.Lock()
		m.custom = CustomConfig{
			BaseURL: strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
			APIKey:  strings.TrimSpace(cfg.APIKey),
			Model:   strings.TrimSpace(cfg.Model),
		}
		m.mu.Unlock()
	}
}

func (m *Manager) SaveCustomConfig(cfg CustomConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	clean := CustomConfig{
		BaseURL: strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		APIKey:  strings.TrimSpace(cfg.APIKey),
		Model:   strings.TrimSpace(cfg.Model),
	}
	// Preserve existing key if user left apiKey blank while keeping same baseUrl
	if clean.APIKey == "" && clean.BaseURL != "" && clean.BaseURL == m.custom.BaseURL {
		clean.APIKey = m.custom.APIKey
	}
	// If baseUrl is cleared, clear everything (revert to default OpenRouter free mode)
	if clean.BaseURL == "" {
		clean = CustomConfig{}
	}

	if m.configPath != "" {
		raw, err := json.MarshalIndent(clean, "", "  ")
		if err != nil {
			return err
		}
		tmp := m.configPath + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, m.configPath); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	m.custom = clean
	return nil
}

func (m *Manager) effectiveCustomConfig() (CustomConfig, string) {
	m.mu.RLock()
	custom := m.custom
	m.mu.RUnlock()
	if custom.BaseURL != "" && custom.APIKey != "" {
		return custom, "ui"
	}
	envURL := strings.TrimRight(strings.TrimSpace(os.Getenv("WEBUDDY_LLM_BASE_URL")), "/")
	envKey := strings.TrimSpace(os.Getenv("WEBUDDY_LLM_API_KEY"))
	if envURL != "" && envKey != "" {
		return CustomConfig{
			BaseURL: envURL,
			APIKey:  envKey,
			Model:   strings.TrimSpace(os.Getenv("WEBUDDY_LLM_MODEL")),
		}, "env"
	}
	return CustomConfig{}, ""
}

func (m *Manager) Status(ctx context.Context) PublicStatus {
	m.mu.RLock()
	custom := m.custom
	m.mu.RUnlock()

	orKey := strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY"))
	freeModels := m.catalog.TopFreeModels(ctx, 5)
	st := PublicStatus{
		FreeModels:    freeModels,
		HasOpenRouter: orKey != "",
		Custom: CustomConfig{
			BaseURL: custom.BaseURL,
			Model:   custom.Model,
		},
		CustomHasKey: custom.APIKey != "",
	}

	if eff, src := m.effectiveCustomConfig(); eff.BaseURL != "" && eff.APIKey != "" {
		st.Ready = true
		st.Mode = "custom"
		if src == "env" {
			st.ModeLabel = "已接入自定义模型（环境变量）"
		} else {
			st.ModeLabel = "已接入自定义模型"
		}
		st.ActiveModel = eff.Model
		return st
	}
	if orKey != "" {
		st.Ready = true
		st.Mode = "openrouter_free"
		st.ModeLabel = "OpenRouter 最新大参数免费模型（自动防限流切换）"
		if len(freeModels) > 0 {
			st.ActiveModel = freeModels[0].ID
		}
		return st
	}
	if local := loadLocalCodexGateway(); local.BaseURL != "" && local.APIKey != "" {
		st.Ready = true
		st.Mode = "local_gateway"
		st.ModeLabel = "本机已配置网关兜底"
		st.ActiveModel = local.Model
		return st
	}
	if envprobe.LookupBinary("codex") != "" {
		st.Ready = true
		st.Mode = "codex_cli"
		st.ModeLabel = "本机 Codex CLI 兜底"
		st.ActiveModel = "codex-cli"
		return st
	}
	st.Ready = false
	st.Mode = "unconfigured"
	st.ModeLabel = "未配置模型"
	return st
}

// Complete runs an LLM completion following the 3-tier priority:
//  1. User/Server Custom Model (UI config or WEBUDDY_LLM_* env)
//  2. OpenRouter Free Large-Parameter Pool (OPENROUTER_API_KEY, auto-failover up to 3 models)
//  3. Local ~/.codex/config.toml gateway or OPENAI_API_KEY or codex exec CLI
func (m *Manager) Complete(ctx context.Context, req CompletionRequest) CompletionResult {
	start := time.Now()
	if req.MaxTokens <= 0 {
		req.MaxTokens = 400
	}
	if req.Temperature <= 0 {
		req.Temperature = 0.2
	}

	totalTimeout := req.Timeout
	if totalTimeout <= 0 {
		totalTimeout = 28 * time.Second
	}
	perModelTimeout := 12 * time.Second
	if totalTimeout > 30*time.Second {
		perModelTimeout = totalTimeout - 8*time.Second
	}
	tctx, cancel := context.WithTimeout(ctx, totalTimeout)
	defer cancel()

	var tried []string
	var lastErr error

	deadline, _ := tctx.Deadline()
	attemptContext := func() (context.Context, context.CancelFunc) {
		remaining := time.Until(deadline)
		// Once a previous attempt has used its share, let fallback use the reserve.
		if remaining > 2*time.Second {
			remaining -= 2 * time.Second
		}
		return context.WithTimeout(tctx, min(perModelTimeout, remaining))
	}
	attempt := func(provider, model string, call func(context.Context) (string, error)) (CompletionResult, bool) {
		if tctx.Err() != nil {
			return CompletionResult{}, false
		}
		tried = append(tried, model)
		actx, stop := attemptContext()
		defer stop()
		txt, err := call(actx)
		if actx.Err() != nil {
			err = actx.Err()
		}
		if err == nil && strings.TrimSpace(txt) == "" {
			err = errEmptyCompletion
		}
		if err != nil {
			lastErr = err
			return CompletionResult{}, false
		}
		return CompletionResult{Text: strings.TrimSpace(txt), Model: model, Provider: provider, LatencyMs: time.Since(start).Milliseconds(), TriedModels: tried}, true
	}
	compatible := func(provider string, cfg CustomConfig) (CompletionResult, bool) {
		return attempt(provider, cfg.Model, func(ctx context.Context) (string, error) {
			return callOpenAICompatible(ctx, cfg.BaseURL, cfg.APIKey, cfg.Model, req, nil)
		})
	}
	if custom, _ := m.effectiveCustomConfig(); custom.BaseURL != "" && custom.APIKey != "" {
		if custom.Model == "" {
			custom.Model = "gpt-4o-mini"
		}
		if res, ok := compatible("custom", custom); ok {
			return res
		}
	}

	if orKey := strings.TrimSpace(os.Getenv("OPENROUTER_API_KEY")); orKey != "" && tctx.Err() == nil {
		// Bound the wait for a cold catalog even when only the reserve remains.
		catalogCtx, stop := context.WithTimeout(tctx, max(0, time.Until(deadline)-2*time.Second))
		candidates := m.catalog.TopFreeModels(catalogCtx, 3)
		stop()
		tryList := make([]string, 0, 3)
		m.mu.RLock()
		for _, c := range candidates {
			if len(tryList) < 2 && c.ID != "openrouter/free" && !time.Now().Before(m.cooldown[c.ID]) {
				tryList = append(tryList, c.ID)
			}
		}
		m.mu.RUnlock()
		tryList = append(tryList, "openrouter/free")
		headers := map[string]string{"HTTP-Referer": "https://webuddy.bbstack.date", "X-Title": "Webuddy Built-in Agent"}
		for _, id := range tryList {
			if tctx.Err() != nil {
				break
			}
			res, ok := attempt("openrouter_free", id, func(ctx context.Context) (string, error) {
				return callChatCompletions(ctx, openRouterBaseURL, orKey, id, req, headers)
			})
			if ok {
				return res
			}
			var status *httpStatusError
			if errors.As(lastErr, &status) && (status.Status == 429 || status.Status == 503) {
				until := time.Now().Add(max(status.RetryAfter, time.Minute))
				m.mu.Lock()
				if until.After(m.cooldown[id]) {
					m.cooldown[id] = until
				}
				m.mu.Unlock()
			}
		}
	}
	if local := loadLocalCodexGateway(); local.BaseURL != "" && local.APIKey != "" {
		if res, ok := compatible("local_gateway", local); ok {
			return res
		}
	}
	if tctx.Err() == nil && envprobe.LookupBinary("codex") != "" {
		if res, ok := attempt("codex_cli", "codex-cli", func(ctx context.Context) (string, error) {
			return callCodexExecFallback(ctx, req.SystemPrompt+"\n\n"+req.UserPrompt)
		}); ok {
			return res
		}
	}
	if tctx.Err() != nil {
		lastErr = tctx.Err()
	}
	errMsg := "AI 暂不可用"
	if lastErr != nil {
		errMsg = lastErr.Error()
		if len(errMsg) > 160 {
			errMsg = errMsg[:160] + "..."
		}
	}
	return CompletionResult{
		LatencyMs:   time.Since(start).Milliseconds(),
		TriedModels: tried,
		Error:       errMsg,
		ErrorCode:   completionErrorCode(lastErr),
	}
}

func loadLocalCodexGateway() CustomConfig {
	home, _ := os.UserHomeDir()
	if home != "" {
		if raw, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml")); err == nil {
			var defaultModel, activeProvider, section string
			providers := make(map[string]CustomConfig)
			for _, rawLine := range strings.Split(string(raw), "\n") {
				line := strings.TrimSpace(rawLine)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
					section = strings.TrimSpace(line[1 : len(line)-1])
					continue
				}
				eq := strings.IndexByte(line, '=')
				if eq < 0 {
					continue
				}
				key := strings.TrimSpace(line[:eq])
				val := strings.TrimSpace(line[eq+1:])
				if idx := strings.IndexByte(val, '#'); idx >= 0 && !strings.Contains(val[:idx], "://") {
					val = strings.TrimSpace(val[:idx])
				}
				val = strings.Trim(val, `"'`)
				if section == "" {
					if key == "model" && val != "" {
						defaultModel = val
					} else if key == "model_provider" && val != "" {
						activeProvider = val
					}
				} else if strings.HasPrefix(section, "model_providers.") {
					pname := strings.Trim(strings.TrimPrefix(section, "model_providers."), `"' `)
					if strings.Contains(pname, ".") || pname == "" {
						continue
					}
					p := providers[pname]
					if key == "base_url" && val != "" {
						p.BaseURL = strings.TrimRight(val, "/")
					} else if key == "experimental_bearer_token" && val != "" {
						p.APIKey = val
					}
					providers[pname] = p
				}
			}
			pick := func(p CustomConfig) CustomConfig {
				p.Model = defaultModel
				if p.Model == "" {
					p.Model = "gpt-6-luna"
				}
				return p
			}
			if activeProvider != "" {
				if p, ok := providers[activeProvider]; ok && p.BaseURL != "" && p.APIKey != "" {
					return pick(p)
				}
			} else {
				for _, p := range providers {
					if p.BaseURL != "" && p.APIKey != "" {
						return pick(p)
					}
				}
			}
		}
	}
	if key := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")); key != "" {
		base := strings.TrimRight(strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")), "/")
		if base == "" {
			base = "https://api.openai.com/v1"
		}
		model := strings.TrimSpace(os.Getenv("OPENAI_MODEL"))
		if model == "" {
			model = "gpt-4o-mini"
		}
		return CustomConfig{BaseURL: base, APIKey: key, Model: model}
	}
	return CustomConfig{}
}

var errEmptyCompletion = errors.New("模型返回空内容")

type httpStatusError struct {
	Status     int
	RetryAfter time.Duration
	Body       string
}

func (e *httpStatusError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body) }

func retryAfter(value string) time.Duration {
	if n, err := strconv.ParseUint(value, 10, 33); err == nil {
		return time.Duration(n) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}

func completionErrorCode(err error) string {
	var status *httpStatusError
	switch {
	case err == nil:
		return "not_configured"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, errEmptyCompletion):
		return "empty"
	case errors.As(err, &status):
		switch status.Status {
		case 429:
			return "rate_limited"
		case 401, 403:
			return "auth"
		}
	}
	return "upstream"
}

func callOpenAICompatible(ctx context.Context, baseURL, token, model string, req CompletionRequest, extraHeaders map[string]string) (string, error) {
	// Try standard /chat/completions first, then /responses (for Codex gateways)
	txt, err := callChatCompletions(ctx, baseURL, token, model, req, extraHeaders)
	var status *httpStatusError
	if !errors.As(err, &status) {
		return txt, err
	}
	body := strings.ToLower(status.Body)
	if status.Status != 404 && status.Status != 405 && !(status.Status == 400 && (strings.Contains(body, "unsupported") || strings.Contains(body, "unknown"))) {
		return "", err
	}
	respBody := map[string]any{
		"model":             model,
		"instructions":      req.SystemPrompt,
		"max_output_tokens": req.MaxTokens,
		"input": []map[string]any{
			{"role": "user", "content": req.UserPrompt},
		},
		"stream": false,
	}
	return postJSON(ctx, strings.TrimRight(baseURL, "/")+"/responses", token, respBody, extraHeaders)
}

func callChatCompletions(ctx context.Context, baseURL, token, model string, req CompletionRequest, extraHeaders map[string]string) (string, error) {
	chatBody := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": req.SystemPrompt},
			{"role": "user", "content": req.UserPrompt},
		},
		"temperature": req.Temperature,
		"max_tokens":  req.MaxTokens,
	}
	if strings.Contains(strings.ToLower(baseURL), "openrouter.ai") {
		chatBody["reasoning"] = map[string]any{"effort": "none"}
	}
	return postJSON(ctx, strings.TrimRight(baseURL, "/")+"/chat/completions", token, chatBody, extraHeaders)
}

func postJSON(ctx context.Context, endpoint, token string, body any, extraHeaders map[string]string) (string, error) {
	rawReq, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+token)
	for k, v := range extraHeaders {
		httpReq.Header.Set(k, v)
	}
	client := &http.Client{}
	resp, err := client.Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
		return "", &httpStatusError{Status: resp.StatusCode, RetryAfter: retryAfter(resp.Header.Get("Retry-After")), Body: strings.TrimSpace(string(b))}
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		return parseSSE(resp.Body)
	}
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return "", err
	}
	return extractText(payload), nil
}

func parseSSE(r io.Reader) (string, error) {
	var sb strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		if data == "" {
			continue
		}
		var ev struct {
			Delta   string `json:"delta"`
			Choices []struct{ Delta struct{ Content string } }
		}
		if json.Unmarshal([]byte(data), &ev) == nil {
			if ev.Delta != "" {
				sb.WriteString(ev.Delta)
			} else if len(ev.Choices) > 0 {
				sb.WriteString(ev.Choices[0].Delta.Content)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return strings.TrimSpace(sb.String()), nil
}

func extractText(payload []byte) string {
	var parsed struct {
		OutputText string `json:"output_text"`
		Output     []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return ""
	}
	if s := strings.TrimSpace(parsed.OutputText); s != "" {
		return s
	}
	for _, out := range parsed.Output {
		for _, c := range out.Content {
			if s := strings.TrimSpace(c.Text); s != "" {
				return s
			}
		}
	}
	if len(parsed.Choices) > 0 {
		if s := strings.TrimSpace(parsed.Choices[0].Message.Content); s != "" {
			return s
		}
	}
	return ""
}

func callCodexExecFallback(ctx context.Context, prompt string) (string, error) {
	bin := envprobe.LookupBinary("codex")
	if bin == "" {
		return "", fmt.Errorf("codex CLI 未安装")
	}
	outFile := filepath.Join(os.TempDir(), fmt.Sprintf("wb-builtin-%d.txt", time.Now().UnixNano()))
	defer os.Remove(outFile)
	cmd := exec.CommandContext(ctx, bin, "exec", "--sandbox", "read-only", "--skip-git-repo-check", "-o", outFile, prompt)
	cmd.Env = envprobe.ExpandedEnv()
	out, err := cmd.CombinedOutput()
	if raw, rerr := os.ReadFile(outFile); rerr == nil && strings.TrimSpace(string(raw)) != "" {
		return strings.TrimSpace(string(raw)), nil
	}
	if err != nil {
		return "", fmt.Errorf("codex exec: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
