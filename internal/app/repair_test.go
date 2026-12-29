//go:build cgo

package app

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func repairTestWAV(sampleRate, channels, frames int) []byte {
	dataSize := frames * channels * 2
	buf := &bytes.Buffer{}
	buf.WriteString("RIFF")
	_ = binary.Write(buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(buf, binary.LittleEndian, uint16(channels))
	_ = binary.Write(buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(buf, binary.LittleEndian, uint32(sampleRate*channels*2))
	_ = binary.Write(buf, binary.LittleEndian, uint16(channels*2))
	_ = binary.Write(buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(buf, binary.LittleEndian, uint32(dataSize))
	for i := 0; i < frames; i++ {
		v := int16(12000 * math.Sin(2*math.Pi*440*float64(i)/float64(sampleRate)))
		for c := 0; c < channels; c++ {
			_ = binary.Write(buf, binary.LittleEndian, v)
		}
	}
	return buf.Bytes()
}

func TestRepairHandlerAndUndo(t *testing.T) {
	orig := repairTestWAV(44100, 2, 4410)
	p := "歌手/专辑/损坏.flac"
	a, root := setupTestApp(t, map[string][]byte{p: orig})
	full := filepath.Join(root, p)
	if _, ok := a.Index.Songs[full]; !ok {
		t.Fatalf("fixture song not indexed: %v", a.Index.Songs)
	}

	body, _ := json.Marshal(map[string]any{
		"path": full, "title": "修复后的歌", "artist": "测试歌手",
		"album": "测试专辑", "overwrite": "all",
	})
	req := httptest.NewRequest("POST", "/api/repair", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	repairHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("repair status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	backup, _ := resp["backup_path"].(string)
	if backup == "" {
		t.Fatalf("missing backup_path: %v", resp)
	}
	if b, err := os.ReadFile(backup); err != nil || !bytes.Equal(b, orig) {
		t.Fatalf("backup content mismatch err=%v", err)
	}

	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 42 || string(data[:4]) != "fLaC" {
		t.Fatalf("repaired file is not FLAC: len=%d", len(data))
	}
	tag, dur, err := readSongFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if !tag.SupportedWrite || dur <= 0 || tag.Title != "修复后的歌" || tag.Artist != "测试歌手" || tag.Album != "测试专辑" {
		t.Fatalf("repaired tag=%+v dur=%v err=%v", tag, dur, err)
	}
	if src := dbGetFieldSources(a.DB, full); src["title"] != "user" || src["artist"] != "user" {
		t.Errorf("sources=%v", src)
	}
	ops, err := dbListOperations(a.DB, 10)
	if err != nil || len(ops) == 0 || ops[0].Type != "repair" {
		t.Fatalf("ops=%+v err=%v", ops, err)
	}

	// Undo should restore the original bytes and remove the repaired file.
	time.Sleep(10 * time.Millisecond)
	req = httptest.NewRequest("POST", "/api/undo", nil)
	w = httptest.NewRecorder()
	undoHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("undo status=%d body=%s", w.Code, w.Body.String())
	}
	restored, err := os.ReadFile(full)
	if err != nil || !bytes.Equal(restored, orig) {
		t.Fatalf("undo did not restore original bytes: err=%v len=%d", err, len(restored))
	}
}

func TestRepairHandlerRejectsUndecodableFile(t *testing.T) {
	orig := bytes.Repeat([]byte{0xA5}, 8192)
	p := "损坏/坏.flac"
	a, root := setupTestApp(t, map[string][]byte{p: orig})
	full := filepath.Join(root, p)
	body, _ := json.Marshal(map[string]any{"path": full, "overwrite": "all"})
	req := httptest.NewRequest("POST", "/api/repair", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	repairHandler(a, w, req)
	if w.Code == 200 {
		t.Fatalf("expected repair failure, body=%s", w.Body.String())
	}
	after, err := os.ReadFile(full)
	if err != nil || !bytes.Equal(after, orig) {
		t.Fatalf("failed repair must leave original untouched: err=%v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(full), ".musicassistant-repair-*"))
	if len(matches) != 0 {
		t.Errorf("temp files left behind: %v", matches)
	}
}

func TestEditHandlerReturnsRepairRequired(t *testing.T) {
	orig := repairTestWAV(44100, 2, 4410)
	p := "歌手/专辑/损坏.flac"
	a, root := setupTestApp(t, map[string][]byte{p: orig})
	full := filepath.Join(root, p)
	body, _ := json.Marshal(map[string]any{
		"path": full, "title": "新标题", "overwrite": "all",
	})
	req := httptest.NewRequest("POST", "/api/edit", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	editHandler(a, w, req)
	if w.Code != 409 {
		t.Fatalf("edit status=%d want 409 body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["repair_required"] != true {
		t.Errorf("repair_required=%v body=%s", resp["repair_required"], w.Body.String())
	}
	after, err := os.ReadFile(full)
	if err != nil || !bytes.Equal(after, orig) {
		t.Fatalf("failed edit must leave original untouched: err=%v", err)
	}
}

func TestScrapeRepairPendingAndBatchRepair(t *testing.T) {
	scrapeJobs.mu.Lock()
	scrapeJobs.running = false
	scrapeJobs.repairRunning = false
	scrapeJobs.resetRepairsLocked()
	scrapeJobs.mu.Unlock()
	defer func() {
		scrapeJobs.mu.Lock()
		scrapeJobs.running = false
		scrapeJobs.repairRunning = false
		scrapeJobs.resetRepairsLocked()
		scrapeJobs.mu.Unlock()
	}()

	orig := repairTestWAV(44100, 2, 4410)
	p := "歌手/专辑/损坏.flac"
	a, root := setupTestApp(t, map[string][]byte{p: orig})
	full := filepath.Join(root, p)
	s := getSong(a, full)
	if s.Path == "" {
		t.Fatalf("fixture song not found: %s", full)
	}
	old, _, err := readSongFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if old.SupportedWrite {
		t.Fatalf("fixture should not be writable: %+v", old)
	}
	res := applyScrapedTag(a, s, "test", 0.9, old, Tag{Title: "刮削标题", Artist: "刮削歌手", Album: "刮削专辑"})
	if res["ok"] == true {
		t.Fatalf("applyScrapedTag should fail on invalid container: %v", res)
	}
	pr, ok := res["_repair"].(*pendingRepair)
	if !ok || pr == nil {
		t.Fatalf("missing _repair payload: %v", res)
	}
	scrapeJobs.addPendingRepair(pr)
	if st := scrapeJobs.snapshot(); st.NeedRepair != 1 {
		t.Fatalf("need_repair=%d want 1", st.NeedRepair)
	}

	req := httptest.NewRequest("POST", "/api/scrapeJob/repair", nil)
	w := httptest.NewRecorder()
	scrapeJobRepairHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("repair start status=%d body=%s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	var st scrapeJobStatus
	for {
		st = scrapeJobs.snapshot()
		if st.RepairDone && !st.RepairRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("batch repair timeout: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.RepairOK != 1 || st.RepairErrors != 0 || st.NeedRepair != 0 {
		t.Fatalf("repair status=%+v", st)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 42 || string(data[:4]) != "fLaC" {
		t.Fatalf("repaired file is not FLAC: len=%d", len(data))
	}
	tag, dur, err := readSongFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if !tag.SupportedWrite || dur <= 0 || tag.Title != "刮削标题" || tag.Artist != "刮削歌手" || tag.Album != "刮削专辑" {
		t.Fatalf("repaired tag=%+v dur=%v err=%v", tag, dur, err)
	}
	if src := dbGetFieldSources(a.DB, full); src["title"] != "scrape" {
		t.Errorf("sources=%v", src)
	}
}
