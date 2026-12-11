package queue

import (
	"strings"
	"unicode/utf8"
)

// capHead keeps at most n leading bytes of s without splitting a rune.
func capHead(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// capTail keeps at most n trailing bytes of s without splitting a rune.
func capTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

// splitNUL splits git -z output, dropping empty items.
func splitNUL(s string) []string {
	var out []string
	for _, item := range strings.Split(s, "\x00") {
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}
