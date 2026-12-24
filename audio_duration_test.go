package main

import (
	"encoding/binary"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testFLACWithDuration(title, artist, album, track string, sampleRate uint64, totalSamples uint64) []byte {
	data := testFLAC(title, artist, album, track)
	// STREAMINFO payload starts at byte 8 (4-byte "fLaC" + 4-byte block header).
	// Bytes 10..18 of the payload hold: 20-bit sample rate, 3-bit channels,
	// 5-bit bits-per-sample, 36-bit total samples.
	var x [8]byte
	val := (sampleRate << 44) | (totalSamples & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(x[:], val)
	copy(data[8+10:8+18], x[:])
	return data
}

func TestFLACDurationScanAndSongBackfill(t *testing.T) {
	flac := testFLACWithDuration("长歌", "歌手", "专辑", "1", 48000, 48000*90)
	root := t.TempDir()
	p := filepath.Join(root, "long.flac")
	if err := os.WriteFile(p, flac, 0644); err != nil {
		t.Fatal(err)
	}
	_, dur, err := readFLACLite(p)
	if err != nil {
		t.Fatal(err)
	}
	if dur < 89.9 || dur > 90.1 {
		t.Fatalf("readFLACLite duration=%v want 90", dur)
	}
	_, durFull, err := readSongFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if durFull < 89.9 || durFull > 90.1 {
		t.Fatalf("readSongFile duration=%v want 90", durFull)
	}

	dataDir := t.TempDir()
	a := initApp([]string{root}, dataDir, []string{"qq", "kugou"}, "", "missing", "")
	if _, err := scanLibraryIncremental(&a, nil); err != nil {
		t.Fatal(err)
	}
	s := a.songByPath(p)
	if s.Duration < 89.9 || s.Duration > 90.1 {
		t.Fatalf("scanned song duration=%v want 90", s.Duration)
	}

	// Simulate an old library entry with duration 0; /api/song should backfill it.
	s.Duration = 0
	a.persistSong(s)
	req := httptest.NewRequest("GET", "/api/song?path="+p, nil)
	w := httptest.NewRecorder()
	serveApp(&a, w, req)
	if w.Code != 200 {
		t.Fatalf("song status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Song struct {
			Duration float64 `json:"duration"`
		} `json:"song"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Song.Duration < 89.9 || resp.Song.Duration > 90.1 {
		t.Fatalf("response duration=%v want 90", resp.Song.Duration)
	}
	if got := a.songByPath(p).Duration; got < 89.9 || got > 90.1 {
		t.Fatalf("persisted duration=%v want 90", got)
	}
	if !strings.Contains(w.Body.String(), `"duration":90`) {
		t.Errorf("unexpected song response: %s", w.Body.String())
	}
}
