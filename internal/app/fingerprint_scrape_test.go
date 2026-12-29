package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"musicassistant/internal/fingerprint"
)

func TestAcoustIDSettingsPersist(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// 默认未配置
	req := httptest.NewRequest("GET", "/api/settings", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("GET /api/settings status=%d", w.Code)
	}
	var gs map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &gs); err != nil {
		t.Fatal(err)
	}
	if got, _ := gs["acoustid_key"].(string); got != "" {
		t.Fatalf("default acoustid_key=%q want empty", got)
	}
	if gs["acoustid_apply_url"] != acoustidApplyURL {
		t.Errorf("acoustid_apply_url=%v want %s", gs["acoustid_apply_url"], acoustidApplyURL)
	}

	// 保存 Key（首尾空白被裁剪）
	req = httptest.NewRequest("POST", "/api/settings/acoustid", strings.NewReader(`{"acoustid_key":"  test-key-123  "}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("POST acoustid status=%d body=%s", w.Code, w.Body.String())
	}
	if got := a.currentAcoustIDKey(); got != "test-key-123" {
		t.Fatalf("currentAcoustIDKey=%q", got)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["acoustid_key"] != "test-key-123" || resp["acoustid_enabled"] != true {
		t.Errorf("resp=%v", resp)
	}

	// 其它设置保存不得覆盖 AcoustID Key
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"providers":["qq"],"score_weights":{"title":40,"artist":30,"cover":16,"lyrics":14}}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("POST settings status=%d body=%s", w.Code, w.Body.String())
	}
	if got := a.currentAcoustIDKey(); got != "test-key-123" {
		t.Fatalf("key lost after settings save: %q", got)
	}
	// 音频/低质/历史设置同样保留
	if err := a.saveAudioSettings(128, "quality"); err != nil {
		t.Fatal(err)
	}
	if err := a.saveLowQualitySettings([]string{}); err != nil {
		t.Fatal(err)
	}
	if err := a.saveHistoryRetention(7); err != nil {
		t.Fatal(err)
	}
	if got := a.currentAcoustIDKey(); got != "test-key-123" {
		t.Fatalf("key lost after other saves: %q", got)
	}

	// 非法 Key
	for _, bad := range []string{`{"acoustid_key":"has space"}`, `{}`} {
		req = httptest.NewRequest("POST", "/api/settings/acoustid", strings.NewReader(bad))
		w = httptest.NewRecorder()
		serveApp(a, w, req)
		if w.Code != 400 {
			t.Errorf("bad body %s status=%d want 400", bad, w.Code)
		}
	}

	// 重新初始化后 Key 仍存在
	a2 := initApp([]string{root}, a.DataDir, []string{"qq"}, "", "missing", "")
	if got := a2.currentAcoustIDKey(); got != "test-key-123" {
		t.Errorf("persisted key=%q want test-key-123", got)
	}

	// 清空 Key
	req = httptest.NewRequest("POST", "/api/settings/acoustid", strings.NewReader(`{"acoustid_key":""}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("clear key status=%d body=%s", w.Code, w.Body.String())
	}
	if got := a.currentAcoustIDKey(); got != "" {
		t.Errorf("cleared key=%q want empty", got)
	}
}

func TestFingerprintLibraryMatches(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a/1.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
		"b/2.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
		"c/3.mp3": testMP3("七里香", "周杰伦", "七里香"),
	})
	p1 := filepath.Join(root, "a/1.mp3")
	p2 := filepath.Join(root, "b/2.mp3")
	p3 := filepath.Join(root, "c/3.mp3")
	s1 := getSong(a, p1)
	s2 := getSong(a, p2)
	s3 := getSong(a, p3)
	if s1.Path == "" || s2.Path == "" || s3.Path == "" {
		t.Fatalf("songs missing: %+v %+v %+v", s1.Path, s2.Path, s3.Path)
	}
	fp1, err := dupFingerprintCompute(p1)
	if err != nil {
		t.Fatal(err)
	}
	// 仅 2.mp3 有缓存指纹（与 1.mp3 同录音），3.mp3 无缓存。
	fp2, _ := dupFingerprintCompute(p2)
	dupSaveCachedFingerprint(a.DB, s2, fp2)

	got := fingerprintLibraryMatches(a, s1, fp1)
	if len(got) != 1 {
		t.Fatalf("matches=%d want 1: %+v", len(got), got)
	}
	c := got[0]
	if c.Provider != "library" || c.ProviderLabel != "库内指纹匹配" || c.ID != p2 {
		t.Errorf("candidate=%+v", c)
	}
	if c.Title != "晴天" || c.Artist != "周杰伦" || c.Album != "叶惠美" {
		t.Errorf("candidate meta=%+v", c)
	}
	if c.Score < fingerprint.SameThreshold || c.Confidence == "" {
		t.Errorf("score=%v confidence=%q", c.Score, c.Confidence)
	}
	// 未缓存指纹的 3.mp3 不应出现在匹配里
	for _, m := range got {
		if m.ID == p3 {
			t.Errorf("uncached song should not match")
		}
	}
}

func TestAcoustIDLookup(t *testing.T) {
	var gotForm url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method=%s want POST", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		gotForm = r.PostForm
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","results":[{"id":"fp1","score":0.92,"recordings":[
			{"id":"mbid-1","title":"晴天","duration":269,"artists":[{"name":"周杰伦"}],
			 "releasegroups":[{"title":"叶惠美","type":"Album","first-release-date":"2003-07-31"}]},
			{"id":"mbid-2","title":"晴天 (Live)","duration":280,"artists":[{"name":"周杰伦"}]}
		]},{"id":"fp2","score":0.30,"recordings":[
			{"id":"mbid-3","title":"低分结果","duration":100,"artists":[{"name":"某人"}]}
		]}]}`))
	}))
	defer srv.Close()
	prev := acoustidLookupURL
	acoustidLookupURL = srv.URL
	t.Cleanup(func() { acoustidLookupURL = prev })

	fp := fingerprint.Fingerprint{Algorithm: fingerprint.AlgorithmDefault, Frames: 3, Raw: []uint32{1, 2, 3}, Duration: 269.4}
	list, err := acoustidLookup(nil, fp, "my-key")
	if err != nil {
		t.Fatalf("acoustidLookup: %v", err)
	}
	if gotForm.Get("user") != "my-key" || gotForm.Get("client") != "my-key" {
		t.Errorf("client/user=%q/%q", gotForm.Get("client"), gotForm.Get("user"))
	}
	if gotForm.Get("duration") != "269" || gotForm.Get("meta") != "recordings+releasegroups" {
		t.Errorf("duration=%q meta=%q", gotForm.Get("duration"), gotForm.Get("meta"))
	}
	if gotForm.Get("fingerprint") != fingerprint.EncodeAcoustIDWire(fp.Raw, fp.Algorithm) {
		t.Errorf("fingerprint=%q", gotForm.Get("fingerprint"))
	}
	if len(list) != 2 {
		t.Fatalf("candidates=%d want 2 (low score filtered): %+v", len(list), list)
	}
	c := list[0]
	if c.Provider != "acoustid" || c.ProviderLabel != "AcoustID" || c.ID != "mbid-1" {
		t.Errorf("candidate=%+v", c)
	}
	if c.Title != "晴天" || c.Artist != "周杰伦" || c.Album != "叶惠美" || c.Year != "2003" {
		t.Errorf("candidate meta=%+v", c)
	}
	if c.Duration != 269 || c.Score != 0.92 || c.Confidence == "" {
		t.Errorf("candidate score/duration=%+v", c)
	}
	if list[1].ID != "mbid-2" || list[1].Title != "晴天 (Live)" {
		t.Errorf("second candidate=%+v", list[1])
	}

	// 无 Key 报错
	if _, err := acoustidLookup(nil, fp, ""); err == nil {
		t.Error("expected error for empty key")
	}
}

func TestAcoustIDLookupError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"error","error":{"code":4,"message":"invalid API key"}}`))
	}))
	defer srv.Close()
	prev := acoustidLookupURL
	acoustidLookupURL = srv.URL
	t.Cleanup(func() { acoustidLookupURL = prev })
	fp := fingerprint.Fingerprint{Algorithm: fingerprint.AlgorithmDefault, Frames: 1, Raw: []uint32{7}, Duration: 100}
	_, err := acoustidLookup(nil, fp, "bad-key")
	if err == nil || !strings.Contains(err.Error(), "invalid API key") {
		t.Fatalf("err=%v want invalid API key", err)
	}
}

// TestAcoustIDLookupRetry 验证传输层错误（如连接被重置/偶发挂起）会触发重试：
// 第一次请求直接断开连接，第二次返回正常响应，最终应成功返回候选。
func TestAcoustIDLookupRetry(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, err := hj.Hijack()
				if err == nil {
					conn.Close() // 模拟传输层失败
				}
				return
			}
			t.Fatal("hijack unsupported")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","results":[{"id":"fp1","score":0.9,"recordings":[{"id":"mbid-1","title":"晴天","duration":269,"artists":[{"name":"周杰伦"}]}]}]}`))
	}))
	defer srv.Close()
	prev := acoustidLookupURL
	acoustidLookupURL = srv.URL
	t.Cleanup(func() { acoustidLookupURL = prev })

	fp := fingerprint.Fingerprint{Algorithm: fingerprint.AlgorithmDefault, Frames: 3, Raw: []uint32{1, 2, 3}, Duration: 269}
	list, err := acoustidLookup(nil, fp, "my-key")
	if err != nil {
		t.Fatalf("acoustidLookup: %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 2 {
		t.Errorf("attempts=%d want 2 (first 失败应重试)", got)
	}
	if len(list) == 0 || list[0].ID != "mbid-1" {
		t.Errorf("candidates=%+v", list)
	}
}

// TestAcoustIDRateLimit 验证全局速率限制：并发调用 acoustidRateWait 时，
// 任意两次放行的间隔 ≥ acoustidRateLimitInterval（每秒不超过 3 次请求）。
func TestAcoustIDRateLimit(t *testing.T) {
	const n = 6
	start := time.Now()
	got := make(chan time.Time, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			acoustidRateWait()
			got <- time.Now()
		}()
	}
	wg.Wait()
	close(got)
	times := []time.Time{}
	for ts := range got {
		times = append(times, ts)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	// 允许少量调度抖动，但不得明显早于限速间隔放行
	const tol = 30 * time.Millisecond
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < acoustidRateLimitInterval-tol {
			t.Errorf("第 %d 次放行间隔 %v < 限速 %v（-容差 %v）", i+1, gap, acoustidRateLimitInterval, tol)
		}
	}
	if elapsed := time.Since(start); elapsed < time.Duration(n-1)*acoustidRateLimitInterval-tol {
		t.Errorf("总耗时 %v 过短，限速未生效（期望 ≥ %v）", elapsed, time.Duration(n-1)*acoustidRateLimitInterval-tol)
	}
	if len(times) != n {
		t.Fatalf("放行次数 %d want %d", len(times), n)
	}
}

func waitFPJob(t *testing.T, a *App, id string) map[string]any {
	t.Helper()
	after := 0
	var resp map[string]any
	for i := 0; i < 400; i++ {
		req := httptest.NewRequest("GET", "/api/fingerprintScrapeJob/status?id="+id+"&after="+strconv.Itoa(after), nil)
		w := httptest.NewRecorder()
		serveApp(a, w, req)
		if w.Code != 200 {
			t.Fatalf("status code=%d body=%s", w.Code, w.Body.String())
		}
		resp = map[string]any{}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if seq, ok := resp["seq"].(float64); ok {
			after = int(seq)
		}
		if done, _ := resp["done"].(bool); done {
			return resp
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fingerprint job %s did not finish", id)
	return nil
}

func TestFingerprintScrapeJob(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a/1.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	p := filepath.Join(root, "a/1.mp3")

	startJob := func() string {
		req := httptest.NewRequest("GET", "/api/fingerprintScrapeJob/start?path="+url.QueryEscape(p), nil)
		w := httptest.NewRecorder()
		serveApp(a, w, req)
		if w.Code != 200 {
			t.Fatalf("start code=%d body=%s", w.Code, w.Body.String())
		}
		var j struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &j); err != nil {
			t.Fatal(err)
		}
		if j.ID == "" {
			t.Fatalf("no job id: %s", w.Body.String())
		}
		return j.ID
	}

	// 1. 无库内匹配且未配置 AcoustID Key → note 提示
	resp := waitFPJob(t, a, startJob())
	note, _ := resp["note"].(string)
	if !strings.Contains(note, "未配置 AcoustID Key") {
		t.Errorf("note=%q want 未配置 AcoustID Key", note)
	}
	if cands, _ := resp["candidates"].([]any); len(cands) != 0 {
		t.Errorf("candidates=%v want none", cands)
	}

	// 2. 配置 Key + AcoustID 在线结果
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		_, _ = w.Write([]byte(`{"status":"ok","results":[{"id":"fp1","score":0.88,"recordings":[
			{"id":"mbid-9","title":"晴天","duration":270,"artists":[{"name":"周杰伦"}],
			 "releasegroups":[{"title":"叶惠美","first-release-date":"2003"}]}]}]}`))
	}))
	defer srv.Close()
	prevURL := acoustidLookupURL
	acoustidLookupURL = srv.URL
	t.Cleanup(func() { acoustidLookupURL = prevURL })
	if err := a.saveAcoustIDSettings("online-key"); err != nil {
		t.Fatal(err)
	}
	resp = waitFPJob(t, a, startJob())
	cands, _ := resp["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("online candidates=%d want 1: %v", len(cands), resp)
	}
	first, _ := cands[0].(map[string]any)
	if first["provider"] != "acoustid" || first["title"] != "晴天" {
		t.Errorf("online candidate=%v", first)
	}

	// 3. 库内命中：另一首同录音歌曲已缓存指纹 → 只返回库内候选
	fp1, err := dupFingerprintCompute(p)
	if err != nil {
		t.Fatal(err)
	}
	samePath := filepath.Join(root, "a/2.mp3")
	if err := os.MkdirAll(filepath.Dir(samePath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(samePath, testMP3("晴天", "周杰伦", "叶惠美"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := scanLibraryIncremental(a, nil); err != nil {
		t.Fatal(err)
	}
	s2 := getSong(a, samePath)
	if s2.Path == "" {
		t.Fatalf("second song missing")
	}
	dupSaveCachedFingerprint(a.DB, s2, fp1)
	resp = waitFPJob(t, a, startJob())
	cands, _ = resp["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("library candidates=%d want 1: %v", len(cands), resp)
	}
	first, _ = cands[0].(map[string]any)
	if first["provider"] != "library" || first["id"] != samePath {
		t.Errorf("library candidate=%v", first)
	}
}
