package main

import "testing"

func TestNormTitlePreservesBalancedBrackets(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"我热恋的故乡（我的故乡并不美）", "我热恋的故乡（我的故乡并不美）"},
		{"我热恋的故乡（来自专辑《我热恋的故乡》）", "我热恋的故乡（来自专辑《我热恋的故乡》）"},
		{"心雨（Live）", "心雨（Live）"},
		{"我热恋的故乡 (DJ版)", "我热恋的故乡 (DJ版)"},
		{"【01】歌曲名", "【01】歌曲名"},
		{"《平凡之路》", "平凡之路"},
		{"（歌名）", "歌名"},
		{"【【歌名】】", "歌名"},
		{"《歌名》（Live）", "《歌名》（Live）"},
		{" - 歌曲名 - ", "歌曲名"},
		{"- 歌曲名", "歌曲名"},
		{"歌名 - ", "歌名"},
		{"", ""},
		{"（）", ""},
	}
	for _, c := range cases {
		if got := normTitle(c.in); got != c.want {
			t.Errorf("normTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
