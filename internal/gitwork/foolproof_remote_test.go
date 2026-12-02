package gitwork

import (
	"context"
	"testing"
	"time"
)

func TestFlexibleGitHTTPURLBlocksSSRFAndNormalizesGiteeGitHub(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1:18929/api/projects",
		"http://localhost:3306/db",
		"http://sub.localhost/a/b",
		"http://169.254.169.254/latest/meta-data",
		"http://[::1]:8080/a/b",
		"http://0.0.0.0/a/b",
		"https://metadata.google.internal/computeMetadata/v1",
		"https://github.com/torvalds",
		"https://gitee.com/mindspore",
		"https://user:secret@gitee.com/a/b.git",
	}
	for _, raw := range blocked {
		if got, name, err := FlexibleGitHTTPURL(raw); err == nil {
			t.Errorf("FlexibleGitHTTPURL(%q) unexpectedly succeeded: remote=%q name=%q", raw, got, name)
		}
	}

	// Same GitHub/Gitee profile-only rejection on strict HTTPSRepositoryURL.
	for _, raw := range []string{"https://github.com/torvalds", "https://gitee.com/mindspore"} {
		if got, name, err := HTTPSRepositoryURL(raw); err == nil {
			t.Errorf("HTTPSRepositoryURL(%q) unexpectedly succeeded: remote=%q name=%q", raw, got, name)
		}
	}

	// Legitimate LAN self-hosted Git + Gitee/GitLab browser URL normalization.
	valid := []struct {
		raw        string
		wantRemote string
		wantName   string
	}{
		{
			raw:        "https://gitee.com/mindspore/mindspore/tree/master/docs",
			wantRemote: "https://gitee.com/mindspore/mindspore.git",
			wantName:   "mindspore",
		},
		{
			raw:        "https://gitee.com/mindspore/mindspore/blob/master/README.md",
			wantRemote: "https://gitee.com/mindspore/mindspore.git",
			wantName:   "mindspore",
		},
		{
			raw:        `git clone "https://gitee.com/mindspore/mindspore.git"`,
			wantRemote: "https://gitee.com/mindspore/mindspore.git",
			wantName:   "mindspore",
		},
		{
			raw:        "http://192.168.1.50:3000/team/demo/-/tree/main/src",
			wantRemote: "http://192.168.1.50:3000/team/demo",
			wantName:   "demo",
		},
	}
	for _, tc := range valid {
		gotRemote, gotName, err := FlexibleGitHTTPURL(tc.raw)
		if err != nil {
			t.Errorf("FlexibleGitHTTPURL(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if gotRemote != tc.wantRemote || gotName != tc.wantName {
			t.Errorf("FlexibleGitHTTPURL(%q) = (%q, %q), want (%q, %q)", tc.raw, gotRemote, gotName, tc.wantRemote, tc.wantName)
		}
	}
}

func TestDetectRemoteDefaultBranchBoundedTimeoutOnUnreachableSSH(t *testing.T) {
	start := time.Now()
	// RFC 5737 blackhole address + SSH must never hang beyond the 4s probe timeout.
	got := DetectRemoteDefaultBranch(context.Background(), "git@192.0.2.1:owner/repo.git")
	elapsed := time.Since(start)
	if got != "" {
		t.Fatalf("expected empty branch for unreachable host, got %q", got)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("DetectRemoteDefaultBranch hung for %v (must finish within 6s)", elapsed)
	}
}
