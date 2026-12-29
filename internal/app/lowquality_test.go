package app

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func lqHasTag(tags []string, want string) bool {
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}

func TestLowQualityVersionTagSplit(t *testing.T) {
	cases := []struct {
		title string
		base  string
		tag   string
	}{
		{"晴天 (DJ版)", "晴天", "dj"},
		{"晴天 - DJ舞曲", "晴天", "dj"},
		{"晴天 (串烧)", "晴天", "medley"},
		{"晴天 (Mashup)", "晴天", "medley"},
		{"晴天 (Medley)", "晴天", "medley"},
		{"晴天 (Remix)", "晴天", "remix"},
	}
	for _, tc := range cases {
		v := dupParseVersion(tc.title, "")
		if v.BaseTitle != tc.base {
			t.Errorf("%q base=%q want %q", tc.title, v.BaseTitle, tc.base)
		}
		if !lqHasTag(v.Tags, tc.tag) {
			t.Errorf("%q tags=%v want %q", tc.title, v.Tags, tc.tag)
		}
	}
	if v := dupParseVersion("晴天 (DJ版)", ""); v.Label != "DJ版" {
		t.Errorf("dj label=%q", v.Label)
	}
	if v := dupParseVersion("晴天 (串烧)", ""); v.Label != "串烧" {
		t.Errorf("medley label=%q", v.Label)
	}
}

func lqTestSong(path, title, artist, format string, size int64, duration float64, sampleRate int) Song {
	return Song{
		Path: path, Title: title, Artist: artist, Format: format,
		Size: size, Duration: duration, SampleRate: sampleRate,
	}
}

func lqTestApp(t *testing.T, songs []Song, filters []string) *App {
	t.Helper()
	a := &App{
		DataDir: t.TempDir(),
		Settings: AppSettings{
			LowQualityFilters: cloneStringSlice(filters),
		},
	}
	a.Index = Index{Songs: map[string]Song{}}
	for _, s := range songs {
		a.Index.Songs[s.Path] = s
	}
	return a
}

func lqReasonCodes(it lowQualityItem) []string {
	out := make([]string, 0, len(it.Reasons))
	for _, r := range it.Reasons {
		out = append(out, r.Code)
	}
	return out
}

func lqHasCode(it lowQualityItem, code string) bool {
	for _, r := range it.Reasons {
		if r.Code == code {
			return true
		}
	}
	return false
}

func TestLowQualityAnalyze(t *testing.T) {
	defer lowQualityCacheClear()
	songs := []Song{
		lqTestSong("/lib/best.flac", "晴天", "周杰伦", "flac", 40_000_000, 240, 44100),
		lqTestSong("/lib/low.mp3", "晴天", "周杰伦", "mp3", 1_200_000, 100, 22050),
		lqTestSong("/lib/short_dj.mp3", "晴天 (DJ版)", "周杰伦", "mp3", 480_000, 30, 44100),
		lqTestSong("/lib/medley.mp3", "串烧联唱", "歌手甲", "mp3", 3_200_000, 200, 44100),
		lqTestSong("/lib/live.flac", "晴天 (Live)", "周杰伦", "flac", 40_000_000, 240, 44100),
		lqTestSong("/lib/unknown.mp3", "未知时长", "歌手乙", "mp3", 100_000, 0, 0),
	}
	// 码率边界：127 kbps 命中，128 kbps 不命中。
	songs = append(songs,
		lqTestSong("/lib/127.mp3", "边界127", "歌手丙", "mp3", 1_587_500, 100, 44100),
		lqTestSong("/lib/128.mp3", "边界128", "歌手丁", "mp3", 1_600_000, 100, 44100),
	)
	a := lqTestApp(t, songs, defaultLowQualityFilters)
	res := lowQualityAnalyze(a, a.currentLowQualityFilters())
	byPath := map[string]lowQualityItem{}
	for _, it := range res.Items {
		byPath[it.Path] = it
	}
	if _, ok := byPath["/lib/best.flac"]; ok {
		t.Errorf("best flac should not be flagged: %+v", byPath["/lib/best.flac"])
	}
	if _, ok := byPath["/lib/unknown.mp3"]; ok {
		t.Errorf("unknown duration/size song should not be flagged")
	}
	if _, ok := byPath["/lib/128.mp3"]; ok {
		t.Errorf("128kbps should not be low_bitrate")
	}
	if it, ok := byPath["/lib/127.mp3"]; !ok || !lqHasCode(it, lqCodeLowBitrate) {
		t.Errorf("127kbps should be low_bitrate: %+v", it)
	}
	low, ok := byPath["/lib/low.mp3"]
	if !ok {
		t.Fatalf("low.mp3 not flagged")
	}
	for _, code := range []string{lqCodeLowBitrate, lqCodeLowSampleRate, lqCodeWorseQuality, lqCodeShortDuration} {
		if !lqHasCode(low, code) {
			t.Errorf("low.mp3 missing reason %s: %v", code, lqReasonCodes(low))
		}
	}
	shortDJ, ok := byPath["/lib/short_dj.mp3"]
	if !ok {
		t.Fatalf("short_dj.mp3 not flagged")
	}
	for _, code := range []string{lqCodeDJ, lqCodeShortDuration, lqCodeWorseQuality} {
		if !lqHasCode(shortDJ, code) {
			t.Errorf("short_dj missing reason %s: %v", code, lqReasonCodes(shortDJ))
		}
	}
	if !lqHasCode(shortDJ, lqCodeDJ) {
		t.Errorf("dj reason missing")
	}
	medley, ok := byPath["/lib/medley.mp3"]
	if !ok || !lqHasCode(medley, lqCodeMedley) {
		t.Errorf("medley missing: %+v", medley)
	}
	if _, ok := byPath["/lib/live.flac"]; ok {
		t.Errorf("live.flac should not be flagged with default filters")
	}
	if res.Summary.TotalSongs != len(res.Items) || res.Summary.Counts[lqCodeDJ] == 0 {
		t.Errorf("summary=%+v", res.Summary)
	}

	// 仅开启 live：只显示带 Live 标签的歌曲。
	liveRes := lowQualityAnalyze(a, []string{lqCodeLive})
	if len(liveRes.Items) != 1 || liveRes.Items[0].Path != "/lib/live.flac" {
		t.Fatalf("live filter items=%+v", liveRes.Items)
	}
	// 全部取消：无结果。
	emptyRes := lowQualityAnalyze(a, []string{})
	if len(emptyRes.Items) != 0 {
		t.Errorf("empty filters items=%d", len(emptyRes.Items))
	}
}

func TestLowQualitySettingsAndAPI(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	defer lowQualityCacheClear()

	req := httptest.NewRequest("GET", "/api/settings/lowquality", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("GET lowquality settings status=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Filters  []string                 `json:"filters"`
		Options  []lowQualityFilterOption `json:"options"`
		Defaults []string                 `json:"defaults"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Filters, ",") != strings.Join(defaultLowQualityFilters, ",") {
		t.Errorf("default filters=%v", got.Filters)
	}
	if len(got.Options) == 0 || len(got.Defaults) == 0 {
		t.Errorf("missing options/defaults")
	}

	req = httptest.NewRequest("POST", "/api/settings/lowquality", strings.NewReader(`{"filters":["medley","dj","dj"]}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("POST settings status=%d body=%s", w.Code, w.Body.String())
	}
	if gotF := a.currentLowQualityFilters(); strings.Join(gotF, ",") != "dj,medley" {
		t.Errorf("saved filters=%v", gotF)
	}
	// 保存其它音频设置不得丢失低质选项。
	req = httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(`{"preview_bitrate":128}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("POST audio status=%d body=%s", w.Code, w.Body.String())
	}
	if gotF := a.currentLowQualityFilters(); strings.Join(gotF, ",") != "dj,medley" {
		t.Errorf("filters wiped by audio save=%v", gotF)
	}
	// 显式空数组持久化后重启仍保持关闭。
	req = httptest.NewRequest("POST", "/api/settings/lowquality", strings.NewReader(`{"filters":[]}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("POST empty filters status=%d body=%s", w.Code, w.Body.String())
	}
	if gotF := a.currentLowQualityFilters(); len(gotF) != 0 || gotF == nil {
		t.Errorf("empty filters after save=%#v", gotF)
	}
	a2 := initApp([]string{root}, a.DataDir, []string{"qq", "kugou"}, "", "missing", "")
	if gotF := a2.currentLowQualityFilters(); len(gotF) != 0 || gotF == nil {
		t.Errorf("empty filters after reload=%#v", gotF)
	}
	// 非法 code / 缺少字段被拒绝。
	for _, body := range []string{`{"filters":["bogus"]}`, `{}`} {
		req = httptest.NewRequest("POST", "/api/settings/lowquality", strings.NewReader(body))
		w = httptest.NewRecorder()
		serveApp(&a2, w, req)
		if w.Code != 400 {
			t.Errorf("bad body %s status=%d body=%s", body, w.Code, w.Body.String())
		}
	}
	// /api/settings 携带新字段。
	req = httptest.NewRequest("GET", "/api/settings", nil)
	w = httptest.NewRecorder()
	serveApp(&a2, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "low_quality_filters") || !strings.Contains(w.Body.String(), "low_quality_filter_options") {
		t.Errorf("settings response missing low quality fields: %d %s", w.Code, w.Body.String())
	}
}

func TestLowQualityEndpointsAndCache(t *testing.T) {
	defer lowQualityCacheClear()
	lowQualityCacheClear()
	songs := []Song{
		lqTestSong("/lib/a.mp3", "晴天 (DJ版)", "周杰伦", "mp3", 480_000, 30, 44100),
		lqTestSong("/lib/b.mp3", "串烧联唱", "歌手甲", "mp3", 3_200_000, 200, 44100),
	}
	a := lqTestApp(t, songs, defaultLowQualityFilters)

	// 缓存为空时 detail 返回 400。
	req := httptest.NewRequest("GET", "/api/lowquality/detail?page=1", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Fatalf("empty cache detail status=%d", w.Code)
	}
	// 扫描。
	req = httptest.NewRequest("GET", "/api/lowquality", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("scan status=%d body=%s", w.Code, w.Body.String())
	}
	var scan struct {
		Total   int               `json:"total"`
		Filters []string          `json:"filters"`
		Summary lowQualitySummary `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &scan); err != nil {
		t.Fatal(err)
	}
	if scan.Total != 2 || scan.Summary.TotalSongs != 2 {
		t.Errorf("scan=%+v", scan)
	}
	// 分页 + 原因筛选。
	req = httptest.NewRequest("GET", "/api/lowquality/detail?page=1&page_size=1&reason=dj", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("detail status=%d body=%s", w.Code, w.Body.String())
	}
	var detail struct {
		Total int              `json:"total"`
		Items []lowQualityItem `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Total != 1 || len(detail.Items) != 1 || detail.Items[0].Path != "/lib/a.mp3" {
		t.Errorf("detail=%+v", detail)
	}
	// 未知筛选类型。
	req = httptest.NewRequest("GET", "/api/lowquality/detail?reason=bogus", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Errorf("bogus reason status=%d", w.Code)
	}
	// 缓存移除路径后 detail 同步更新。
	lowQualityCacheRemovePaths([]string{"/lib/a.mp3"})
	req = httptest.NewRequest("GET", "/api/lowquality/detail?page=1", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/lib/b.mp3") || strings.Contains(w.Body.String(), "/lib/a.mp3") {
		t.Errorf("after remove detail=%s", w.Body.String())
	}
}
