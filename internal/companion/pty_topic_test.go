package companion

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPTYSessionsListByTopicAndStartForTopic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_HOME", t.TempDir())
	t.Setenv("WEBUDDY_COMPANION_DISABLE_KEYRING", "1")
	dir := t.TempDir()
	svc, err := NewService(Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.PTYs.CloseAll()

	router := NewServer(svc)
	payload := map[string]any{
		"topicId":  "ct_topic_alpha",
		"path":     dir,
		"tool":     "shell",
		"syncDrop": false,
	}
	raw, _ := json.Marshal(payload)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/pty/sessions", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("start pty status=%d body=%s", rec.Code, rec.Body.String())
	}
	var started struct {
		OK      bool              `json:"ok"`
		Session PTYSessionSummary `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	if !started.OK || started.Session.TopicID != "ct_topic_alpha" || started.Session.ID == "" {
		t.Fatalf("unexpected started session: %+v", started)
	}

	// Filter by topicId returns only matching session.
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/pty/sessions?topicId=ct_topic_alpha", nil))
	var listed struct {
		OK       bool                `json:"ok"`
		Sessions []PTYSessionSummary `json:"sessions"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if !listed.OK || len(listed.Sessions) != 1 || listed.Sessions[0].ID != started.Session.ID {
		t.Fatalf("unexpected topic sessions: %+v", listed)
	}

	// Unrelated topic returns empty list.
	rec3 := httptest.NewRecorder()
	router.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/pty/sessions?topicId=ct_other", nil))
	var other struct {
		Sessions []PTYSessionSummary `json:"sessions"`
	}
	_ = json.Unmarshal(rec3.Body.Bytes(), &other)
	if len(other.Sessions) != 0 {
		t.Fatalf("expected 0 sessions for other topic, got %+v", other.Sessions)
	}
}
