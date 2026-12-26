package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"agentflow/internal/domain"

	"github.com/gin-gonic/gin"
)

func TestDistillLoopBidirectionalTasteKBSync(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")

	var mu sync.Mutex
	serverAtoms := map[string]domain.TasteAtom{
		"taste_srv_1": {
			ID:        "taste_srv_1",
			ProjectID: "proj_ade",
			Dimension: "workflow",
			Title:     "Server WorkItem Lesson",
			Rule:      "交付前必须检查 TreeSHA 与确认 Challenge",
			Status:    "approved",
		},
	}
	publishedRuleID := ""
	publishedKBID := ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/taste/atoms":
			var body struct {
				ProjectID string             `json:"projectId"`
				Atoms     []domain.TasteAtom `json:"atoms"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, a := range body.Atoms {
				if a.ID == "" {
					a.ID = hashAtomID(a.Dimension, a.Rule)
				}
				if a.ProjectID == "" {
					a.ProjectID = body.ProjectID
				}
				serverAtoms[a.ID] = a
			}
			out := make([]domain.TasteAtom, 0, len(serverAtoms))
			for _, a := range serverAtoms {
				out = append(out, a)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "atoms": out})

		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/taste/report":
			out := make([]domain.TasteAtom, 0, len(serverAtoms))
			for _, a := range serverAtoms {
				out = append(out, a)
			}
			_ = json.NewEncoder(w).Encode(domain.TasteReport{
				ProjectID:    r.URL.Query().Get("projectId"),
				OverallScore: 72,
				Atoms:        out,
			})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/taste/distill-from-work-item":
			var body struct {
				WorkItemID string `json:"workItemId"`
				Note       string `json:"note"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			a := domain.TasteAtom{
				ID:               "taste_wi_distill",
				ProjectID:        "proj_ade",
				Dimension:        "anti_pattern",
				Title:            "Never bypass ABA confirm challenge",
				Rule:             body.Note,
				SourceTool:       "work_item",
				SourceWorkItemID: body.WorkItemID,
				Status:           "candidate",
			}
			serverAtoms[a.ID] = a
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "distilled": []domain.TasteAtom{a}, "count": 1})

		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/taste/publish":
			var body struct {
				AtomID        string `json:"atomId"`
				ProjectID     string `json:"projectId"`
				Scope         string `json:"scope"`
				Mandatory     bool   `json:"mandatory"`
				PromoteAsRule bool   `json:"promoteAsRule"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			a, ok := serverAtoms[body.AtomID]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"atom not found"}`))
				return
			}
			publishedKBID = "kb_from_taste_1"
			if body.PromoteAsRule {
				publishedRuleID = "rule_from_taste_1"
			}
			a.Status = "published"
			a.SharedKBID = publishedKBID
			a.RuleID = publishedRuleID
			serverAtoms[a.ID] = a
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            true,
				"atom":          a,
				"knowledgeItem": map[string]any{"id": publishedKBID, "title": a.Title, "content": a.Rule},
				"ruleId":        publishedRuleID,
			})

		case r.Method == http.MethodGet && r.URL.Path == "/api/webuddy/kb/shared":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/webuddy/kb/project-knowledge":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/rules":
			_, _ = w.Write([]byte(`{"rules":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := DefaultConfig()
	cfg.ServerURL = srv.URL
	cfg.APIToken = "tok_taste_loop"
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	gin.SetMode(gin.TestMode)
	r := NewServer(svc)

	// 1. Save a local curated atom via /api/v1/taste/atoms -> pushes to server & persists taste.json.
	atomReq, _ := json.Marshal(map[string]any{
		"projectId": "proj_ade",
		"dimension": "architecture",
		"title":     "Single ADE WorkItem Entity",
		"rule":      "禁止并存 Issue 与 CollabTopic 双实体状态机",
		"status":    "approved",
	})
	wAtom := httptest.NewRecorder()
	reqAtom := httptest.NewRequest(http.MethodPost, "/api/v1/taste/atoms", bytes.NewReader(atomReq))
	reqAtom.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wAtom, reqAtom)
	if wAtom.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/taste/atoms failed: %d %s", wAtom.Code, wAtom.Body.String())
	}
	var atomResp struct {
		OK   bool      `json:"ok"`
		Atom TasteAtom `json:"atom"`
	}
	if err := json.Unmarshal(wAtom.Body.Bytes(), &atomResp); err != nil || !atomResp.OK || atomResp.Atom.ID == "" {
		t.Fatalf("unexpected atomResp: %v %s", err, wAtom.Body.String())
	}

	// 2. GET /api/v1/taste/report syncs server atom ("taste_srv_1") into local taste.json.
	wRep := httptest.NewRecorder()
	r.ServeHTTP(wRep, httptest.NewRequest(http.MethodGet, "/api/v1/taste/report?projectId=proj_ade", nil))
	if wRep.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/taste/report failed: %d %s", wRep.Code, wRep.Body.String())
	}
	if !strings.Contains(wRep.Body.String(), "taste_srv_1") {
		t.Fatalf("expected server atom taste_srv_1 synced into report: %s", wRep.Body.String())
	}

	// 3. POST /api/v1/taste/distill-from-work-item pulls work-item lesson into local taste.json.
	wDistill := httptest.NewRecorder()
	reqDistill := httptest.NewRequest(http.MethodPost, "/api/v1/taste/distill-from-work-item", bytes.NewBufferString(`{"workItemId":"wi_42","note":"复审必须校对最新 TreeSHA"}`))
	reqDistill.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wDistill, reqDistill)
	if wDistill.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/taste/distill-from-work-item failed: %d %s", wDistill.Code, wDistill.Body.String())
	}
	storedAfterDistill, err := LoadTasteStore()
	if err != nil {
		t.Fatalf("LoadTasteStore after distill: %v", err)
	}
	foundInLocalStore := false
	for _, a := range storedAfterDistill {
		if a.ID == "taste_wi_distill" && a.SourceWorkItemID == "wi_42" {
			foundInLocalStore = true
		}
	}
	if !foundInLocalStore {
		t.Fatalf("expected taste_wi_distill merged into local taste.json, got %+v", storedAfterDistill)
	}

	// 4. POST /api/v1/taste/publish publishes local atom to SharedKB + RuleDefinition and updates taste.json.
	pubBody, _ := json.Marshal(map[string]any{
		"atomId":        atomResp.Atom.ID,
		"projectId":     "proj_ade",
		"scope":         "project",
		"mandatory":     true,
		"promoteAsRule": true,
	})
	wPub := httptest.NewRecorder()
	reqPub := httptest.NewRequest(http.MethodPost, "/api/v1/taste/publish", bytes.NewReader(pubBody))
	reqPub.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(wPub, reqPub)
	if wPub.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/taste/publish failed: %d %s", wPub.Code, wPub.Body.String())
	}
	var pubResp struct {
		OK            bool           `json:"ok"`
		Atom          TasteAtom      `json:"atom"`
		RuleID        string         `json:"ruleId"`
		KnowledgeItem map[string]any `json:"knowledgeItem"`
	}
	if err := json.Unmarshal(wPub.Body.Bytes(), &pubResp); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}
	if !pubResp.OK || pubResp.RuleID != "rule_from_taste_1" || pubResp.Atom.Status != "published" || pubResp.Atom.SharedKBID != "kb_from_taste_1" {
		t.Fatalf("unexpected publish response: %+v", pubResp)
	}

	// 5. Verify KB aggregation includes synced approved/published taste atoms.
	snips, warnings := svc.aggregateKB(t.Context(), "proj_ade", "")
	if len(warnings) > 0 {
		t.Fatalf("unexpected aggregateKB warnings: %v", warnings)
	}
	foundPublished := false
	foundDistilled := false
	for _, sn := range snips {
		if sn.ID == atomResp.Atom.ID && sn.Source == "taste" {
			foundPublished = true
		}
		if sn.ID == "taste_srv_1" && sn.Source == "taste" {
			foundDistilled = true
		}
	}
	if !foundPublished || !foundDistilled {
		t.Fatalf("expected published & server taste atoms in KB aggregation, got %+v", snips)
	}
}
