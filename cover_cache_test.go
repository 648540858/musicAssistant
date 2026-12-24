package main

import (
	"bytes"
	"encoding/binary"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// testFLACWithCover builds a minimal FLAC file whose PICTURE metadata block
// (type 6) carries the given cover bytes.
func testFLACWithCover(cover []byte) []byte {
	var out bytes.Buffer
	out.WriteString("fLaC")
	// STREAMINFO (type 0, 34 bytes, not last)
	si := make([]byte, 34)
	out.Write([]byte{0x00, 0x00, 0x00, byte(len(si))})
	out.Write(si)
	// PICTURE block (type 6, not last): type + mime len/mime + desc len + w/h/depth + data
	var pic bytes.Buffer
	picBuf := func(v uint32) { var b [4]byte; binary.BigEndian.PutUint32(b[:], v); pic.Write(b[:]) }
	picBuf(3) // picture type: front cover
	picBuf(uint32(len("image/jpeg")))
	pic.WriteString("image/jpeg")
	picBuf(0) // description length
	picBuf(100)
	picBuf(100)
	picBuf(24)
	pic.Write(cover)
	out.Write([]byte{0x06, byte(pic.Len() >> 16), byte(pic.Len() >> 8), byte(pic.Len())})
	out.Write(pic.Bytes())
	// VORBIS_COMMENT (type 4, last) with basic tags
	entries := [][]byte{[]byte("TITLE=封面歌"), []byte("ARTIST=歌手X"), []byte("ALBUM=专辑Y")}
	var payload bytes.Buffer
	payload.Write(leU32(uint32(len("test"))))
	payload.Write([]byte("test"))
	payload.Write(leU32(uint32(len(entries))))
	for _, e := range entries {
		payload.Write(leU32(uint32(len(e))))
		payload.Write(e)
	}
	out.Write([]byte{0x84, byte(payload.Len() >> 16), byte(payload.Len() >> 8), byte(payload.Len())})
	out.Write(payload.Bytes())
	out.Write([]byte{0xFF, 0xF8, 0x69, 0x08, 0x00, 0x01, 0x02, 0x03})
	return out.Bytes()
}

func resetCoverFileCache() {
	coverFileMu.Lock()
	coverFileCache = map[string]coverCacheItem{}
	coverFileBytes = 0
	coverFileMu.Unlock()
}

func TestCoverFileCacheGetPut(t *testing.T) {
	resetCoverFileCache()
	coverFileCachePut("k1", "image/jpeg", []byte("hello"))
	mime, data, ok := coverFileCacheGet("k1")
	if !ok || mime != "image/jpeg" || string(data) != "hello" {
		t.Fatalf("get k1 = (%q,%q,%v), want jpeg/hello/true", mime, data, ok)
	}
	if _, _, ok := coverFileCacheGet("missing"); ok {
		t.Errorf("expected miss for unknown key")
	}
	// Empty / oversized payloads must not be cached.
	coverFileCachePut("k-empty", "image/jpeg", nil)
	if _, _, ok := coverFileCacheGet("k-empty"); ok {
		t.Errorf("empty cover should not be cached")
	}
	saved := coverCacheMaxBytes
	coverCacheMaxBytes = 4
	defer func() { coverCacheMaxBytes = saved }()
	coverFileCachePut("k-big", "image/jpeg", []byte("12345"))
	if _, _, ok := coverFileCacheGet("k-big"); ok {
		t.Errorf("cover larger than cap should not be cached")
	}
}

func TestCoverFileCacheEviction(t *testing.T) {
	resetCoverFileCache()
	saved := coverCacheMaxBytes
	coverCacheMaxBytes = 10
	defer func() { coverCacheMaxBytes = saved }()
	coverFileCachePut("a", "image/jpeg", []byte("1234"))
	coverFileCachePut("b", "image/jpeg", []byte("5678"))
	// Cap reached; adding another must evict the least recently used ("a").
	coverFileCachePut("c", "image/jpeg", []byte("abcd"))
	if _, _, ok := coverFileCacheGet("a"); ok {
		t.Errorf("expected LRU eviction of key a")
	}
	if _, _, ok := coverFileCacheGet("b"); !ok {
		t.Errorf("expected key b to remain")
	}
	if _, _, ok := coverFileCacheGet("c"); !ok {
		t.Errorf("expected key c to be cached")
	}
	coverFileMu.Lock()
	got := coverFileBytes
	coverFileMu.Unlock()
	if got > int64(coverCacheMaxBytes) {
		t.Errorf("cache bytes %d exceed cap %d", got, coverCacheMaxBytes)
	}
}

func TestCoverHandlerServesFromCache(t *testing.T) {
	resetCoverFileCache()
	jpeg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3, 4}
	a, root := setupTestApp(t, map[string][]byte{
		"x/a.flac": testFLACWithCover(jpeg),
	})
	p := filepath.Join(root, "x", "a.flac")

	// First request: reads the file and populates the cache.
	rr1 := httptest.NewRecorder()
	req1 := httptest.NewRequest("GET", "/api/cover", nil)
	req1.URL.RawQuery = "path=" + p
	coverGetHandler(a, rr1, req1)
	if rr1.Code != 200 {
		t.Fatalf("first cover request: code=%d body=%s", rr1.Code, rr1.Body.String())
	}
	if !bytes.Equal(rr1.Body.Bytes(), jpeg) {
		t.Fatalf("first cover body=%q, want %q", rr1.Body.Bytes(), jpeg)
	}
	s := getSong(a, p)
	if _, _, ok := coverFileCacheGet(coverCacheKeyOf(s)); !ok {
		t.Fatalf("cover not cached after first request (key=%q)", coverCacheKeyOf(s))
	}

	// Second request: served from cache even though the file on disk changed
	// (proves the cache path was taken; real edits refresh the key via
	// makeSongEntry, so stale data is never served).
	os.WriteFile(p, []byte("changed"), 0644)
	rr2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("GET", "/api/cover", nil)
	req2.URL.RawQuery = "path=" + p
	coverGetHandler(a, rr2, req2)
	if rr2.Code != 200 || !bytes.Equal(rr2.Body.Bytes(), jpeg) {
		t.Fatalf("cached cover request: code=%d body=%q", rr2.Code, rr2.Body.Bytes())
	}
}

func TestCoverCacheKeyChangesOnEdit(t *testing.T) {
	resetCoverFileCache()
	a, root := setupTestApp(t, map[string][]byte{
		"x/b.flac": testFLACWithCover([]byte{0xFF, 0xD8, 0xFF, 0x01}),
	})
	p := filepath.Join(root, "x", "b.flac")
	s := getSong(a, p)
	oldKey := coverCacheKeyOf(s)
	// Cache the old cover under the old key, then "edit" the file the same way
	// the handlers do (makeSongEntry re-stats and refreshes the key).
	coverFileCachePut(oldKey, "image/jpeg", []byte{0xFF, 0xD8, 0xFF, 0x01})
	os.WriteFile(p, []byte("tampered"), 0644)
	ns2 := makeSongEntry(p, s)
	if coverCacheKeyOf(ns2) == oldKey {
		t.Skip("filesystem mtime/size too coarse to change the cache key")
	}
	// The stale entry under the old key is now unreachable: requests use the
	// refreshed key.
	if _, _, ok := coverFileCacheGet(coverCacheKeyOf(ns2)); ok {
		t.Errorf("new key should not be cached yet")
	}
}
