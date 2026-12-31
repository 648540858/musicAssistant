package app

import (
	"bytes"
	"encoding/binary"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"musicassistant/internal/transcode"
)

// maopTestFile 构造一个最小合法 MAOP 流文件：头部 + n 个 [u32le len][payload] 包。
func maopTestFile(t *testing.T, dir, name string, packets int) (string, []byte) {
	t.Helper()
	body := []byte(transcode.MAOPMagic)
	// 头部 8 字节：魔数(4) | 版本=1 | 声道=2 | 每包 20ms | 保留=0。
	body = append(body, 1, 2, byte(transcode.MAOPPacketMs), 0)
	payload := []byte("opus-frame")
	var l [4]byte
	binary.LittleEndian.PutUint32(l[:], uint32(len(payload)))
	for i := 0; i < packets; i++ {
		body = append(body, l[:]...)
		body = append(body, payload...)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, body, 0600); err != nil {
		t.Fatal(err)
	}
	return p, body
}

// TestServeMaopFile 验证 MAOP 缓存文件的流式服务：头部校验、整文件输出、
// 按包跳过（缓存内按时长 seek）与损坏文件拒绝。
func TestServeMaopFile(t *testing.T) {
	dir := t.TempDir()
	goodPath, good := maopTestFile(t, dir, "good.maop", 3)
	req := httptest.NewRequest("GET", "/api/audio", nil)

	w := httptest.NewRecorder()
	serveMaopFile(w, req, goodPath, 0, "/music/good.flac")
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != maopContentType {
		t.Errorf("content-type=%s", ct)
	}
	if !bytes.Equal(w.Body.Bytes(), good) {
		t.Errorf("body mismatch: got %d bytes want %d", w.Body.Len(), len(good))
	}

	// 跳包：startMs=60（3 个 20ms 包全部跳过）应只输出头部。
	w2 := httptest.NewRecorder()
	serveMaopFile(w2, req, goodPath, int64(3*transcode.MAOPPacketMs), "/music/good.flac")
	if w2.Code != 200 {
		t.Fatalf("skip status=%d body=%s", w2.Code, w2.Body.String())
	}
	if !bytes.Equal(w2.Body.Bytes(), good[:transcode.MAOPHeaderSize]) {
		t.Errorf("skip body=%q want header only", w2.Body.String())
	}

	// 损坏文件（魔数不符）应拒绝。
	bad := filepath.Join(dir, "bad.maop")
	if err := os.WriteFile(bad, append([]byte("XXXX"), good[4:]...), 0600); err != nil {
		t.Fatal(err)
	}
	w3 := httptest.NewRecorder()
	serveMaopFile(w3, req, bad, 0, "/music/good.flac")
	if w3.Code != 500 {
		t.Errorf("bad magic status=%d body=%s", w3.Code, w3.Body.String())
	}

	// 不存在的文件应 404。
	w4 := httptest.NewRecorder()
	serveMaopFile(w4, req, filepath.Join(dir, "missing.maop"), 0, "/music/good.flac")
	if w4.Code != 404 {
		t.Errorf("missing status=%d", w4.Code)
	}
}

// TestAudioCacheKeyVersion 验证缓存键随输出格式与版本提升而失效（旧 .ogg
// 条目不会被新键命中，由 pruneAudioCache 逐步清理；maop/mp3 缓存互不串扰）。
func TestAudioCacheKeyVersion(t *testing.T) {
	s := Song{Path: "/m/a.mp3", Size: 100, MTime: 42, Format: "mp3"}
	key := audioCacheKey(s, 96, "maop")
	if key == "" || len(key) != 40 {
		t.Errorf("cache key=%q", key)
	}
	// 同输入同参数 → 同键（确定性）。
	if audioCacheKey(s, 96, "maop") != key {
		t.Error("cache key not deterministic")
	}
	// 码率变化 → 键变化。
	if audioCacheKey(s, 128, "maop") == key {
		t.Error("bitrate change should change cache key")
	}
	// 输出格式变化 → 键变化（maop 与 mp3 缓存互不串扰）。
	if audioCacheKey(s, 96, "mp3") == key {
		t.Error("format change should change cache key")
	}
	// 空格式按 maop 处理，与显式 maop 同键。
	if audioCacheKey(s, 96, "") != key {
		t.Error("empty format should default to maop")
	}
}
