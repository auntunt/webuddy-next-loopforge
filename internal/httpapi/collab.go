package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/knowledge"
	"agentflow/internal/webuddykb"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type collabHandlers struct {
	*deps
	knowSvc *knowledge.Service
	codeKB  *webuddykb.Service
}

const collabMaxSource = 15 << 20

func collabError(c *gin.Context, status int, err error) { c.JSON(status, gin.H{"error": err.Error()}) }
func (h *collabHandlers) actor(c *gin.Context) string {
	if u, ok := h.requestUser(c.Request, true); ok {
		if u.ChineseName != "" {
			return u.ChineseName
		}
		return u.LoginName
	}
	return ""
}
func (h *collabHandlers) topic(c *gin.Context) (domain.CollabTopic, bool) {
	t, ok, err := h.repo.GetCollabTopic(c.Param("id"))
	if err != nil {
		collabError(c, 500, err)
		return t, false
	}
	if !ok {
		collabError(c, 404, errors.New("topic not found"))
		return t, false
	}
	if t.ProjectID != "" {
		if c.Request.Method == http.MethodGet {
			ok = h.requireProjectReader(c, t.ProjectID)
		} else {
			ok = h.requireProjectWriter(c, t.ProjectID)
		}
	}
	return t, ok
}
func collabSourcesURL(sources []domain.CollabSource) {
	for i := range sources {
		sources[i].DownloadURL = "/api/collab/topics/" + sources[i].TopicID + "/sources/" + sources[i].ID + "/raw"
	}
}
func (h *collabHandlers) syncState(c *gin.Context) {
	topics, err := h.repo.ListCollabTopics(c.Query("projectId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if u, ok := h.requestUser(c.Request, true); authRequired() && ok && !h.isPlatformAdmin(c.Request) {
		filtered := make([]domain.CollabTopic, 0, len(topics))
		for _, t := range topics {
			if t.ProjectID == "" || h.projectMemberReads(t.ProjectID, u.ID) {
				filtered = append(filtered, t)
			}
		}
		topics = filtered
	}
	var latest time.Time
	var totalSources, totalEntries int64
	for _, t := range topics {
		if t.UpdatedAt.After(latest) {
			latest = t.UpdatedAt
		}
		totalSources += t.SourceCount
		totalEntries += t.EntryCount
	}
	latestStr := ""
	if !latest.IsZero() {
		latestStr = latest.UTC().Format(time.RFC3339Nano)
	}
	rev := fmt.Sprintf("t%d-s%d-e%d-%d", len(topics), totalSources, totalEntries, latest.UTC().UnixNano())
	c.JSON(200, gin.H{
		"revision":        rev,
		"topicCount":      len(topics),
		"sourceCount":     totalSources,
		"entryCount":      totalEntries,
		"latestUpdatedAt": latestStr,
	})
}

func (h *collabHandlers) list(c *gin.Context) {
	topics, err := h.repo.ListCollabTopics(c.Query("projectId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if u, ok := h.requestUser(c.Request, true); authRequired() && ok && !h.isPlatformAdmin(c.Request) {
		filtered := make([]domain.CollabTopic, 0, len(topics))
		for _, t := range topics {
			if t.ProjectID == "" || h.projectMemberReads(t.ProjectID, u.ID) {
				filtered = append(filtered, t)
			}
		}
		topics = filtered
	}
	c.JSON(200, topics)
}
func (h *collabHandlers) detail(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	entries, err := h.repo.ListCollabEntries(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	t.EntryCount = int64(len(entries))
	t.SourceCount = int64(len(sources))
	collabSourcesURL(sources)
	c.JSON(200, gin.H{"topic": t, "sources": sources, "entries": entries})
}

// ListCollabEntries returns oldest first. A decision closes earlier objections.
func collabConsensus(t domain.CollabTopic, entries []domain.CollabEntry) (decision int, open []domain.CollabEntry) {
	decision = -1
	for i, e := range entries {
		switch e.Stance {
		case "decision":
			decision = i
			open = nil
		case "disagree":
			open = append(open, e)
		}
	}
	if t.Status == "resolved" {
		open = nil
	}
	return decision, open
}

type collabTopicInput struct {
	Title             *string `json:"title"`
	Status            *string `json:"status"`
	DocMarkdown       *string `json:"docMarkdown"`
	BaseBranch        *string `json:"baseBranch"`
	HeadCommitSHA     *string `json:"headCommitSha"`
	ProjectID         *string `json:"projectId"`
	RepositoryID      *string `json:"repositoryId"`
	MetricsJSON       *string `json:"metricsJson"`
	ExpectedUpdatedAt *string `json:"expectedUpdatedAt"`
}

func (h *collabHandlers) saveTopic(c *gin.Context) {
	t := domain.CollabTopic{Status: "draft"}
	create := c.Request.Method == http.MethodPost
	if !create {
		var ok bool
		t, ok = h.topic(c)
		if !ok {
			return
		}
	}
	var in collabTopicInput
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	if !create && in.ExpectedUpdatedAt != nil && strings.TrimSpace(*in.ExpectedUpdatedAt) != "" {
		if expected, pErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(*in.ExpectedUpdatedAt)); pErr == nil {
			if t.UpdatedAt.UTC().Truncate(time.Millisecond).After(expected.UTC().Truncate(time.Millisecond)) {
				c.JSON(http.StatusConflict, gin.H{"error": "文档已被其他协作者更新，请刷新后再保存", "current": t})
				return
			}
		}
	}
	for _, p := range []struct {
		dst *string
		src *string
	}{{&t.Title, in.Title}, {&t.Status, in.Status}, {&t.DocMarkdown, in.DocMarkdown}, {&t.BaseBranch, in.BaseBranch}, {&t.HeadCommitSHA, in.HeadCommitSHA}, {&t.ProjectID, in.ProjectID}, {&t.RepositoryID, in.RepositoryID}, {&t.MetricsJSON, in.MetricsJSON}} {
		if p.src != nil {
			*p.dst = *p.src
		}
	}
	t.Title = strings.TrimSpace(t.Title)
	if t.Title == "" || (t.Status != "draft" && t.Status != "active" && t.Status != "resolved") {
		collabError(c, 400, errors.New("title and valid status are required"))
		return
	}
	if !h.requireProjectWriter(c, t.ProjectID) {
		return
	}
	t.UpdatedBy = h.actor(c)
	var err error
	status := 200
	if create {
		t.ID = "ct_" + uuid.NewString()
		t.Slug = t.ID
		t.DocRepoPath = ".webuddy/topics/" + t.Slug + "/doc.md"
		t.CreatedBy = t.UpdatedBy
		t, err = h.repo.CreateCollabTopic(t)
		status = 201
	} else {
		t, err = h.repo.UpdateCollabTopic(t)
	}
	if err != nil {
		collabError(c, 500, err)
		return
	}
	c.JSON(status, t)
}
func (h *collabHandlers) deleteTopic(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	for _, s := range sources {
		if err := os.Remove(s.StoragePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			collabError(c, 500, err)
			return
		}
	}
	if err := h.repo.DeleteCollabTopic(t.ID); err != nil {
		collabError(c, 500, err)
		return
	}
	c.JSON(200, gin.H{"ok": true})
}
func collabSafeFilename(name string) (string, error) {
	// Reject traversal rather than silently accepting a different destination.
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return "", errors.New("invalid fileName: path traversal")
	}
	name = filepath.Base(strings.TrimSpace(name))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || len(name) > 200 {
		return "", errors.New("invalid fileName")
	}
	return name, nil
}
func (h *collabHandlers) upload(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	isMultipart := strings.HasPrefix(strings.ToLower(c.GetHeader("Content-Type")), "multipart/form-data")
	if isMultipart {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, collabMaxMultipartSource+(4<<20))
	} else {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 22<<20)
	}
	var name, contentType, caption, uploader string
	var storagePath, hexHash, sniffMime string
	var sizeBytes int64
	var headSample []byte
	var err error
	root := os.Getenv("WEBUDDY_DATA_DIR")
	if root == "" {
		root = os.Getenv("AGENTFLOW_DATA_DIR")
	}
	if root == "" {
		root = filepath.Join(os.TempDir(), "webuddy-data")
	}
	blobsDir := filepath.Join(root, "collab-blobs")
	if isMultipart {
		if err = c.Request.ParseMultipartForm(4 << 20); err != nil {
			collabError(c, 400, err)
			return
		}
		defer c.Request.MultipartForm.RemoveAll()
		file, header, e := c.Request.FormFile("file")
		if e != nil {
			collabError(c, 400, e)
			return
		}
		defer file.Close()
		_, params, e := mime.ParseMediaType(header.Header.Get("Content-Disposition"))
		if e != nil {
			collabError(c, 400, e)
			return
		}
		name = params["filename"]
		contentType = header.Header.Get("Content-Type")
		caption = c.Request.FormValue("caption")
		uploader = c.Request.FormValue("uploadedBy")
		storagePath, hexHash, sniffMime, sizeBytes, headSample, err = streamToContentAddressedFile(file, blobsDir, collabMaxMultipartSource)
		if err != nil {
			if strings.Contains(err.Error(), "exceeds") {
				collabError(c, 413, err)
			} else {
				collabError(c, 400, err)
			}
			return
		}
	} else {
		var in struct {
			FileName      string `json:"fileName"`
			MimeType      string `json:"mimeType"`
			ContentBase64 string `json:"contentBase64"`
			Caption       string `json:"caption"`
			UploadedBy    string `json:"uploadedBy"`
		}
		if e := c.ShouldBindJSON(&in); e != nil {
			collabError(c, 400, e)
			return
		}
		name, contentType, caption, uploader = in.FileName, in.MimeType, in.Caption, in.UploadedBy
		var data []byte
		data, err = base64.StdEncoding.DecodeString(in.ContentBase64)
		if err != nil {
			collabError(c, 400, err)
			return
		}
		if len(data) > collabMaxSource {
			collabError(c, 413, errors.New("source exceeds 15 MB"))
			return
		}
		storagePath, hexHash, sniffMime, sizeBytes, headSample, err = streamToContentAddressedFile(strings.NewReader(string(data)), blobsDir, collabMaxSource)
		if err != nil {
			collabError(c, 500, err)
			return
		}
	}
	name, err = collabSafeFilename(name)
	if err != nil {
		collabError(c, 400, err)
		return
	}
	if contentType == "" || contentType == "application/octet-stream" {
		if extMime := mime.TypeByExtension(filepath.Ext(name)); extMime != "" {
			contentType = extMime
		} else if sniffMime != "" {
			contentType = sniffMime
		} else {
			contentType = "application/octet-stream"
		}
	}
	if _, _, err = mime.ParseMediaType(contentType); err != nil {
		contentType = "application/octet-stream"
	}
	mediaKind := detectCollabMediaKind(contentType, name)
	derivedText := buildDerivedText(mediaKind, name, caption, sizeBytes, headSample)
	id := "cs_" + uuid.NewString()
	if uploader == "" {
		uploader = h.actor(c)
	}
	source, err := h.repo.CreateCollabSource(domain.CollabSource{
		ID:               id,
		TopicID:          t.ID,
		FileName:         name,
		MimeType:         contentType,
		MediaKind:        mediaKind,
		Status:           "ready",
		DerivedText:      derivedText,
		SHA256:           hexHash,
		SizeBytes:        sizeBytes,
		StoragePath:      storagePath,
		RepoRelativePath: ".webuddy/topics/" + t.Slug + "/sources/" + name,
		Caption:          caption,
		UploadedBy:       uploader,
	})
	if err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			collabError(c, 409, errors.New("fileName already attached"))
			return
		}
		collabError(c, 500, err)
		return
	}
	sources := []domain.CollabSource{source}
	collabSourcesURL(sources)
	c.JSON(201, sources[0])
}
func (h *collabHandlers) source(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	s, ok, err := h.repo.GetCollabSource(t.ID, c.Param("sourceId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !ok {
		collabError(c, 404, errors.New("source not found"))
		return
	}
	if c.Request.Method == http.MethodDelete {
		if err = os.Remove(s.StoragePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			collabError(c, 500, err)
			return
		}
		if err = h.repo.DeleteCollabSource(t.ID, s.ID); err != nil {
			collabError(c, 500, err)
			return
		}
		c.JSON(200, gin.H{"ok": true})
		return
	}
	file, err := os.Open(s.StoragePath)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		collabError(c, 500, err)
		return
	}
	c.Header("Content-Type", s.MimeType)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": s.FileName}))
	http.ServeContent(c.Writer, c.Request, s.FileName, info.ModTime(), file)
}

var collabBullet = regexp.MustCompile(`^\s*(?:\d+\.|[-*])\s+(.+)$`)

func (h *collabHandlers) createEntry(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	var e domain.CollabEntry
	if err := c.ShouldBindJSON(&e); err != nil {
		collabError(c, 400, err)
		return
	}
	switch e.Kind {
	case "comment", "ai_audit", "ai_session", "fix_receipt", "debate_reply", "orchestrator_note":
	default:
		collabError(c, 400, errors.New("invalid entry kind"))
		return
	}
	switch e.Stance {
	case "", "agree", "disagree", "question", "proposal", "decision":
	default:
		collabError(c, 400, errors.New("invalid stance"))
		return
	}
	if e.AuthorKind == "" {
		e.AuthorKind = "human"
		if e.Kind == "ai_audit" || e.Kind == "ai_session" || e.Kind == "orchestrator_note" {
			e.AuthorKind = "ai"
		}
	}
	if e.AuthorKind != "human" && e.AuthorKind != "ai" {
		collabError(c, 400, errors.New("invalid authorKind"))
		return
	}
	e.ID = "ce_" + uuid.NewString()
	e.TopicID = t.ID
	e.DroppedAt = nil
	e.DroppedBy = ""
	if e.AuthorName == "" {
		e.AuthorName = h.actor(c)
	}
	if e.Kind == "ai_audit" && len(e.Items) == 0 {
		fileLocRe := regexp.MustCompile("`([a-zA-Z0-9_./-]+\\.[a-zA-Z0-9]+(?::\\d+)?)`")
		for _, line := range strings.Split(e.BodyMarkdown, "\n") {
			if m := collabBullet.FindStringSubmatch(line); m != nil {
				text := strings.TrimSpace(m[1])
				cat, sev := classifyAuditItem(text)
				loc := ""
				if fm := fileLocRe.FindStringSubmatch(text); fm != nil {
					loc = fm[1]
				}
				e.Items = append(e.Items, domain.CollabAuditItem{
					ID:             fmt.Sprintf("item-%d", len(e.Items)+1),
					Text:           text,
					Category:       cat,
					Severity:       sev,
					FilePath:       loc,
					VerifierStatus: "verified",
				})
			}
		}
	}
	for i := range e.Items {
		if e.Items[i].ID == "" {
			e.Items[i].ID = fmt.Sprintf("item-%d", i+1)
		}
		if e.Items[i].Category == "" {
			e.Items[i].Category, e.Items[i].Severity = classifyAuditItem(e.Items[i].Text)
		}
		if e.Items[i].Severity == "" {
			if e.Items[i].Category == "bug" {
				e.Items[i].Severity = "medium"
			} else {
				e.Items[i].Severity = "low"
			}
		}
		if e.Items[i].VerifierStatus == "" {
			e.Items[i].VerifierStatus = "verified"
		}
	}
	e, err := h.repo.CreateCollabEntry(e)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if e.Stance == "disagree" {
		_, _ = h.repo.CreateCollabIntervention(domain.CollabIntervention{
			ID:        "civ_" + uuid.NewString(),
			TopicID:   t.ID,
			EntryID:   e.ID,
			Kind:      "disagree",
			GapTag:    t.ID,
			Summary:   truncateText(e.Summary+" "+e.BodyMarkdown, 140),
			ActorName: e.AuthorName,
		})
	}
	c.JSON(201, e)
}
func (h *collabHandlers) editEntry(c *gin.Context) {
	t, ok := h.topic(c)
	if !ok {
		return
	}
	e, ok, err := h.repo.GetCollabEntry(t.ID, c.Param("entryId"))
	if err != nil {
		collabError(c, 500, err)
		return
	}
	if !ok {
		collabError(c, 404, errors.New("entry not found"))
		return
	}
	if e.Kind == domain.CollabEntryKindDeliveryCandidate || e.Kind == domain.CollabEntryKindAcceptanceReceipt {
		collabError(c, 409, errors.New("delivery records cannot be edited"))
		return
	}
	if c.Request.Method == http.MethodPatch {
		var in struct {
			Summary      *string `json:"summary"`
			BodyMarkdown *string `json:"bodyMarkdown"`
			Items        []struct {
				ID        string  `json:"id"`
				Category  *string `json:"category"`
				Severity  *string `json:"severity"`
				Checked   *bool   `json:"checked"`
				Dismissed *bool   `json:"dismissed"`
				HumanNote *string `json:"humanNote"`
			} `json:"items"`
		}
		if err = c.ShouldBindJSON(&in); err != nil {
			collabError(c, 400, err)
			return
		}
		if in.Summary != nil {
			e.Summary = *in.Summary
		}
		if in.BodyMarkdown != nil {
			e.BodyMarkdown = *in.BodyMarkdown
		}
		for _, item := range in.Items {
			found := false
			for i := range e.Items {
				if e.Items[i].ID != item.ID {
					continue
				}
				found = true
				if item.Category != nil && (*item.Category == "bug" || *item.Category == "nit" || *item.Category == "pre_existing") {
					e.Items[i].Category = *item.Category
				}
				if item.Severity != nil && (*item.Severity == "high" || *item.Severity == "medium" || *item.Severity == "low") {
					e.Items[i].Severity = *item.Severity
				}
				if item.Checked != nil {
					e.Items[i].Checked = *item.Checked
				}
				if item.Dismissed != nil {
					e.Items[i].Dismissed = *item.Dismissed
				}
				if item.HumanNote != nil {
					e.Items[i].HumanNote = *item.HumanNote
				}
			}
			if !found {
				collabError(c, 400, fmt.Errorf("unknown audit item %q", item.ID))
				return
			}
		}
		e, err = h.repo.UpdateCollabEntry(e)
		if err != nil {
			collabError(c, 500, err)
			return
		}
		c.JSON(200, e)
		return
	}
	sources, err := h.repo.ListCollabSources(t.ID)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	collabSourcesURL(sources)
	now := time.Now().UTC()
	e.DroppedAt = &now
	e.DroppedBy = h.actor(c)
	e, err = h.repo.UpdateCollabEntry(e)
	if err != nil {
		collabError(c, 500, err)
		return
	}
	b := domain.BuildCollabDropBundle(t, &e, sources)
	c.JSON(200, gin.H{"bundle": b})
}

func classifyAuditItem(text string) (category, severity string) {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "[pre-existing]") || strings.Contains(lower, "[pre_existing]") || strings.Contains(text, "历史遗留") || strings.Contains(text, "既有问题"):
		return "pre_existing", "low"
	case strings.Contains(lower, "[nit]") || strings.Contains(text, "微调") || strings.Contains(text, "样式") || strings.Contains(text, "风格") || strings.Contains(text, "可选"):
		return "nit", "low"
	case strings.Contains(lower, "[high]") || strings.Contains(lower, "[p0]") || strings.Contains(lower, "[bug]") || strings.Contains(text, "高危") || strings.Contains(text, "严重") || strings.Contains(text, "安全") || strings.Contains(text, "矛盾") || strings.Contains(text, "过期") || strings.Contains(text, "缺失"):
		return "bug", "high"
	default:
		return "bug", "medium"
	}
}
