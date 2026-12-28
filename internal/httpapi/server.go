package httpapi

import (
	"compress/gzip"
	"context"
	"crypto/subtle"
	"flag"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	stdsync "sync"
	"time"

	deployassets "agentflow/deploy"
	apidocs "agentflow/docs/api"
	"agentflow/internal/application"
	"agentflow/internal/auth"
	"agentflow/internal/builtinagent"
	"agentflow/internal/codereview"
	"agentflow/internal/config"
	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/envprobe"
	"agentflow/internal/knowledge"
	"agentflow/internal/mcpserver"
	"agentflow/internal/notification"
	"agentflow/internal/observability"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/schedule"
	"agentflow/internal/tracker"
	"agentflow/internal/webuddykb"
	webassets "agentflow/web"

	"github.com/gin-gonic/gin"
)

// deps 聚合所有领域 handler 共享的基础依赖与跨领域行为。
type deps struct {
	repo       *repo.Store
	engine     *engine.Engine
	sync       *tracker.Service
	schedule   *schedule.Service
	authClient *auth.Client
	api        http.Handler
	// passwordAttempts is this server's brute-force budget (auth_password.go).
	passwordAttempts  *passwordLimiter
	revokedSessions   *sessionRevocationStore
	feishuStates      *feishuOAuthStateStore
	envProber         *envprobe.ProbeManager
	runnerProfiles    *stdsync.Map
	runnerControls    *runnerControlHub
	runners           *runnersHandlers
	assistant         *assistantHandlers
	kbBuiltinComplete func(context.Context, builtinagent.CompletionRequest) builtinagent.CompletionResult
	kbRunnerComplete  func(context.Context, domain.User, domain.Runner, string, string) (string, error)
}

// configureSync 是跨领域共享的依赖配置行为（mcp/issues/sync 都调用）。
func (d deps) configureSync(cfg domain.SyncConfig) {
	if d.sync == nil {
		return
	}
	d.sync.ConfigureWithStore(cfg, d.repo)
}

// getAuthClient 挂 deps（token 鉴权与 auth 流程共用）。
func (d deps) getAuthClient() *auth.Client {
	if d.authClient == nil {
		d.authClient = auth.NewClientFromEnv()
	}
	return d.authClient
}

// Server 组合各领域 handler，仅保留服务级端点与入口装配。
// 领域 handler 一律以指针持有：deps 是共享指针，schedule 服务装配后
// 对所有领域可见；需要跨领域协作的领域（issues → tasks/stream）显式注入。
type Server struct {
	*deps
	workItems       *workItemsHandlers
	cloudHub        *cloudHubHandlers
	taste           *tasteHandlers
	adePreview      adePreviewHandler
	feishu          *feishuHandlers
	auth            *authHandlers // auth.go
	github          *githubHandlers
	users           *usersHandlers // users.go
	sshHostTrust    *sshHostTrustHandlers
	projects        *projectsHandlers
	insights        *insightsHandlers
	businessDomains *businessDomainsHandlers
	catalog         *catalogHandlers  // catalog.go
	mcp             *mcpHandlers      // mcp.go
	market          *marketHandlers   // mcp_market.go
	skillhub        *skillhubHandlers // skillhub_market.go
	issues          *issuesHandlers   // issues.go（依赖 tasks/stream）
	tasks           *tasksHandlers    // tasks.go
	runs            *runsHandlers     // runs.go
	previews        *previewsHandlers // run_preview.go
	browser         *browserHandlers  // browser.go
	stream          *streamHandlers   // stream.go
	runners         *runnersHandlers  // runners.go
	schedule        *scheduleHandlers // schedule.go（align.go 并入）
	tokens          *tokenHandlers    // auth_tokens.go
	syncAPI         *syncHandlers     // tracker.go
	notifications   *notificationHandlers
	botInteractions *botInteractionHandlers
	botIdentities   *botIdentityHandlers
	know            *knowledgeHandlers        // knowledge.go / knowledge_proxy.go
	codeReview      *codeReviewHandlers       // codereview.go
	webuddyKB       *webuddyKBHandlers        // webuddy_kb.go
	webuddyEnv      *webuddyEnvHandlers       // webuddy_env.go
	webuddyAutoTest *webuddyAutoTestHandlers  // webuddy_autotest.go
	webuddyMCPv2    *webuddyMCPv2Handlers     // webuddy_mcp_v2.go
	onboarding      *collabOnboardingHandlers // collab_onboarding.go
}

func New(s *repo.Store, e *engine.Engine, syncSvc *tracker.Service, basicUser, basicPass string) *gin.Engine {
	return NewWithNotifications(s, e, syncSvc, basicUser, basicPass, notification.New(s))
}

func NewWithNotifications(s *repo.Store, e *engine.Engine, syncSvc *tracker.Service, basicUser, basicPass string, notifications *notification.Service) *gin.Engine {
	return newWithNotifications(s, e, syncSvc, basicUser, basicPass, notifications, nil, nil)
}

func (b *Background) gate() <-chan struct{} {
	if b == nil {
		return nil
	}
	return b.recoveryGate
}

// NewWithNotificationsAndBackground ties autonomous group follow-ups to the
// caller's shutdown context. The returned stop function cancels and joins them.
// Cancelling ctx stops claiming; running work is only cancelled by Stop.
func NewWithNotificationsAndBackground(ctx context.Context, s *repo.Store, e *engine.Engine, syncSvc *tracker.Service, basicUser, basicPass string, notifications *notification.Service, opts BackgroundOptions) (*gin.Engine, *Background) {
	bg := &Background{recoveryGate: opts.RecoveryGate}
	router := newWithNotifications(s, e, syncSvc, basicUser, basicPass, notifications, bg, func(h *assistantHandlers, runs *runsHandlers) {
		h.startSessionJanitor(ctx)
		h.startAttachmentSweeper(ctx)
	})
	return router, bg
}

func newWithNotifications(s *repo.Store, e *engine.Engine, syncSvc *tracker.Service, basicUser, basicPass string, notifications *notification.Service, bg *Background, startBackground func(*assistantHandlers, *runsHandlers)) *gin.Engine {
	d := &deps{
		repo:             s,
		engine:           e,
		sync:             syncSvc,
		authClient:       auth.NewClientFromEnv(),
		passwordAttempts: newPasswordLimiter(),
		revokedSessions:  newSessionRevocationStore(),
		feishuStates:     newFeishuOAuthStateStore(),
		envProber:        envprobe.NewProbeManager(envprobe.DefaultProbeTTL),
		runnerProfiles:   &stdsync.Map{},
	}
	BindADEPlatformStateRepo(d.repo)
	if trustGatewayIdentityHeaders() && strings.TrimSpace(os.Getenv("AGENTFLOW_IDENTITY_HEADER_SECRET")) == "" {
		log.Printf("warning: AGENTFLOW_TRUST_IDENTITY_HEADERS is on without AGENTFLOW_IDENTITY_HEADER_SECRET; any loopback caller without forwarding headers, including a proxy that passes client headers through, can sign in as any user")
	}
	if err := ensureDefaultMCPsForAllProjects(s); err != nil {
		log.Printf("ensure default project MCPs: %v", err)
	} else {
		d.configureSync(s.SyncConfig())
	}
	tasks := &tasksHandlers{deps: d}
	stream := &streamHandlers{deps: d, clarifyCancels: map[string]context.CancelFunc{}, clarifyRepoLock: map[string]*stdsync.Mutex{}}
	stream.jobs = newClarifyHub(stream)
	stream.predecessor = bg.gate()
	stream.clarifyRun = stream.executeClarify
	if flag.Lookup("test.v") != nil {
		stream.clarifyRun = testClarifyExec
	}
	runnerControls := newRunnerControlHub()
	runnerControls.sshHostLookup = s.PlatformSSHKnownHosts
	runnerControls.successor = relayRunnerWorkspaceToSuccessor(e)
	d.runnerControls = runnerControls
	if bg != nil {
		bg.runnerControls = runnerControls
	}
	e.WorkspaceCheckpointTransport = func(ctx context.Context, run domain.Run, request domain.RunnerWorkspaceRequest) (domain.RunnerWorkspaceResponse, error) {
		return runnerControls.requestWorkspace(ctx, e.RunExecutionRunner(run), request)
	}
	crSvc := codereview.NewService(d.repo, randomID)
	kbSvc := webuddykb.NewService()
	crSvc.SetGraphProvider(kbSvc)
	knowSvc := knowledge.NewService(d.repo, randomID)
	codeReviewH := &codeReviewHandlers{deps: d, svc: crSvc}
	wiH := &workItemsHandlers{deps: d, knowSvc: knowSvc, codeKB: kbSvc, codeReview: codeReviewH, adePreview: unconfiguredADEPreviewHandler{}}
	wiH.adePreview = newADEPreviewHandler(d, wiH)
	tasteH := &tasteHandlers{deps: d, workItems: wiH}
	feishuH := &feishuHandlers{deps: d, workItems: wiH}
	prevSettled := e.OnRunSettled
	_ = prevSettled
	e.OnRunSettled = func(settled domain.Run) {
		wiH.ensureCandidateForSettledRun(settled)
		pid := strings.TrimSpace(settled.WorkflowSnapshot.ProjectID)
		if pid == "" {
			pid = strings.TrimSpace(settled.ExecutionContext.ProjectID)
		}
		if pid == "" && settled.ExecutionContext.IssueID != "" {
			if iss, ok := s.Issue(settled.ExecutionContext.IssueID); ok {
				pid = strings.TrimSpace(iss.ProjectID)
			}
		}
		if pid == "" {
			return
		}
		projName := pid
		if p, ok := s.Project(pid); ok && p.Name != "" {
			projName = p.Name
		}
		tid := defaultTenantStore.projectTenant(pid)
		latestKnowledge, isDeliveryFallback := selectSettledRunKnowledgeArtifact(settled)
		if latestKnowledge != nil {
			title, summary, _, body := parseKBMdFrontmatter(latestKnowledge.Content, "")
			tl := strings.ToLower(strings.TrimSpace(title))
			if tl == "" || tl == "knowledge" || tl == "knowledge.md" || tl == "deliver" || tl == "deliver.md" || tl == "delivery" || tl == "delivery.md" || tl == "design" || tl == "design.md" || tl == "知识沉淀" || tl == "经验总结" {
				topic := strings.TrimSpace(settled.WorkflowSnapshot.Name)
				if settled.ExecutionContext.IssueID != "" {
					if iss, ok := s.Issue(settled.ExecutionContext.IssueID); ok && strings.TrimSpace(iss.Title) != "" {
						topic = strings.TrimSpace(iss.Title)
					}
				}
				if settled.Status == "failed" {
					title = "SOP 踩坑沉淀：" + topic
				} else if isDeliveryFallback {
					title = "SOP 方案交付：" + topic
				} else {
					title = "SOP 交付沉淀：" + topic
				}
			}
			body = strings.TrimSpace(body)
			if runes := []rune(body); len(runes) > 24000 {
				body = string(runes[:24000]) + "\n\n…（内容较长，完整交付物请在对应 SOP 运行记录中查看）"
			}
			if summary == "" {
				runes := []rune(body)
				if len(runes) > 90 {
					summary = string(runes[:90]) + "…"
				} else {
					summary = string(runes)
				}
			}
			tags := []string{projName, "SOP沉淀", settled.WorkflowSnapshot.Name}
			if isDeliveryFallback {
				tags = append(tags, "SOP交付")
			}
			if settled.Status == "failed" {
				tags = append(tags, "失败复盘")
			}
			relName := filepath.Base(strings.TrimSpace(latestKnowledge.Path))
			if relName == "" || relName == "." {
				relName = filepath.Base(strings.TrimSpace(latestKnowledge.Name))
			}
			if relName == "" || relName == "." {
				relName = domain.KnowledgeArtifactBasename
			}
			author := "SOP自动沉淀"
			if isDeliveryFallback {
				author = "SOP交付归档"
			}
			_, _ = defaultSharedKBStore.upsert(SharedKnowledgeItem{
				TenantID:          tid,
				Title:             title,
				Summary:           summary,
				Content:           body,
				SourceType:        "sop_lesson",
				SourceProjectID:   pid,
				SourceProjectName: projName,
				SourceRelPath:     "runs/" + settled.ID + "/" + relName,
				Tags:              tags,
				Author:            author,
			})
		}
		defaultEventHub.publish("run_changed", pid, settled.ID)
		if settled.Status == "succeeded" {
			go func(runSnapshot domain.Run, projID string) {
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				defer cancel()
				rcs := runSnapshot.RepositoryContexts()
				seenRepos := map[string]bool{}
				var repoIDs []string
				for _, rc := range rcs {
					rid := strings.TrimSpace(rc.RepositoryID)
					key := firstNonEmpty(rid, strings.TrimSpace(rc.Name), strings.TrimSpace(rc.CloneURL))
					if key != "" && seenRepos[key] {
						continue
					}
					if key != "" {
						seenRepos[key] = true
					}
					repoIDs = append(repoIDs, rid)
				}
				if len(repoIDs) == 0 {
					repoIDs = []string{""}
				}
				for _, rid := range repoIDs {
					mr, err := d.createGitHubPRFromRunPatchForRepo(ctx, runSnapshot.ID, 0, rid)
					if err == nil && strings.TrimSpace(mr.URL) != "" {
						d.engine.AppendRunEventIfGeneration(
							runSnapshot.ID,
							"succeeded",
							runSnapshot.Generation,
							"autonomy.pr_created",
							"🤖 全托管交付：已自动推送独立分支并创建 PR/MR，等待人类审阅合入："+mr.URL,
						)
						defaultEventHub.publish("run_changed", projID, runSnapshot.ID)
					} else if err != nil {
						msg := strings.TrimSpace(err.Error())
						if msg != "" &&
							!strings.Contains(msg, "未关联可推送的远端 Git 代码仓库") &&
							!strings.Contains(msg, "未关联 GitHub 代码仓库") &&
							!strings.Contains(msg, "没有可提交的代码变更") &&
							!strings.Contains(msg, "补丁中的变更已存在于目标基线分支") {
							d.engine.AppendRunEventIfGeneration(
								runSnapshot.ID,
								"succeeded",
								runSnapshot.Generation,
								"autonomy.pr_failed",
								"⚠️ 自动创建 PR/MR 失败（代码变更已保存，可点击重试）："+msg,
							)
							defaultEventHub.publish("run_changed", projID, runSnapshot.ID)
						}
					}
				}
			}(settled, pid)
			if len(settled.RepositoryContexts()) > 0 && settled.WorkflowID != repo.PstackProveAuditWorkflowID && settled.WorkflowID != repo.PstackRecallIntakeWorkflowID {
				_ = d.startAsyncKBBatchUpdate("sop-auto-sync", pid, 3, "", false)
			}
		}
	}
	if d.repo != nil {
		// Silent Auto-Healer boot sweep: migrate retired project default SOPs (e.g. generic-backend-delivery).
		d.silentHealAllProjectsOnBoot()
	}
	api := &Server{
		deps:            d,
		workItems:       wiH,
		taste:           tasteH,
		adePreview:      wiH.adePreview,
		feishu:          feishuH,
		notifications:   &notificationHandlers{deps: d, service: notifications},
		auth:            &authHandlers{deps: d},
		github:          newGitHubHandlers(d),
		users:           &usersHandlers{deps: d},
		sshHostTrust:    &sshHostTrustHandlers{deps: d, hosts: s.SSHHostTrustRepo, runnerControls: runnerControls},
		catalog:         &catalogHandlers{deps: d},
		businessDomains: &businessDomainsHandlers{deps: d},
		insights:        &insightsHandlers{deps: d},
		projects:        &projectsHandlers{deps: d},
		mcp:             &mcpHandlers{deps: d},
		market:          &marketHandlers{deps: d},
		skillhub:        &skillhubHandlers{deps: d, client: newSkillhubClientFromEnv()},
		issues:          &issuesHandlers{deps: d, tasks: tasks, stream: stream},
		tasks:           tasks,
		runs:            &runsHandlers{deps: d, runnerControls: runnerControls, evalJobs: newRunEvalHub()},
		previews:        &previewsHandlers{deps: d},
		browser:         &browserHandlers{deps: d, runnerControls: runnerControls},
		stream:          stream,
		runners:         &runnersHandlers{deps: d, runnerWaiters: newRunnerWaiterRegistry(), runnerControls: runnerControls, runnerBindCodes: map[string]runnerBindCode{}},
		schedule:        &scheduleHandlers{deps: d},
		tokens:          &tokenHandlers{deps: d},
		syncAPI:         &syncHandlers{deps: d},
		know:            &knowledgeHandlers{deps: d, svc: knowSvc, activity: &knowledgeActivityLog{}},
		codeReview:      codeReviewH,
		webuddyKB:       &webuddyKBHandlers{deps: d, svc: kbSvc},
		webuddyEnv:      &webuddyEnvHandlers{deps: d},
		webuddyAutoTest: &webuddyAutoTestHandlers{deps: d},
		onboarding:      newCollabOnboardingHandlers(d),
	}
	api.webuddyMCPv2 = &webuddyMCPv2Handlers{
		deps:       d,
		kb:         api.webuddyKB,
		codeReview: api.codeReview,
		autoTest:   api.webuddyAutoTest,
	}
	e.WorkspaceActive = func(run domain.Run) bool { return api.runs.terminals.HasRunScope(run.ID) }
	d.runners = api.runners
	api.catalog.notifications = api.notifications
	api.schedule.notifications = api.notifications
	api.workItems.notifications = api.notifications
	api.cloudHub = &cloudHubHandlers{deps: d, onboarding: api.onboarding, workItems: api.workItems}
	api.feishu.notifications = api.notifications
	if api.notifications != nil && api.notifications.service != nil {
		api.notifications.service.OnFeishuEvent = api.feishu.handleFeishuWSEvent
	}
	if syncSvc != nil {
		e.MergeIntoBranch = syncSvc.EnsureAndMergeBranchMR
		e.FindBranchMR = syncSvc.FindBranchMR
		e.FindBranchMRsInto = syncSvc.FindBranchMRsInto
	}
	// Wake long-polling CLI runners the moment the engine queues a task.
	e.SetRunnerDispatchNotify(func(provider string) { api.runners.runnerWaiters.notify([]string{provider}) })
	// Push durable task controls (cancel) to connected runners over WebSocket.
	e.SetRunnerControlNotify(api.runners.runnerControls.sendControl)
	sched := schedule.New(s, syncSvc, api.schedule.dispatchScheduled)
	sched.SetBaselineGuard(api.schedule.guardScheduledBaseline)
	sched.SetRunDispatcher(api.schedule.dispatchScheduledRun)
	// deps 由所有领域共享，schedule 服务就绪后回填一次即全局可见。
	d.schedule = sched
	if schedulerEnabled() {
		d.schedule.StartAfter(bg.gate())
		if bg != nil {
			bg.scheduler = d.schedule
		}
	}
	api.runners.startRunnerSweeper()
	runAfterGate(bg.gate(), stream.recoverClarifyJobs)
	runAfterGate(bg.gate(), api.feishu.recoverPendingFeishuReceipts)
	g := gin.New()
	g.HandleMethodNotAllowed = true
	// master(net/http) 对带尾斜杠的 /api 子树路径按各自 handler 语义返回
	// 405/404；gin 默认会 301 重定向到无斜杠路径，行为不同，关闭之。
	g.RedirectTrailingSlash = false
	g.Use(api.webuddyEnv.candidatePreviewHost())
	g.Use(api.previews.previewHost())
	g.Use(api.browser.devServerHost())
	// gin 只有在显式注册 NoMethod 后才会对"路径匹配但方法不符"返回 405，
	// 否则落入 404；这里同时把 405 响应统一成 JSON 形态。
	g.NoMethod(func(c *gin.Context) {
		// gin 的 :id 通配路由会把 "/api/repositories/"（尾斜杠）匹配成
		// "方法不符"；master(net/http) 对这类请求按子树 handler 的空 id
		// 语义返回 404/405，这里先走兼容层再落 405。
		if masterTrailingSlashCompat(c, api) {
			return
		}
		c.JSON(http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	})
	g.Use(logging(), securityHeaders(), cors(), gzipMaybe())
	g.Use(api.tokens.userAccessAuth())
	if basicUser != "" && basicPass != "" {
		g.Use(basicAuth(basicUser, basicPass))
	}
	g.Use(d.runWriteGuard(), d.assetWriteGuard(), readOnlyVSCodeGuard())
	api.feishu.router = g

	g.GET("/api/notification-bots", api.notifications.bots)
	g.POST("/api/notification-bots", api.notifications.bots)
	g.PUT("/api/notification-bots/:id", api.notifications.bot)
	g.DELETE("/api/notification-bots/:id", api.notifications.bot)
	g.GET("/api/notification-bots/:id/sessions", api.notifications.sessions)
	g.POST("/api/notification-bots/:id/test", api.notifications.test)
	g.POST("/api/notification-preview", api.notifications.preview)
	g.GET("/api/notification-deliveries", api.notifications.deliveries)
	g.POST("/api/notification-deliveries/:deliveryId/retry", api.notifications.retry)
	g.POST("/api/integrations/feishu/events", api.feishu.feishuEvents)
	g.POST("/api/integrations/feishu/events/:botId", api.feishu.feishuEvents)
	g.GET("/api/integrations/feishu/status", api.notifications.feishuWSStatus)

	// --- unified 4-pillar ADE v1 API (/api/v1/...) ---
	g.POST("/api/v1/work-items/smart-entry", api.workItems.smartEntry)
	g.GET("/api/v1/work-items", api.workItems.list)
	g.POST("/api/v1/work-items", api.workItems.create)
	g.GET("/api/v1/work-items/:id", api.workItems.detail)
	g.PATCH("/api/v1/work-items/:id", api.workItems.update)
	g.DELETE("/api/v1/work-items/:id", api.workItems.remove)
	g.POST("/api/v1/work-items/:id/subtasks", api.workItems.createSubtask)
	g.PUT("/api/v1/work-items/:id/policy", api.workItems.updatePolicy)
	g.POST("/api/v1/work-items/:id/dispatch", api.workItems.dispatch)
	g.POST("/api/v1/work-items/:id/entries", api.workItems.createEntry)
	g.PATCH("/api/v1/work-items/:id/entries/:entryId", api.workItems.editEntry)
	g.GET("/api/v1/work-items/:id/candidates", api.workItems.listCandidates)
	g.POST("/api/v1/work-items/:id/candidates", api.workItems.createCandidate)
	g.GET("/api/v1/work-items/:id/candidates/:candId/snapshot", api.workItems.downloadCandidateSnapshot)
	g.GET("/api/v1/work-items/:id/delivery-sheet", api.workItems.deliverySheet)
	g.POST("/api/v1/work-items/:id/candidates/:candId/confirm-challenge", api.workItems.createConfirmChallenge)
	g.POST("/api/v1/work-items/:id/candidates/:candId/reviews", api.workItems.recordReview)
	g.POST("/api/v1/work-items/:id/candidates/:candId/reviews/run", api.workItems.runAutomatedReview)
	g.POST("/api/v1/work-items/:id/candidates/:candId/blindspots/ack", api.workItems.ackCandidateBlindSpots)
	g.POST("/api/v1/work-items/:id/candidates/:candId/signoffs", api.workItems.recordSignoff)
	g.GET("/api/v1/work-items/:id/candidates/:candId/tmh-impact", api.workItems.tmhImpact)
	g.POST("/api/v1/work-items/:id/candidates/:candId/autotest/run", api.workItems.runCandidateAutoTest)
	g.GET("/api/v1/work-items/:id/candidates/:candId/trace-replay", api.workItems.traceReplay)
	g.POST("/api/v1/work-items/:id/candidates/:candId/trace-replay/pin", api.workItems.pinTraceReplayGuardrail)
	g.GET("/api/v1/work-items/:id/candidates/:candId/pr-status", api.workItems.candidatePRStatus)
	g.POST("/api/v1/work-items/:id/candidates/:candId/pr-verify", api.workItems.verifyCandidatePR)
	g.POST("/api/v1/work-items/:id/eject", api.workItems.eject)
	g.GET("/api/v1/work-items/:id/roi", api.workItems.roi)
	g.GET("/api/v1/work-items/:id/vscode", api.workItems.vscodeDescriptor)
	g.GET("/api/v1/work-items/:id/vscode/tree", api.workItems.vscodeTree)
	g.GET("/api/v1/work-items/:id/vscode/file", api.workItems.vscodeFile)
	g.GET("/api/v1/work-items/:id/vscode/diff", api.workItems.vscodeDiff)
	for _, roPath := range []string{
		"/api/v1/work-items/:id/vscode",
		"/api/v1/work-items/:id/vscode/tree",
		"/api/v1/work-items/:id/vscode/file",
		"/api/v1/work-items/:id/vscode/diff",
		"/api/v1/work-items/:id/vscode/write",
		"/api/v1/work-items/:id/vscode/save",
		"/api/v1/work-items/:id/vscode/delete",
		"/api/v1/work-items/:id/vscode/terminal",
	} {
		for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			g.Handle(m, roPath, func(c *gin.Context) {
				c.JSON(http.StatusForbidden, gin.H{
					"error": "只读 VS Code 模式禁止写入或执行终端",
					"code":  "read_only_vscode",
				})
			})
		}
	}
	g.GET("/api/v1/repositories/:id/ade-contract", api.adePreview.GetRepoContract)
	g.POST("/api/v1/repositories/:id/ade-contract/generate", api.adePreview.GenerateRepoContract)
	g.POST("/api/v1/repositories/:id/ade-contract/export", api.adePreview.ExportRepoContract)
	g.POST("/api/v1/work-items/:id/candidates/:candId/preview/launch", api.adePreview.LaunchCandidatePreview)
	g.GET("/api/v1/work-items/:id/candidates/:candId/preview/status", api.adePreview.CandidatePreviewStatus)
	g.POST("/api/v1/work-items/:id/candidates/:candId/preview/stop", api.adePreview.StopCandidatePreview)
	g.POST("/api/v1/work-items/:id/candidates/:candId/preview/reset", api.adePreview.ResetCandidatePreview)
	g.GET("/api/v1/taste/report", api.taste.report)
	g.POST("/api/v1/taste/atoms", api.taste.upsertAtoms)
	g.POST("/api/v1/taste/distill-from-work-item", api.taste.distillFromWorkItem)
	g.POST("/api/v1/taste/publish", api.taste.publish)
	g.GET("/api/v1/events", api.workItems.events)
	g.POST("/api/v1/workspace-sessions/sync", api.workItems.syncWorkspaceSessions)
	g.GET("/api/v1/workspace-sessions", api.workItems.listWorkspaceSessions)
	g.GET("/api/v1/workspace-sessions/:id", api.workItems.getWorkspaceSession)
	g.POST("/api/v1/workspace-sessions/:id/notify", api.workItems.notifyWorkspaceSession)
	g.DELETE("/api/v1/workspace-sessions/:id", api.workItems.deleteWorkspaceSession)
	// --- lightweight personal/team Cloud Hub v1 API (/api/v1/hub/...) ---
	g.GET("/api/v1/hub/overview", api.cloudHub.overview)
	g.GET("/api/v1/hub/my-work", api.cloudHub.myWork)
	g.GET("/api/v1/hub/account", api.cloudHub.account)
	g.POST("/api/v1/hub/github/token", api.cloudHub.saveGitHubToken)
	g.DELETE("/api/v1/hub/github/token", api.cloudHub.deleteGitHubToken)
	g.POST("/api/v1/hub/github/bind-project", api.cloudHub.bindGitHubProject)
	g.GET("/api/v1/projects/:id/effective-knowledge", api.workItems.getEffectiveKnowledge)
	g.GET("/api/v1/projects/:id/workspace-spec", api.workItems.getProjectWorkspaceSpec)
	g.PUT("/api/v1/projects/:id/workspace-spec", api.workItems.upsertProjectWorkspaceSpec)
	g.GET("/api/v1/projects/:id/workspace-spec/snapshot", api.workItems.downloadProjectBaselineSnapshot)
	g.POST("/api/v1/checkpoints", api.workItems.createCheckpoint)
	g.GET("/api/v1/checkpoints", api.workItems.listCheckpoints)
	g.GET("/api/v1/checkpoints/:id", api.workItems.getCheckpoint)
	g.GET("/api/v1/checkpoints/:id/snapshot", api.workItems.downloadCheckpointSnapshot)
	g.POST("/api/v1/checkpoints/:id/accept", api.workItems.acceptCheckpoint)
	g.GET("/api/v1/hub/devices", api.cloudHub.listDevices)
	g.POST("/api/v1/hub/devices/heartbeat", api.cloudHub.deviceHeartbeat)
	g.POST("/api/v1/hub/devices/pair-code", api.cloudHub.createDevicePairCode)
	g.GET("/api/v1/hub/devices/runtime-keys", api.cloudHub.deviceRuntimeKeys)
	g.PATCH("/api/v1/hub/devices/:deviceId", api.cloudHub.updateDevice)
	g.DELETE("/api/v1/hub/devices/:deviceId", api.cloudHub.revokeDevice)
	g.GET("/api/v1/hub/usage", api.cloudHub.usage)
	g.POST("/api/v1/hub/usage/report", api.cloudHub.reportUsage)
	g.GET("/api/v1/hub/sessions", api.cloudHub.listSessions)
	g.POST("/api/v1/hub/sessions/quick-dispatch", api.cloudHub.quickDispatch)
	g.GET("/api/v1/hub/knowledge", api.cloudHub.listKnowledge)
	g.POST("/api/v1/hub/knowledge/rules", api.cloudHub.mutateKnowledgeRule)
	g.GET("/api/v1/hub/keys", api.cloudHub.listKeys)
	g.POST("/api/v1/hub/keys", api.cloudHub.createKey)
	g.PATCH("/api/v1/hub/keys/:id", api.cloudHub.updateKey)
	g.DELETE("/api/v1/hub/keys/:id", api.cloudHub.deleteKey)
	g.GET("/api/health", api.health)
	g.GET("/api/webuddy/events", api.webuddyEvents)
	g.GET("/api/auth/current", api.auth.authCurrent)
	g.POST("/api/auth/password", api.auth.authPassword)
	g.GET("/api/auth/setup", api.auth.authSetup)
	g.POST("/api/auth/register", api.auth.authRegister)
	g.GET("/api/auth/local", api.auth.authLocal)
	g.POST("/api/auth/local", api.auth.authLocal)
	g.GET("/api/auth/gongfeng", api.auth.gongfengOAuthStatus)
	g.GET("/api/auth/gongfeng/start", api.auth.gongfengOAuthStart)
	g.GET("/api/auth/gongfeng/callback", api.auth.gongfengOAuthCallback)
	g.GET("/api/auth/feishu/status", api.auth.feishuOAuthStatus)
	g.GET("/api/auth/feishu/login", api.auth.feishuOAuthLogin)
	g.GET("/api/auth/feishu/start", api.auth.feishuOAuthLogin)
	g.GET("/api/auth/feishu/callback", api.auth.feishuOAuthCallback)
	g.GET("/gateway-sso", api.auth.gatewaySSOComplete)
	g.GET("/api/auth/github", api.github.status)
	g.PUT("/api/auth/github/config", api.github.configure)
	g.POST("/api/auth/github/device", api.github.start)
	g.POST("/api/auth/github/poll", api.github.poll)
	g.GET("/api/auth/github/repositories", api.github.repositories)
	g.GET("/api/auth/exchange", api.auth.authExchange)
	g.POST("/api/auth/exchange", api.auth.authExchange)
	g.POST("/api/auth/logout", api.auth.authLogout)
	g.GET("/api/auth/photo", api.auth.authPhoto)
	g.GET("/api/auth/photo/:spec/:username", api.auth.authPhoto)
	g.GET("/api/auth/tokens", api.tokens.authTokens)
	g.POST("/api/auth/tokens", api.tokens.authTokens)
	g.DELETE("/api/auth/tokens/:id", api.tokens.authToken)
	// --- desktop onboarding & short-lived single-use invite / pairing ---
	g.POST("/api/onboarding/invites", api.onboarding.createInvite)
	g.GET("/api/onboarding/invites", api.onboarding.listInvites)
	g.DELETE("/api/onboarding/invites/:id", api.onboarding.revokeInvite)
	g.POST("/api/onboarding/pair-codes", api.onboarding.createPairCode)
	g.POST("/api/onboarding/exchange", api.onboarding.exchangeCode)
	g.GET("/api/onboarding/session", api.onboarding.getVerifiedSession)
	g.GET("/api/users", api.users.users)
	g.GET("/api/platform/admins", api.users.platformAdmins)
	g.PUT("/api/platform/admins", api.users.platformAdmins)
	g.GET("/api/platform/accounts", api.users.platformAccounts)
	g.POST("/api/platform/accounts", api.users.platformAccounts)
	g.PUT("/api/platform/accounts/:id/password", api.users.resetPlatformAccountPassword)
	g.GET("/api/platform/policy", api.users.platformPolicy)
	g.PUT("/api/platform/policy", api.users.platformPolicy)
	g.GET("/api/platform/rbac/users", api.users.platformRBACUsers)
	g.PUT("/api/platform/rbac/users/:id", api.users.updatePlatformRBACUser)
	g.GET("/api/platform/codebuddy-key", api.users.platformCodeBuddyKey)
	g.PUT("/api/platform/codebuddy-key", api.users.platformCodeBuddyKey)
	g.DELETE("/api/platform/codebuddy-key", api.users.platformCodeBuddyKey)
	g.GET("/api/platform/git-ssh-hosts", api.sshHostTrust.list)
	g.POST("/api/platform/git-ssh-hosts", api.sshHostTrust.save)
	g.DELETE("/api/platform/git-ssh-hosts", api.sshHostTrust.remove)
	g.POST("/api/platform/git-ssh-hosts/preview", api.sshHostTrust.preview)
	g.PUT("/api/platform/git-ssh-hosts/:host", api.sshHostTrust.save)
	g.DELETE("/api/platform/git-ssh-hosts/:host", api.sshHostTrust.remove)
	// master(net/http) 的 /api/users/ 子树只接受 PUT /api/users/<id>/credentials
	// 一种形态，其余任何方法/子路径都走 method(w) → 405 JSON。
	g.Any("/api/users/:id/credentials", func(c *gin.Context) {
		if c.Request.Method != http.MethodPut {
			c.JSON(http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		api.users.user(c)
	})
	// 工蜂 Git Token 校验：只允许当前登录用户校验自己的令牌。
	g.GET("/api/users/:id/git-token/verify", api.users.verifyGitToken)
	g.POST("/api/users/:id/git-token/verify", api.users.verifyGitToken)
	g.GET("/api/users/:id/git-ssh-keys", api.users.gitSSHKeys)
	g.PUT("/api/users/:id/git-ssh-keys", api.users.gitSSHKeys)
	g.DELETE("/api/users/:id/git-ssh-keys/:keyID", api.users.gitSSHKeys)
	g.GET("/api/users/:id/git-http-credentials", api.users.gitHTTPCredentials)
	g.PUT("/api/users/:id/git-http-credentials", api.users.gitHTTPCredentials)
	g.DELETE("/api/users/:id/git-http-credentials/:credID", api.users.gitHTTPCredentials)
	g.POST("/api/users/:id/git-http-credentials/:credID/verify", api.users.verifyGitHTTPCredential)
	g.POST("/api/users/:id/cli-models/probe", api.users.probeCLIModels)
	g.Any("/api/users/:id", func(c *gin.Context) {
		c.JSON(http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	})

	api.botIdentities = &botIdentityHandlers{deps: d, publicURL: api.notifications.service.PublicURL}
	asst := &assistantHandlers{deps: d, runnerControls: runnerControls, sourceRoot: assistantSourceRoot(), notifications: api.notifications, identities: api.botIdentities, attachmentSweepWake: make(chan struct{}, 1)}
	d.assistant = asst
	api.runs.assistant = asst
	api.runners.assistant = asst
	api.schedule.assistant = asst
	api.stream.assistant = asst
	if api.codeReview != nil {
		api.codeReview.assistant = asst
	}
	api.notifications.service.GenerateReport = asst.generateSOPReport
	if api.notifications.service.Interactions != nil {
		api.notifications.service.Interactions.Generate = asst.generateBotReply
		api.notifications.service.Interactions.Action = asst.handleBotCardAction
	}
	api.botInteractions = &botInteractionHandlers{deps: d, notifications: api.notifications}
	g.GET("/api/notification-bots/:id/interactions", api.botInteractions.records)
	g.POST("/api/bot-bindings/claim", api.botIdentities.binding)
	g.POST("/api/bot-bindings/status", api.botIdentities.binding)
	g.GET("/api/bot-bindings", api.botIdentities.list)
	g.DELETE("/api/bot-bindings/:id", api.botIdentities.remove)
	g.POST("/api/assistant/chat", asst.chat)
	g.POST("/api/assistant/generations", asst.startGeneration)
	g.GET("/api/assistant/sessions/:id/generation", asst.generation)
	g.GET("/api/assistant/sessions/:id/generations/:generationId/diagnostics", asst.generationDiagnostics)
	g.POST("/api/assistant/sessions/:id/generation/cancel", asst.generation)
	g.POST("/api/assistant/sessions/:id/generation/steer", asst.steerGeneration)
	g.POST("/api/assistant/sessions/:id/proposals", asst.decideProposal)
	g.GET("/api/assistant/preferences", asst.preferences)
	g.PUT("/api/assistant/preferences", asst.preferences)
	g.GET("/api/assistant/models", asst.models)
	g.POST("/api/assistant/cli-install", asst.installCLI)
	g.GET("/api/assistant/cli-install", asst.cliInstallStatus)
	g.POST("/api/assistant/attachments", asst.uploadAttachment)
	g.GET("/api/assistant/attachments/:id", asst.downloadAttachment)
	g.GET("/api/assistant/references", asst.workbenchReferences)
	g.GET("/api/runs/:id/conversation", asst.runConversation)
	g.GET("/api/runs/:id/control", api.runs.runControl)
	g.POST("/api/assistant/sessions/:id/edit", asst.editSession)
	g.GET("/api/issues/:id/conversations", asst.issueConversations)
	g.PUT("/api/assistant/sessions/:id/issue", asst.sessionIssue)
	g.GET("/api/assistant/sessions", asst.listSessions)
	g.POST("/api/assistant/sessions/:id/archive", asst.archiveSession)
	g.POST("/api/assistant/sessions/:id/read", asst.markSessionRead)
	g.POST("/api/assistant/sessions/:id/fork", asst.forkSession)
	g.POST("/api/assistant/groups", asst.createGroupSession)
	g.PUT("/api/assistant/sessions/:id/group", asst.updateSessionGroup)
	g.POST("/api/assistant/sessions/:id/note", asst.postGroupNote)
	g.POST("/api/assistant/sessions/:id/split", asst.splitSessionTopic)
	g.GET("/api/assistant/shared/:token", asst.sharedSessionByToken)
	g.POST("/api/issues/:id/group-session", asst.ensureIssueGroupSession)
	g.GET("/api/assistant/sessions/:id", asst.session)
	g.PUT("/api/assistant/sessions/:id/sandbox", asst.sessionSandbox)
	g.PUT("/api/assistant/sessions/:id/mode", asst.sessionMode)
	g.GET("/api/assistant/sessions/:id/native-approvals", asst.nativeApprovals)
	g.POST("/api/assistant/sessions/:id/native-approvals/:approvalId", asst.nativeApprovals)
	g.PUT("/api/assistant/sessions/:id", asst.session)
	g.DELETE("/api/assistant/sessions/:id", asst.session)
	g.GET("/api/assistant/tasks", asst.listTasks)
	g.PUT("/api/assistant/tasks", asst.putTask)
	g.DELETE("/api/assistant/tasks/:id", asst.deleteTask)
	g.POST("/api/assistant/tasks/:id/run", asst.runTaskNow)
	prefetchAssistantModels()

	// --- catalog ---
	g.GET("/api/capabilities", api.capabilities)
	g.GET("/api/executor-models", api.catalog.executorModels)
	g.GET("/api/openapi.yaml", api.openAPI)
	g.GET("/api/bootstrap", api.bootstrap)
	g.GET("/api/business-domains", api.businessDomains.domains)
	g.PUT("/api/business-domains", api.businessDomains.domains)
	g.GET("/api/business-domain-report", api.businessDomains.report)
	g.PUT("/api/projects/:id/business-domain", api.projects.businessDomainAssignment)
	g.GET("/api/projects/:id/business-domain/history", api.projects.businessDomainAssignment)
	g.GET("/api/projects", api.projects.projects)
	g.PUT("/api/projects", api.projects.projects)
	g.POST("/api/projects", api.projects.projects)
	g.GET("/api/projects/:id", api.projects.project)
	g.DELETE("/api/projects/:id", api.projects.deleteProject)
	g.POST("/api/projects/:id/restore", api.projects.restoreProject)
	g.GET("/api/repositories", api.catalog.repositories)
	g.POST("/api/repositories", api.catalog.repositories)
	g.PUT("/api/repositories", api.catalog.repositories)
	g.DELETE("/api/repositories", api.catalog.repositories)
	g.GET("/api/repositories/:id", api.catalog.repository)
	g.GET("/api/issues", api.issues.issues)
	g.PUT("/api/issues", api.issues.issues)
	g.POST("/api/issues", api.issues.issues)
	g.POST("/api/issues/import-tapd", api.issues.importTAPD)
	// master(net/http) 的 /api/issues/<id> 子树对任意方法先做存在性检查
	//（404 JSON），再按 (子路径, method) 分派，不匹配的组合兜底 404 text。
	// gin 用 Any 注册 + handler 内方法分派复刻该语义。
	g.Any("/api/issues/:id", api.issues.issue)
	g.Any("/api/issues/:id/comments", api.issues.issue)
	g.Any("/api/issues/:id/runs", api.issues.issue)
	g.Any("/api/issues/:id/clarification", api.issues.issue)
	g.Any("/api/issues/:id/chat-clarify", api.issues.issue)
	g.GET("/api/issues/:id/clarify-models", api.issues.issue)
	g.Any("/api/issues/:id/chat-clarify/cancel", api.issues.issue)
	g.Any("/api/issues/:id/reopen", api.issues.issue)
	g.Any("/api/issues/:id/close", api.issues.issue)
	g.Any("/api/issues/:id/resync-tapd", api.issues.issue)
	g.Any("/api/issues/:id/requirement", api.issues.issue)
	g.Any("/api/issues/:id/sops", api.issues.issue)
	g.Any("/api/issues/:id/dispatch", api.issues.issue)
	g.POST("/api/chat-clarify", api.stream.chatClarify)
	g.GET("/api/chat-clarify", api.stream.attachChatClarify)
	g.POST("/api/chat-clarify/cancel", api.stream.chatClarifyCancel)
	g.GET("/api/tasks", api.tasks.tasks)
	g.GET("/api/tasks/:id", api.tasks.task)
	g.GET("/api/agents", api.catalog.agents)
	g.PUT("/api/agents", api.catalog.agents)
	g.GET("/api/agents/:id", api.catalog.agent)
	g.DELETE("/api/agents/:id", api.catalog.agent)
	g.GET("/api/agents/:id/revisions", api.catalog.agent)
	g.GET("/api/agents/:id/revisions/:rev", api.catalog.agent)
	g.POST("/api/agents/:id/revisions/:rev/restore", api.catalog.agent)
	g.POST("/api/agents/:id/clone", api.catalog.agent)
	g.GET("/api/rules", api.catalog.rules)
	g.PUT("/api/rules", api.catalog.rules)
	g.DELETE("/api/rules", api.catalog.rules)
	g.GET("/api/skills", api.catalog.skills)
	g.PUT("/api/skills", api.catalog.skills)
	g.DELETE("/api/skills", api.catalog.skills)
	g.POST("/api/skills/:id/files", api.catalog.skillFiles)
	g.GET("/api/skills/:id/files/*path", api.catalog.skillFile)
	g.DELETE("/api/skills/:id/files/*path", api.catalog.skillFile)
	g.GET("/api/mcp-servers", api.mcp.mcpServers)
	g.PUT("/api/mcp-servers", api.mcp.mcpServers)
	g.DELETE("/api/mcp-servers", api.mcp.mcpServers)
	g.POST("/api/mcp-servers/import", api.mcp.mcpImport)
	g.POST("/api/mcp-servers/:id/files", api.mcp.mcpFiles)
	g.GET("/api/mcp-servers/:id/files/*path", api.mcp.mcpFile)
	g.DELETE("/api/mcp-servers/:id/files/*path", api.mcp.mcpFile)
	g.POST("/api/mcp-servers/custom", api.market.mcpCustomInstall)
	g.GET("/api/mcp-market", api.market.mcpMarket)
	g.POST("/api/mcp-market/install", api.market.mcpMarketInstall)
	g.GET("/api/skillhub/skills", api.skillhub.list)
	g.GET("/api/skillhub/categories", api.skillhub.categories)
	g.GET("/api/skillhub/skills/:slug", api.skillhub.detail)
	g.GET("/api/skillhub/skills/:slug/versions", api.skillhub.versions)
	g.GET("/api/skillhub/skills/:slug/files", api.skillhub.files)
	g.GET("/api/skillhub/skills/:slug/file", api.skillhub.file)
	g.GET("/api/skillhub/skills/:slug/evaluation", api.skillhub.evaluation)
	g.POST("/api/skillhub/install", api.skillhub.install)
	g.POST("/api/skillhub/update", api.skillhub.update)
	g.GET("/api/executors", api.catalog.executors)
	g.GET("/api/dockerfiles", api.catalog.dockerfiles)
	g.PUT("/api/dockerfiles", api.catalog.dockerfiles)
	g.DELETE("/api/dockerfiles", api.catalog.dockerfiles)
	g.GET("/api/environments", api.catalog.environments)
	g.PUT("/api/environments", api.catalog.environments)
	g.DELETE("/api/environments", api.catalog.environments)
	g.GET("/api/sandboxes", api.catalog.sandboxes)
	g.PUT("/api/sandboxes", api.catalog.sandboxes)
	g.DELETE("/api/sandboxes", api.catalog.sandboxes)
	g.GET("/api/workflows", api.catalog.workflows)
	g.PUT("/api/workflows", api.catalog.workflows)
	g.GET("/api/workflows/:id", api.catalog.workflow)
	g.DELETE("/api/workflows/:id", api.catalog.workflow)
	g.GET("/api/workflows/:id/revisions", api.catalog.workflow)
	g.GET("/api/workflows/:id/revisions/:rev", api.catalog.workflow)
	g.POST("/api/workflows/:id/revisions/:rev/restore", api.catalog.workflow)
	g.POST("/api/workflows/:id/publish", api.catalog.workflow)
	g.GET("/api/workflows/:id/agents", api.catalog.workflow)
	g.PUT("/api/workflows/:id/agents", api.catalog.workflow)
	g.GET("/api/workflows/:id/executor-requirements", api.catalog.workflow)
	g.GET("/api/workflows/:id/skill-assets", api.catalog.workflow)
	g.POST("/api/workflows/:id/clone", api.catalog.workflow)
	g.GET("/api/workflow-metrics", api.runs.workflowMetrics)
	g.POST(insightIngestPath, api.insights.ingest)
	g.GET("/api/insights/v1/sources", api.insights.sources)
	g.POST("/api/insights/v1/sources", api.insights.sources)
	g.DELETE("/api/insights/v1/sources/:id", api.insights.revokeSource)
	g.GET("/api/insights/v1/tickets/:id/budget", api.insights.ticketBudget)
	g.GET("/api/insights/v1/tickets/:id/roi", api.insights.ticketROI)
	g.GET("/api/analytics", api.runs.analytics)
	g.GET("/api/observability/spec", api.observabilitySpec)
	g.POST("/api/otel/*path", api.otel)

	// --- knowledge base ---
	g.GET("/api/knowledge/settings", api.know.settings)
	g.PUT("/api/knowledge/settings", api.know.settings)
	g.POST("/api/knowledge/check", api.know.check)
	g.GET("/api/knowledge/sources", api.know.sources)
	g.POST("/api/knowledge/search", api.know.search)
	g.GET("/api/knowledge/document", api.know.document)
	g.GET("/api/knowledge/usage", api.know.usage)
	g.GET("/api/knowledge/candidates", api.know.candidates)
	g.GET("/api/knowledge/submissions", api.know.submissions)
	g.POST("/api/knowledge/submissions", api.know.submissions)
	g.GET("/api/knowledge/submissions/:id", api.know.submission)
	g.PUT("/api/knowledge/submissions/:id", api.know.submission)
	g.DELETE("/api/knowledge/submissions/:id", api.know.submission)
	g.POST("/api/knowledge/submissions/:id/publish", api.know.publish)
	g.POST("/api/knowledge/submissions/:id/reject", api.know.reject)

	// --- webuddy code review ---
	g.GET("/api/codereview/executors", api.codeReview.executors)
	g.GET("/api/codereview/reviews", api.codeReview.list)
	g.POST("/api/codereview/reviews", api.codeReview.create)
	g.POST("/api/codereview/reviews/run", api.codeReview.runAutomated)
	g.GET("/api/codereview/jobs/:jobId", api.codeReview.getJob)
	g.GET("/api/codereview/reviews/:id", api.codeReview.get)
	g.GET("/api/codereview/reviews/:id/diff", api.codeReview.fileDiff)
	g.GET("/api/codereview/reviews/:id/evidence-card", api.codeReview.evidenceCard)
	g.GET("/api/codereview/reviews/:id/rework-brief", api.codeReview.reworkBrief)
	g.POST("/api/codereview/reviews/:id/rereview", api.codeReview.rereview)
	g.POST("/api/codereview/reviews/:id/enrich", api.codeReview.enrich)
	g.POST("/api/codereview/reviews/:id/publish-pr-comment", api.codeReview.publishPRComment)
	g.POST("/api/codereview/reviews/:id/feedback", api.codeReview.saveFeedback)
	g.POST("/api/codereview/reviews/:id/blindspots/ack", api.codeReview.ackBlindSpots)
	g.POST("/api/codereview/reviews/:id/push-business-signoff", api.codeReview.pushBusinessSignoff)
	g.POST("/api/codereview/reviews/:id/pickup-receipt", api.codeReview.recordPickupReceipt)
	g.POST("/api/codereview/reviews/:id/eject", api.codeReview.ejectToCursor)
	g.POST("/api/codereview/reviews/:id/deliver-pr", api.codeReview.deliverPR)
	g.POST("/api/codereview/reviews/:id/merge-pr", api.codeReview.mergePR)
	g.POST("/api/codereview/reviews/:id/complete", api.codeReview.completeLocalDelivery)
	g.GET("/api/codereview/reviews/:id/patch", api.codeReview.exportPatch)
	g.GET("/api/codereview/summary", api.codeReview.summary)
	g.GET("/api/codereview/tmh-impact", api.codeReview.tmhImpactReport)

	// --- webuddy knowledge base & code graph ---
	g.GET("/api/webuddy/kb/repos", api.webuddyKB.repos)
	g.POST("/api/webuddy/kb/pick-folder", api.webuddyKB.pickFolder)
	g.POST("/api/webuddy/kb/import-local", api.webuddyKB.importLocal)
	g.POST("/api/webuddy/kb/import-archive", api.webuddyKB.importArchive)
	g.GET("/api/webuddy/kb/git-refs", api.webuddyKB.gitRefs)
	g.GET("/api/webuddy/kb/overview", api.webuddyKB.overview)
	g.POST("/api/webuddy/kb/scan", api.webuddyKB.scan)
	g.POST("/api/webuddy/kb/search", api.webuddyKB.search)
	g.GET("/api/webuddy/kb/file", api.webuddyKB.file)
	g.POST("/api/webuddy/kb/verify-evidence", api.webuddyKB.verifyEvidence)
	g.GET("/api/webuddy/kb/statecharts", api.webuddyKB.statecharts)
	g.POST("/api/webuddy/kb/impact", api.webuddyKB.impact)
	g.POST("/api/webuddy/kb/chain", api.webuddyKB.chain)
	g.GET("/api/webuddy/kb/questions", api.webuddyKB.questions)
	g.POST("/api/webuddy/kb/questions/ask", api.webuddyKB.askQuestion)
	g.POST("/api/webuddy/kb/questions/answer", api.webuddyKB.answerQuestion)
	g.POST("/api/webuddy/kb/confirm-page", api.webuddyKB.confirmPage)
	g.POST("/api/webuddy/kb/mcp", api.webuddyKB.mcp)
	g.GET("/api/webuddy/env/overview", api.webuddyEnv.overview)
	g.POST("/api/webuddy/env/probe", api.webuddyEnv.probe)
	g.POST("/api/webuddy/env/mount-kb", api.webuddyEnv.mountKB)
	g.POST("/api/webuddy/env/import-mcp", api.webuddyEnv.importMCP)
	g.POST("/api/webuddy/env/set-default-runner", api.webuddyEnv.setDefaultRunner)
	g.GET("/api/webuddy/env/project-readiness", api.webuddyEnv.projectReadiness)
	g.POST("/api/webuddy/env/auto-configure", api.webuddyEnv.autoConfigure)
	g.GET("/api/webuddy/selfheal/incidents", api.webuddyEnv.listSelfHealIncidents)
	g.POST("/api/webuddy/selfheal/scan", api.webuddyEnv.scanSelfHeal)
	g.POST("/api/webuddy/selfheal/incidents/:id/review", api.webuddyEnv.reviewSelfHealIncident)
	g.POST("/api/webuddy/sop/quick-create", api.webuddyEnv.sopQuickCreate)
	// --- multi-tenant & team collaboration ---
	g.GET("/api/tenants", api.webuddyEnv.listTenants)
	g.POST("/api/tenants", api.webuddyEnv.createTenant)
	g.POST("/api/tenants/switch", api.webuddyEnv.switchTenant)
	g.POST("/api/tenants/join", api.webuddyEnv.joinTenantByInvite)
	g.PUT("/api/tenants/:id", api.webuddyEnv.updateTenant)
	g.POST("/api/tenants/:id/invite/rotate", api.webuddyEnv.rotateTenantInvite)
	g.POST("/api/tenants/:id/members", api.webuddyEnv.upsertTenantMember)
	g.DELETE("/api/tenants/:id/members/:userId", api.webuddyEnv.removeTenantMember)
	g.POST("/api/tenants/:id/sops/:sopId/clone", api.webuddyEnv.clonePresetSOPToTenant)
	g.GET("/api/webuddy/kb/status", api.webuddyEnv.kbStatus)
	g.GET("/api/webuddy/kb/project-knowledge", api.webuddyEnv.projectKnowledge)
	g.POST("/api/webuddy/kb/batch-update", api.webuddyEnv.kbBatchUpdate)
	g.GET("/api/webuddy/kb/shared", api.webuddyEnv.listSharedKB)
	g.POST("/api/webuddy/kb/shared", api.webuddyEnv.publishSharedKB)
	g.POST("/api/webuddy/kb/shared/pin-baseline", api.webuddyEnv.pinSharedBaseline)
	g.POST("/api/webuddy/kb/shared/sync-project", api.webuddyEnv.syncProjectKBToShared)
	g.POST("/api/webuddy/kb/shared/:id/resolve-conflict", api.webuddyEnv.resolveSharedKBConflict)
	g.POST("/api/webuddy/kb/shared/:id/confirm", api.webuddyEnv.confirmSharedKB)
	g.POST("/api/webuddy/kb/shared/:id/revoke", api.webuddyEnv.revokeSharedKB)
	g.DELETE("/api/webuddy/kb/shared/:id", api.webuddyEnv.deleteSharedKB)
	// --- AWS-style hierarchical governance, RAM cross-tenant sharing & SOP/Skill releases ---
	g.POST("/api/webuddy/governance/delegate", api.webuddyEnv.governanceDelegateRole)
	g.GET("/api/webuddy/governance/shares", api.webuddyEnv.governanceListShares)
	g.POST("/api/webuddy/governance/shares", api.webuddyEnv.governanceCreateShare)
	g.DELETE("/api/webuddy/governance/shares/:id", api.webuddyEnv.governanceRevokeShare)
	g.GET("/api/webuddy/governance/sop-releases", api.webuddyEnv.governanceListSOPReleases)
	g.POST("/api/webuddy/governance/sop-releases", api.webuddyEnv.governanceSubmitSOPRelease)
	g.POST("/api/webuddy/governance/sop-releases/:id/approve", api.webuddyEnv.governanceApproveSOPRelease)
	g.PUT("/api/webuddy/governance/sop-pins", api.webuddyEnv.governanceSetSOPPin)
	g.GET("/api/webuddy/governance/audit", api.webuddyEnv.governanceListAudit)
	g.POST("/api/webuddy/kb/requirements", api.webuddyEnv.upsertRequirementDoc)
	g.GET("/api/webuddy/kb/requirements/conflicts", api.webuddyEnv.listRequirementConflicts)
	g.POST("/api/webuddy/projects/:id/upload-archive", api.webuddyEnv.uploadProjectArchive)
	g.GET("/api/webuddy/tasks/active", api.webuddyEnv.activeTasks)
	g.GET("/api/webuddy/preview/status", api.webuddyEnv.previewStatus)
	g.POST("/api/webuddy/preview/start", api.webuddyEnv.previewStart)
	g.POST("/api/webuddy/preview/stop", api.webuddyEnv.previewStop)
	g.Any("/app-preview/:projectId", api.webuddyEnv.previewProxy)
	g.Any("/app-preview/:projectId/*path", api.webuddyEnv.previewProxy)
	g.GET("/api/webuddy/preview/candidates/:candidateId/status", api.webuddyEnv.candidatePreviewStatus)
	g.POST("/api/webuddy/preview/candidates/:candidateId/launch", api.webuddyEnv.candidatePreviewLaunch)
	g.POST("/api/webuddy/preview/candidates/:candidateId/stop", api.webuddyEnv.candidatePreviewStop)
	g.POST("/api/webuddy/preview/candidates/:candidateId/reset", api.webuddyEnv.candidatePreviewReset)
	g.GET("/api/webuddy/builtin-agent/status", api.webuddyEnv.builtinStatus)
	g.PUT("/api/webuddy/builtin-agent/config", api.webuddyEnv.builtinSaveConfig)
	g.POST("/api/webuddy/builtin-agent/chat", api.webuddyKB.builtinChat)

	// --- webuddy AI automated testing & 5-step self-healing ---
	g.GET("/api/webuddy/autotest/overview", api.webuddyAutoTest.overview)
	g.GET("/api/webuddy/autotest/cases", api.webuddyAutoTest.listCases)
	g.GET("/api/webuddy/autotest/cases/:id", api.webuddyAutoTest.getCase)
	g.DELETE("/api/webuddy/autotest/cases/:id", api.webuddyAutoTest.deleteCase)
	g.POST("/api/webuddy/autotest/cases/generate", api.webuddyAutoTest.generateAndSolidifyCase)
	g.POST("/api/webuddy/autotest/cases/:id/run", api.webuddyAutoTest.runCaseHandler)
	g.POST("/api/webuddy/autotest/suites/run", api.webuddyAutoTest.runSuiteHandler)
	g.POST("/api/webuddy/autotest/cases/:id/inject-drift", api.webuddyAutoTest.injectUIDriftHandler)
	g.POST("/api/webuddy/autotest/cases/:id/rollback", api.webuddyAutoTest.rollbackCaseHandler)
	g.GET("/api/webuddy/autotest/runs", api.webuddyAutoTest.listRunsHandler)
	g.GET("/api/webuddy/autotest/runs/:id", api.webuddyAutoTest.getRunHandler)
	g.POST("/api/webuddy/autotest/runs/:id/create-issue", api.webuddyAutoTest.escalateRunToIssueHandler)
	g.GET("/api/webuddy/autotest/precedents", api.webuddyAutoTest.listPrecedentsHandler)
	g.GET("/api/webuddy/autotest/screenshots/:name", api.webuddyAutoTest.serveScreenshot)

	// --- runs ---
	g.GET("/api/runs", api.runs.runs)
	g.POST("/api/runs", api.runs.runs)
	g.GET("/api/runs/:id", api.runs.run)
	g.GET("/api/runs/:id/wait", api.runs.waitRun)
	g.DELETE("/api/runs/:id", api.runs.run)
	g.GET("/api/runs/:id/telemetry", api.runs.run)
	g.GET("/api/runs/:id/logs", api.runs.run)
	g.GET("/api/runs/:id/logs.txt", api.runs.run)
	g.POST("/api/runs/:id/workspace/takeover", api.runs.workspaceTakeover)
	g.POST("/api/runs/:id/workspace/release", api.runs.workspaceRelease)
	g.POST("/api/runs/:id/workspace/restore", api.runs.workspaceRestore)
	g.GET("/api/runs/:id/workspace/restore", api.runs.workspaceRestoreStatus)
	g.GET("/api/runs/:id/workspace/preparation", api.runs.workspacePreparation)
	g.POST("/api/runs/:id/workspace/preparation", api.runs.workspacePreparation)
	g.POST("/api/runs/:id/workspace/use", api.runs.workspaceActivity)
	g.PUT("/api/runs/:id/workspace/file", api.runs.workspaceWrite)
	g.POST("/api/runs/:id/workspace/terminal", api.runs.workspaceTerminal)
	g.POST("/api/runs/:id/browser", api.browser.browser)
	g.GET("/api/runs/:id/browser/stream", api.browser.stream)
	g.GET("/api/runs/:id/workspace", api.runs.runWorkspace)
	g.GET("/api/runs/:id/workspace/tree", api.runs.runWorkspace)
	g.GET("/api/runs/:id/workspace/file", api.runs.runWorkspace)
	g.GET("/api/runs/:id/workspace/log", api.runs.runWorkspace)
	g.GET("/api/runs/:id/workspace/commit", api.runs.runWorkspace)
	g.GET("/api/runs/:id/workspace/diff", api.runs.runWorkspace)
	g.GET("/api/runs/:id/workspace/search", api.runs.runWorkspace)
	g.POST("/api/runs/:id/signals", api.runs.run)
	g.GET("/api/runs/:id/artifacts/:name", api.runs.run)
	g.POST("/api/runs/:id/approve", api.runs.run)
	g.POST("/api/runs/:id/reject", api.runs.run)
	g.POST("/api/runs/:id/retry", api.runs.run)
	g.POST("/api/runs/:id/decline-retry", api.runs.run)
	g.POST("/api/runs/:id/cancel", api.runs.run)
	g.POST("/api/runs/:id/pause", api.runs.run)
	g.POST("/api/runs/:id/resume", api.runs.run)
	g.POST("/api/runs/:id/refresh-sop", api.runs.run)
	g.POST("/api/runs/:id/pass", api.runs.run)
	g.POST("/api/runs/:id/eval", api.runs.startRunEval)
	g.GET("/api/runs/:id/eval", api.runs.getRunEval)
	g.GET("/api/runs/:id/evals", api.runs.listRunEvals)
	g.GET("/api/runs/:id/eval/stream", api.runs.streamRunEval)
	g.POST("/api/runs/:id/eval/apply", api.runs.applyRunEval)
	g.POST("/api/runs/:id/create-pr", api.runs.createGitHubPR)
	g.POST("/api/runs/:id/merge-pr", api.runs.mergeGitHubPR)
	g.POST("/api/runs/:id/revert-pr", api.runs.revertGitHubPR)
	g.POST("/api/runs/:id/mark-delivered", api.runs.markRunPatchDelivered)
	g.GET("/api/runs/:id/preview", api.previews.runPreview)
	g.GET("/api/runs/:id/preview/download", api.previews.downloadRunPreview)
	g.PUT("/api/runs/:id/preview/backend", api.previews.updatePreviewBackend)
	g.POST("/api/runs/:id/preview/session", api.previews.runPreviewSession)
	g.DELETE("/api/runs/:id/preview/session/:sid", api.previews.deletePreviewSession)
	g.DELETE("/api/runs/:id/preview", api.previews.deletePreview)
	g.GET("/api/runs/:id/stream", api.stream.streamRun)

	// --- sync & schedule ---
	g.GET("/api/sync/config", api.syncAPI.syncConfig)
	g.PUT("/api/sync/config", api.syncAPI.syncConfig)
	g.POST("/api/sync/config", api.syncAPI.syncConfig)
	g.POST("/api/sync/now", api.syncAPI.syncNow)
	g.GET("/api/sync/logs", api.syncAPI.syncLogs)
	g.GET("/api/sync/status", api.syncAPI.syncStatus)
	g.POST("/api/sync/create", api.syncAPI.syncCreate)
	g.GET("/api/shared-schedule-tasks", api.schedule.sharedScheduleTasks)
	g.GET("/api/shared-schedule-tasks/:id/versions", api.schedule.sharedScheduleVersions)
	g.POST("/api/schedule-jobs/:id/publish", api.schedule.publishSharedSchedule)
	g.GET("/api/schedule-jobs", api.schedule.scheduleJobs)
	g.PUT("/api/schedule-jobs", api.schedule.scheduleJobs)
	g.POST("/api/schedule-jobs", api.schedule.scheduleJobs)
	// master 子树语义：非 DELETE（或 DELETE 之外的方法）落到 handler 末尾
	// http.NotFound（404 text），由 handler 内方法分派实现。
	g.Any("/api/schedule-jobs/:id", api.schedule.scheduleJob)
	g.POST("/api/schedule-jobs/:id/run", api.schedule.scheduleJobRun)
	g.POST("/api/schedule-jobs/:id/enabled", api.schedule.scheduleJobEnabled)
	g.GET("/api/schedule-job-executions", api.schedule.scheduleJobExecutions)
	g.GET("/api/schedule-job-executions/dashboard", api.schedule.scheduleJobExecutionDashboard)

	// --- runner management plane ---
	g.GET("/api/runners", api.runners.runners)
	g.POST("/api/runners/register", api.runners.runnerRegister)
	g.POST("/api/runners/deregister", api.runners.runnerDeregister)
	g.POST("/api/runners/disconnect", api.runners.runnerDisconnect)
	g.POST("/api/runners/bind-codes", api.runners.issueRunnerBindCode)
	g.GET("/api/runners/default", api.runners.runnerDefault)
	g.PUT("/api/runners/default", api.runners.runnerDefaultSet)
	g.DELETE("/api/runners/:id", api.runners.runnerRemove)
	g.PUT("/api/runners/:id/run-limit", api.runners.runnerRunLimitSet)
	g.GET("/api/runners/:id/maintenance", api.runners.runnerMaintenance)
	g.POST("/api/runners/:id/maintenance", api.runners.runnerMaintenance)
	g.POST("/api/runners/:id/models/probe", api.runners.probeRunnerModels)
	g.GET("/api/runners/:id/cli-config", api.runners.runnerCLIConfig)
	g.PUT("/api/runners/:id/cli-config", api.runners.runnerCLIConfig)
	g.POST("/api/runners/heartbeat", api.runners.runnerHeartbeat)
	g.GET("/api/runners/tasks", api.runners.runnerTasksCollection)
	g.POST("/api/runners/tasks", api.runners.runnerTasksCollection)
	g.POST("/api/runners/tasks/claim", api.runners.runnerTaskClaim)
	g.GET("/api/runners/tasks/:id", api.runners.runnerTaskGet)
	g.POST("/api/runners/tasks/:id/cancel", api.runners.runnerTaskCancel)
	g.POST("/api/runners/tasks/:id/start", api.runners.runnerTaskStart)
	g.POST("/api/runners/tasks/:id/lease/renew", api.runners.runnerTaskLeaseRenew)
	g.GET("/api/runners/tasks/:id/events", api.runners.runnerTaskEventsOut)
	g.POST("/api/runners/tasks/:id/events", api.runners.runnerTaskEventsIngest)
	g.POST("/api/runners/tasks/:id/complete", api.runners.runnerTaskComplete)
	g.GET("/api/runners/tasks/:id/control", api.runners.runnerTaskControl)
	g.PUT("/api/runners/runtimes", api.runners.runnerRuntimeStatus)
	g.POST("/api/runners/runtimes", api.runners.runnerRuntimeStatus)
	g.POST("/api/runners/runtimes/test", api.runners.runnerRuntimeTest)

	// Machine plane: this prefix is safe to exempt from gateway interactive
	// login. Public install assets are read-only; daemon APIs authenticate with
	// one-time bind codes or runner session tokens instead of a user identity.
	g.GET("/runners/install.sh", serveBindCLIScript)
	g.GET("/runners/install.ps1", serveBindCLIPS1)
	g.GET("/deploy/install.ps1", serveBindCLIPS1)
	g.GET("/runners/agentflow-runner", serveRunnerBinary)
	g.GET("/runners/agentflow-gate-mcp", serveGateMCPBinary)
	g.GET("/runners/webuddy-companion", serveCompanionBinary)
	g.GET("/runners/desktop", serveDesktopReleaseIndex)
	g.GET("/runners/desktop/:filename", serveDesktopReleaseArtifact)
	g.GET("/runners/health", api.health)
	g.GET("/runners/connect", api.runners.runnerControlConnect)
	g.POST("/runners/register", api.runners.runnerRegister)
	g.POST("/runners/deregister", api.runners.runnerDeregister)
	g.POST("/runners/disconnect", api.runners.runnerDisconnect)
	g.POST("/runners/heartbeat", api.runners.runnerHeartbeat)
	g.POST("/runners/tasks/claim", api.runners.runnerTaskClaim)
	g.POST("/runners/tasks/:id/start", api.runners.runnerTaskStart)
	g.POST("/runners/tasks/:id/lease/renew", api.runners.runnerTaskLeaseRenew)
	g.POST("/runners/tasks/:id/events", api.runners.runnerTaskEventsIngest)
	g.POST("/runners/tasks/:id/complete", api.runners.runnerTaskComplete)
	g.GET("/runners/tasks/:id/control", api.runners.runnerTaskControl)
	g.Any(knowledge.ProxyPath, api.know.proxyMCP)
	g.PUT("/runners/previews/:previewId/content", api.runners.runnerPreviewContent)
	g.POST("/runners/previews/:previewId/complete", api.runners.runnerPreviewComplete)
	g.GET("/runners/repo-archives/:repoId", api.runners.runnerRepoArchiveDownload)
	g.GET("/deploy/bind-cli.sh", serveBindCLIScript)
	g.GET("/deploy/agentflow-runner", serveRunnerBinary)
	g.GET("/deploy/agentflow-gate-mcp", serveGateMCPBinary)
	g.GET("/deploy/webuddy-companion", serveCompanionBinary)
	g.GET("/deploy/desktop", serveDesktopReleaseIndex)
	g.GET("/deploy/desktop/:filename", serveDesktopReleaseArtifact)
	g.GET("/start", api.onboarding.serveStartPage)
	g.GET("/start.js", api.onboarding.serveStartScript)
	mcpHandler := mcpserver.New(mcpserver.LocalInvoker{Handler: g}).HTTPHandler()
	g.Any("/mcp", func(c *gin.Context) {
		ctx := withConversationSession(c.Request.Context(), c.GetHeader(chatSessionHeader))
		mcpHandler.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
	})
	g.POST("/mcp/v2", api.webuddyMCPv2.handle)
	g.GET("/api/mcp/v2/audits", api.webuddyMCPv2.listAudits)
	g.POST("/internal/workspace-checkpoint", func(c *gin.Context) { e.HandleWorkspaceCheckpoint(c.Writer, c.Request) })
	g.POST(runnerWorkspaceRelayPath, handleRunnerWorkspaceRelay(e, runnerControls))
	g.POST("/internal/agent-tools/:token/mcp", api.handleAgentToolMCP)
	g.DELETE("/internal/agent-tools/:token/mcp", api.handleAgentToolMCP)
	asst.api = g
	d.api = g
	if d.schedule != nil {
		d.schedule.SetAssistantPrep(asst.prepareScheduleJob)
		d.schedule.SetAssistantSessionPrep(asst.runScheduleJobPromptResult)
	}
	static, _ := fs.Sub(webassets.Files, ".")
	g.NoRoute(func(c *gin.Context) {
		// master(net/http ServeMux 前缀挂载) 时代每个实体同时注册了
		// "/api/<entity>" 与 "/api/<entity>/" 两个模式，子树 handler 对
		// 空/多段 id 的返回不一致（405 JSON / 404 text / 401 JSON）。gin
		// 的精确路由会把这类请求全部交给 NoRoute，这里按 master 的
		// handler 语义复刻，保证行为等价。
		if masterTrailingSlashCompat(c, api) {
			return
		}
		// gin 预置 NoRoute 状态码为 404；studioFileServer 的 index 分支只写
		// body 不显式 WriteHeader，会继承该 404。先显式置 200，静态文件
		// 缺失时 FileServer 仍会以显式 WriteHeader(404) 覆盖。
		c.Status(http.StatusOK)
		studioFileServer(static).ServeHTTP(c.Writer, c.Request)
	})
	if startBackground != nil {
		startBackground(asst, api.runs)
	}
	return g
}

func schedulerEnabled() bool {
	raw := strings.TrimSpace(os.Getenv("AGENTFLOW_SCHEDULER_ENABLED"))
	if raw == "" {
		return true
	}
	enabled, err := strconv.ParseBool(raw)
	return err != nil || enabled
}

// serveBindCLIScript serves the machine-facing bind-cli installer so onboarding
// is a single copy-pasted curl command (个人 → 执行器 页面).
func serveBindCLIScript(c *gin.Context) {
	script := deployassets.BindCLIScript()
	if len(script) == 0 {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Content-Type", "text/x-shellscript; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	_, _ = c.Writer.Write(script)
}

var healthKBCache struct {
	mu        stdsync.Mutex
	checkedAt time.Time
	ok        bool
	reason    string
	source    string
}

func (s *Server) health(c *gin.Context) {
	healthKBCache.mu.Lock()
	if time.Since(healthKBCache.checkedAt) > 30*time.Second {
		svc := webuddykb.NewService()
		if s.webuddyKB != nil && s.webuddyKB.svc != nil {
			svc = s.webuddyKB.svc
		}
		healthKBCache.ok, healthKBCache.reason, healthKBCache.source = svc.HealthStatus()
		healthKBCache.checkedAt = time.Now()
	}
	kbOK, kbReason, kbSource := healthKBCache.ok, healthKBCache.reason, healthKBCache.source
	healthKBCache.mu.Unlock()
	payload := map[string]any{
		"status": "ok",
		"role":   "api",
		"pid":    os.Getpid(),
		"kb": map[string]any{
			"available": kbOK,
			"reason":    kbReason,
			"source":    kbSource,
		},
	}
	if ver := buildVersion(); ver != "" {
		payload["version"] = ver
	}
	if _, full := buildCommit(); full != "" {
		payload["commit"] = full
	}
	c.JSON(http.StatusOK, payload)
}

func (s *Server) capabilities(c *gin.Context) {
	c.JSON(http.StatusOK, map[string]any{
		"operations": application.PublicOperations(),
		"mcp": map[string]any{
			"streamableHttp": "/mcp",
			"stdioCommand":   "agentflow-mcp",
		},
	})
}

func (s *Server) openAPI(c *gin.Context) {
	c.Header("Content-Type", "application/yaml; charset=utf-8")
	c.Header("Cache-Control", "public, max-age=300")
	c.Status(http.StatusOK)
	_, _ = c.Writer.Write(apidocs.OpenAPI)
}

func (s *Server) bootstrap(c *gin.Context) {
	var projects []domain.Project
	var repositories []domain.Repository
	var agents []domain.AgentDefinition
	var rules []domain.RuleDefinition
	var skills []domain.SkillDefinition
	var mcpServers []domain.MCPServerDefinition
	var executors []domain.ExecutorDefinition
	var dockerfiles []domain.DockerfileDefinition
	var environments []domain.EnvironmentDefinition
	var sandboxes []domain.SandboxProfile
	var workflows []domain.WorkflowDefinition
	var syncConfig domain.SyncConfig
	var scheduleJobs []domain.ScheduleJob
	var users []domain.User
	var load stdsync.WaitGroup
	load.Add(14)
	go func() { defer load.Done(); projects = s.repo.Projects() }()
	go func() { defer load.Done(); repositories = s.repo.Repositories() }()
	go func() { defer load.Done(); agents = s.repo.Agents() }()
	go func() { defer load.Done(); rules = s.repo.Rules() }()
	go func() { defer load.Done(); skills = s.repo.Skills() }()
	go func() { defer load.Done(); mcpServers = s.repo.MCPServers() }()
	go func() { defer load.Done(); executors = repo.BuiltInExecutors() }()
	go func() { defer load.Done(); dockerfiles = s.repo.Dockerfiles() }()
	go func() { defer load.Done(); environments = s.repo.Environments() }()
	go func() { defer load.Done(); sandboxes = s.repo.Sandboxes() }()
	go func() { defer load.Done(); workflows = s.repo.Workflows() }()
	go func() { defer load.Done(); syncConfig = s.repo.SyncConfig() }()
	go func() {
		defer load.Done()
		scheduleJobs = s.schedule.visibleScheduleJobs(c.Request, s.repo.ScheduleJobs())
	}()
	go func() { defer load.Done(); users = s.repo.Users() }()
	load.Wait()
	businessDomains, err := s.repo.BusinessDomains()
	if err != nil {
		respond(c, err)
		return
	}
	var currentUserID int64
	if current, ok := s.requestUser(c.Request, true); ok {
		currentUserID = current.ID
	}
	var assistantDefaults domain.AssistantDefaults
	for _, user := range users {
		if user.ID == currentUserID {
			assistantDefaults = user.AssistantDefaults
			break
		}
	}
	mcpServers = domain.PublicMCPServers(withMarketIcons(visibleMCPServersForUser(mcpServers, currentUserID)))
	// Tenant isolation scoping for bootstrap payload
	projects = s.visibleProjectsForRequest(c.Request, projects)
	visibleProjSet := make(map[string]bool, len(projects))
	for _, p := range projects {
		visibleProjSet[p.ID] = true
	}
	if authRequired() {
		scopedRepos := make([]domain.Repository, 0, len(repositories))
		for _, rp := range repositories {
			if rp.ProjectID == "" || visibleProjSet[rp.ProjectID] {
				scopedRepos = append(scopedRepos, rp)
			}
		}
		repositories = scopedRepos

		scopedAgents := make([]domain.AgentDefinition, 0, len(agents))
		for _, ag := range agents {
			if ag.ProjectID == "" || visibleProjSet[ag.ProjectID] {
				scopedAgents = append(scopedAgents, ag)
			}
		}
		agents = scopedAgents

		scopedSandboxes := make([]domain.SandboxProfile, 0, len(sandboxes))
		for _, sb := range sandboxes {
			if sb.ProjectID == "" || visibleProjSet[sb.ProjectID] {
				scopedSandboxes = append(scopedSandboxes, sb)
			}
		}
		sandboxes = scopedSandboxes

		workflows = s.visibleWorkflowsForRequest(c.Request, workflows)
		users = s.visibleUsersForTenant(c.Request, users)
	}
	tenantSummaries, activeTenantID := s.webuddyEnv.buildTenantSummaries(c.Request)
	sharedModels := s.repo.SharedCodeBuddyModels()
	sponsoredModel := ""
	if len(sharedModels) > 0 {
		sponsoredModel = sharedModels[0]
	}
	c.JSON(200, map[string]any{
		"businessDomains": businessDomains, "projects": domain.PublicProjects(projects), "repositories": domain.PublicRepositories(repositories),
		"agents": catalogAgents(agents), "rules": rules, "skills": skills, "mcpServers": mcpServers,
		"executors": executors, "dockerfiles": dockerfiles, "environments": environments, "sandboxes": sandboxes,
		"workflows": workflows, "syncConfig": syncConfig, "scheduleJobs": scheduleJobs, "schedulerEnabled": schedulerEnabled(),
		"users":          domain.PublicUsers(users),
		"activeTenantId": activeTenantID,
		"tenants":        tenantSummaries,
		"storage":        s.repo.StorageInfo(),
		"capabilities":   map[string]bool{"docker": runtime.DockerReady()},
		// Set when users without their own CodeBuddy API Key can still chat
		// and run SOPs on the platform's shared key, limited to these models
		// (sponsoredModel is the default).
		"sponsoredModel":    sponsoredModel,
		"sponsoredModels":   sharedModels,
		"assistantDefaults": assistantDefaults,
		"gongfengHost":      config.GongfengHost(),
	})
}

func (s *Server) observabilitySpec(c *gin.Context) {
	c.JSON(200, runtime.ObservabilitySpec())
}

func (s *Server) otel(c *gin.Context) {
	if !strings.HasSuffix(strings.TrimRight(c.Param("path"), "/"), "/v1/traces") {
		http.NotFound(c.Writer, c.Request)
		return
	}
	if !isLoopbackAddr(c.Request.RemoteAddr) {
		c.JSON(http.StatusForbidden, map[string]string{"error": "otel collector is loopback-only"})
		return
	}
	body := io.Reader(c.Request.Body)
	if strings.EqualFold(c.GetHeader("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(c.Request.Body)
		if err != nil {
			c.JSON(400, map[string]string{"error": "invalid gzip body"})
			return
		}
		defer gz.Close()
		body = gz
	}
	raw, err := io.ReadAll(io.LimitReader(body, 16<<20))
	if err != nil {
		c.JSON(400, map[string]string{"error": "read otlp body"})
		return
	}
	accepted := s.engine.IngestOTLPTraces(observability.ParseOTLPTraces(raw))
	_ = accepted
	c.JSON(200, map[string]any{})
}

func isLoopbackAddr(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func catalogAgents(agents []domain.AgentDefinition) []domain.AgentDefinition {
	out := make([]domain.AgentDefinition, len(agents))
	for i, agent := range agents {
		out[i] = domain.AgentDefinition{
			ID: agent.ID, Name: agent.Name, Version: agent.Version, ProjectID: agent.ProjectID, Shared: agent.Shared,
			Description:     clipRunText(agent.Description, 160),
			ExecutorID:      agent.ExecutorID,
			Model:           agent.Model,
			Effort:          agent.Effort,
			Skills:          agent.Skills,
			Rules:           agent.Rules,
			MCPServers:      agent.MCPServers,
			PlatformMCP:     agent.PlatformMCP,
			KnowledgeBase:   agent.KnowledgeBase,
			ArtifactOutputs: agent.ArtifactOutputs,
			Verification:    agent.Verification,
			Loop:            domain.AgentLoopPolicy{Enabled: agent.Loop.Enabled, MaxIterations: agent.Loop.MaxIterations, OnExhausted: agent.Loop.OnExhausted},
			UpdatedAt:       agent.UpdatedAt,
		}
	}
	return out
}

// logging 记录每个 HTTP 请求（method/path/status/bytes/耗时），用于排查上传等问题。
func logging() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		log.Printf("[HTTP] %s %s -> %d (%d bytes, %s)",
			c.Request.Method, redactAgentToolPath(c.Request.URL.Path),
			c.Writer.Status(), c.Writer.Size(), time.Since(start).Truncate(time.Millisecond))
	}
}

// basicAuth 挂 runner 外网访问的 Basic 鉴权。
func basicAuth(user, pass string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// The runner machine plane has its own bind/session authentication and
		// must remain usable behind a gateway login or preview Basic Auth.
		if c.Request.URL.Path == insightIngestPath || strings.HasPrefix(c.Request.URL.Path, "/runners/") || strings.HasPrefix(c.Request.URL.Path, "/internal/agent-tools/") {
			c.Next()
			return
		}
		gotUser, gotPass, ok := c.Request.BasicAuth()
		userOK := subtle.ConstantTimeCompare([]byte(gotUser), []byte(user)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(gotPass), []byte(pass)) == 1
		if !ok || !userOK || !passOK {
			if strings.HasPrefix(c.Request.URL.Path, "/api/otel/") && isLoopbackAddr(c.Request.RemoteAddr) {
				c.Next()
				return
			}
			c.Header("WWW-Authenticate", `Basic realm="AgentFlow"`)
			c.JSON(http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			c.Abort()
			return
		}
		c.Next()
	}
}

func artifactMatchesBasenames(art domain.Artifact, names ...string) bool {
	ap := strings.ToLower(strings.TrimSpace(art.Path))
	an := strings.ToLower(strings.TrimSpace(art.Name))
	for _, n := range names {
		nl := strings.ToLower(n)
		stem := strings.TrimSuffix(nl, ".md")
		if ap == nl || strings.HasSuffix(ap, "/"+nl) || an == nl || (stem != nl && an == stem) {
			return true
		}
	}
	return false
}

// selectSettledRunKnowledgeArtifact picks the primary knowledge artifact to harvest into Shared KB:
// 1) latest non-empty knowledge.md / lessons-encoded.md for any settled run
// 2) for succeeded runs without a separate knowledge artifact, latest non-empty deliver.md/delivery.md,
// falling back to design.md so product/design SOP outputs are still archived in Shared KB.
func selectSettledRunKnowledgeArtifact(settled domain.Run) (*domain.Artifact, bool) {
	var lessonArt, deliverArt, designArt *domain.Artifact
	for i := range settled.Artifacts {
		art := settled.Artifacts[i]
		if strings.TrimSpace(art.Content) == "" {
			continue
		}
		if artifactMatchesBasenames(art, domain.KnowledgeArtifactBasename, "lessons-encoded.md") {
			cp := art
			lessonArt = &cp
			continue
		}
		if settled.Status != "succeeded" {
			continue
		}
		if artifactMatchesBasenames(art, "deliver.md", "delivery.md") {
			cp := art
			deliverArt = &cp
		} else if artifactMatchesBasenames(art, "design.md") {
			cp := art
			designArt = &cp
		}
	}
	if lessonArt != nil {
		return lessonArt, false
	}
	if deliverArt != nil {
		return deliverArt, true
	}
	if designArt != nil {
		return designArt, true
	}
	return nil, false
}
