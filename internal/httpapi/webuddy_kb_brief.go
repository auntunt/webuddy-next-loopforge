package httpapi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"agentflow/internal/domain"
)

type kbProjectBrief struct {
	Name         string   `json:"name"`
	Summary      string   `json:"summary"`
	TechStack    []string `json:"techStack"`
	Integrations []string `json:"integrations"`
}

var (
	reMDHeading = regexp.MustCompile(`^#{1,6}\s+`)
	reMDLink    = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reMDBadge   = regexp.MustCompile(`!\[[^\]]*\]\([^)]+\)`)
	reCodeTick  = regexp.MustCompile("`([^`]+)`")
)

func readSmallTextFile(path string, maxBytes int64) string {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi.Size() > maxBytes {
		buf := make([]byte, maxBytes)
		n, _ := f.Read(buf)
		return string(buf[:n])
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func extractReadmeSummary(repoPath string) string {
	candidates := []string{
		"README.zh-CN.md",
		"README.md",
		"readme.md",
		"docs/README.md",
	}
	for _, rel := range candidates {
		raw := readSmallTextFile(filepath.Join(repoPath, rel), 16*1024)
		if raw == "" {
			continue
		}
		lines := strings.Split(raw, "\n")
		inCode := false
		var paras []string
		for _, ln := range lines {
			t := strings.TrimSpace(ln)
			if strings.HasPrefix(t, "```") {
				inCode = !inCode
				continue
			}
			if inCode || t == "" || strings.HasPrefix(t, "<") || strings.HasPrefix(t, "---") || strings.HasPrefix(t, "|") {
				continue
			}
			t = reMDBadge.ReplaceAllString(t, "")
			t = reMDLink.ReplaceAllString(t, "$1")
			t = reCodeTick.ReplaceAllString(t, "$1")
			t = strings.TrimSpace(strings.TrimLeft(t, ">- *"))
			if strings.HasPrefix(ln, "#") {
				t = strings.TrimSpace(reMDHeading.ReplaceAllString(t, ""))
				// Skip generic headings like "Overview" or repo slug alone
				if len([]rune(t)) < 8 {
					continue
				}
			}
			if len([]rune(t)) >= 12 {
				paras = append(paras, t)
				if len(paras) >= 2 || len([]rune(strings.Join(paras, " "))) >= 90 {
					break
				}
			}
		}
		if len(paras) > 0 {
			s := strings.Join(paras, " ")
			runes := []rune(s)
			if len(runes) > 150 {
				s = string(runes[:149]) + "…"
			}
			return s
		}
	}
	return ""
}

func buildKBProjectBrief(repoPath string, proj *domain.Project, repoRec *domain.Repository) kbProjectBrief {
	brief := kbProjectBrief{}
	if proj != nil {
		brief.Name = strings.TrimSpace(proj.Name)
		brief.Summary = strings.TrimSpace(proj.Description)
	}
	if brief.Name == "" && repoPath != "" {
		brief.Name = filepath.Base(strings.TrimRight(repoPath, "/"))
	}

	techSet := map[string]bool{}
	intSet := map[string]bool{}
	addTech := func(s string) {
		if s != "" {
			techSet[s] = true
		}
	}
	addInt := func(s string) {
		if s != "" {
			intSet[s] = true
		}
	}

	if repoRec != nil && strings.TrimSpace(repoRec.CloneURL) != "" {
		u := strings.ToLower(repoRec.CloneURL)
		switch {
		case strings.Contains(u, "github.com"):
			addInt("GitHub 代码仓库")
		case strings.Contains(u, "gitlab"):
			addInt("GitLab 代码仓库")
		case strings.Contains(u, "gitee.com"):
			addInt("Gitee 代码仓库")
		default:
			addInt("远程 Git 仓库")
		}
	}

	if repoPath == "" {
		brief.TechStack = kbSortedKeys(techSet)
		brief.Integrations = kbSortedKeys(intSet)
		return brief
	}

	// Scan root + common 1-level subdirectories (server, client, web, frontend, backend, api, app)
	scanDirs := []string{repoPath}
	if entries, err := os.ReadDir(repoPath); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			switch strings.ToLower(e.Name()) {
			case "server", "backend", "api", "client", "web", "frontend", "app", "chatbot", "service", "services":
				scanDirs = append(scanDirs, filepath.Join(repoPath, e.Name()))
			}
		}
	}

	var pkgDesc string
	var signalCorpus strings.Builder

	for _, dir := range scanDirs {
		// 1. package.json (Node / React / Vue / Express / DB / SDKs)
		if raw := readSmallTextFile(filepath.Join(dir, "package.json"), 64*1024); raw != "" {
			addTech("Node.js")
			signalCorpus.WriteString("\n" + raw)
			var pkg struct {
				Description     string            `json:"description"`
				Dependencies    map[string]string `json:"dependencies"`
				DevDependencies map[string]string `json:"devDependencies"`
			}
			if json.Unmarshal([]byte(raw), &pkg) == nil {
				if pkgDesc == "" && strings.TrimSpace(pkg.Description) != "" {
					pkgDesc = strings.TrimSpace(pkg.Description)
				}
				allDeps := map[string]bool{}
				for k := range pkg.Dependencies {
					allDeps[strings.ToLower(k)] = true
				}
				for k := range pkg.DevDependencies {
					allDeps[strings.ToLower(k)] = true
				}
				if allDeps["react"] {
					addTech("React")
				}
				if allDeps["vue"] {
					addTech("Vue")
				}
				if allDeps["next"] {
					addTech("Next.js")
				}
				if allDeps["vite"] {
					addTech("Vite")
				}
				if allDeps["typescript"] {
					addTech("TypeScript")
				}
				if allDeps["express"] {
					addTech("Express")
				}
				if allDeps["fastify"] {
					addTech("Fastify")
				}
				if allDeps["koa"] {
					addTech("Koa")
				}
				if allDeps["tailwindcss"] {
					addTech("Tailwind CSS")
				}
				if allDeps["better-sqlite3"] || allDeps["sqlite3"] {
					addTech("SQLite")
				}
				if allDeps["pg"] || allDeps["postgres"] {
					addTech("PostgreSQL")
					addInt("PostgreSQL 数据库")
				}
				if allDeps["mysql"] || allDeps["mysql2"] {
					addTech("MySQL")
					addInt("MySQL 数据库")
				}
				if allDeps["redis"] || allDeps["ioredis"] {
					addTech("Redis")
					addInt("Redis 缓存")
				}
				if allDeps["playwright"] || allDeps["@playwright/test"] {
					addTech("Playwright")
				}
				if allDeps["openai"] || allDeps["@anthropic-ai/sdk"] || allDeps["@google/genai"] {
					addInt("大模型 API (LLM)")
				}
				if allDeps["nodemailer"] {
					addInt("邮件服务 (SMTP)")
				}
				if allDeps["axios"] || allDeps["node-fetch"] {
					// only mark external HTTP if other integration signals exist
				}
			}
		}

		// 2. go.mod
		if raw := readSmallTextFile(filepath.Join(dir, "go.mod"), 64*1024); raw != "" {
			addTech("Go")
			signalCorpus.WriteString("\n" + raw)
			low := strings.ToLower(raw)
			if strings.Contains(low, "gin-gonic/gin") {
				addTech("Gin")
			}
			if strings.Contains(low, "gorm.io/gorm") {
				addTech("GORM")
			}
			if strings.Contains(low, "sqlite") {
				addTech("SQLite")
			}
			if strings.Contains(low, "postgres") || strings.Contains(low, "pgx") {
				addTech("PostgreSQL")
				addInt("PostgreSQL 数据库")
			}
			if strings.Contains(low, "go-sql-driver/mysql") || strings.Contains(low, "gorm.io/driver/mysql") {
				addTech("MySQL")
				addInt("MySQL 数据库")
			}
			if strings.Contains(low, "go-redis") {
				addTech("Redis")
				addInt("Redis 缓存")
			}
		}

		// 3. Python
		if raw := readSmallTextFile(filepath.Join(dir, "pyproject.toml"), 32*1024) + "\n" + readSmallTextFile(filepath.Join(dir, "requirements.txt"), 32*1024); strings.TrimSpace(raw) != "" {
			addTech("Python")
			signalCorpus.WriteString("\n" + raw)
			low := strings.ToLower(raw)
			if strings.Contains(low, "fastapi") {
				addTech("FastAPI")
			}
			if strings.Contains(low, "django") {
				addTech("Django")
			}
			if strings.Contains(low, "flask") {
				addTech("Flask")
			}
			if strings.Contains(low, "sqlalchemy") {
				addTech("SQLAlchemy")
			}
		}

		// 4. Java / Maven / Gradle
		if raw := readSmallTextFile(filepath.Join(dir, "pom.xml"), 32*1024); raw != "" {
			addTech("Java")
			if strings.Contains(strings.ToLower(raw), "spring-boot") {
				addTech("Spring Boot")
			}
		}

		// 5. Docker / Compose / Env signals
		if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err == nil {
			addTech("Docker")
		}
		for _, envFile := range []string{".env.example", ".env.sample", "compose.yaml", "docker-compose.yml", "README.md", "README.zh-CN.md"} {
			if raw := readSmallTextFile(filepath.Join(dir, envFile), 24*1024); raw != "" {
				signalCorpus.WriteString("\n" + raw)
			}
		}
	}

	// Detect external integrations from config/docs corpus (never exposing secrets)
	corpus := strings.ToLower(signalCorpus.String())
	integrationRules := []struct {
		label string
		pats  []string
	}{
		{"企业微信 / WeCom", []string{"wecom", "qyapi.weixin.qq.com", "wechat_work", "wemanage", "企微"}},
		{"飞书 / Lark", []string{"feishu", "open.feishu.cn", "larksuite"}},
		{"钉钉 / DingTalk", []string{"dingtalk", "oapi.dingtalk.com"}},
		{"大模型 API (LLM)", []string{"openai_api_key", "deepseek_api_key", "anthropic_api_key", "gemini_api_key", "dashscope", "llm_base_url"}},
		{"OCR / 票据识别", []string{"ocr", "invoice_ocr", "baidu_ocr", "tencent_ocr", "发票识别"}},
		{"对象存储 (S3 / OSS / COS)", []string{"aws_s3", "s3_bucket", "aliyun_oss", "oss_bucket", "cos_bucket", "minio"}},
		{"OAuth / SSO 登录", []string{"oauth", "oidc", "sso_", "github_client_id"}},
		{"邮件服务 (SMTP)", []string{"smtp_host", "smtp_port", "mail_host"}},
		{"Webhook / 外部回调", []string{"webhook_url", "callback_url", "notify_url"}},
		{"MCP 协议接入", []string{"/mcp/v2", "mcp_token", "modelcontextprotocol"}},
	}
	for _, rule := range integrationRules {
		for _, p := range rule.pats {
			if strings.Contains(corpus, p) {
				addInt(rule.label)
				break
			}
		}
	}

	if brief.Summary == "" {
		if s := extractReadmeSummary(repoPath); s != "" {
			brief.Summary = s
		} else if pkgDesc != "" {
			brief.Summary = pkgDesc
		}
	}

	brief.TechStack = kbSortedKeys(techSet)
	brief.Integrations = kbSortedKeys(intSet)
	return brief
}

func kbSortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return []string{}
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
