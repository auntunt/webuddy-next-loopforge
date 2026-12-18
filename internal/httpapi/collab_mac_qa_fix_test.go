package httpapi

import (
	"agentflow/internal/domain"
	"encoding/base64"
	"testing"
)

func TestCollabListTopicSourceCountExcludesArtifacts(t *testing.T) {
	h, store := collabTestServer(t)
	topic := collabDecode[domain.CollabTopic](t, collabRequest(t, h, "POST", "/api/collab/topics", map[string]string{
		"title":       "Artifact source count consistency",
		"projectId":   "p1",
		"docMarkdown": "verify source counts match between list and detail",
	}, 201))
	base := "/api/collab/topics/" + topic.ID

	// Upload 2 artifact sources (same convention as delivery artifacts) and 0 user sources.
	for _, name := range []string{"report_v1.md", "report_v2.md"} {
		collabRequest(t, h, "POST", base+"/sources", map[string]string{
			"fileName":      name,
			"mimeType":      "text/markdown",
			"contentBase64": base64.StdEncoding.EncodeToString([]byte("# " + name)),
			"caption":       "artifact:loop:" + name,
		}, 201)
	}

	listed, err := store.ListCollabTopics("p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 {
		t.Fatalf("expected 1 topic, got %d", len(listed))
	}
	if listed[0].SourceCount != 0 {
		t.Fatalf("expected list SourceCount=0 when only artifact: sources exist, got %d", listed[0].SourceCount)
	}
	if listed[0].LastActivityAt.IsZero() {
		t.Fatal("expected LastActivityAt to remain populated")
	}

	// Upload 1 regular user source; both list and detail should report 1.
	collabRequest(t, h, "POST", base+"/sources", map[string]string{
		"fileName":      "spec.txt",
		"mimeType":      "text/plain",
		"contentBase64": base64.StdEncoding.EncodeToString([]byte("user attachment")),
		"caption":       "需求附件",
	}, 201)

	listed, err = store.ListCollabTopics("p1")
	if err != nil {
		t.Fatal(err)
	}
	if listed[0].SourceCount != 1 {
		t.Fatalf("expected list SourceCount=1 after adding regular source, got %d", listed[0].SourceCount)
	}

	var det struct {
		Topic   domain.CollabTopic    `json:"topic"`
		Sources []domain.CollabSource `json:"sources"`
	}
	det = collabDecode[struct {
		Topic   domain.CollabTopic    `json:"topic"`
		Sources []domain.CollabSource `json:"sources"`
	}](t, collabRequest(t, h, "GET", base, nil, 200))
	if det.Topic.SourceCount != 1 || len(det.Sources) != 1 {
		t.Fatalf("expected detail SourceCount=1 and 1 visible source, got %d / %d", det.Topic.SourceCount, len(det.Sources))
	}
}
