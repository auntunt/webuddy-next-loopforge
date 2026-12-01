package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebuddyMCPv2SkillListAndGet(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	f.s.EnsurePstackSOPsAndCodexDefaults()

	callMCP := func(tool string, args map[string]any) map[string]any {
		payload := map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      tool,
				"arguments": args,
			},
		}
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/mcp/v2", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("MCP %s HTTP %d: %s", tool, w.Code, w.Body.String())
		}
		var rpcResp struct {
			Result struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &rpcResp); err != nil {
			t.Fatalf("unmarshal rpc: %v", err)
		}
		if rpcResp.Result.IsError || len(rpcResp.Result.Content) == 0 {
			t.Fatalf("MCP %s returned error: %s", tool, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(rpcResp.Result.Content[0].Text), &out); err != nil {
			t.Fatalf("unmarshal content: %v", err)
		}
		return out
	}

	listed := callMCP("skill_list", map[string]any{})
	skills, _ := listed["skills"].([]any)
	if len(skills) < 5 {
		t.Fatalf("expected >=5 seeded Pstack skills, got %d (%+v)", len(skills), listed)
	}
	first := skills[0].(map[string]any)
	skillID, _ := first["skillId"].(string)
	if skillID == "" {
		t.Fatalf("expected non-empty skillId in %+v", first)
	}

	got := callMCP("skill_get", map[string]any{"skillId": skillID})
	md, _ := got["instructionsMarkdown"].(string)
	if !strings.Contains(md, "# ") {
		t.Fatalf("expected markdown instructions in skill_get, got %q", md)
	}
	stages, _ := got["stages"].([]any)
	if len(stages) < 2 {
		t.Fatalf("expected >=2 stages in skill_get(%s), got %d", skillID, len(stages))
	}
}
