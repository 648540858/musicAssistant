package main

import (
	"path/filepath"
	"testing"
)

// 回归：歌曲级音质推荐与专辑级目录推荐冲突时，删除全部推荐项后不应仍有重复残留。
func TestDuplicatesTrackAndAlbumRecommendationConsistent(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手X/专辑A/歌1.mp3": testMP3("歌1", "歌手X", "专辑A"),
		"歌手X/专辑A/歌2.mp3": testMP3("歌2", "歌手X", "专辑A"),
		"歌手X/专辑B/歌1.mp3": testMP3("歌1", "歌手X", "专辑A"),
		"歌手X/专辑B/歌2.mp3": testMP3("歌2", "歌手X", "专辑A"),
	})
	// 让专辑保留目录为 专辑A（整体码率更高），但歌1 单独音质最好的是 专辑B 中的副本。
	sizes := map[string]int64{
		"歌手X/专辑A/歌1.mp3": 3_000_000,
		"歌手X/专辑A/歌2.mp3": 8_000_000,
		"歌手X/专辑B/歌1.mp3": 4_000_000,
		"歌手X/专辑B/歌2.mp3": 2_000_000,
	}
	for _, rel := range []string{"歌手X/专辑A/歌1.mp3", "歌手X/专辑A/歌2.mp3", "歌手X/专辑B/歌1.mp3", "歌手X/专辑B/歌2.mp3"} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		s, ok := a.Index.Songs[p]
		if !ok {
			t.Fatalf("missing scanned song: %s", p)
		}
		s.Size = sizes[rel]
		s.Duration = 100
		s.Format = "mp3"
		s.SampleRate = 44100
		s.BitDepth = 16
		s.HasCover = true
		a.Index.Songs[p] = s
	}
	j := dupRegFetch(t, a)
	if dupRegContains(j, "") {
		t.Fatalf("unexpected empty path in groups")
	}
	groups, _, tt, at, ok := dupCacheGet()
	if !ok || tt != 2 || at != 1 {
		t.Fatalf("cache stats = ok:%v track:%d album:%d groups:%+v", ok, tt, at, groups)
	}
	rec := dupRecommendedPaths(groups)
	if len(rec) != 2 {
		t.Fatalf("recommended delete = %v, want 2 files from non-keep album dir", rec)
	}
	resp := dupRegDeleteBatch(t, a, rec)
	if errs, _ := resp["errors"].([]any); len(errs) > 0 {
		t.Fatalf("delete errors: %v", errs)
	}
	// 删除后重新检测（模拟刷新）：不应再出现重复歌曲或重复专辑。
	j2 := dupRegFetch(t, a)
	if got, _ := j2["total"].(float64); got != 0 {
		t.Fatalf("duplicates remain after deleting recommended files: total=%v groups=%+v", got, j2["groups"])
	}
	// 保留目录内的两个文件仍在。
	for _, keep := range []string{"歌手X/专辑A/歌1.mp3", "歌手X/专辑A/歌2.mp3"} {
		p := filepath.Join(root, filepath.FromSlash(keep))
		if _, ok := a.Index.Songs[p]; !ok {
			t.Fatalf("kept song missing from index: %s", p)
		}
	}
}

// 回归：部分删除后缓存应按当前策略重新计算 Keep/KeepDir/Delete，
// 不能出现 Keep 为空而其余副本全部被推荐删除的情况。
func TestDupCacheRemoveRecomputesRecommendations(t *testing.T) {
	dupCacheClear()
	defer dupCacheClear()
	dupCacheSet([]dupGroup{
		{
			Kind: "track", Key: "t",
			Songs: []SongBrief{
				{Path: "/lib/a/1.mp3", Size: 3000, Format: "mp3"},
				{Path: "/lib/b/1.mp3", Size: 2000, Format: "mp3"},
				{Path: "/lib/c/1.mp3", Size: 1000, Format: "mp3"},
			},
			Keep:   "/lib/a/1.mp3",
			Delete: []string{"/lib/b/1.mp3", "/lib/c/1.mp3"},
		},
		{
			Kind: "album", Key: "a",
			Songs: []SongBrief{
				{Path: "/lib/dirA/1.mp3", Size: 3000, Format: "mp3"},
				{Path: "/lib/dirB/1.mp3", Size: 2000, Format: "mp3"},
				{Path: "/lib/dirC/1.mp3", Size: 1000, Format: "mp3"},
			},
			KeepDir: "/lib/dirC",
			Delete:  []string{"/lib/dirA/1.mp3", "/lib/dirB/1.mp3"},
		},
	}, "size")

	// 删除歌曲组原保留项与专辑组原保留目录中的文件。
	dupCacheRemovePaths([]string{"/lib/a/1.mp3", "/lib/dirC/1.mp3"})
	groups, _, tt, at, ok := dupCacheGet()
	if !ok || tt != 1 || at != 1 {
		t.Fatalf("cache stats after remove = ok:%v track:%d album:%d", ok, tt, at)
	}
	var track, album *dupGroup
	for i := range groups {
		g := &groups[i]
		if g.Kind == "track" {
			track = g
		} else {
			album = g
		}
	}
	if track == nil || album == nil {
		t.Fatalf("missing groups after remove: %+v", groups)
	}
	if track.Keep != "/lib/c/1.mp3" {
		t.Errorf("track.Keep=%q want /lib/c/1.mp3", track.Keep)
	}
	if len(track.Delete) != 1 || track.Delete[0] != "/lib/b/1.mp3" {
		t.Errorf("track.Delete=%v want [/lib/b/1.mp3]", track.Delete)
	}
	if album.KeepDir != "/lib/dirB" {
		t.Errorf("album.KeepDir=%q want /lib/dirB", album.KeepDir)
	}
	if len(album.Delete) != 1 || album.Delete[0] != "/lib/dirA/1.mp3" {
		t.Errorf("album.Delete=%v want [/lib/dirA/1.mp3]", album.Delete)
	}
}
