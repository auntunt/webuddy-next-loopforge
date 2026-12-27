package httpapi

import (
	"os"
	"strconv"
	"strings"
)

// teamFullAccessEnabled reports whether initial team-wide full-permissions
// collaboration mode is enabled (AGENTFLOW_TEAM_FULL_ACCESS=true).
//
// When enabled, every authenticated non-guest, non-disabled user automatically
// joins DefaultTenantID ("default") with full project read/write/create/preview/
// review/signoff capabilities so teammates never hit 403 ACL walls during early
// team collaboration. Human Writer != Reviewer checks in work_items_review.go
// remain strictly enforced so two-person signoff stays meaningful.
func teamFullAccessEnabled() bool {
	v, err := strconv.ParseBool(strings.TrimSpace(os.Getenv("AGENTFLOW_TEAM_FULL_ACCESS")))
	return err == nil && v
}
