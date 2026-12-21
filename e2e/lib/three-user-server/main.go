package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agentflow/internal/engine"
	"agentflow/internal/httpapi"
	"agentflow/internal/notification"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"

	"github.com/gin-gonic/gin"
)

type seedUser struct {
	Login    string `json:"login"`
	Password string `json:"password"`
	Name     string `json:"name"`
	Admin    bool   `json:"admin"`
}

type seedConfig struct {
	Users []seedUser `json:"users"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	seedPath := flag.String("seed", "", "optional JSON file with initial password users")
	workRoot := flag.String("work-root", "", "isolated workspace root")
	flag.Parse()

	if os.Getenv("AGENTFLOW_SESSION_SECRET") == "" {
		_ = os.Setenv("AGENTFLOW_SESSION_SECRET", "e2e-three-user-secret-0123456789abcdef0123456789abcdef")
	}
	if os.Getenv("AGENTFLOW_AUTH_REQUIRED") == "" {
		_ = os.Setenv("AGENTFLOW_AUTH_REQUIRED", "true")
	}
	if os.Getenv("WEBUDDY_SIGNUP_ENABLED") == "" {
		_ = os.Setenv("WEBUDDY_SIGNUP_ENABLED", "1")
	}

	root := strings.TrimSpace(*workRoot)
	if root == "" {
		var err error
		root, err = os.MkdirTemp("", "webuddy-e2e-server-*")
		if err != nil {
			log.Fatalf("mktemp: %v", err)
		}
		defer os.RemoveAll(root)
	}
	if os.Getenv("WEBUDDY_DATA_DIR") == "" {
		_ = os.Setenv("WEBUDDY_DATA_DIR", filepath.Join(root, "data"))
	}
	if os.Getenv("WEBUDDY_TEAM_KB_DIR") == "" {
		_ = os.Setenv("WEBUDDY_TEAM_KB_DIR", filepath.Join(root, "team_kb"))
	}

	store, err := repo.OpenTest()
	if err != nil {
		log.Fatalf("open test store: %v", err)
	}
	defer store.Close()

	seeded := make([]map[string]any, 0)
	if strings.TrimSpace(*seedPath) != "" {
		raw, err := os.ReadFile(*seedPath)
		if err != nil {
			log.Fatalf("read seed: %v", err)
		}
		var cfg seedConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			log.Fatalf("decode seed: %v", err)
		}
		for _, u := range cfg.Users {
			acc, err := store.CreateLocalAccount(u.Login, u.Password, u.Admin)
			if err != nil {
				log.Fatalf("register %s: %v", u.Login, err)
			}
			stored, ok := store.User(acc.ID)
			if !ok {
				log.Fatalf("user %s missing after register", u.Login)
			}
			if strings.TrimSpace(u.Name) != "" {
				stored.ChineseName = strings.TrimSpace(u.Name)
			}
			if u.Admin {
				stored.PlatformRole = "admin"
			} else {
				stored.PlatformRole = ""
			}
			if err := store.PutUser(stored); err != nil {
				log.Fatalf("update user %s: %v", u.Login, err)
			}
			seeded = append(seeded, map[string]any{
				"id":          stored.ID,
				"loginName":   stored.LoginName,
				"chineseName": stored.ChineseName,
				"admin":       u.Admin,
			})
		}
	}

	gin.SetMode(gin.ReleaseMode)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	eng := engine.New(store, runtime.NewManager(filepath.Join(root, "workspaces")))
	syncSvc := tracker.NewService()
	notifSvc := notification.New(store)
	handler, bg := httpapi.NewWithNotificationsAndBackground(ctx, store, eng, syncSvc, "", "", notifSvc, httpapi.BackgroundOptions{})
	defer bg.Stop()

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("listen %s: %v", *addr, err)
	}
	baseURL := "http://" + ln.Addr().String()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}()

	ready, _ := json.Marshal(map[string]any{
		"baseUrl": baseURL,
		"users":   seeded,
	})
	fmt.Printf("READY %s\n", string(ready))
	_ = os.Stdout.Sync()

	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Fatalf("serve: %v", err)
	}
}
