package main

import "testing"

// tagged 返回带较全元数据的歌曲（用于元数据完整度比较）。
func taggedSong(path, format string, size int64, dur float64) Song {
	return Song{
		Path: path, Format: format, Size: size, Duration: dur,
		Title: "歌X", Artist: "歌手X", Album: "专辑X", Year: "2020", Track: "1", Disc: "1",
		HasCover: true,
	}
}

func TestDupPrecedesQualityTier(t *testing.T) {
	// 带全元数据的 320kbps MP3 vs 无元数据的 FLAC：音质档优先，保留 FLAC。
	mp3 := Song{Path: "/m/a.mp3", Format: "mp3", Size: 9_600_000, Duration: 240} // 320kbps
	flac := Song{Path: "/m/b.flac", Format: "flac", Size: 30_000_000, Duration: 240}
	if !dupPrecedes(flac, mp3, "quality") {
		t.Error("flac should beat tagged mp3 in quality mode")
	}
	if dupPrecedes(mp3, flac, "quality") {
		t.Error("mp3 should not precede flac in quality mode")
	}
	// m4a 归有损档：两个有损文件按码率比较。
	m4a := Song{Path: "/m/c.m4a", Format: "m4a", Size: 20_000_000, Duration: 240} // ~667kbps
	if !dupPrecedes(m4a, mp3, "quality") {
		t.Error("higher bitrate m4a should beat 320kbps mp3")
	}
}

func TestDupPrecedesQualityCloseSmaller(t *testing.T) {
	// 两个 44.1k/16bit FLAC，码率相差 <10%：质量相近 → 保留较小文件。
	small := Song{Path: "/m/a.flac", Format: "flac", Size: 9_500_000, Duration: 300, SampleRate: 44100, BitDepth: 16} // ~253kbps
	big := Song{Path: "/m/b.flac", Format: "flac", Size: 10_000_000, Duration: 300, SampleRate: 44100, BitDepth: 16}  // ~266kbps
	if !dupPrecedes(small, big, "quality") {
		t.Error("quality-close should keep smaller file")
	}
	// 码率相差 ≥10%：保留较大（高码率）文件。
	small2 := Song{Path: "/m/c.flac", Format: "flac", Size: 10_000_000, Duration: 300, SampleRate: 44100, BitDepth: 16} // ~266kbps
	big2 := Song{Path: "/m/d.flac", Format: "flac", Size: 20_000_000, Duration: 300, SampleRate: 44100, BitDepth: 16}  // ~533kbps
	if !dupPrecedes(big2, small2, "quality") {
		t.Error("15% bitrate gap should keep higher-bitrate file")
	}
	if dupPrecedes(small2, big2, "quality") {
		t.Error("lower-bitrate file should not precede")
	}
}

func TestDupPrecedesSampleRateAndDepth(t *testing.T) {
	// 同为 FLAC：96kHz/24bit 优先于 44.1kHz/16bit（先比采样率）。
	hi := Song{Path: "/m/a.flac", Format: "flac", Size: 10_000_000, Duration: 300, SampleRate: 96000, BitDepth: 24}
	lo := Song{Path: "/m/b.flac", Format: "flac", Size: 30_000_000, Duration: 300, SampleRate: 44100, BitDepth: 16}
	if !dupPrecedes(hi, lo, "quality") {
		t.Error("96kHz should beat 44.1kHz")
	}
	// 同采样率不同位深：24bit 优先。
	d24 := Song{Path: "/m/c.flac", Format: "flac", Size: 10_000_000, Duration: 300, SampleRate: 44100, BitDepth: 24}
	d16 := Song{Path: "/m/d.flac", Format: "flac", Size: 20_000_000, Duration: 300, SampleRate: 44100, BitDepth: 16}
	if !dupPrecedes(d24, d16, "quality") {
		t.Error("24bit should beat 16bit at same sample rate")
	}
}

func TestDupPrecedesMetadataFallback(t *testing.T) {
	// 质量无法分胜负（同格式、规格未知、码率相近）时比元数据完整度。
	rich := Song{Path: "/m/a.flac", Format: "flac", Size: 9_000_000, Duration: 300}
	rich.Title, rich.Artist, rich.Album, rich.Year, rich.Track = "歌X", "歌手X", "专辑X", "2020", "1"
	rich.HasCover = true
	plain := Song{Path: "/m/b.flac", Format: "flac", Size: 9_500_000, Duration: 300} // 略大
	if !dupPrecedes(rich, plain, "quality") {
		t.Error("richer metadata should win when quality undecided")
	}
	// metadata 模式：元数据多者优先，即使文件更小。
	if !dupPrecedes(rich, plain, "metadata") {
		t.Error("metadata mode should prefer richer tags")
	}
}

func TestDupPrecedesSizeMode(t *testing.T) {
	// 大小优先：最小文件胜出，即使无元数据、格式有损。
	tiny := Song{Path: "/m/a.mp3", Format: "mp3", Size: 3_000_000, Duration: 300}
	huge := Song{Path: "/m/b.flac", Format: "flac", Size: 30_000_000, Duration: 300, Title: "歌X", Artist: "歌手X"}
	if !dupPrecedes(tiny, huge, "size") {
		t.Error("size mode should keep smallest file")
	}
	// 大小相同再比元数据。
	s1 := Song{Path: "/m/c.flac", Format: "flac", Size: 5_000_000, Duration: 300}
	s2 := Song{Path: "/m/d.flac", Format: "flac", Size: 5_000_000, Duration: 300, Title: "歌X"}
	if !dupPrecedes(s2, s1, "size") {
		t.Error("equal size should fall back to metadata")
	}
}

func TestDupPrecedesPathTieBreak(t *testing.T) {
	// 完全相同的歌曲：按路径字典序稳定选择。
	a := Song{Path: "/m/a.flac", Format: "flac", Size: 10_000_000, Duration: 300}
	b := Song{Path: "/m/b.flac", Format: "flac", Size: 10_000_000, Duration: 300}
	if !dupPrecedes(a, b, "quality") {
		t.Error("identical songs: smaller path should win")
	}
	if dupPrecedes(b, a, "quality") {
		t.Error("tie-break must be antisymmetric")
	}
}

func TestDupDirPrecedesModes(t *testing.T) {
	// quality 模式：歌曲多的目录优先。
	a := dupDirStat{dir: "/m/A", count: 2, meta: 10, size: 40_000_000, bitrate: 1600}
	b := dupDirStat{dir: "/m/B", count: 1, meta: 7, size: 30_000_000, bitrate: 1000}
	if !dupDirPrecedes(a, b, "quality") {
		t.Error("quality dir mode should prefer more songs")
	}
	// 数量相同再比平均码率（不相近时）。
	c := dupDirStat{dir: "/m/C", count: 1, meta: 5, size: 20_000_000, bitrate: 1000}
	d := dupDirStat{dir: "/m/D", count: 1, meta: 5, size: 30_000_000, bitrate: 500}
	if !dupDirPrecedes(c, d, "quality") {
		t.Error("higher avg bitrate dir should win when counts equal")
	}
	// size 模式：总大小小的目录优先。
	if !dupDirPrecedes(c, d, "size") {
		t.Error("size dir mode should prefer smaller total size")
	}
	// metadata 模式：元数据多的目录优先。
	e := dupDirStat{dir: "/m/E", count: 1, meta: 8, size: 50_000_000}
	f := dupDirStat{dir: "/m/F", count: 2, meta: 5, size: 30_000_000}
	if !dupDirPrecedes(e, f, "metadata") {
		t.Error("metadata dir mode should prefer richer metadata")
	}
}

func TestFormatQualityTier(t *testing.T) {
	for _, f := range []string{"flac", "FLAC", "dsf", "dff", "wav", "aiff", "ape"} {
		if formatQualityTier(f) != 2 {
			t.Errorf("tier(%s)=%d want 2", f, formatQualityTier(f))
		}
	}
	for _, f := range []string{"mp3", "ogg", "m4a", "mp4", "wma", "oga", "unknown"} {
		if formatQualityTier(f) != 1 {
			t.Errorf("tier(%s)=%d want 1", f, formatQualityTier(f))
		}
	}
}

func TestBitrateNear(t *testing.T) {
	if !bitrateNear(253, 266) {
		t.Error("5% gap should be near")
	}
	if bitrateNear(266, 533) {
		t.Error("100% gap should not be near")
	}
	if bitrateNear(0, 300) {
		t.Error("unknown bitrate should not be near")
	}
}
