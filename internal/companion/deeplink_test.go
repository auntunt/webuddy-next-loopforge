package companion

import (
	"testing"
)

func TestParseDeepLink(t *testing.T) {
	act, err := ParseDeepLink("webuddy://eject?ticketId=ISS-12&projectId=proj_1&reviewId=rev_9&branch=feat%2Ffix-1&baseBranch=main&tool=cursor&line=42&file=internal%2Fapp.go")
	if err != nil {
		t.Fatalf("ParseDeepLink failed: %v", err)
	}
	if act.Action != "eject" {
		t.Fatalf("expected action eject, got %q", act.Action)
	}
	if act.TicketID != "ISS-12" || act.ProjectID != "proj_1" || act.ReviewID != "rev_9" {
		t.Fatalf("unexpected IDs: %+v", act)
	}
	if act.Branch != "feat/fix-1" || act.BaseBranch != "main" {
		t.Fatalf("unexpected branches: %+v", act)
	}
	if act.Tool != "cursor" || act.Line != 42 || act.File != "internal/app.go" {
		t.Fatalf("unexpected editor target: %+v", act)
	}

	wakeAct, err := ParseDeepLink("webuddy://wake?path=%2Ftmp%2Fwt&tool=claude&terminal=true&prompt=fix+bug")
	if err != nil {
		t.Fatalf("ParseDeepLink wake failed: %v", err)
	}
	if wakeAct.Action != "wake" || wakeAct.Path != "/tmp/wt" || wakeAct.Tool != "claude" || !wakeAct.Terminal || wakeAct.Prompt != "fix bug" {
		t.Fatalf("unexpected wake action: %+v", wakeAct)
	}

	if _, err := ParseDeepLink("https://example.com/eject"); err == nil {
		t.Fatal("expected error for non-webuddy scheme")
	}
	if _, err := ParseDeepLink("webuddy://unknown?x=1"); err == nil {
		t.Fatal("expected error for unknown action")
	}
}
