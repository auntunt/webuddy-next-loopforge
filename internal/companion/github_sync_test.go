package companion

import (
	"testing"
)

func TestParseGHAuthStatus(t *testing.T) {
	sample := `github.com
  ✓ Logged in to github.com account auntunt (keyring)
  - Active account: true
  - Git operations protocol: https
  - Token: gho_************************************
  - Token scopes: 'gist', 'read:org', 'repo', 'workflow'
`
	st := parseGHAuthStatus(sample)
	if !st.Installed || !st.Authenticated || st.Login != "auntunt" {
		t.Fatalf("unexpected gh status: %+v", st)
	}
	if len(st.Scopes) != 4 || st.Scopes[0] != "gist" || st.Scopes[2] != "repo" {
		t.Fatalf("unexpected scopes: %+v", st.Scopes)
	}
}
