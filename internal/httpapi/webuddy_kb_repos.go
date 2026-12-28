package httpapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

type localRepoItem struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	RepoID      string `json:"repoId"`
	RepoName    string `json:"repoName"`
	LocalPath   string `json:"localPath"`
	Exists      bool   `json:"exists"`
	HasGraph    bool   `json:"hasGraph"`
	HasKB       bool   `json:"hasKb"`
	IsGit       bool   `json:"isGit"`
}

func inspectLocalRepo(p string) (exists, hasGraph, hasKB, isGit bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return false, false, false, false
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		return false, false, false, false
	}
	exists = true
	if _, err := os.Stat(filepath.Join(p, ".tmh", "cache", "graph.db")); err == nil {
		hasGraph = true
	} else if _, err := os.Stat(filepath.Join(p, ".tmh", "graph.db")); err == nil {
		hasGraph = true
	}
	if stKB, err := os.Stat(filepath.Join(p, ".tmh", "knowledge")); err == nil && stKB.IsDir() {
		hasKB = true
	}
	if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
		isGit = true
	}
	return exists, hasGraph, hasKB, isGit
}

// GET /api/webuddy/kb/repos
// Returns all imported projects/repositories with local paths and live disk status.
func (h *webuddyKBHandlers) repos(c *gin.Context) {
	var visible map[string]bool
	if authRequired() {
		visible = h.visibleProjectIDSetForRequest(c.Request)
	}
	projects := h.repo.Projects()
	projName := make(map[string]string, len(projects))
	for _, p := range projects {
		projName[p.ID] = p.Name
	}
	var actorUID int64
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		actorUID = u.ID
	}
	allRepos := h.repo.Repositories()
	items := make([]localRepoItem, 0, len(allRepos))
	for _, r := range allRepos {
		if visible != nil && !visible[r.ProjectID] {
			continue
		}
		lp := strings.TrimSpace(r.LocalPath)
		if lp == "" && h.deps != nil {
			// Non-blocking lookup: never run synchronous git clone or 12s scan inside GET /kb/repos.
			lp = h.deps.effectiveKBRepoPath(c.Request.Context(), r, actorUID, false, false)
			if lp == "" && strings.TrimSpace(r.CloneURL) != "" {
				h.deps.triggerAsyncKBRepoMirror(r, actorUID)
				continue
			}
		}
		if lp == "" {
			continue
		}
		ex, hg, hkb, ig := inspectLocalRepo(lp)
		pn := projName[r.ProjectID]
		if pn == "" {
			pn = r.ProjectID
		}
		items = append(items, localRepoItem{
			ProjectID:   r.ProjectID,
			ProjectName: pn,
			RepoID:      r.ID,
			RepoName:    r.Name,
			LocalPath:   lp,
			Exists:      ex,
			HasGraph:    hg,
			HasKB:       hkb,
			IsGit:       ig,
		})
	}
	host := ""
	if !authRequired() || h.isPlatformAdmin(c.Request) {
		host, _ = os.Hostname()
	}
	c.JSON(http.StatusOK, gin.H{"host": host, "repos": items})
}

// POST /api/webuddy/kb/pick-folder
// Opens the native OS folder chooser (macOS Finder) so users select a local repo
// instead of typing filesystem paths.
func (h *webuddyKBHandlers) pickFolder(c *gin.Context) {
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有平台管理员可以打开宿主机目录选择器"})
		return
	}
	if runtime.GOOS != "darwin" {
		c.JSON(http.StatusNotImplemented, gin.H{"error": "原生文件夹选择器当前仅支持 macOS"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "osascript", "-e", `POSIX path of (choose folder with prompt "选择要导入 Webuddy 的本地代码仓库目录")`)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if strings.Contains(msg, "-128") || strings.Contains(strings.ToLower(msg), "cancel") {
			c.JSON(http.StatusOK, gin.H{"cancelled": true})
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "打开文件夹选择器失败: " + msg})
		return
	}
	picked := strings.TrimRight(strings.TrimSpace(stdout.String()), "/")
	if picked == "" {
		c.JSON(http.StatusOK, gin.H{"cancelled": true})
		return
	}
	ex, hg, hkb, ig := inspectLocalRepo(picked)
	c.JSON(http.StatusOK, gin.H{
		"cancelled": false,
		"path":      picked,
		"name":      filepath.Base(picked),
		"exists":    ex,
		"hasGraph":  hg,
		"hasKb":     hkb,
		"isGit":     ig,
	})
}

// POST /api/webuddy/kb/import-local
// Imports a selected local directory as a Project + Local Repository in one click.
func (h *webuddyKBHandlers) importLocal(c *gin.Context) {
	if authRequired() && !h.isPlatformAdmin(c.Request) {
		c.JSON(http.StatusForbidden, gin.H{"error": "仅平台管理员可直接挂载服务端本地目录；普通成员请使用代码压缩包上传或绑定 Git 仓库"})
		return
	}
	var input struct {
		LocalPath string `json:"localPath"`
		Name      string `json:"name"`
	}
	if !decode(c, &input) {
		return
	}
	lp := strings.TrimRight(strings.TrimSpace(input.LocalPath), "/")
	ex, hg, hkb, ig := inspectLocalRepo(lp)
	if !ex {
		c.JSON(http.StatusBadRequest, gin.H{"error": "所选本地目录不存在: " + lp})
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = filepath.Base(lp)
	}
	slug := sanitizeRepoSlug(name)
	if slug == "" {
		slug = "local-" + randomID()[:6]
	}
	if _, exists := h.repo.Project(slug); exists {
		slug = slug + "-" + randomID()[:4]
	}
	rid := "repo-" + slug
	if _, exists := h.repo.Repository(rid); exists {
		rid = rid + "-" + randomID()[:4]
	}

	// Reuse existing project/repo if already imported for this path.
	for _, r := range h.repo.Repositories() {
		if strings.TrimRight(strings.TrimSpace(r.LocalPath), "/") == lp {
			p, _ := h.repo.Project(r.ProjectID)
			c.JSON(http.StatusOK, gin.H{
				"reused": true,
				"repo": localRepoItem{
					ProjectID: r.ProjectID, ProjectName: p.Name, RepoID: r.ID, RepoName: r.Name,
					LocalPath: lp, Exists: ex, HasGraph: hg, HasKB: hkb, IsGit: ig,
				},
			})
			return
		}
	}

	key := strings.ToUpper(slug)
	if len(key) > 4 {
		key = key[:4]
	}
	var ownerID int64
	actor := "local-import"
	if u, ok := h.requestUser(c.Request, true); ok && u != nil {
		ownerID = u.ID
		if strings.TrimSpace(u.LoginName) != "" {
			actor = strings.TrimSpace(u.LoginName)
		}
	}
	proj := domain.Project{
		ID:                  slug,
		Key:                 key,
		Name:                name,
		Description:         "本地导入项目：" + lp,
		Color:               "#2563eb",
		OwnerID:             ownerID,
		DefaultRepositoryID: rid,
	}
	if err := defaultTenantStore.bindProjectTenant(slug, h.currentActiveTenant(c.Request)); err != nil {
		writeADEMutationError(c, err)
		return
	}
	if err := h.repo.PutProject(proj); err != nil {
		_ = defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
			delete(state.ProjectTenants, slug)
			return nil
		})
		respond(c, err)
		return
	}
	defaultBranch := "main"
	if ig {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		out, err := exec.CommandContext(ctx, "git", "-C", lp, "rev-parse", "--abbrev-ref", "HEAD").Output()
		cancel()
		if b := strings.TrimSpace(string(out)); err == nil && b != "" && b != "HEAD" {
			defaultBranch = b
		}
	}
	repoObj := domain.Repository{
		ID:            rid,
		ProjectID:     slug,
		Name:          name,
		DefaultBranch: defaultBranch,
		LocalPath:     lp,
	}
	if err := h.repo.PutRepository(repoObj); err != nil {
		respond(c, err)
		return
	}
	// Automatically kick off background Code Graph scan + KB page synthesis!
	_ = h.deps.startAsyncKBBatchUpdate(actor, slug, 3, "", true)
	c.JSON(http.StatusOK, gin.H{
		"reused": false,
		"repo": localRepoItem{
			ProjectID: slug, ProjectName: name, RepoID: rid, RepoName: name,
			LocalPath: lp, Exists: ex, HasGraph: hg, HasKB: hkb, IsGit: ig,
		},
	})
}

const (
	kbArchiveMaxUploadBytes    = 150 << 20 // 150 MB upload cap
	kbArchiveMaxExtractedBytes = 500 << 20 // 500 MB uncompressed cap
	kbArchiveMaxExtractedFiles = 15000
)

func kbSafeArchiveJoin(rootDir, memberName string) (string, bool) {
	cleaned := filepath.Clean(strings.ReplaceAll(memberName, "\\", "/"))
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "..") {
		return "", false
	}
	parts := strings.Split(cleaned, string(filepath.Separator))
	for _, p := range parts {
		if p == ".." || p == "__MACOSX" || p == ".DS_Store" {
			return "", false
		}
	}
	target := filepath.Join(rootDir, cleaned)
	rel, err := filepath.Rel(rootDir, target)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", false
	}
	return target, true
}

func extractZipArchive(zipPath, destDir string) (int, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, fmt.Errorf("无法读取 ZIP 压缩包: %w", err)
	}
	defer zr.Close()

	var totalBytes int64
	fileCount := 0
	for _, f := range zr.File {
		if f.FileInfo().Mode()&os.ModeSymlink != 0 {
			continue
		}
		target, skip, pathErr := classifyArchivePath(destDir, f.Name)
		if pathErr != nil {
			return fileCount, pathErr
		}
		if skip {
			continue
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fileCount, err
			}
			continue
		}
		fileCount++
		if fileCount > kbArchiveMaxExtractedFiles {
			return fileCount, fmt.Errorf("压缩包文件数超过上限 (%d)", kbArchiveMaxExtractedFiles)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fileCount, err
		}
		rc, err := f.Open()
		if err != nil {
			return fileCount, err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return fileCount, err
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, kbArchiveMaxExtractedBytes-totalBytes+1))
		out.Close()
		rc.Close()
		if copyErr != nil {
			return fileCount, copyErr
		}
		totalBytes += n
		if totalBytes > kbArchiveMaxExtractedBytes {
			return fileCount, fmt.Errorf("压缩包解压体积超过上限 (500MB)")
		}
	}
	return fileCount, nil
}

func extractTarGzArchive(tarPath, destDir string) (int, error) {
	f, err := os.Open(tarPath)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, fmt.Errorf("无法读取 tar.gz 压缩包: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	var totalBytes int64
	fileCount := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fileCount, fmt.Errorf("解析 tar.gz 失败: %w", err)
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			continue
		}
		target, skip, pathErr := classifyArchivePath(destDir, hdr.Name)
		if pathErr != nil {
			return fileCount, pathErr
		}
		if skip {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fileCount, err
			}
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		fileCount++
		if fileCount > kbArchiveMaxExtractedFiles {
			return fileCount, fmt.Errorf("压缩包文件数超过上限 (%d)", kbArchiveMaxExtractedFiles)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fileCount, err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return fileCount, err
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, kbArchiveMaxExtractedBytes-totalBytes+1))
		out.Close()
		if copyErr != nil {
			return fileCount, copyErr
		}
		totalBytes += n
		if totalBytes > kbArchiveMaxExtractedBytes {
			return fileCount, fmt.Errorf("压缩包解压体积超过上限 (500MB)")
		}
	}
	return fileCount, nil
}

func kbUnwrapSingleRootDir(destDir string) string {
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return destDir
	}
	var visible []os.DirEntry
	for _, e := range entries {
		name := e.Name()
		if name == "__MACOSX" || name == ".DS_Store" {
			continue
		}
		visible = append(visible, e)
	}
	if len(visible) == 1 && visible[0].IsDir() {
		return filepath.Join(destDir, visible[0].Name())
	}
	return destDir
}

// POST /api/webuddy/kb/import-archive
// Allows any signed-in user to drop a .zip or .tar.gz archive to create a project + local repo + auto KB scan in 1 step.
func (h *webuddyKBHandlers) importArchive(c *gin.Context) {
	u, ok := h.requestUser(c.Request, true)
	if authRequired() && (!ok || u == nil || u.IsGuest) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "请先登录后再上传代码压缩包"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, kbArchiveMaxUploadBytes)
	fh, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请上传 .zip 或 .tar.gz 代码压缩包"})
		return
	}
	origFilename := strings.TrimSpace(fh.Filename)
	lowerName := strings.ToLower(origFilename)
	isZip := strings.HasSuffix(lowerName, ".zip")
	isTarGz := strings.HasSuffix(lowerName, ".tar.gz") || strings.HasSuffix(lowerName, ".tgz")
	if !isZip && !isTarGz {
		c.JSON(http.StatusBadRequest, gin.H{"error": "目前仅支持 .zip、.tar.gz 或 .tgz 格式的压缩包"})
		return
	}

	name := strings.TrimSpace(c.PostForm("name"))
	if name == "" {
		base := origFilename
		for _, ext := range []string{".tar.gz", ".TAR.GZ", ".tgz", ".TGZ", ".zip", ".ZIP"} {
			if strings.HasSuffix(base, ext) {
				base = strings.TrimSuffix(base, ext)
				break
			}
		}
		name = strings.TrimSpace(base)
		if name == "" {
			name = "uploaded-project"
		}
	}

	slug := sanitizeRepoSlug(name)
	if slug == "" {
		slug = "proj-" + randomID()[:6]
	}
	if _, exists := h.repo.Project(slug); exists {
		slug = slug + "-" + randomID()[:4]
	}
	rid := "repo-" + slug
	if _, exists := h.repo.Repository(rid); exists {
		rid = rid + "-" + randomID()[:4]
	}

	baseRoot := strings.TrimSpace(os.Getenv("AGENTFLOW_WORKSPACES"))
	if baseRoot == "" {
		baseRoot = filepath.Join(os.TempDir(), "webuddy-workspaces")
	}
	destRoot := filepath.Join(baseRoot, "uploaded-repos", fmt.Sprintf("%s-%d", slug, time.Now().Unix()))
	if err := os.MkdirAll(destRoot, 0o755); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "创建项目代码目录失败: " + err.Error()})
		return
	}

	tmpFile, err := os.CreateTemp(filepath.Dir(destRoot), "wb-upload-*.archive")
	if err != nil {
		_ = os.RemoveAll(destRoot)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "创建临时上传文件失败: " + err.Error()})
		return
	}
	tmpArchive := tmpFile.Name()
	defer os.Remove(tmpArchive)
	srcFile, err := fh.Open()
	if err != nil {
		_ = tmpFile.Close()
		_ = os.RemoveAll(destRoot)
		c.JSON(http.StatusBadRequest, gin.H{"error": "读取上传文件失败: " + err.Error()})
		return
	}
	_, copyErr := io.Copy(tmpFile, srcFile)
	_ = srcFile.Close()
	closeErr := tmpFile.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.RemoveAll(destRoot)
		errMsg := copyErr
		if errMsg == nil {
			errMsg = closeErr
		}
		c.JSON(http.StatusBadRequest, gin.H{"error": "保存上传文件失败: " + errMsg.Error()})
		return
	}

	var fileCount int
	if isZip {
		fileCount, err = extractZipArchive(tmpArchive, destRoot)
	} else {
		fileCount, err = extractTarGzArchive(tmpArchive, destRoot)
	}
	if err != nil {
		_ = os.RemoveAll(destRoot)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if fileCount == 0 {
		_ = os.RemoveAll(destRoot)
		c.JSON(http.StatusBadRequest, gin.H{"error": "压缩包中未发现有效代码文件"})
		return
	}

	repoDir := kbUnwrapSingleRootDir(destRoot)
	defaultBranch := "main"
	if _, statErr := os.Stat(filepath.Join(repoDir, ".git")); statErr != nil {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
		_ = exec.CommandContext(ctx, "git", "-C", repoDir, "init", "-b", "main").Run()
		_ = exec.CommandContext(ctx, "git", "-C", repoDir, "config", "user.name", "webuddy").Run()
		_ = exec.CommandContext(ctx, "git", "-C", repoDir, "config", "user.email", "webuddy@local").Run()
		_ = exec.CommandContext(ctx, "git", "-C", repoDir, "add", "-A").Run()
		_ = exec.CommandContext(ctx, "git", "-C", repoDir, "commit", "-m", "Initial import from archive").Run()
		cancel()
	} else {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		out, bErr := exec.CommandContext(ctx, "git", "-C", repoDir, "rev-parse", "--abbrev-ref", "HEAD").Output()
		cancel()
		if b := strings.TrimSpace(string(out)); bErr == nil && b != "" && b != "HEAD" {
			defaultBranch = b
		}
	}

	key := strings.ToUpper(slug)
	if len(key) > 4 {
		key = key[:4]
	}
	var ownerID int64
	actor := "archive-import"
	if ok && u != nil {
		ownerID = u.ID
		if strings.TrimSpace(u.LoginName) != "" {
			actor = strings.TrimSpace(u.LoginName)
		}
	}
	proj := domain.Project{
		ID:                  slug,
		Key:                 key,
		Name:                name,
		Description:         "压缩包上传导入：" + origFilename,
		Color:               "#2563eb",
		OwnerID:             ownerID,
		DefaultRepositoryID: rid,
	}
	if err := defaultTenantStore.bindProjectTenant(slug, h.currentActiveTenant(c.Request)); err != nil {
		_ = os.RemoveAll(destRoot)
		writeADEMutationError(c, err)
		return
	}
	if err := h.repo.PutProject(proj); err != nil {
		_ = defaultTenantStore.mutateTenantState(func(state *tenantStateSnapshot) error {
			delete(state.ProjectTenants, slug)
			return nil
		})
		_ = os.RemoveAll(destRoot)
		respond(c, err)
		return
	}
	repoObj := domain.Repository{
		ID:            rid,
		ProjectID:     slug,
		Name:          name,
		DefaultBranch: defaultBranch,
		LocalPath:     repoDir,
	}
	if err := h.repo.PutRepository(repoObj); err != nil {
		respond(c, err)
		return
	}
	// Automatically kick off background Code Graph scan + KB analysis!
	_ = h.deps.startAsyncKBBatchUpdate(actor, slug, 3, "", true)
	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"project":       proj,
		"repository":    repoObj,
		"localPath":     repoDir,
		"fileCount":     fileCount,
		"autoKbStarted": true,
	})
}

func sanitizeRepoSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-_")
}

type gitRefItem struct {
	Ref     string `json:"ref"`
	Label   string `json:"label"`
	Kind    string `json:"kind"` // branch | commit
	Subject string `json:"subject,omitempty"`
}

// GET /api/webuddy/kb/git-refs?repoPath=...
// Returns local branches and recent commits for dropdown selection in Code Review.
func (h *webuddyKBHandlers) gitRefs(c *gin.Context) {
	rp := strings.TrimRight(strings.TrimSpace(c.Query("repoPath")), "/")
	if authRequired() {
		visible := h.visibleProjectIDSetForRequest(c.Request)
		allowed := false
		for _, r := range h.repo.Repositories() {
			lp := strings.TrimRight(strings.TrimSpace(r.LocalPath), "/")
			mp := strings.TrimRight(remoteMirrorDirForRepo(r), "/")
			if ((lp != "" && lp == rp) || (mp != "" && mp == rp)) && visible[r.ProjectID] {
				allowed = true
				break
			}
		}
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权访问该仓库的 Git 引用"})
			return
		}
	}
	ex, _, _, isGit := inspectLocalRepo(rp)
	if !ex || !isGit {
		c.JSON(http.StatusOK, gin.H{"isGit": false, "branches": []gitRefItem{}, "commits": []gitRefItem{}})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()

	var branches []gitRefItem
	if out, err := runGitQuick(ctx, rp, "for-each-ref", "--format=%(refname:short)", "refs/heads"); err == nil {
		for _, ln := range strings.Split(strings.TrimSpace(out), "\n") {
			if ln = strings.TrimSpace(ln); ln != "" {
				branches = append(branches, gitRefItem{Ref: ln, Label: "分支 · " + ln, Kind: "branch"})
			}
		}
	}

	var commits []gitRefItem
	if out, err := runGitQuick(ctx, rp, "log", "-n", "15", "--pretty=format:%H%x1f%h%x1f%s"); err == nil {
		for _, ln := range strings.Split(strings.TrimSpace(out), "\n") {
			parts := strings.Split(ln, "\x1f")
			if len(parts) >= 3 {
				commits = append(commits, gitRefItem{
					Ref:     parts[0],
					Label:   parts[1] + " · " + parts[2],
					Kind:    "commit",
					Subject: parts[2],
				})
			}
		}
	}
	if branches == nil {
		branches = []gitRefItem{}
	}
	if commits == nil {
		commits = []gitRefItem{}
	}
	c.JSON(http.StatusOK, gin.H{"isGit": true, "branches": branches, "commits": commits})
}

func runGitQuick(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return stdout.String(), nil
}
