package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"
)

// TestGzipAPIResponses 验证大 JSON/HTML 响应在客户端支持 gzip 时被压缩，
// 且二进制/流式端点（封面、音频、下载）保持不压缩。
func TestGzipAPIResponses(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"a.flac": testFLAC("歌名一", "周杰伦", "叶惠美", "01"),
		"b.flac": testFLAC("歌名二", "周杰伦", "叶惠美", "02"),
		"c.flac": testFLAC("歌名三", "陈奕迅", "The Key", "01"),
	})
	h := &WebHandler{App: a}

	// /api/artists + Accept-Encoding: gzip → 压缩且内容可正常解码
	req := httptest.NewRequest("GET", "/api/artists", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("content-encoding=%q", w.Header().Get("Content-Encoding"))
	}
	if w.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("vary=%q", w.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip decode: %v", err)
	}
	var stats []ArtistStat
	if err := json.NewDecoder(zr).Decode(&stats); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(stats) != 2 {
		t.Errorf("artists=%d want 2", len(stats))
	}

	// 不带 Accept-Encoding → 普通 JSON
	req2 := httptest.NewRequest("GET", "/api/artists", nil)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if ce := w2.Header().Get("Content-Encoding"); ce != "" {
		t.Errorf("unexpected content-encoding=%q", ce)
	}
	var stats2 []ArtistStat
	if err := json.Unmarshal(w2.Body.Bytes(), &stats2); err != nil {
		t.Fatalf("plain decode: %v", err)
	}
	if len(stats2) != 2 {
		t.Errorf("artists=%d want 2", len(stats2))
	}

	// 主页面 HTML 也应压缩
	req3 := httptest.NewRequest("GET", "/", nil)
	req3.Header.Set("Accept-Encoding", "gzip")
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, req3)
	if w3.Header().Get("Content-Encoding") != "gzip" {
		t.Errorf("main page content-encoding=%q", w3.Header().Get("Content-Encoding"))
	}
	zr3, err := gzip.NewReader(bytes.NewReader(w3.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip decode page: %v", err)
	}
	page, err := io.ReadAll(zr3)
	if err != nil {
		t.Fatalf("read page: %v", err)
	}
	if !bytes.Contains(page, []byte("<!doctype html>")) {
		t.Errorf("page body missing doctype")
	}

	// 封面端点（图片）不压缩
	req4 := httptest.NewRequest("GET", "/api/cover?path=a.flac", nil)
	req4.Header.Set("Accept-Encoding", "gzip")
	w4 := httptest.NewRecorder()
	h.ServeHTTP(w4, req4)
	if ce := w4.Header().Get("Content-Encoding"); ce != "" {
		t.Errorf("cover should not be gzipped: %q", ce)
	}

	// 音频流端点不压缩
	req5 := httptest.NewRequest("GET", "/api/audio?path=a.flac", nil)
	req5.Header.Set("Accept-Encoding", "gzip")
	w5 := httptest.NewRecorder()
	h.ServeHTTP(w5, req5)
	if ce := w5.Header().Get("Content-Encoding"); ce != "" {
		t.Errorf("audio should not be gzipped: %q", ce)
	}
}