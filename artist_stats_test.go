package main

import "testing"

func TestArtistStats(t *testing.T) {
	a := App{}
	a.Index.Songs = map[string]Song{
		"/m/a1.mp3": {Path: "/m/a1.mp3", Artist: "周杰伦", Album: "叶惠美", HasCover: true, Updated: 10},
		"/m/a2.mp3": {Path: "/m/a2.mp3", Artist: "周杰伦", Album: "叶惠美", Updated: 20},
		"/m/a3.mp3": {Path: "/m/a3.mp3", Artist: "周杰伦", Album: "范特西", HasCover: true, Updated: 5},
		"/m/b1.mp3": {Path: "/m/b1.mp3", Artist: "", HasCover: true, Updated: 3},
		"/m/b2.mp3": {Path: "/m/b2.mp3", Artist: "  ", Album: "X", Updated: 1},
		"/m/c1.mp3": {Path: "/m/c1.mp3", Artist: "王菲", Album: "", Updated: 7},
	}
	got := artistStats(&a)
	if len(got) != 3 {
		t.Fatalf("expected 3 artist rows, got %d: %+v", len(got), got)
	}
	// 周杰伦: 3 songs, 2 albums, cover from the newest song that has one.
	// 王菲: 1 song, empty album counted as 未知专辑. 未知歌手 last.
	if got[0].Key != "周杰伦" || got[0].Name != "周杰伦" {
		t.Errorf("row0 = %+v, want 周杰伦", got[0])
	}
	if got[0].Songs != 3 || got[0].Albums != 2 {
		t.Errorf("周杰伦 songs/albums = %d/%d, want 3/2", got[0].Songs, got[0].Albums)
	}
	if got[0].CoverPath != "/m/a1.mp3" || got[0].CoverT != 10 {
		t.Errorf("周杰伦 cover = %s@%d, want /m/a1.mp3@10", got[0].CoverPath, got[0].CoverT)
	}
	if got[1].Key != "王菲" || got[1].Songs != 1 || got[1].Albums != 1 {
		t.Errorf("row1 = %+v, want 王菲 1 song 1 album", got[1])
	}
	if got[2].Key != "__unknown__" || got[2].Name != "未知歌手" || got[2].Songs != 2 || got[2].Albums != 2 {
		t.Errorf("row2 = %+v, want 未知歌手 2 songs 2 albums", got[2])
	}
	if got[2].CoverPath != "/m/b1.mp3" || got[2].CoverT != 3 {
		t.Errorf("未知歌手 cover = %s@%d, want /m/b1.mp3@3", got[2].CoverPath, got[2].CoverT)
	}
}

func TestArtistStatsEmpty(t *testing.T) {
	a := App{}
	got := artistStats(&a)
	if len(got) != 0 {
		t.Fatalf("expected empty result, got %+v", got)
	}
}