package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
)

// dupCacheFiles 构造 6 组重复：每个歌手在 目录1/目录2 各有一份完全相同的歌曲，
// 产生 6 个歌曲组 + 6 个专辑组（共 12 组缓存结果）。
func dupCacheFiles() map[string][]byte {
	files := map[string][]byte{}
	for i := 1; i <= 6; i++ {
		files[fmt.Sprintf("歌手%d/目录1/歌%d.mp3", i, i)] = testMP3(fmt.Sprintf("歌%d", i), fmt.Sprintf("歌手%d", i), fmt.Sprintf("专辑%d", i))
		files[fmt.Sprintf("歌手%d/目录2/歌%d.mp3", i, i)] = testMP3(fmt.Sprintf("歌%d", i), fmt.Sprintf("歌手%d", i), fmt.Sprintf("专辑%d", i))
	}
	return files
}

// TestDupCacheDetailPagination 验证重复检测结果的内存缓存与明细分页：
// 明细分页按 page_size 切片返回全部缓存结果（不再截断为前若干组），
// 越界页码收敛到最后一页，缺省参数一次返回全部。
func TestDupCacheDetailPagination(t *testing.T) {
	a, _ := setupTestApp(t, dupCacheFiles())
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("duplicates status=%d body=%s", w.Code, w.Body.String())
	}
	var summaryResp struct {
		TrackTotal int `json:"track_total"`
		AlbumTotal int `json:"album_total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &summaryResp); err != nil {
		t.Fatalf("duplicates json: %v (%s)", err, w.Body.String())
	}
	if summaryResp.TrackTotal != 6 || summaryResp.AlbumTotal != 6 {
		t.Fatalf("expected 6 track + 6 album groups, got %+v", summaryResp)
	}
	// 第 1 页（page_size=5）应返回 5 组。
	req2 := httptest.NewRequest("GET", "/api/duplicates/detail?page=1&page_size=5", nil)
	w2 := httptest.NewRecorder()
	dupDetailHandler(a, w2, req2)
	if w2.Code != 200 {
		t.Fatalf("detail page1 status=%d body=%s", w2.Code, w2.Body.String())
	}
	var p1 struct {
		Page     int        `json:"page"`
		PageSize int        `json:"page_size"`
		Total    int        `json:"total"`
		Groups   []dupGroup `json:"groups"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &p1); err != nil {
		t.Fatalf("detail json: %v (%s)", err, w2.Body.String())
	}
	if p1.Page != 1 || p1.PageSize != 5 || p1.Total != 12 || len(p1.Groups) != 5 {
		t.Errorf("page1=%+v want page=1 page_size=5 total=12 groups=5", p1)
	}
	// 越界页码应收敛到最后一页（12 组 / 5 = 3 页），返回剩余 2 组。
	req3 := httptest.NewRequest("GET", "/api/duplicates/detail?page=99&page_size=5", nil)
	w3 := httptest.NewRecorder()
	dupDetailHandler(a, w3, req3)
	if w3.Code != 200 {
		t.Fatalf("detail clamped status=%d body=%s", w3.Code, w3.Body.String())
	}
	var p3 struct {
		Page   int        `json:"page"`
		Groups []dupGroup `json:"groups"`
	}
	if err := json.Unmarshal(w3.Body.Bytes(), &p3); err != nil {
		t.Fatalf("detail json: %v (%s)", err, w3.Body.String())
	}
	if p3.Page != 3 || len(p3.Groups) != 2 {
		t.Errorf("page=99 clamped to %+v want page=3 groups=2", p3)
	}
	// 不带参数：默认 page_size=50，一次返回全部 12 组。
	req4 := httptest.NewRequest("GET", "/api/duplicates/detail", nil)
	w4 := httptest.NewRecorder()
	dupDetailHandler(a, w4, req4)
	if w4.Code != 200 {
		t.Fatalf("detail default status=%d body=%s", w4.Code, w4.Body.String())
	}
	var pAll struct {
		PageSize int        `json:"page_size"`
		Groups   []dupGroup `json:"groups"`
	}
	if err := json.Unmarshal(w4.Body.Bytes(), &pAll); err != nil {
		t.Fatalf("detail json: %v (%s)", err, w4.Body.String())
	}
	if pAll.PageSize != 50 || len(pAll.Groups) != 12 {
		t.Errorf("default page: page_size=%d groups=%d want 50/12", pAll.PageSize, len(pAll.Groups))
	}
}

// TestDupCacheEmptyThenDeleteAll 验证缓存生命周期与「移入回收站」全量处理：
// 缓存为空时明细端点报 400；检测后 deleteAll 一次性处理全部推荐删除项
// （6 个歌曲组 + 6 个专辑组去重后共 6 个文件，超出单页可见范围），
// 完成后缓存同步刷新，明细与重新检测均不再返回重复结果。
func TestDupCacheEmptyThenDeleteAll(t *testing.T) {
	a, _ := setupTestApp(t, dupCacheFiles())
	// 确保从空缓存开始（全局缓存在测试间共享）。
	dupCacheClear()
	// 缓存为空：明细端点应报 400。
	reqEmpty := httptest.NewRequest("GET", "/api/duplicates/detail?page=1", nil)
	wEmpty := httptest.NewRecorder()
	dupDetailHandler(a, wEmpty, reqEmpty)
	if wEmpty.Code != 400 {
		t.Errorf("empty-cache detail status=%d body=%s", wEmpty.Code, wEmpty.Body.String())
	}
	// 检测填充缓存。
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("duplicates status=%d body=%s", w.Code, w.Body.String())
	}
	// 执行全部推荐删除。
	req2 := httptest.NewRequest("POST", "/api/duplicates/deleteAll", nil)
	w2 := httptest.NewRecorder()
	dupDeleteAllHandler(a, w2, req2)
	if w2.Code != 200 {
		t.Fatalf("deleteAll status=%d body=%s", w2.Code, w2.Body.String())
	}
	var delResp struct {
		Deleted []string         `json:"deleted"`
		Errors  []map[string]any `json:"errors"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &delResp); err != nil {
		t.Fatalf("deleteAll json: %v (%s)", err, w2.Body.String())
	}
	if len(delResp.Deleted) != 6 {
		t.Errorf("deleted=%d want 6 (all recommended beyond one page)", len(delResp.Deleted))
	}
	if len(delResp.Errors) != 0 {
		t.Errorf("delete errors: %v", delResp.Errors)
	}
	// 索引中应只剩每个歌手的 1 份文件。
	if len(a.Index.Songs) != 6 {
		t.Errorf("index songs=%d want 6", len(a.Index.Songs))
	}
	// 缓存已刷新：明细应为空。
	req3 := httptest.NewRequest("GET", "/api/duplicates/detail?page=1&page_size=50", nil)
	w3 := httptest.NewRecorder()
	dupDetailHandler(a, w3, req3)
	var after struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(w3.Body.Bytes(), &after); err != nil {
		t.Fatalf("detail after delete: %v (%s)", err, w3.Body.String())
	}
	if after.Total != 0 {
		t.Errorf("cache total after deleteAll=%d want 0", after.Total)
	}
	// 重新检测也不应再发现重复。
	req4 := httptest.NewRequest("GET", "/api/duplicates", nil)
	w4 := httptest.NewRecorder()
	duplicatesHandler(a, w4, req4)
	var redetect struct {
		TrackTotal int `json:"track_total"`
		AlbumTotal int `json:"album_total"`
	}
	if err := json.Unmarshal(w4.Body.Bytes(), &redetect); err != nil {
		t.Fatalf("redetect json: %v (%s)", err, w4.Body.String())
	}
	if redetect.TrackTotal != 0 || redetect.AlbumTotal != 0 {
		t.Errorf("redetect after deleteAll: %+v want 0/0", redetect)
	}
}
