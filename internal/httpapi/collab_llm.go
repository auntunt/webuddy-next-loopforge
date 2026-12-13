package httpapi

import (
	"agentflow/internal/builtinagent"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type collabOverrideOptions struct {
	maxTokens     int
	temperature   float64
	timeout       time.Duration
	responseLimit int64
}

func (h *collabHandlers) completeCollab(ctx context.Context, system, user string, opts collabOverrideOptions) (text, model, reason string) {
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	apiKey := strings.TrimSpace(os.Getenv("WEBUDDY_ORCHESTRATOR_API_KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	if apiKey != "" {
		text, model, reason = completeCollabOverride(ctx, apiKey, system, user, opts)
		if text != "" {
			return text, model, ""
		}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || ctx.Err() != nil {
		return "", "", "timeout"
	}
	req := builtinagent.CompletionRequest{
		SystemPrompt: system, UserPrompt: user,
		MaxTokens: opts.maxTokens, Temperature: opts.temperature, Timeout: remaining,
	}
	var res builtinagent.CompletionResult
	if h.deps != nil && h.deps.kbBuiltinComplete != nil {
		res = h.deps.kbBuiltinComplete(ctx, req)
	} else {
		res = builtinagent.Default().Complete(ctx, req)
	}
	if ctx.Err() != nil {
		return "", "", "timeout"
	}
	if res.Error == "" && res.ErrorCode == "" && strings.TrimSpace(res.Text) != "" {
		return strings.TrimSpace(res.Text), res.Model, ""
	}
	switch res.ErrorCode {
	case "timeout", "rate_limited", "auth", "upstream", "empty":
		reason = res.ErrorCode
	case "not_configured":
		if reason == "" {
			reason = "not_configured"
		}
	default:
		if res.Error == "timeout" {
			reason = "timeout"
		} else if res.Error == "" {
			reason = "empty"
		} else if reason == "" {
			reason = "upstream"
		}
	}
	return "", "", reason
}

func completeCollabOverride(ctx context.Context, apiKey, system, user string, opts collabOverrideOptions) (string, string, string) {
	baseURL := strings.TrimSpace(os.Getenv("WEBUDDY_ORCHESTRATOR_BASE_URL"))
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("OPENAI_BASE_URL"))
	}
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	model := strings.TrimSpace(os.Getenv("WEBUDDY_ORCHESTRATOR_MODEL"))
	if model == "" {
		model = "gpt-4o-mini"
	}

	reqBody, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"temperature": opts.temperature,
		"max_tokens":  opts.maxTokens,
	})
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return "", "", "upstream"
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return "", "", "upstream"
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401, 403:
		return "", "", "auth"
	case 429:
		return "", "", "rate_limited"
	case 408, 504:
		return "", "", "timeout"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", "upstream"
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, opts.responseLimit))
	if err != nil {
		return "", "", "upstream"
	}
	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", "", "upstream"
	}
	if len(parsed.Choices) == 0 || strings.TrimSpace(parsed.Choices[0].Message.Content) == "" {
		return "", "", "empty"
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nonEmptyStr(parsed.Model, model), ""
}
