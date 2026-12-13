package builtinagent

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fakeRouter(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("WEBUDDY_LLM_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "test")
	srv := httptest.NewServer(handler)
	old := openRouterBaseURL
	openRouterBaseURL = srv.URL
	t.Cleanup(func() { srv.Close(); openRouterBaseURL = old })
}

func TestCatalogNegativeCache(t *testing.T) {
	var hits atomic.Int32
	fakeRouter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		hits.Add(1)
		w.WriteHeader(500)
	})
	c := NewOpenRouterCatalog()
	start := time.Now()
	for range 10 {
		models := c.TopFreeModels(t.Context(), 3)
		if len(models) != 1 || models[0].ID != "openrouter/free" {
			t.Fatal(models)
		}
	}
	if elapsed := time.Since(start); elapsed >= 4*time.Second || hits.Load() != 1 {
		t.Fatalf("%d hits in %v", hits.Load(), elapsed)
	}
}

func TestCompleteCustomTierDoesNotStarveOpenRouter(t *testing.T) {
	fakeRouter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})
	var hits atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(30 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer slow.Close()
	m := NewManager("")
	if err := m.SaveCustomConfig(CustomConfig{BaseURL: slow.URL, APIKey: "test", Model: "slow"}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res := m.Complete(t.Context(), CompletionRequest{Timeout: 6 * time.Second})
	if elapsed := time.Since(start); elapsed >= 6*time.Second || res.Provider != "openrouter_free" || hits.Load() != 1 {
		t.Fatalf("custom hits=%d in %v: %+v", hits.Load(), elapsed, res)
	}
}

func TestNoResponsesFallbackOn401(t *testing.T) {
	var responses, chat atomic.Int32
	fakeRouter(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/responses":
			responses.Add(1)
		case "/chat/completions":
			chat.Add(1)
		}
		w.WriteHeader(401)
	})
	_, err := callOpenAICompatible(t.Context(), openRouterBaseURL, "test", "custom", CompletionRequest{}, nil)
	if completionErrorCode(err) != "auth" || responses.Load() != 0 || chat.Load() != 1 {
		t.Fatalf("chat=%d responses=%d err=%v", chat.Load(), responses.Load(), err)
	}
}

func TestRateLimitedModelCooledDown(t *testing.T) {
	var hits atomic.Int32
	fakeRouter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"A:free"}]}`)
			return
		}
		var req struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.Model == "A:free" {
			hits.Add(1)
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})
	m := NewManager("")
	for range 2 {
		res := m.Complete(t.Context(), CompletionRequest{Timeout: 6 * time.Second})
		if res.Model != "openrouter/free" || hits.Load() != 1 {
			t.Fatalf("A hits=%d: %+v", hits.Load(), res)
		}
	}
	if time.Until(m.cooldown["A:free"]) < 110*time.Second {
		t.Fatal("Retry-After ignored")
	}
}

func TestParseSSEChatCompletions(t *testing.T) {
	got, err := parseSSE(strings.NewReader(`data: {"choices":[{"delta":{"content":"a"}}]}
data: {"choices":[{"delta":{"content":"b"}}]}
data: [DONE]
`))
	if err != nil || got != "ab" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestParseSSELineLimits(t *testing.T) {
	text := strings.Repeat("x", 80<<10)
	got, err := parseSSE(strings.NewReader(`data: {"delta":"` + text + `"}`))
	if err != nil || got != text {
		t.Fatalf("length=%d err=%v", len(got), err)
	}
	if _, err := parseSSE(strings.NewReader("data: " + strings.Repeat("x", 1<<20))); err == nil {
		t.Fatal("missing scanner error")
	}
}
