package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
)

// Non-route compatibility helpers kept out of work_items_projections.go so that
// ADE WorkItem projections remain strictly isolated from legacy Rooms/Spaces/AgentToolGateway.

const spaceDeliverablePrompt = "用户在云端网页里看这个会话，看不到服务器上的文件。页面、PPT、图片和文档必须调用 workbench_publish_artifact，把内容本身传进去，不要回复 /tmp、/data、/home 这类路径。可交互页面用 kind=prototype、format=html；幻灯片用 kind=ppt、format=markdown，每页之间用单独一行 --- 分隔；图片用 imageBase64（png、jpeg、gif 或 webp 的 base64 或 data URL）；已经公开的 https 页面用 kind=browser 和 url。发布后只告诉用户标题，侧边栏会打开。"

func withSpaceDeliverable(req assistantRequest, prompt string) string {
	if strings.TrimSpace(req.SpaceID) == "" {
		return prompt
	}
	return prompt + "\n" + spaceDeliverablePrompt
}

func spaceDeliverableSuffix(session *AgentToolSession) string {
	if session == nil || strings.TrimSpace(session.SpaceID) == "" {
		return ""
	}
	return "\n" + spaceDeliverablePrompt
}

const workspaceAttachInternal = "workbench_workspace_attach"

var spaceArtifactFormats = map[string]bool{
	"": true, "markdown": true, "html": true, "json": true, "text": true,
	"png": true, "jpeg": true, "gif": true, "webp": true,
}

func roomTrim(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func newChatID(prefix string) string {
	return prefix + "-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strings.TrimPrefix(newADEID(""), prefix)
}

func decodeArtifactImage(body string) ([]byte, error) {
	s := strings.TrimSpace(body)
	if strings.HasPrefix(s, "data:") {
		if i := strings.Index(s, ","); i >= 0 {
			s = s[i+1:]
		}
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(s)
	}
	if err != nil || len(raw) == 0 {
		return nil, fmt.Errorf("图片内容无法读取")
	}
	return raw, nil
}

func sniffImageFormat(raw []byte) string {
	switch {
	case len(raw) >= 8 && bytes.HasPrefix(raw, []byte{0x89, 'P', 'N', 'G'}):
		return "png"
	case len(raw) >= 3 && raw[0] == 0xff && raw[1] == 0xd8:
		return "jpeg"
	case len(raw) >= 6 && (bytes.HasPrefix(raw, []byte("GIF87a")) || bytes.HasPrefix(raw, []byte("GIF89a"))):
		return "gif"
	case len(raw) >= 12 && string(raw[8:12]) == "WEBP":
		return "webp"
	default:
		return ""
	}
}

func looksLikeLocalPath(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "\n") || len(s) > 500 {
		return false
	}
	return strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~/") || strings.Contains(s, ":\\")
}

func (h *agentToolGateway) publishWorkbenchArtifact(session *AgentToolSession, raw json.RawMessage) (map[string]any, error) {
	if session == nil || session.Mode != AgentToolAssistant || strings.TrimSpace(session.SpaceID) == "" || session.terminalToolsOnly() {
		return mcpToolTextResult("当前会话不能发布产物", true), nil
	}
	var args struct {
		Title       string `json:"title"`
		Kind        string `json:"kind"`
		Format      string `json:"format"`
		Body        string `json:"body"`
		URL         string `json:"url"`
		Summary     string `json:"summary"`
		ImageBase64 string `json:"imageBase64"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return mcpToolTextResult("参数不是 JSON", true), nil
	}
	room, ok := h.repo.Room(session.SpaceID)
	if !ok || room.ProjectID != session.ProjectID {
		return mcpToolTextResult("当前会话不存在，不能发布", true), nil
	}
	title := strings.TrimSpace(args.Title)
	if title == "" {
		return mcpToolTextResult("需要标题", true), nil
	}
	body, format, kind := args.Body, strings.TrimSpace(args.Format), strings.TrimSpace(args.Kind)
	if strings.TrimSpace(args.ImageBase64) != "" {
		img, err := decodeArtifactImage(args.ImageBase64)
		if err != nil {
			return mcpToolTextResult("imageBase64 不是有效的 png、jpeg、gif 或 webp", true), nil
		}
		if len(img) > 700<<10 {
			return mcpToolTextResult("图片不能超过 700 KB，侧边栏才能直接打开", true), nil
		}
		sniffed := sniffImageFormat(img)
		if sniffed == "" {
			return mcpToolTextResult("只接受 png、jpeg、gif 或 webp", true), nil
		}
		body, format = base64.StdEncoding.EncodeToString(img), sniffed
		if kind == "" {
			kind = "file"
		}
	} else if looksLikeLocalPath(body) && strings.TrimSpace(args.URL) == "" {
		return mcpToolTextResult("不要提交本机路径。把 HTML、Markdown 或图片内容本身传进来。", true), nil
	}
	if kind == "" {
		if strings.TrimSpace(args.URL) != "" && strings.TrimSpace(body) == "" {
			kind = "browser"
		} else {
			kind = "doc"
		}
	}
	if format == "" {
		switch kind {
		case "prototype":
			format = "html"
		case "ppt":
			format = "markdown"
		default:
			format = "markdown"
		}
	}
	if !spaceArtifactFormats[format] {
		return mcpToolTextResult("format 只能是 markdown、html、json、text 或图片", true), nil
	}
	author := strings.TrimSpace(session.User.ChineseName)
	if author == "" {
		author = strings.TrimSpace(session.User.LoginName)
	}
	if author == "" {
		author = "Webuddy AI"
	}
	item := domain.SpaceArtifact{
		ID: newChatID("art"), SpaceID: room.ID, Kind: kind, Title: title,
		Summary: roomTrim(strings.TrimSpace(args.Summary), 500), Format: format,
		Body: body, URL: strings.TrimSpace(args.URL), AuthorID: session.UserID,
		AuthorName: author, ByAI: true,
	}
	if err := item.Validate(); err != nil {
		return mcpToolTextResult(err.Error(), true), nil
	}
	saved, err := h.repo.PutSpaceArtifact(item, 0)
	if err != nil {
		return mcpToolTextResult(err.Error(), true), nil
	}
	now := time.Now().UTC()
	_ = h.repo.PutMessage(domain.ChatMessage{
		ID: newChatID("msg"), RoomID: room.ID, UserID: session.UserID, Author: "Webuddy AI",
		Kind: domain.ChatKindArtifact, ArtifactID: saved.ID, ArtifactVersion: saved.Version,
		Body: fmt.Sprintf("发布了「%s」", saved.Title), CreatedAt: now,
	})
	room.UpdatedAt = now
	_ = h.repo.PutRoom(room)
	text := fmt.Sprintf("已发布到当前会话，用户可以在侧边栏打开。\n标题：%s\n类型：%s\n回复里只提标题，不要再给本机路径。", saved.Title, saved.Kind)
	return mcpToolTextResult(text, false), nil
}

func publishArtifactDescriptor(s *AgentToolSession, workspace bool) agentToolDescriptor {
	space := strings.TrimSpace(s.SpaceID) != ""
	props := map[string]any{"title": map[string]any{"type": "string"}}
	var parts []string
	if workspace {
		props["path"] = map[string]any{"type": "string", "description": "工作区里的文本文件，相对工作区根目录"}
		parts = append(parts, "传 path 把工作区里的文本文件（HTML demo、Markdown/文本报告、JSON、CSV 等，单个不超过 1MB）附在本轮回复里：HTML 在产物栏以沙箱方式可交互预览，其他文件可查看和下载。每轮最多 4 个；同名文件以最新内容为准，改完文件后重新发布即可。工作区地址只在工作区存活时能在侧栏「浏览器」页签打开，要让用户留存的文件就用它发布")
	}
	if space {
		props["kind"] = map[string]any{"type": "string", "enum": []string{"doc", "prototype", "api", "diff", "report", "ppt", "browser", "file"}}
		props["format"] = map[string]any{"type": "string", "enum": []string{"markdown", "html", "json", "text", "png", "jpeg", "gif", "webp"}}
		for _, key := range []string{"body", "url", "summary", "imageBase64"} {
			props[key] = map[string]any{"type": "string"}
		}
		parts = append(parts, "不传 path 时把页面、PPT、图片或文档内容发布到当前会话侧边栏，用户看不到服务器磁盘路径：prototype+html 是可交互页面；ppt+markdown 用 --- 分页；图片传 imageBase64；browser 传 https url")
	}
	schema, _ := json.Marshal(map[string]any{"type": "object", "properties": props, "additionalProperties": false})
	return agentToolDescriptor{Name: "workbench_publish_artifact", Description: "把产物交给用户。" + strings.Join(parts, "。") + "。", InputSchema: schema, Kind: "workbench"}
}

func (h *agentToolGateway) publishArtifact(ctx context.Context, session *AgentToolSession, raw json.RawMessage) (map[string]any, error) {
	var args struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(raw, &args)
	if strings.TrimSpace(args.Path) == "" {
		return h.publishWorkbenchArtifact(session, raw)
	}
	if session == nil || session.RuntimeMode != domain.AssistantModeWorkspace || session.workspaceRun() == "" {
		return mcpToolTextResult("path 只能在已打开的工作区里使用；先用 workbench_workspace_open 打开工作区", true), nil
	}
	text, err := h.callMainBotWorkspace(ctx, session, workspaceAttachInternal, map[string]any{"path": args.Path})
	if err != nil {
		return mcpToolTextResult(err.Error(), true), nil
	}
	return mcpToolTextResult(text, false), nil
}
