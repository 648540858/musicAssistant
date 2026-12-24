package main

import (
	"strings"
	"testing"
)

func TestIsVolumePath(t *testing.T) {
	cases := []struct {
		p    string
		want bool
	}{
		{"/vol1/music", true},
		{"/vol1/1000/音乐", true},
		{"/vol1", true},
		{"/vol", false},
		{"/volume-fake/x", false},
		{"/vol1x", false},
		{"/etc", false},
		{"/tmp/music", false},
		{"vol1/music", false},
		{"", false},
	}
	for _, c := range cases {
		if got := isVolumePath(c.p); got != c.want {
			t.Errorf("isVolumePath(%q)=%v want %v", c.p, got, c.want)
		}
	}
}

func TestSanitizeLibraryRoots(t *testing.T) {
	if _, err := sanitizeLibraryRoots(nil); err == nil {
		t.Error("empty list should fail")
	}
	if _, err := sanitizeLibraryRoots([]string{"music"}); err == nil || !strings.Contains(err.Error(), "以 / 开头") {
		t.Errorf("relative path should fail: %v", err)
	}
	if _, err := sanitizeLibraryRoots([]string{"/etc"}); err == nil || !strings.Contains(err.Error(), "存储卷") {
		t.Errorf("/etc should fail: %v", err)
	}
	if _, err := sanitizeLibraryRoots([]string{"/volume-fake/x"}); err == nil || !strings.Contains(err.Error(), "存储卷") {
		t.Errorf("/volume-fake should fail: %v", err)
	}
	missing := "/vol1/definitely-missing-dir"
	if _, err := sanitizeLibraryRoots([]string{missing}); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Errorf("missing dir should fail: %v", err)
	}
}

func TestNormalizeLibraryRoots(t *testing.T) {
	got := normalizeLibraryRoots([]string{" /vol1/music ", "/vol1/music", "", ".", "/", "/vol2//music"})
	want := []string{"/vol1/music", "/vol2/music"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("normalize got=%v want=%v", got, want)
	}
}
