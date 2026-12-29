package app

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"musicassistant/internal/fingerprint"
)

func testRawFromSeed(seed string) fingerprint.Fingerprint {
	raw := make([]uint32, 64)
	for i := range raw {
		h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", seed, i)))
		raw[i] = binary.LittleEndian.Uint32(h[:4])
	}
	return fingerprint.Fingerprint{
		Algorithm: fingerprint.AlgorithmDefault, Frames: len(raw), Raw: raw, Duration: 10,
	}
}

// 同一首歌的现场版与录音室版应进入「疑似同曲不同版本」分组，且不产生删除推荐。
func TestDuplicatesVersionGroupingNoRecommendation(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"周杰伦/演唱会/晴天 (Live).mp3": testMP3("晴天 (Live)", "周杰伦", "演唱会"),
		"周杰伦/叶惠美/晴天.mp3":        testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// 模拟真实指纹：两个文件测得的录音不同（低于阈值）。
	dupFingerprintCompute = func(path string) (fingerprint.Fingerprint, error) {
		if path == "" {
			return testRawFromSeed("none"), nil
		}
		// 根据文件名区分两个录音版本。
		seed := "studio"
		if strings.Contains(path, "Live") {
			seed = "live"
		}
		return testRawFromSeed(seed), nil
	}

	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("duplicates status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		TrackTotal   int        `json:"track_total"`
		AlbumTotal   int        `json:"album_total"`
		VersionTotal int        `json:"version_total"`
		Summary      dupSummary `json:"summary"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TrackTotal != 0 || resp.VersionTotal != 1 || resp.AlbumTotal != 0 {
		t.Fatalf("expected 1 version group, got %+v body=%s", resp, w.Body.String())
	}
	if resp.Summary.VersionGroups != 1 || resp.Summary.VersionSongs != 2 {
		t.Errorf("summary version stats=%+v", resp.Summary)
	}
	if resp.Summary.Recommended != 0 {
		t.Errorf("version group must not recommend deletion, got %d", resp.Summary.Recommended)
	}
	groups, _, tt, at, ok := dupCacheGet()
	if !ok || tt != 0 || at != 0 || len(groups) != 1 || groups[0].Kind != "version" {
		t.Fatalf("cache groups=%+v tt=%d at=%d", groups, tt, at)
	}
	g := groups[0]
	if g.Verification != "fingerprint" || g.Reason == "" {
		t.Errorf("version group verification=%q reason=%q", g.Verification, g.Reason)
	}
	if g.Keep != "" || len(g.Delete) != 0 {
		t.Errorf("version group must not keep/delete: keep=%q delete=%v", g.Keep, g.Delete)
	}
	if len(dupRecommendedPaths(groups)) != 0 {
		t.Errorf("recommended paths should be empty")
	}
	// 两个版本应被分到不同 cluster，并有可读标签。
	seenCluster := map[int]bool{}
	for _, s := range g.Songs {
		if s.Cluster == 0 || s.VersionLabel == "" {
			t.Errorf("song missing cluster/version label: %+v", s)
		}
		seenCluster[s.Cluster] = true
	}
	if len(seenCluster) != 2 {
		t.Errorf("expected 2 clusters, got %v", seenCluster)
	}
}

// 同一录音即使标签带 Live 也应归为普通重复歌曲组（指纹优先于元数据标签）。
func TestDuplicatesSameRecordingDifferentTagStillTrack(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"周杰伦/A/晴天 (Live).mp3": testMP3("晴天 (Live)", "周杰伦", "专辑A"),
		"周杰伦/B/晴天.mp3":        testMP3("晴天", "周杰伦", "专辑B"),
	})
	dupFingerprintCompute = func(path string) (fingerprint.Fingerprint, error) {
		return testRawFromSeed("same-recording"), nil
	}
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	var resp struct {
		TrackTotal   int `json:"track_total"`
		VersionTotal int `json:"version_total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TrackTotal != 1 || resp.VersionTotal != 0 {
		t.Fatalf("expected 1 track group, got %+v body=%s", resp, w.Body.String())
	}
	groups, _, _, _, _ := dupCacheGet()
	if len(groups) != 1 || groups[0].Kind != "track" || len(groups[0].Delete) != 1 {
		t.Errorf("same recording should be track group with recommendation: %+v", groups)
	}
}

// 指纹计算失败但元数据带不同版本标签时，应进入未校验版本组，不推荐删除。
func TestDuplicatesVersionUnverifiedFallback(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"周杰伦/演唱会/晴天 (Live).mp3": testMP3("晴天 (Live)", "周杰伦", "演唱会"),
		"周杰伦/叶惠美/晴天.mp3":        testMP3("晴天", "周杰伦", "叶惠美"),
	})
	installTestFingerprintCompute(t)
	dupFingerprintCompute = func(path string) (fingerprint.Fingerprint, error) {
		return fingerprint.Fingerprint{}, fmt.Errorf("simulated failure")
	}
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	groups, _, tt, _, ok := dupCacheGet()
	if !ok || tt != 0 || len(groups) != 1 || groups[0].Kind != "version" {
		t.Fatalf("expected 1 unverified version group, groups=%+v", groups)
	}
	g := groups[0]
	if g.Verification != "unverified" || g.Reason == "" {
		t.Errorf("verification=%q reason=%q", g.Verification, g.Reason)
	}
	if g.Keep != "" || len(g.Delete) != 0 || len(dupRecommendedPaths(groups)) != 0 {
		t.Errorf("unverified group must not recommend delete: %+v", g)
	}
}

// 指纹结果应缓存到 SQLite：第二次检测命中缓存而不重复计算。
func TestDuplicatesFingerprintCachedInDB(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"歌手/目录A/歌1.mp3": testMP3("歌1", "歌手", "专辑"),
		"歌手/目录B/歌1.mp3": testMP3("歌1", "歌手", "专辑"),
	})
	calls := 0
	// 两个文件指纹相同，确保进入候选校验逻辑。
	dupFingerprintCompute = func(path string) (fingerprint.Fingerprint, error) {
		calls++
		return testRawFromSeed("same"), nil
	}
	run := func() dupDetectStatus {
		req := httptest.NewRequest("GET", "/api/duplicates", nil)
		w := httptest.NewRecorder()
		duplicatesHandler(a, w, req)
		if w.Code != 200 {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		dupDetectStatusMu.Lock()
		defer dupDetectStatusMu.Unlock()
		return dupDetectStatusCur
	}
	st1 := run()
	if st1.FingerprintTotal != 2 || st1.FingerprintDone != 2 || st1.FingerprintCache != 0 {
		t.Fatalf("first run progress=%+v", st1)
	}
	if calls != 2 {
		t.Fatalf("first run compute calls=%d want 2", calls)
	}
	st2 := run()
	if st2.FingerprintTotal != 2 || st2.FingerprintCache != 2 || st2.FingerprintDone != 2 {
		t.Fatalf("second run should hit cache: %+v", st2)
	}
	if calls != 2 {
		t.Fatalf("second run should not recompute, calls=%d", calls)
	}
}

// 后台静默采集应只为重复检测候选歌曲计算指纹并缓存；重复检测直接命中缓存。
func TestFingerprintBackgroundCollectsCandidates(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"歌手/目录A/歌1.mp3": testMP3("歌1", "歌手", "专辑"),
		"歌手/目录B/歌1.mp3": testMP3("歌1", "歌手", "专辑"),
		"其他/目录C/歌2.mp3": testMP3("歌2", "其他歌手", "专辑"),
	})
	calls := 0
	dupFingerprintCompute = func(path string) (fingerprint.Fingerprint, error) {
		calls++
		return testRawFromSeed("same"), nil
	}
	runFingerprintBackground(a)
	if calls != 2 {
		t.Fatalf("background compute calls=%d want 2 (only duplicate candidates)", calls)
	}
	st := fingerprintBgStatusSnapshot()
	if st.Running || st.Total != 2 || st.Done != 2 || st.Cached != 0 || st.Failed != 0 {
		t.Fatalf("background status=%+v", st)
	}
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if calls != 2 {
		t.Fatalf("duplicate detection should use background cache, calls=%d", calls)
	}
	dupDetectStatusMu.Lock()
	det := dupDetectStatusCur
	dupDetectStatusMu.Unlock()
	if det.FingerprintTotal != 2 || det.FingerprintDone != 2 || det.FingerprintCache != 2 {
		t.Fatalf("detect progress should hit cache: %+v", det)
	}
}
