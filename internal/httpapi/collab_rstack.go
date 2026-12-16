package httpapi

import (
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const collabMaxMultipartSource = 200 << 20 // 200 MB streaming multipart cap for video/audio/files

func detectCollabMediaKind(mimeType, fileName string) string {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	ext := strings.ToLower(filepath.Ext(fileName))
	switch {
	case strings.HasPrefix(mt, "image/") || ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || ext == ".webp" || ext == ".svg":
		return "image"
	case strings.HasPrefix(mt, "video/") || ext == ".mp4" || ext == ".mov" || ext == ".webm" || ext == ".mkv" || ext == ".m4v":
		return "video"
	case strings.HasPrefix(mt, "audio/") || ext == ".mp3" || ext == ".wav" || ext == ".m4a" || ext == ".ogg" || ext == ".aac" || ext == ".flac":
		return "audio"
	case mt == "application/pdf" || ext == ".pdf":
		return "pdf"
	case ext == ".md" || ext == ".markdown" || ext == ".txt" || ext == ".json" || ext == ".yaml" || ext == ".yml" || ext == ".csv" || ext == ".ts" || ext == ".tsx" || ext == ".go" || ext == ".py" || strings.HasPrefix(mt, "text/"):
		return "markdown"
	default:
		return "file"
	}
}

func inferModelFamily(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case m == "":
		return "unknown"
	case strings.Contains(m, "claude") || strings.Contains(m, "opus") || strings.Contains(m, "sonnet") || strings.Contains(m, "haiku"):
		return "anthropic"
	case strings.Contains(m, "codex") || strings.Contains(m, "gpt") || strings.Contains(m, "astra") || strings.Contains(m, "o1") || strings.Contains(m, "o3"):
		return "openai"
	case strings.Contains(m, "gemini"):
		return "google"
	case strings.Contains(m, "deepseek"):
		return "deepseek"
	case strings.Contains(m, "doubao") || strings.Contains(m, "ark"):
		return "bytedance"
	default:
		return m
	}
}

var collabBlobMu sync.Mutex

// Stage the upload outside the lock. The caller publishes or removes the temporary file.
func streamToContentAddressedFile(r io.Reader, blobsDir string, maxBytes int64) (storagePath, hexHash, sniffMime string, size int64, headSample []byte, err error) {
	if err = os.MkdirAll(blobsDir, 0o700); err != nil {
		return "", "", "", 0, nil, err
	}
	tmp, err := os.CreateTemp(blobsDir, ".upload-*")
	if err != nil {
		return "", "", "", 0, nil, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		_ = tmp.Close()
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	limited := io.LimitReader(r, maxBytes+1)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			size += int64(n)
			if size > maxBytes {
				return "", "", "", size, nil, fmt.Errorf("file exceeds %d MB limit", maxBytes/(1<<20))
			}
			if len(headSample) < 8192 {
				need := 8192 - len(headSample)
				if n < need {
					need = n
				}
				headSample = append(headSample, buf[:need]...)
			}
			if _, werr := hasher.Write(buf[:n]); werr != nil {
				return "", "", "", size, nil, werr
			}
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				return "", "", "", size, nil, werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", "", "", size, nil, rerr
		}
	}
	if err = tmp.Close(); err != nil {
		return "", "", "", size, nil, err
	}
	hexHash = hex.EncodeToString(hasher.Sum(nil))
	cleanupTmp = false
	if len(headSample) > 0 {
		sniffMime = http.DetectContentType(headSample)
	}
	return tmpPath, hexHash, sniffMime, size, headSample, nil
}

func buildDerivedText(mediaKind, fileName, caption string, sizeBytes int64, headSample []byte) string {
	sizeKB := (sizeBytes + 1023) / 1024
	switch mediaKind {
	case "markdown":
		if utf8.Valid(headSample) && len(headSample) > 0 {
			text := strings.TrimSpace(string(headSample))
			if len([]rune(text)) > 1500 {
				text = string([]rune(text)[:1500]) + "\n…(已截断)"
			}
			return text
		}
	case "image":
		if caption != "" {
			return fmt.Sprintf("图片素材：%s（%d KB）· 说明：%s", fileName, sizeKB, caption)
		}
		return fmt.Sprintf("图片素材：%s（%d KB）", fileName, sizeKB)
	case "video":
		return fmt.Sprintf("视频素材：%s（%.1f MB）· 支持在画布浮层流式播放与 Range 拖动", fileName, float64(sizeBytes)/(1<<20))
	case "audio":
		return fmt.Sprintf("音频/录音素材：%s（%.1f MB）· 支持内联播放", fileName, float64(sizeBytes)/(1<<20))
	case "pdf":
		return fmt.Sprintf("PDF 文档：%s（%.1f MB）· 支持在线预览与下载", fileName, float64(sizeBytes)/(1<<20))
	}
	return fmt.Sprintf("附件文件：%s（%d KB）", fileName, sizeKB)
}

func (h *collabHandlers) recordDispatchRun(c *gin.Context) {
	var in struct {
		RequestID        string `json:"requestId"`
		TargetDevice     string `json:"targetDevice"`
		TargetDeviceName string `json:"targetDeviceName"`
		ThreadID         string `json:"threadId"`
		InstanceID       string `json:"instanceId"`
		LeaseID          string `json:"leaseId"`
		Round            int    `json:"round"`
		Status           string `json:"status"`
		ContextVersion   int    `json:"contextVersion"`
		TopicID          string `json:"topicId"`
		BuilderModel     string `json:"builderModel"`
		ReviewerModel    string `json:"reviewerModel"`
		Verdict          string `json:"verdict"`
		GapTag           string `json:"gapTag"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		collabError(c, 400, err)
		return
	}
	if strings.TrimSpace(in.TopicID) == "" {
		collabError(c, 400, fmt.Errorf("topicId is required"))
		return
	}
	t, ok := h.topicByID(c, in.TopicID)
	if !ok {
		return
	}
	bFam := inferModelFamily(in.BuilderModel)
	rFam := inferModelFamily(in.ReviewerModel)
	hetero := rFam != "unknown" && bFam != "unknown" && rFam != bFam
	verdict := strings.TrimSpace(in.Verdict)
	if verdict == "" {
		verdict = "pending"
	}
	run := domain.CollabDispatchRun{
		RequestID: strings.TrimSpace(in.RequestID), TargetDevice: in.TargetDevice, TargetDeviceName: in.TargetDeviceName,
		ThreadID: in.ThreadID, InstanceID: in.InstanceID, LeaseID: in.LeaseID, Round: in.Round,
		Status: nonEmptyStr(strings.TrimSpace(in.Status), verdict), ContextVersion: in.ContextVersion,
		ID:             "cdr_" + uuid.NewString(),
		TopicID:        in.TopicID,
		BuilderModel:   in.BuilderModel,
		BuilderFamily:  bFam,
		ReviewerModel:  in.ReviewerModel,
		ReviewerFamily: rFam,
		Heterogeneous:  hetero,

		Verdict:   verdict,
		GapTag:    strings.TrimSpace(in.GapTag),
		CreatedBy: h.actor(c),
	}
	status := 201
	ignoredReason := ""
	err := withCollabWrite(h.repo, t, func(tx *repo.Store, fresh domain.CollabTopic) error {
		if fresh.ExecutorDeviceID != "" && strings.TrimSpace(run.TargetDevice) != "" && strings.TrimSpace(run.TargetDevice) != fresh.ExecutorDeviceID {
			ignoredReason = "stale_device"
			status = 200
			return nil
		}
		if run.Round > 0 && fresh.ActiveRound > 0 && run.Round < fresh.ActiveRound {
			ignoredReason = "stale_round"
			status = 200
			return nil
		}
		if run.RequestID != "" {
			old, found, err := tx.CollabDispatchByRequest(t.ID, run.RequestID)
			if err != nil {
				return err
			}
			if found {
				run = old
				status = 200
				return nil
			}
		}
		if run.Status == "running" && run.Round > 0 {
			if latest, ok, _ := tx.LatestCollabDispatchRun(t.ID); ok && latest.Round == run.Round && (latest.Status == "queued" || latest.Status == "queued_for_device") && (latest.LeaseID == "" || latest.LeaseID == run.LeaseID) {
				latest.InstanceID = nonEmptyStr(run.InstanceID, latest.InstanceID)
				latest.LeaseID = nonEmptyStr(run.LeaseID, latest.LeaseID)
				latest.ThreadID = nonEmptyStr(run.ThreadID, latest.ThreadID)
				latest.TargetDevice = nonEmptyStr(run.TargetDevice, latest.TargetDevice)
				latest.TargetDeviceName = nonEmptyStr(run.TargetDeviceName, latest.TargetDeviceName)
				latest.Status = "running"
				latest.Verdict = "running"
				if run.ContextVersion > 0 {
					latest.AdoptedContextVersion = run.ContextVersion
				}
				up, upErr := tx.UpdateCollabDispatchRun(latest)
				if upErr != nil {
					return upErr
				}
				run = up
				status = 200
				return nil
			}
		}
		last, err := tx.MaxCollabDispatchAttempt(t.ID)
		if err != nil {
			return err
		}
		run.Attempt = last + 1
		run, err = tx.CreateCollabDispatchRun(run)
		return err
	})
	if err != nil {
		writeDeliveryResult(c, nil, err)
		return
	}
	if ignoredReason != "" {
		c.JSON(200, gin.H{"ok": true, "ignored": true, "reason": ignoredReason})
		return
	}
	c.JSON(status, gin.H{"ok": true, "run": run})
}

func (h *collabHandlers) rstackSummary(c *gin.Context) {
	topicID := strings.TrimSpace(c.Query("topicId"))
	var runs []domain.CollabDispatchRun
	var interventions []domain.CollabIntervention
	var err error
	if topicID != "" {
		if _, ok := h.topicByID(c, topicID); !ok {
			return
		}
	}
	if topicID == "" && authRequired() && !h.isPlatformAdmin(c.Request) {
		topics, e := h.repo.CollabTopicDigests("")
		if e != nil {
			collabError(c, 500, e)
			return
		}
		var ids []string
		for _, t := range h.readableTopics(c, topics) {
			ids = append(ids, t.ID)
		}
		runs, err = h.repo.ListCollabDispatchRunsForTopics(ids, 100)
		if err == nil {
			interventions, err = h.repo.ListCollabInterventionsForTopics(ids, 100)
		}
	} else {
		runs, err = h.repo.ListCollabDispatchRuns(topicID, 100)
		if err == nil {
			interventions, err = h.repo.ListCollabInterventions(topicID, 100)
		}
	}
	if err != nil {
		collabError(c, 500, err)
		return
	}
	passedFirst := 0
	heteroCount := 0
	for _, r := range runs {
		if r.Verdict == "passed" && r.Attempt <= 1 {
			passedFirst++
		}
		if r.Heterogeneous {
			heteroCount++
		}
	}

	// Group repeated friction points (>= 2 occurrences) into suggested team rules!
	type suggestion struct {
		GapTag    string `json:"gapTag"`
		Count     int    `json:"count"`
		TopicID   string `json:"topicId"`
		Title     string `json:"title"`
		DraftRule string `json:"draftRule"`
	}
	tagCounts := map[string]*suggestion{}
	for _, iv := range interventions {
		if iv.Resolved {
			continue
		}
		key := iv.GapTag
		if key == "" {
			key = iv.TopicID
		}
		s, ok := tagCounts[key]
		if !ok {
			s = &suggestion{
				GapTag:    key,
				TopicID:   iv.TopicID,
				Title:     "建议沉淀：避免再次卡在「" + truncateText(iv.Summary, 24) + "」",
				DraftRule: "团队反复在此处出现返工/分歧：" + truncateText(iv.Summary, 120) + "。后续任务默认按最新共识执行。",
			}
			tagCounts[key] = s
		}
		s.Count++
	}
	suggestedRules := make([]suggestion, 0)
	for _, s := range tagCounts {
		if s.Count >= 2 {
			suggestedRules = append(suggestedRules, *s)
		}
	}

	c.JSON(200, gin.H{
		"ok":                 true,
		"totalRuns":          len(runs),
		"firstPassCount":     passedFirst,
		"heterogeneousCount": heteroCount,
		"interventionCount":  len(interventions),
		"suggestedRules":     suggestedRules,
		"recentRuns":         runs,
	})
}
