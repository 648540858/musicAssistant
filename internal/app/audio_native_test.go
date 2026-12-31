package app

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// mp3TestFrame 构造一个合法 MPEG1 Layer III 帧（128kbps / 44.1kHz，417 字节）。
func mp3TestFrame() []byte {
	frame := make([]byte, 417)
	frame[0], frame[1], frame[2], frame[3] = 0xFF, 0xFB, 0x90, 0x00
	for i := 4; i < len(frame); i++ {
		frame[i] = byte(i)
	}
	return frame
}

// mp3TestFile 写入 n 个连续 MPEG 帧组成的裸 MP3 流文件（缓存文件格式）。
func mp3TestFile(t *testing.T, dir, name string, n int) (string, []byte) {
	t.Helper()
	frame := mp3TestFrame()
	body := bytes.Repeat(frame, n)
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, body, 0600); err != nil {
		t.Fatal(err)
	}
	return p, body
}

// TestServeMP3File 验证裸 MP3 缓存文件的流式服务：整文件输出、按帧跳帧
// （startMs seek）与损坏文件返回 false（未写响应，可回退转码）。
func TestServeMP3File(t *testing.T) {
	dir := t.TempDir()
	frameLen := len(mp3TestFrame())
	goodPath, good := mp3TestFile(t, dir, "good.mp3", 3)
	req := httptest.NewRequest("GET", "/api/audio?fmt=mp3", nil)

	w := httptest.NewRecorder()
	if !serveMP3File(w, req, goodPath, 0, "/music/good.flac") {
		t.Fatalf("serveMP3File returned false: status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != mp3ContentType {
		t.Errorf("content-type=%s", ct)
	}
	if !bytes.Equal(w.Body.Bytes(), good) {
		t.Errorf("body mismatch: got %d bytes want %d", w.Body.Len(), len(good))
	}

	// 跳帧：每帧 1152/44100≈26.12ms，startMs=30 跳过前 2 帧，输出第 3 帧。
	w2 := httptest.NewRecorder()
	if !serveMP3File(w2, req, goodPath, 30, "/music/good.flac") {
		t.Fatalf("serveMP3File skip returned false: status=%d body=%s", w2.Code, w2.Body.String())
	}
	if w2.Code != 200 {
		t.Fatalf("skip status=%d body=%s", w2.Code, w2.Body.String())
	}
	if !bytes.Equal(w2.Body.Bytes(), good[2*frameLen:]) {
		t.Errorf("skip body len=%d want %d", w2.Body.Len(), len(good)-2*frameLen)
	}

	// 损坏文件（无法解析出任何 MP3 帧）：返回 false 且不写响应体。
	bad := filepath.Join(dir, "bad.mp3")
	if err := os.WriteFile(bad, bytes.Repeat([]byte{0xA5}, 4096), 0600); err != nil {
		t.Fatal(err)
	}
	w3 := httptest.NewRecorder()
	if serveMP3File(w3, req, bad, 0, "/music/good.flac") {
		t.Errorf("corrupt mp3 should return false: status=%d", w3.Code)
	}
	if w3.Body.Len() != 0 {
		t.Errorf("corrupt mp3 should not write body, got %d bytes", w3.Body.Len())
	}

	// 不存在的文件应 404。
	w4 := httptest.NewRecorder()
	serveMP3File(w4, req, filepath.Join(dir, "missing.mp3"), 0, "/music/good.flac")
	if w4.Code != 404 {
		t.Errorf("missing status=%d", w4.Code)
	}
}

// TestParseMP3FrameHeader 验证帧头解析（MPEG1/MPEG2 及非法头）。
func TestParseMP3FrameHeader(t *testing.T) {
	info, ok := parseMP3FrameHeader([]byte{0xFF, 0xFB, 0x90, 0x00})
	if !ok || info.sampleRate != 44100 || info.samples != 1152 || info.length != 417 {
		t.Errorf("MPEG1 128k/44.1k parse: ok=%v info=%+v", ok, info)
	}
	// MPEG2 (ver bits=10) 64kbps / 24kHz：brIdx=8(64k), srIdx=1(24000)
	info2, ok2 := parseMP3FrameHeader([]byte{0xFF, 0xF3, 0x84, 0x00})
	if !ok2 || info2.sampleRate != 24000 || info2.samples != 576 {
		t.Errorf("MPEG2 parse: ok=%v info=%+v", ok2, info2)
	}
	if _, ok := parseMP3FrameHeader([]byte{0x00, 0x00, 0x00, 0x00}); ok {
		t.Error("zero header should be invalid")
	}
	if _, ok := parseMP3FrameHeader([]byte{0xFF, 0xFB, 0xF0, 0x00}); ok {
		t.Error("bitrate index 15 should be invalid")
	}
}

// TestAudioNativeHandler 验证 /api/audioNative：inline 服务原始文件、支持 Range(206)、
// Content-Type 按扩展名、未知歌曲 404。
func TestAudioNativeHandler(t *testing.T) {
	dir := t.TempDir()
	songPath := filepath.Join(dir, "a.flac")
	data := bytes.Repeat([]byte("fLaC-payload-"), 100)
	if err := os.WriteFile(songPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	a := &App{DataDir: dir, Index: Index{Songs: map[string]Song{
		songPath: {Path: songPath, Format: "flac", Size: int64(len(data))},
	}}}

	// 整文件
	req := httptest.NewRequest("GET", "/api/audioNative?path="+songPath, nil)
	w := httptest.NewRecorder()
	audioNativeHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "audio/flac" {
		t.Errorf("content-type=%s", ct)
	}
	if cd := w.Header().Get("Content-Disposition"); cd != "" {
		t.Errorf("inline should not set attachment, got %q", cd)
	}
	if !bytes.Equal(w.Body.Bytes(), data) {
		t.Errorf("body mismatch: got %d want %d", w.Body.Len(), len(data))
	}

	// Range: bytes=0-3 → 206
	req2 := httptest.NewRequest("GET", "/api/audioNative?path="+songPath, nil)
	req2.Header.Set("Range", "bytes=0-3")
	w2 := httptest.NewRecorder()
	audioNativeHandler(a, w2, req2)
	if w2.Code != 206 {
		t.Fatalf("range status=%d", w2.Code)
	}
	if !bytes.Equal(w2.Body.Bytes(), data[:4]) {
		t.Errorf("range body=%q", w2.Body.String())
	}

	// 未知歌曲 → 404
	req3 := httptest.NewRequest("GET", "/api/audioNative?path=/no/such.mp3", nil)
	w3 := httptest.NewRecorder()
	audioNativeHandler(a, w3, req3)
	if w3.Code != 404 {
		t.Errorf("unknown song status=%d", w3.Code)
	}
}
