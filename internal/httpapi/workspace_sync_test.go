package httpapi

import (
	"agentflow/internal/domain"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestWorkspaceSessionSyncRoundTripRedactionAndTeamKeyWork(t *testing.T) {
	h := newThreeUserHarness(t, [3]string{"周悦", "林溪", "苏宁"}, "零售运营", "渠道分析")

	// 1. Tech A pushes a workspace/session checkpoint from Mac with a secret inside a turn.
	_, rawSync := h.call(h.cookieA, "POST", "/api/collab/workspace-sessions/sync", map[string]any{
		"projectId":     h.proj.ID,
		"repoName":      "export-sample",
		"repoUrl":       "https://github.com/team/export-sample.git",
		"deviceId":      "dev-mac-a",
		"deviceName":    "林溪的 MacBook Pro",
		"deviceOs":      "darwin",
		"worktreeId":    "wt-1",
		"branch":        "feat/collab-topics",
		"headSha":       "31c60a2960b96a59893288dde98ab0a57ed8fedf",
		"dirty":         true,
		"dirtySummary":  "2 个未提交改动",
		"modifiedFiles": []string{"internal/httpapi/workspace_sync.go", "chatbot/src/App.jsx"},
		"toolId":        "codex",
		"title":         "三人协作与飞书同步联调",
		"summary":       "已完成后端接口，下一步在 Windows 验证",
		"keyWork":       true,
		"recentTurns": []map[string]any{
			{"role": "user", "text": "用 token sk-1234567890abcdef 测试一下导出"},
		},
	}, http.StatusOK)

	var syncBody struct {
		OK    bool                          `json:"ok"`
		Items []domain.WorkspaceSessionSync `json:"items"`
	}
	if err := json.Unmarshal(rawSync, &syncBody); err != nil || len(syncBody.Items) != 1 {
		t.Fatalf("unexpected sync response: %s", string(rawSync))
	}
	item := syncBody.Items[0]
	if item.ID == "" || item.DeviceOS != "darwin" || !item.KeyWork {
		t.Fatalf("unexpected saved item: %+v", item)
	}
	if len(item.RecentTurns) != 1 || strings.Contains(item.RecentTurns[0].Text, "sk-1234567890abcdef") || !strings.Contains(item.RecentTurns[0].Text, "[REDACTED_TOKEN]") {
		t.Fatalf("secret was not redacted: %+v", item.RecentTurns)
	}

	// 2. Tech A lists own synced sessions (from another device, e.g. Windows).
	_, rawListA := h.call(h.cookieA, "GET", "/api/collab/workspace-sessions?scope=mine", nil, http.StatusOK)
	if !strings.Contains(string(rawListA), item.ID) {
		t.Fatalf("owner list missing synced item: %s", string(rawListA))
	}

	// 3. Ops B cannot see A's private "mine" list, but CAN see A's keyWork item in scope=team.
	_, rawListBMine := h.call(h.cookieB, "GET", "/api/collab/workspace-sessions?scope=mine", nil, http.StatusOK)
	if strings.Contains(string(rawListBMine), item.ID) {
		t.Fatalf("other user mine list must be isolated: %s", string(rawListBMine))
	}
	_, rawListBTeam := h.call(h.cookieB, "GET", "/api/collab/workspace-sessions?scope=team&projectId="+h.proj.ID, nil, http.StatusOK)
	if !strings.Contains(string(rawListBTeam), item.ID) {
		t.Fatalf("team keyWork list should include shared milestone: %s", string(rawListBTeam))
	}

	// 4. Outsider cannot view team keyWork item.
	h.call(h.cookieOut, "GET", "/api/collab/workspace-sessions/"+item.ID, nil, http.StatusForbidden)

	// 5. Ops B cannot delete A's synced checkpoint.
	h.call(h.cookieB, "DELETE", "/api/collab/workspace-sessions/"+item.ID, nil, http.StatusNotFound)
}
