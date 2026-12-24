package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

// TestDupDetectProgress 验证重复检测进度状态：检测完成后 /api/duplicates/progress
// 应报告已完成（非 running）且 total/processed 与实际曲库规模一致。
func TestDupDetectProgress(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"周杰伦/旧目录/晴天.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
		"周杰伦/重复/晴天.mp3":  testMP3("晴天", "周杰伦", "叶惠美"),
		"周杰伦/其他/不能说的秘密.mp3": testMP3("不能说的秘密", "周杰伦", "十二新作"),
	})

	// 检测结束后，进度端点应反映最终状态。
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("duplicates code=%d body=%s", w.Code, w.Body.String())
	}

	dupDetectStatusMu.Lock()
	st := dupDetectStatusCur
	dupDetectStatusMu.Unlock()
	if st.Running {
		t.Error("detection should not still be running after handler returned")
	}
	if st.Total != len(a.Index.Songs) {
		t.Errorf("total=%d want %d", st.Total, len(a.Index.Songs))
	}
	if st.Processed != st.Total {
		t.Errorf("processed=%d want %d (progress should reach 100%%)", st.Processed, st.Total)
	}

	// 进度端点本身应返回可解析的 JSON 状态。
	req2 := httptest.NewRequest("GET", "/api/duplicates/progress", nil)
	w2 := httptest.NewRecorder()
	dupDetectProgressHandler(a, w2, req2)
	if w2.Code != 200 {
		t.Fatalf("progress code=%d", w2.Code)
	}
	var got dupDetectStatus
	if err := json.Unmarshal(w2.Body.Bytes(), &got); err != nil {
		t.Fatalf("progress json: %v (%s)", err, w2.Body.String())
	}
	if got.Running || got.Total != st.Total {
		t.Errorf("endpoint status should mirror finished detection: %+v", got)
	}
}