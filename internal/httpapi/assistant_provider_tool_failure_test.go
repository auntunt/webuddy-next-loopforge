package httpapi

import (
	"context"
	"errors"
	"testing"
)

func TestProviderToolIncompatibilityIsActionableAndNotRetried(t *testing.T) {
	err := errors.New(`invalid_request_error: Unsupported custom tool: 'exec'. Only 'apply_patch' is supported.`)
	failure := classifyAssistantFailure(context.Background(), err)
	if failure.Code != "PROVIDER_TOOL_INCOMPATIBLE" || failure.Phase != "provider" || failure.Suggestion == "" {
		t.Fatalf("failure = %+v", failure)
	}
	if assistantResumeRecoverable(context.Background(), err) {
		t.Fatal("tool mismatch must not replay the full prompt in a fresh session")
	}
}
