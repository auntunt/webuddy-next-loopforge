package domain

import (
	"fmt"
	"strings"
	"time"
)

type CollabTopic struct {
	ID            string    `json:"id"`
	ProjectID     string    `json:"projectId"`
	RepositoryID  string    `json:"repositoryId"`
	Slug          string    `json:"slug"`
	Title         string    `json:"title"`
	Status        string    `json:"status"`
	DocMarkdown   string    `json:"docMarkdown"`
	BaseBranch    string    `json:"baseBranch"`
	HeadCommitSHA string    `json:"headCommitSha"`
	DocRepoPath   string    `json:"docRepoPath"`
	CreatedBy     string    `json:"createdBy"`
	UpdatedBy     string    `json:"updatedBy"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
	SourceCount   int64     `json:"sourceCount"`
	EntryCount    int64     `json:"entryCount"`
	AuditCount    int64     `json:"auditCount"`
}

type CollabSource struct {
	ID               string    `json:"id"`
	TopicID          string    `json:"topicId"`
	FileName         string    `json:"fileName"`
	MimeType         string    `json:"mimeType"`
	SizeBytes        int64     `json:"sizeBytes"`
	StoragePath      string    `json:"-"`
	RepoRelativePath string    `json:"repoRelativePath"`
	Caption          string    `json:"caption"`
	UploadedBy       string    `json:"uploadedBy"`
	CreatedAt        time.Time `json:"createdAt"`
	DownloadURL      string    `json:"downloadUrl,omitempty"`
}

type CollabAuditItem struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	Checked   bool   `json:"checked"`
	Dismissed bool   `json:"dismissed"`
	HumanNote string `json:"humanNote"`
}

type CollabEntry struct {
	ID                string            `json:"id"`
	TopicID           string            `json:"topicId"`
	Kind              string            `json:"kind"`
	AuthorName        string            `json:"authorName"`
	AuthorKind        string            `json:"authorKind"`
	AgentName         string            `json:"agentName"`
	CommitSHA         string            `json:"commitSha"`
	Summary           string            `json:"summary"`
	BodyMarkdown      string            `json:"bodyMarkdown"`
	SessionTranscript string            `json:"sessionTranscript"`
	Items             []CollabAuditItem `json:"items"`
	DroppedAt         *time.Time        `json:"droppedAt"`
	DroppedBy         string            `json:"droppedBy"`
	CreatedAt         time.Time         `json:"createdAt"`
	UpdatedAt         time.Time         `json:"updatedAt"`
}

type CollabDropBundle struct {
	Topic          CollabTopic       `json:"topic"`
	Entry          *CollabEntry      `json:"entry,omitempty"`
	ActiveItems    []CollabAuditItem `json:"activeItems"`
	Sources        []CollabSource    `json:"sources"`
	PromptMarkdown string            `json:"promptMarkdown"`
}

// BuildCollabDropBundle is shared by the platform and the doc-only companion path.
func BuildCollabDropBundle(topic CollabTopic, entry *CollabEntry, sources []CollabSource) CollabDropBundle {
	b := CollabDropBundle{Topic: topic, Entry: entry, Sources: sources, ActiveItems: []CollabAuditItem{}}
	var p strings.Builder
	fmt.Fprintf(&p, "# 协作议题：%s\n\n## 议题元数据\n议题：%s\n仓库：%s\n基线分支：%s\n验收 Commit SHA：%s\n\n", topic.Title, topic.ID, topic.RepositoryID, topic.BaseBranch, topic.HeadCommitSHA)
	p.WriteString("## 待处理审计项与人工批注\n已划掉项明确排除，不得重新加入本次任务。\n")
	if entry != nil {
		fmt.Fprintf(&p, "卡片：%s\n验收 Commit SHA：%s\n%s\n", entry.ID, entry.CommitSHA, entry.Summary)
		for _, item := range entry.Items {
			if item.Dismissed {
				continue
			}
			b.ActiveItems = append(b.ActiveItems, item)
			fmt.Fprintf(&p, "- %s\n  人工批注：%s\n", item.Text, item.HumanNote)
		}
		if entry.Kind != "ai_audit" {
			fmt.Fprintf(&p, "\n%s\n", entry.BodyMarkdown)
			if entry.Kind == "ai_session" && entry.SessionTranscript != "" {
				fmt.Fprintf(&p, "\n### 完整 AI 会话记录\n%s\n", entry.SessionTranscript)
			}
		}
	}
	p.WriteString("\n## 源头素材仓库路径\n")
	for _, s := range sources {
		fmt.Fprintf(&p, "- %s — %s\n", s.RepoRelativePath, s.Caption)
	}
	fmt.Fprintf(&p, "\n## 文档正文\n%s\n\n## 系统性排查要求\n先阅读文档与源头素材，核对验收 Commit SHA。沿调用链核实问题与影响范围，遵循人工批注，仅处理未划掉项。保留原始附件，不压缩或删减。完成针对性测试，报告修改、验证证据与未解决事项，再发布修复回执。\n", topic.DocMarkdown)
	b.PromptMarkdown = p.String()
	return b
}
