//go:build testserver

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/httpapi"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "HTTP listen address")
	workspaces := flag.String("workspaces", "", "isolated sandbox workspace root (required or derived from temp dir)")
	repoDir := flag.String("repo-dir", "", "optional isolated temp git repository fixture directory (never a real repo)")
	mysqlDSN := flag.String("mysql-dsn", "", "optional MySQL DSN; defaults to repo.OpenTest() isolated sqlite")
	seedPass := flag.String("seed-password", "", "password for seeded test accounts (writer/reviewer/signer/admin)")
	flag.Parse()

	if strings.TrimSpace(os.Getenv("AGENTFLOW_AUTH_REQUIRED")) == "" {
		_ = os.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	}
	if strings.TrimSpace(os.Getenv("AGENTFLOW_SESSION_SECRET")) == "" {
		log.Fatal("AGENTFLOW_SESSION_SECRET is required")
	}
	if strings.TrimSpace(os.Getenv("AGENTFLOW_SCHEDULER_ENABLED")) == "" {
		_ = os.Setenv("AGENTFLOW_SCHEDULER_ENABLED", "false")
	}

	wsRoot := strings.TrimSpace(*workspaces)
	if wsRoot == "" {
		wsRoot = filepath.Join(os.TempDir(), fmt.Sprintf("ade-testserver-ws-%d", os.Getpid()))
	}
	if err := os.MkdirAll(wsRoot, 0o755); err != nil {
		log.Fatalf("create workspace root: %v", err)
	}

	dsn := strings.TrimSpace(*mysqlDSN)
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("AGENTFLOW_MYSQL_DSN"))
	}
	var (
		s   *repo.Store
		err error
	)
	if dsn != "" {
		s, err = repo.Open(dsn)
	} else {
		s, err = repo.OpenTest()
	}
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer s.Close()

	pass := strings.TrimSpace(*seedPass)
	if pass == "" {
		pass = strings.TrimSpace(os.Getenv("ADE_TEST_PASSWORD"))
	}
	if pass == "" {
		pass = "ade-test-pass-2026"
	}

	demoRepoPath := strings.TrimSpace(*repoDir)
	if demoRepoPath == "" {
		demoRepoPath = strings.TrimSpace(os.Getenv("ADE_DEMO_REPO_DIR"))
	}
	if err := seedIsolatedTestFixtures(s, pass, demoRepoPath); err != nil {
		log.Fatalf("seed test fixtures: %v", err)
	}

	e := engine.New(s, runtime.NewManagerWithLimit(wsRoot, 4))
	e.ConfigureExecution(fmt.Sprintf("ade-test-%d", os.Getpid()), "127.0.0.1", 30*time.Second, false)

	ln, err := net.Listen("tcp", strings.TrimSpace(*addr))
	if err != nil {
		log.Fatalf("listen %s: %v", *addr, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	gin.SetMode(gin.ReleaseMode)
	syncSvc := tracker.NewService()
	notifSvc := notification.New(s)
	handler, bg := httpapi.NewWithNotificationsAndBackground(ctx, s, e, syncSvc, "", "", notifSvc, httpapi.BackgroundOptions{})
	defer bg.Stop()

	srv := &http.Server{
		Addr:              ln.Addr().String(),
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("ADE_TESTSERVER_READY http://%s", ln.Addr().String())
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		bg.StopClaiming()
		_ = srv.Shutdown(shutCtx)
	case serveErr := <-errCh:
		if serveErr != nil {
			log.Fatalf("serve failed: %v", serveErr)
		}
	}
}

func seedIsolatedTestFixtures(s *repo.Store, password, demoRepoDir string) error {
	type accountSpec struct {
		login string
		name  string
		admin bool
	}
	specs := []accountSpec{
		{login: "admin", name: "平台管理员", admin: true},
		{login: "writer", name: "研发作者", admin: false},
		{login: "reviewer", name: "独立复核人", admin: false},
		{login: "signer", name: "业务签收人", admin: false},
	}

	var memberIDs []int64
	for _, sp := range specs {
		u, err := s.CreateLocalAccount(sp.login, password, sp.admin)
		if err != nil {
			return fmt.Errorf("create local account %s: %w", sp.login, err)
		}
		u.ChineseName = sp.name
		if err := s.PutUser(u); err != nil {
			return fmt.Errorf("update user display %s: %w", sp.login, err)
		}
		memberIDs = append(memberIDs, u.ID)
	}

	proj, ok := s.Project("platform")
	if !ok {
		proj = domain.Project{
			ID:          "platform",
			Key:         "AFP",
			Name:        "AgentFlow Platform",
			Description: "ADE 4-Pillar Isolated Test Project",
			OwnerID:     memberIDs[0],
		}
	}
	existing := map[int64]bool{}
	for _, m := range proj.Members {
		existing[m.UserID] = true
	}
	for _, uid := range memberIDs {
		if !existing[uid] {
			proj.Members = append(proj.Members, domain.ProjectMember{UserID: uid, Role: "maintainer"})
		}
	}
	if demoRepoDir != "" {
		if err := initDemoGitRepo(demoRepoDir); err != nil {
			return fmt.Errorf("init demo git repo: %w", err)
		}
		repoObj := domain.Repository{
			ID:            "repo-ade-demo",
			ProjectID:     proj.ID,
			Name:          "ade-demo-app",
			LocalPath:     demoRepoDir,
			DefaultBranch: "main",
			CloneURL:      "file://" + demoRepoDir,
		}
		if err := s.PutRepository(repoObj); err != nil {
			return fmt.Errorf("put demo repository: %w", err)
		}
		proj.DefaultRepositoryID = repoObj.ID
	}
	if err := s.PutProject(proj); err != nil {
		return fmt.Errorf("put project: %w", err)
	}

	// Ensure at least one SOP workflow exists for policy attachment tests.
	if len(s.Workflows()) == 0 {
		_ = s.PutWorkflow(domain.WorkflowDefinition{
			ID:          "ade-delivery-sop",
			Name:        "标准 ADE 交付流程",
			ProjectID:   proj.ID,
			Description: "需求澄清 -> 实现 -> 独立审查 -> 预览验证",
			Nodes: []domain.WorkflowNode{
				{ID: "implement", Name: "实现与自测", Type: "agent", AgentID: "developer"},
				{ID: "review", Name: "独立审查", Type: "agent", AgentID: "reviewer"},
			},
			Edges: []domain.WorkflowEdge{
				{ID: "e1", Source: "implement", Target: "review", When: "success"},
			},
			UpdatedAt: time.Now().UTC(),
		})
	}
	return nil
}

func initDemoGitRepo(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, "internal", "auth"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "public"), 0o755); err != nil {
		return err
	}
	files := map[string]string{
		"package.json": `{
  "name": "ade-demo-app",
  "version": "1.0.0",
  "scripts": {
    "start": "node server.js",
    "test": "node -e \"console.log('ok')\""
  }
}
`,
		"server.js": `const http = require('http');
const port = Number(process.env.PORT || 3000);
http.createServer((req, res) => {
  if (req.url === '/api/ping') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ ok: true, service: 'ade-demo-app' }));
    return;
  }
  res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
  res.end('<!doctype html><html><head><title>ADE Demo</title></head><body><h1>ADE_DEMO_PREVIEW_OK</h1></body></html>');
}).listen(port, '127.0.0.1');
`,
		"public/index.html": "<!doctype html><html><body><h1>ADE Demo Static</h1></body></html>\n",
		"internal/auth/guard.go": `package auth

func EnforceTenantBoundary(tenantID string) bool {
	return tenantID != ""
}
`,
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return err
		}
	}
	runGit := func(args ...string) error {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %w (%s)", args, err, string(out))
		}
		return nil
	}
	if err := runGit("init", "-b", "main"); err != nil {
		return err
	}
	if err := runGit("config", "user.email", "ade-test@webuddy.local"); err != nil {
		return err
	}
	if err := runGit("config", "user.name", "ADE Test"); err != nil {
		return err
	}
	if err := runGit("add", "-A"); err != nil {
		return err
	}
	return runGit("commit", "-m", "init ade demo repo")
}
