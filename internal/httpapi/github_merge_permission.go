package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

func githubMergePermissionReason(allowed bool) string {
	if allowed {
		return ""
	}
	return "当前 GitHub 账号没有上游仓库的合并权限，PR 已提交，请等待仓库维护者审核合并"
}

// Check with the same credential and target used for merging; a public PR is
// readable even when the caller cannot merge it. Unknown permissions fail closed.
func githubRepositoryMergePermission(ctx context.Context, apiBase, token, owner, repo string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/%s", apiBase, owner, repo), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("暂时无法确认 GitHub 合并权限，请稍后重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("无法确认 GitHub 合并权限（HTTP %d），请检查令牌对上游仓库的访问权限", resp.StatusCode)
	}
	var data struct {
		Permissions *struct {
			Push     bool `json:"push"`
			Admin    bool `json:"admin"`
			Maintain bool `json:"maintain"`
		} `json:"permissions"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&data); err != nil || data.Permissions == nil {
		return false, fmt.Errorf("GitHub 未返回仓库权限，暂不能确认是否可以合并")
	}
	return data.Permissions.Push || data.Permissions.Admin || data.Permissions.Maintain, nil
}
