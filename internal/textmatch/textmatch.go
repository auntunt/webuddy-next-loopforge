// Package textmatch provides multilingual search shared by collab clients and servers.
package textmatch

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func Normalize(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0xff01 && r <= 0xff5e {
			r -= 0xfee0
		}
		return unicode.ToLower(r)
	}, s)
}

func Tokens(q string) []string {
	var tokens []string
	seen := make(map[string]bool)
	add := func(s string) {
		if !seen[s] && len(tokens) < 32 {
			tokens = append(tokens, s)
			seen[s] = true
		}
	}
	script := func(r rune) int {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul):
			return 1
		case unicode.IsDigit(r) || unicode.Is(unicode.Latin, r):
			return 2
		}
		return 0
	}
	runes := []rune(Normalize(q))
	for i := 0; i < len(runes) && len(tokens) < 32; {
		kind := script(runes[i])
		j := i + 1
		for j < len(runes) && script(runes[j]) == kind {
			j++
		}
		switch kind {
		case 1:
			if j == i+1 {
				add(string(runes[i]))
			}
			for k := i; k+1 < j && len(tokens) < 32; k++ {
				add(string(runes[k : k+2]))
			}
		case 2:
			if j-i >= 2 {
				add(string(runes[i:j]))
			}
		}
		i = j
	}
	return tokens
}

func Score(q string, fields ...string) int {
	q = Normalize(strings.TrimSpace(q))
	if q == "" {
		return 1
	}
	tokens := Tokens(q)
	var matched [32]bool
	score, count := 0, 0
	for i, field := range fields {
		w := 1
		if i == 0 {
			w = 3
		}
		f := Normalize(field)
		if strings.Contains(f, q) {
			score += 4 * w
		}
		for j, tok := range tokens {
			if strings.Contains(f, tok) {
				score += w
				if !matched[j] {
					matched[j] = true
					count++
				}
			}
		}
	}
	if len(tokens) >= 3 && count*2 < len(tokens) {
		return 0
	}
	return score
}

func Snippet(text, q string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	normalized := Normalize(text)
	idx := strings.Index(normalized, Normalize(strings.TrimSpace(q)))
	if idx < 0 {
		for _, token := range Tokens(q) {
			idx = strings.Index(normalized, token)
			if idx >= 0 {
				break
			}
		}
	}
	start := 0
	if idx > 0 {
		start = max(0, utf8.RuneCountInString(normalized[:idx])-min(24, maxRunes/3))
	}
	runes := []rune(text)
	end := min(len(runes), start+maxRunes)
	return string(runes[start:end])
}
