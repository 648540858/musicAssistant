package main

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSettingsAPIAndPersistence(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	req := httptest.NewRequest("GET", "/api/settings", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings get status=%d body=%s", w.Code, w.Body.String())
	}
	var got struct {
		Providers    []string     `json:"providers"`
		ScoreWeights ScoreWeights `json:"score_weights"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Providers, ",") != "qq,kugou" {
		t.Errorf("default providers=%v", got.Providers)
	}
	if got.ScoreWeights != defaultScoreWeights() {
		t.Errorf("default weights=%+v", got.ScoreWeights)
	}

	body := `{"providers":["kuwo","qq","kuwo"],"score_weights":{"title":50,"artist":30,"cover":10,"lyrics":10}}`
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(body))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings post status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Join(a.currentProviders(), ",") != "qq,kuwo" {
		t.Errorf("updated providers=%v", a.currentProviders())
	}
	if gotW := a.currentScoreWeights(); gotW.Title != 50 || gotW.Artist != 30 || gotW.Cover != 10 || gotW.Lyrics != 10 {
		t.Errorf("updated weights=%+v", gotW)
	}
	settingsPath := filepath.Join(a.DataDir, "settings.json")
	fi, err := os.Stat(settingsPath)
	if err != nil {
		t.Fatalf("settings file missing: %v", err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Errorf("settings perm=%o", fi.Mode().Perm())
	}

	// Re-init using the same data-dir; stored settings must override CLI provider defaults.
	a2 := initApp([]string{root}, a.DataDir, []string{"qq", "kugou", "netease", "kuwo"}, "", "missing", "")
	if strings.Join(a2.currentProviders(), ",") != "qq,kuwo" {
		t.Errorf("persisted providers=%v", a2.currentProviders())
	}
	if gotW := a2.currentScoreWeights(); gotW != (ScoreWeights{Title: 50, Artist: 30, Cover: 10, Lyrics: 10}) {
		t.Errorf("persisted weights=%+v", gotW)
	}

	// Invalid settings should be rejected.
	for _, bad := range []string{
		`{"providers":[],"score_weights":{"title":40,"artist":30,"cover":16,"lyrics":14}}`,
		`{"providers":["qq"],"score_weights":{"title":0,"artist":0,"cover":0,"lyrics":0}}`,
		`{"providers":["qq"],"score_weights":{"title":-1,"artist":30,"cover":16,"lyrics":14}}`,
	} {
		req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(bad))
		w = httptest.NewRecorder()
		serveApp(a, w, req)
		if w.Code != 400 {
			t.Errorf("bad settings %s status=%d body=%s", bad, w.Code, w.Body.String())
		}
	}
}

func TestPreviewBitratePersistsAcrossOtherSaves(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// 通过音频设置接口把播放码率设为 128。
	req := httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(`{"preview_bitrate":128}`))
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("audioSettings post status=%d body=%s", w.Code, w.Body.String())
	}
	if a.currentPreviewBitrate() != 128 {
		t.Fatalf("bitrate after audio save=%d want 128", a.currentPreviewBitrate())
	}
	// 保存刮削设置不得清空播放码率（回归：saveAppSettings 曾丢失 PreviewBitrate）。
	body := `{"providers":["qq","kuwo"],"score_weights":{"title":50,"artist":30,"cover":10,"lyrics":10}}`
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(body))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings post status=%d body=%s", w.Code, w.Body.String())
	}
	if a.currentPreviewBitrate() != 128 {
		t.Errorf("bitrate wiped by scrape save=%d want 128", a.currentPreviewBitrate())
	}
	// 保存音乐库目录也不得清空播放码率（回归：persistLibraryRoots 曾丢失 PreviewBitrate）。
	if err := persistLibraryRoots(a, []string{root}); err != nil {
		t.Fatalf("persistLibraryRoots: %v", err)
	}
	if a.currentPreviewBitrate() != 128 {
		t.Errorf("bitrate wiped by library-root save=%d want 128", a.currentPreviewBitrate())
	}
	// 落盘的 settings.json 必须携带码率。
	settingsPath := filepath.Join(a.DataDir, "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var stored struct {
		PreviewBitrate int `json:"previewBitrate"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.PreviewBitrate != 128 {
		t.Errorf("persisted previewBitrate=%d want 128", stored.PreviewBitrate)
	}
	// 用同一数据目录重新初始化；重启后码率必须保留。
	a2 := initApp([]string{root}, a.DataDir, []string{"qq", "kugou", "netease", "kuwo"}, "", "missing", "")
	if a2.currentPreviewBitrate() != 128 {
		t.Errorf("bitrate after re-init=%d want 128", a2.currentPreviewBitrate())
	}
}

func TestCandidateWeightedScoreCustomWeights(t *testing.T) {
	local := Song{Title: "晴天", Artist: "周杰伦"}
	c := Candidate{Title: "晴天", Artist: "周杰伦"}
	if got := candidateWeightedScore(local, c, defaultScoreWeights()); got != 0.7 {
		t.Errorf("default score=%v want 0.7", got)
	}
	custom := ScoreWeights{Title: 50, Artist: 30, Cover: 10, Lyrics: 10}
	if got := candidateWeightedScore(local, c, custom); got != 0.8 {
		t.Errorf("custom score=%v want 0.8", got)
	}
	c.CoverURL = "https://example/cover.jpg"
	if got := candidateWeightedScore(local, c, custom); got != 0.9 {
		t.Errorf("cover score=%v want 0.9", got)
	}
}

func TestTranscodeFormatsSettings(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// 默认转码格式应覆盖浏览器无法直接播放的无损/特殊格式。
	if got := strings.Join(a.currentTranscodeFormats(), ","); got != "flac,dsf,dff,ape,wma,aiff" {
		t.Errorf("default transcode formats=%v", got)
	}
	// GET /api/settings 应携带转码格式与可选项。
	req := httptest.NewRequest("GET", "/api/settings", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings get status=%d", w.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if tf, _ := got["transcode_formats"].([]any); len(tf) != 6 {
		t.Errorf("settings transcode_formats=%v", got["transcode_formats"])
	}
	if _, ok := got["transcode_format_options"]; !ok {
		t.Error("settings missing transcode_format_options")
	}
	// 保存转码格式：大小写、去重、非法值过滤都应生效。
	body := `{"transcode_formats":["mp3","FLAC","mp3","badfmt"]}`
	req = httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(body))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("audioSettings post status=%d body=%s", w.Code, w.Body.String())
	}
	if got := strings.Join(a.currentTranscodeFormats(), ","); got != "mp3,flac" {
		t.Errorf("transcode formats after save=%v", got)
	}
	// 保存刮削设置不得清空转码格式。
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"providers":["qq","kuwo"],"score_weights":{"title":50,"artist":30,"cover":10,"lyrics":10}}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings post status=%d", w.Code)
	}
	if got := strings.Join(a.currentTranscodeFormats(), ","); got != "mp3,flac" {
		t.Errorf("transcode formats wiped by scrape save=%v", got)
	}
	// 保存音乐库目录也不得清空转码格式。
	if err := persistLibraryRoots(a, []string{root}); err != nil {
		t.Fatalf("persistLibraryRoots: %v", err)
	}
	if got := strings.Join(a.currentTranscodeFormats(), ","); got != "mp3,flac" {
		t.Errorf("transcode formats wiped by library-root save=%v", got)
	}
	// 落盘的 settings.json 必须携带转码格式；重启后从磁盘恢复。
	settingsPath := filepath.Join(a.DataDir, "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if tf, _ := stored["transcode_formats"].([]any); len(tf) != 2 || tf[0] != "mp3" || tf[1] != "flac" {
		t.Errorf("persisted transcode_formats=%v", stored["transcode_formats"])
	}
	a2 := initApp([]string{root}, a.DataDir, []string{"qq", "kugou", "netease", "kuwo"}, "", "missing", "")
	if got := strings.Join(a2.currentTranscodeFormats(), ","); got != "mp3,flac" {
		t.Errorf("transcode formats after re-init=%v", got)
	}
	// 空列表表示全部格式直接输出，保存后同样要持久化。
	req = httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(`{"transcode_formats":[]}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("audioSettings empty post status=%d body=%s", w.Code, w.Body.String())
	}
	if n := len(a.currentTranscodeFormats()); n != 0 {
		t.Errorf("empty transcode formats=%v", a.currentTranscodeFormats())
	}
	a3 := initApp([]string{root}, a.DataDir, []string{"qq"}, "", "missing", "")
	if n := len(a3.currentTranscodeFormats()); n != 0 {
		t.Errorf("empty transcode formats after re-init=%v", a3.currentTranscodeFormats())
	}
	// 两个字段都未提供时应拒绝。
	req = httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(`{}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Errorf("audioSettings empty body status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestTranscodeFormatSelected(t *testing.T) {
	def := &App{}
	if !def.transcodeFormatSelected("/m/x.dsf") {
		t.Error("default should transcode dsf")
	}
	if def.transcodeFormatSelected("/m/x.mp3") {
		t.Error("default should not transcode mp3")
	}
	none := &App{}
	none.Settings = AppSettings{TranscodeFormats: []string{}}
	if none.transcodeFormatSelected("/m/x.flac") {
		t.Error("empty selection should not transcode flac")
	}
	only := &App{}
	only.Settings = AppSettings{TranscodeFormats: []string{"mp3"}}
	if !only.transcodeFormatSelected("/m/x.mp3") {
		t.Error("mp3 selected should transcode")
	}
	if only.transcodeFormatSelected("/m/x.dsf") {
		t.Error("dsf not selected should not transcode")
	}
	if only.transcodeFormatSelected("/m/x.xyz") {
		t.Error("unknown extension should not transcode")
	}
}

func TestAudioStreamDirectOutputForUnselectedFormat(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// 默认 mp3 未勾选转码，应直接输出原始文件。
	p := filepath.Join(root, "a.mp3")
	req := httptest.NewRequest("GET", "/api/audio?path="+url.QueryEscape(p)+"&preview=1", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("audio stream status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("content-type=%s", ct)
	}
}

// TestDuplicatePrioritySettings 验证重复保留策略设置的默认值、保存、
// 校验与跨保存/重启持久化。
func TestDuplicatePrioritySettings(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// 默认策略为音质优先。
	if got := a.currentDuplicatePriority(); got != "quality" {
		t.Fatalf("default duplicate priority=%s want quality", got)
	}
	// GET /api/audioSettings 应携带策略与可选项。
	req := httptest.NewRequest("GET", "/api/audioSettings", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("audioSettings get status=%d", w.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["duplicate_priority"] != "quality" {
		t.Errorf("audioSettings duplicate_priority=%v", got["duplicate_priority"])
	}
	if opts, _ := got["duplicate_priority_options"].([]any); len(opts) != 3 {
		t.Errorf("duplicate_priority_options=%v", got["duplicate_priority_options"])
	}
	if _, ok := got["duplicate_priority_labels"]; !ok {
		t.Error("audioSettings missing duplicate_priority_labels")
	}
	// 保存大小优先策略。
	req = httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(`{"duplicate_priority":"size"}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("audioSettings post status=%d body=%s", w.Code, w.Body.String())
	}
	if a.currentDuplicatePriority() != "size" {
		t.Fatalf("priority after save=%s want size", a.currentDuplicatePriority())
	}
	// 保存其它设置不得清空策略（回归：saveAppSettings/persistLibraryRoots 曾丢字段）。
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"providers":["qq","kuwo"],"score_weights":{"title":50,"artist":30,"cover":10,"lyrics":10}}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings post status=%d", w.Code)
	}
	if a.currentDuplicatePriority() != "size" {
		t.Errorf("priority wiped by scrape save=%s", a.currentDuplicatePriority())
	}
	if err := persistLibraryRoots(a, []string{root}); err != nil {
		t.Fatalf("persistLibraryRoots: %v", err)
	}
	if a.currentDuplicatePriority() != "size" {
		t.Errorf("priority wiped by library-root save=%s", a.currentDuplicatePriority())
	}
	// 落盘的 settings.json 必须携带策略；重启后从磁盘恢复。
	settingsPath := filepath.Join(a.DataDir, "settings.json")
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored["duplicate_priority"] != "size" {
		t.Errorf("persisted duplicate_priority=%v", stored["duplicate_priority"])
	}
	a2 := initApp([]string{root}, a.DataDir, []string{"qq", "kugou", "netease", "kuwo"}, "", "missing", "")
	if a2.currentDuplicatePriority() != "size" {
		t.Errorf("priority after re-init=%s want size", a2.currentDuplicatePriority())
	}
	// 非法策略应被拒绝且不改动现有值。
	req = httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(`{"duplicate_priority":"bogus"}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Errorf("invalid priority status=%d body=%s", w.Code, w.Body.String())
	}
	if a.currentDuplicatePriority() != "size" {
		t.Errorf("invalid save changed priority=%s", a.currentDuplicatePriority())
	}
	// 三个字段都未提供时应拒绝。
	req = httptest.NewRequest("POST", "/api/audioSettings", strings.NewReader(`{}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Errorf("empty audioSettings body status=%d body=%s", w.Code, w.Body.String())
	}
	// /api/settings 也应携带策略与可选项。
	req = httptest.NewRequest("GET", "/api/settings", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings get status=%d", w.Code)
	}
	var all map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	if all["duplicate_priority"] != "size" {
		t.Errorf("settings duplicate_priority=%v", all["duplicate_priority"])
	}
	if _, ok := all["duplicate_priority_options"]; !ok {
		t.Error("settings missing duplicate_priority_options")
	}
}
