package textmatch

import (
	"slices"
	"strings"
	"testing"
)

func TestTokens(t *testing.T) {
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"Git同步冲突", []string{"git", "同步", "步冲", "冲突"}},
		{"sync conflict 处理", []string{"sync", "conflict", "处理"}},
		{"Ｇｉｔ git x 中", []string{"git", "中"}},
	} {
		if got := Tokens(tc.q); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v", tc.q, got)
		}
	}
	if len(Tokens("一二三四五六七八九十甲乙丙丁戊己庚辛壬癸天地玄黄宇宙洪荒日月盈昃辰宿列张")) != 32 {
		t.Error("token cap")
	}
}
func TestScore(t *testing.T) {
	for _, tc := range []struct {
		q, text  string
		positive bool
	}{
		{"Git同步冲突", "Git 同步时出现冲突", true},
		{"数据库连接池超时", "完全无关的文本", false},
		{"数据库连接池超时", "数据库", false},
	} {
		if (Score(tc.q, tc.text) > 0) != tc.positive {
			t.Errorf("%s: %s", tc.q, tc.text)
		}
	}
	if Score("git", "Git", "git") != 20 {
		t.Error("field weights")
	}
	if !strings.Contains(Snippet(strings.Repeat("旧", 80)+"同步时出现冲突", "Git同步冲突", 12), "同步") {
		t.Error("snippet anchor")
	}
}
