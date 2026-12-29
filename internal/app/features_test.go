package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"musicassistant/internal/fingerprint"
)

func testFLAC(title, artist, album, track string) []byte {
	si := make([]byte, 34)
	hdr0 := []byte{0x00, 0x00, 0x00, byte(len(si))}
	entries := [][]byte{[]byte("TITLE=" + title), []byte("ARTIST=" + artist), []byte("ALBUM=" + album), []byte("TRACKNUMBER=" + track)}
	var payload bytes.Buffer
	vendor := []byte("test")
	payload.Write(leU32(uint32(len(vendor))))
	payload.Write(vendor)
	payload.Write(leU32(uint32(len(entries))))
	for _, e := range entries {
		payload.Write(leU32(uint32(len(e))))
		payload.Write(e)
	}
	hdr4 := []byte{0x84, byte(payload.Len() >> 16), byte(payload.Len() >> 8), byte(payload.Len())}
	out := append([]byte("fLaC"), hdr0...)
	out = append(out, si...)
	out = append(out, hdr4...)
	out = append(out, payload.Bytes()...)
	out = append(out, []byte{0xFF, 0xF8, 0x69, 0x08, 0x00, 0x01, 0x02, 0x03}...)
	return out
}

func testMP3(title, artist, album string) []byte {
	mk := func(id, val string) []byte {
		data := append([]byte{0}, []byte(val)...)
		h := make([]byte, 10)
		copy(h, id)
		binary.BigEndian.PutUint32(h[4:8], uint32(len(data)))
		return append(h, data...)
	}
	body := append(mk("TIT2", title), mk("TPE1", artist)...)
	body = append(body, mk("TALB", album)...)
	tag := []byte{'I', 'D', '3', 3, 0, 0}
	tag = append(tag, syncsafeBytes(uint32(len(body)))...)
	tag = append(tag, body...)
	return append(tag, []byte{0xFF, 0xFB, 0x90, 0x64, 1, 2, 3, 4}...)
}

// installTestFingerprintCompute 让合成测试文件无需真实解码即可得到确定性指纹：
// 同歌手 + 同基础歌名视为同一录音，不同 (歌手, 歌名) 生成低相似度随机指纹。
func installTestFingerprintCompute(t *testing.T) {
	t.Helper()
	prev := dupFingerprintCompute
	prevAvail := dupFingerprintIsAvailable
	dupFingerprintIsAvailable = func() bool { return true }
	dupFingerprintCompute = func(path string) (fingerprint.Fingerprint, error) {
		title, artist := "", ""
		data, err := os.ReadFile(path)
		if err != nil {
			return fingerprint.Fingerprint{}, err
		}
		var tag Tag
		if len(data) >= 4 && string(data[:4]) == "fLaC" {
			tag, _, _ = readFLAC(path)
		} else {
			tag, _, _ = readMP3(path)
		}
		title, artist = tag.Title, tag.Artist
		if title == "" && artist == "" {
			// 无标签时按文件内容聚类，避免不同空标签文件被误判为同一录音。
			h := sha256.Sum256(data)
			raw := make([]uint32, 64)
			for i := range raw {
				raw[i] = binary.LittleEndian.Uint32(h[:4])
			}
			return fingerprint.Fingerprint{Algorithm: fingerprint.AlgorithmDefault, Frames: len(raw), Raw: raw, Duration: 10}, nil
		}
		base := dupParseVersion(title, "").BaseTitle
		seed := normKey(artist) + "|" + normKey(base)
		raw := make([]uint32, 64)
		for i := range raw {
			h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d", seed, i)))
			raw[i] = binary.LittleEndian.Uint32(h[:4])
		}
		return fingerprint.Fingerprint{Algorithm: fingerprint.AlgorithmDefault, Frames: len(raw), Raw: raw, Duration: 10}, nil
	}
	t.Cleanup(func() {
		dupFingerprintCompute = prev
		dupFingerprintIsAvailable = prevAvail
		dupCacheClear()
	})
}

func setupTestApp(t *testing.T, files map[string][]byte) (*App, string) {
	t.Helper()
	installTestFingerprintCompute(t)
	root := t.TempDir()
	for rel, data := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	dataDir := t.TempDir()
	a := initApp([]string{root}, dataDir, []string{"qq", "kugou"}, "", "missing", "")
	if _, err := scanLibraryIncremental(&a, nil); err != nil {
		t.Fatal(err)
	}
	return &a, root
}

func TestScanIncrementalAndRemove(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
		"歌手B/专辑2/b.mp3":  testMP3("歌B", "", "专辑2"),
	})
	if len(a.Index.Songs) != 2 {
		t.Fatalf("songs=%d want 2", len(a.Index.Songs))
	}
	if a.Index.Songs[filepath.Join(root, "歌手B/专辑2/b.mp3")].Artist != "" {
		t.Errorf("expected empty artist in scanned MP3")
	}
	// Second scan with no changes should be all unchanged.
	stats, err := scanLibraryIncremental(a, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Unchanged != 2 || stats.Added != 0 || stats.Updated != 0 {
		t.Fatalf("stats=%+v", stats)
	}
	// Add a new file and delete one.
	os.MkdirAll(filepath.Join(root, "歌手C"), 0755)
	os.WriteFile(filepath.Join(root, "歌手C/c.mp3"), testMP3("歌C", "歌手C", "专辑3"), 0644)
	os.Remove(filepath.Join(root, "歌手A/专辑1/a.flac"))
	stats, err = scanLibraryIncremental(a, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Added != 1 || stats.Removed != 1 || len(a.Index.Songs) != 2 {
		t.Fatalf("stats=%+v songs=%d", stats, len(a.Index.Songs))
	}
	// DB should match memory index.
	dbSongs, err := dbLoadSongs(a.DB)
	if err != nil || len(dbSongs) != 2 {
		t.Fatalf("db songs=%d err=%v", len(dbSongs), err)
	}
}

func TestMetadataApplyFieldSourcesAndUndo(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"周杰伦/专辑A/晴天.mp3": testMP3("晴天", "", "专辑A"),
	})
	p := filepath.Join(root, "周杰伦/专辑A/晴天.mp3")
	payload := map[string]any{
		"path": p, "provider": "qq", "title": "晴天", "artist": "周杰伦",
		"album": "叶惠美", "year": "2003", "fields": []string{"artist", "album", "year"}, "overwrite": true,
	}
	b, _ := json.Marshal(payload)
	req := httptest.NewRequest("POST", "/api/metadata/apply", bytes.NewReader(b))
	w := httptest.NewRecorder()
	metadataApplyHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("apply status=%d body=%s", w.Code, w.Body.String())
	}
	song := a.Index.Songs[p]
	if song.Artist != "周杰伦" || song.Album != "叶惠美" || song.Year != "2003" {
		t.Fatalf("song after apply=%+v", song)
	}
	src := dbGetFieldSources(a.DB, p)
	if src["artist"] != "qq" || src["album"] != "qq" || src["year"] != "qq" {
		t.Errorf("sources=%v", src)
	}
	ops, _ := dbListOperations(a.DB, 10)
	if len(ops) != 1 || ops[0].Type != "metadata" {
		t.Fatalf("ops=%+v", ops)
	}
	// Undo latest.
	req = httptest.NewRequest("POST", "/api/undo", nil)
	w = httptest.NewRecorder()
	undoHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("undo status=%d body=%s", w.Code, w.Body.String())
	}
	got, _, _ := readMP3(p)
	if got.Artist != "" || got.Album != "专辑A" {
		t.Errorf("after undo tag=%+v", got)
	}
	// Audio bytes preserved.
	data, _ := os.ReadFile(p)
	if !bytes.HasSuffix(data, []byte{0xFF, 0xFB, 0x90, 0x64, 1, 2, 3, 4}) {
		t.Errorf("MP3 audio tail lost after edit/undo")
	}
}

func TestOrganizePreviewApplyUndoAndTools(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"周杰伦/旧目录/晴天.mp3":  testMP3("晴天", "周杰伦", "叶惠美"),
		"周杰伦/旧目录/七里香.mp3": testMP3("七里香", "周杰伦", "七里香"),
		"周杰伦/重复/晴天.mp3":   testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// Duplicates should detect duplicate track and album folders; the summary
	// endpoint reports counts only while the detail endpoint carries the
	// per-song comparison fields (size/duration/format).
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Errorf("duplicates status=%d body=%s", w.Code, w.Body.String())
	}
	var dupResp struct {
		TrackTotal int `json:"track_total"`
		AlbumTotal int `json:"album_total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dupResp); err != nil {
		t.Fatalf("duplicates json: %v (%s)", err, w.Body.String())
	}
	if dupResp.TrackTotal < 1 || dupResp.AlbumTotal < 1 {
		t.Errorf("expected duplicate track and album groups: %+v", dupResp)
	}
	req = httptest.NewRequest("GET", "/api/duplicates/detail?page=1&page_size=100", nil)
	w = httptest.NewRecorder()
	dupDetailHandler(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "晴天") {
		t.Errorf("duplicates detail body=%s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"size"`) || !strings.Contains(w.Body.String(), `"duration"`) || !strings.Contains(w.Body.String(), `"format"`) {
		t.Errorf("duplicates detail should include size/duration/format comparison fields: %s", w.Body.String())
	}
	body := `{"template":"{artist}/{album}/{title}.{ext}"}`
	// Preview should propose moves and report conflicts for duplicate target?
	req = httptest.NewRequest("POST", "/api/organize/preview", strings.NewReader(body))
	w = httptest.NewRecorder()
	organizePreviewHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("preview status=%d", w.Code)
	}
	var plan OrganizePlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Total != 3 || len(plan.Changes) == 0 {
		t.Fatalf("plan=%+v", plan)
	}
	// Apply.
	req = httptest.NewRequest("POST", "/api/organize/apply", strings.NewReader(body))
	w = httptest.NewRecorder()
	organizeApplyHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("apply status=%d body=%s", w.Code, w.Body.String())
	}
	newPath := filepath.Join(root, "周杰伦/叶惠美/晴天.mp3")
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("expected moved file %s: %v", newPath, err)
	}
	if _, ok := a.Index.Songs[newPath]; !ok {
		t.Errorf("index not updated to %s", newPath)
	}
	// Undo organize.
	ops, _ := dbListOperations(a.DB, 10)
	if len(ops) == 0 || ops[0].Type != "organize" {
		t.Fatalf("ops=%+v", ops)
	}
	req = httptest.NewRequest("POST", "/api/undo?id="+jsonNumber(ops[0].ID), nil)
	w = httptest.NewRecorder()
	undoHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("undo organize status=%d body=%s", w.Code, w.Body.String())
	}
	oldPath := filepath.Join(root, "周杰伦/旧目录/晴天.mp3")
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("expected restored file %s: %v", oldPath, err)
	}
}

// TestOrganizeConflictAutoSuffix verifies that songs mapping to the same
// target path no longer get skipped: the higher-priority song (flac wins)
// keeps the default name and the rest get " (N)" suffixes.
func TestOrganizeConflictAutoSuffix(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"周杰伦/叶惠美/晴天.flac": testFLAC("晴天", "周杰伦", "叶惠美", "1"),
		"周杰伦/重复/晴天.mp3":   testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// Template without {ext} so the flac and mp3 map to the same target.
	body := `{"template":"{artist}/{album}/{title}"}`
	req := httptest.NewRequest("POST", "/api/organize/preview", strings.NewReader(body))
	w := httptest.NewRecorder()
	organizePreviewHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("preview status=%d", w.Code)
	}
	var plan OrganizePlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Suffixed != 1 || len(plan.Changes) != 2 || plan.Conflicts != 0 {
		t.Fatalf("plan=%+v", plan)
	}
	clean := filepath.Join(root, "周杰伦/叶惠美/晴天")
	suffixed := clean + " (1)"
	var cleanMove, suffixMove OrganizeMove
	for _, c := range plan.Changes {
		if c.To == clean {
			cleanMove = c
		} else if c.To == suffixed {
			suffixMove = c
		}
	}
	if !strings.HasSuffix(cleanMove.From, ".flac") || cleanMove.AutoSuffix {
		t.Errorf("flac should keep the default name: %+v", cleanMove)
	}
	if !strings.HasSuffix(suffixMove.From, ".mp3") || !suffixMove.AutoSuffix {
		t.Errorf("mp3 should get the suffix: %+v", suffixMove)
	}
	req = httptest.NewRequest("POST", "/api/organize/apply", strings.NewReader(body))
	w = httptest.NewRecorder()
	organizeApplyHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("apply status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Moved            int `json:"moved"`
		Suffixed         int `json:"suffixed"`
		ConflictsSkipped int `json:"conflicts_skipped"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Moved != 2 || resp.Suffixed != 1 || resp.ConflictsSkipped != 0 {
		t.Fatalf("resp=%+v body=%s", resp, w.Body.String())
	}
	if _, err := os.Stat(clean); err != nil {
		t.Errorf("expected %s: %v", clean, err)
	}
	if _, err := os.Stat(suffixed); err != nil {
		t.Errorf("expected %s: %v", suffixed, err)
	}
	if _, ok := a.Index.Songs[clean]; !ok {
		t.Errorf("index missing %s", clean)
	}
	if _, ok := a.Index.Songs[suffixed]; !ok {
		t.Errorf("index missing %s", suffixed)
	}
}

// TestOrganizeSuffixSizePriority verifies the larger file wins the default
// name when format and metadata are equal.
func TestOrganizeSuffixSizePriority(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"小/歌.mp3": testMP3("歌", "歌手", "专辑"),
		"大/歌.mp3": testMP3("歌", "歌手", "专辑"),
	})
	p1 := filepath.Join(root, "小/歌.mp3")
	p2 := filepath.Join(root, "大/歌.mp3")
	s1 := a.Index.Songs[p1]
	s2 := a.Index.Songs[p2]
	s1.Size = 100
	s2.Size = 999
	a.Index.Songs[p1] = s1
	a.Index.Songs[p2] = s2
	body := `{"template":"{artist}/{album}/{title}.{ext}"}`
	req := httptest.NewRequest("POST", "/api/organize/preview", strings.NewReader(body))
	w := httptest.NewRecorder()
	organizePreviewHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("preview status=%d", w.Code)
	}
	var plan OrganizePlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	clean := filepath.Join(root, "歌手/专辑/歌.mp3")
	suffixed := filepath.Join(root, "歌手/专辑/歌 (1).mp3")
	if plan.Suffixed != 1 || len(plan.Changes) != 2 {
		t.Fatalf("plan=%+v", plan)
	}
	for _, c := range plan.Changes {
		if c.To == clean && c.From != p2 {
			t.Errorf("larger file %s should keep the default name, got %+v", p2, c)
		}
		if c.To == suffixed && c.From != p1 {
			t.Errorf("smaller file %s should get the suffix, got %+v", p1, c)
		}
	}
	req = httptest.NewRequest("POST", "/api/organize/apply", strings.NewReader(body))
	w = httptest.NewRecorder()
	organizeApplyHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("apply status=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(clean); err != nil {
		t.Errorf("expected %s: %v", clean, err)
	}
	if _, err := os.Stat(suffixed); err != nil {
		t.Errorf("expected %s: %v", suffixed, err)
	}
}

// TestOrganizeSuffixMetadataPriority verifies richer metadata beats a larger
// file when neither is flac.
func TestOrganizeSuffixMetadataPriority(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"甲/歌.mp3": testMP3("歌", "歌手", "专辑"),
		"乙/歌.mp3": testMP3("歌", "歌手", "专辑"),
	})
	p1 := filepath.Join(root, "甲/歌.mp3")
	p2 := filepath.Join(root, "乙/歌.mp3")
	// p1 is larger but p2 has richer metadata: metadata wins.
	s1 := a.Index.Songs[p1]
	s2 := a.Index.Songs[p2]
	s1.Size = 999
	s2.Size = 100
	s2.Year = "2020"
	s2.Track = "1"
	a.Index.Songs[p1] = s1
	a.Index.Songs[p2] = s2
	body := `{"template":"{artist}/{album}/{title}.{ext}"}`
	req := httptest.NewRequest("POST", "/api/organize/preview", strings.NewReader(body))
	w := httptest.NewRecorder()
	organizePreviewHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("preview status=%d", w.Code)
	}
	var plan OrganizePlan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	clean := filepath.Join(root, "歌手/专辑/歌.mp3")
	for _, c := range plan.Changes {
		if c.To == clean && c.From != p2 {
			t.Errorf("richer-metadata file %s should keep the default name, got %+v", p2, c)
		}
	}
}

// TestOrganizeProgressStatus verifies the progress endpoint reflects a
// completed organize run (the apply handler keeps its synchronous contract).
func TestOrganizeProgressStatus(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"歌手/专辑1/a.flac": testFLAC("歌A", "歌手", "专辑1", "1"),
		"歌手/专辑2/b.mp3":  testMP3("歌B", "歌手", "专辑2"),
	})
	body := `{"template":"{artist}/{album}/{title}.{ext}"}`
	req := httptest.NewRequest("POST", "/api/organize/apply", strings.NewReader(body))
	w := httptest.NewRecorder()
	organizeApplyHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("apply status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/organize/progress", nil)
	w = httptest.NewRecorder()
	organizeProgressHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("progress status=%d body=%s", w.Code, w.Body.String())
	}
	var st organizeJobStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Done || st.Running || st.Total != 2 || st.Processed != 2 || st.Moved != 2 {
		t.Errorf("status=%+v", st)
	}
}

// TestUndoContinueOnError verifies that an organize undo which hits a broken
// move aborts by default, but with continue_error=1 still reverts the
// remaining moves and reports the failures.
func TestUndoContinueOnError(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"歌手/专辑1/a.flac": testFLAC("歌A", "歌手", "专辑1", "1"),
		"歌手/专辑2/b.mp3":  testMP3("歌B", "歌手", "专辑2"),
	})
	body := `{"template":"{artist}/{album}/{title}.{ext}"}`
	req := httptest.NewRequest("POST", "/api/organize/apply", strings.NewReader(body))
	w := httptest.NewRecorder()
	organizeApplyHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("apply status=%d body=%s", w.Code, w.Body.String())
	}
	ops, _ := dbListOperations(a.DB, 10)
	var op *Operation
	for i := range ops {
		if ops[i].Type == "organize" {
			cp := ops[i]
			op = &cp
			break
		}
	}
	if op == nil {
		t.Fatal("no organize operation recorded")
	}
	moves := movesFromOperation(op)
	if len(moves) != 2 {
		t.Fatalf("moves=%+v", moves)
	}
	// Break the move that reverse-order undo attempts first.
	victim := moves[len(moves)-1]
	if err := os.Remove(victim.To); err != nil {
		t.Fatal(err)
	}
	// Strict undo: abort with an error, restore nothing.
	req = httptest.NewRequest("POST", "/api/undo?id="+strconv.FormatInt(op.ID, 10), nil)
	w = httptest.NewRecorder()
	undoHandler(a, w, req)
	if w.Code != 500 {
		t.Fatalf("strict undo status=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(victim.From); err == nil {
		t.Error("strict undo should not have restored anything")
	}
	// Continue-on-error: the broken move is reported, the rest still reverts.
	req = httptest.NewRequest("POST", "/api/undo?id="+strconv.FormatInt(op.ID, 10)+"&continue_error=1", nil)
	w = httptest.NewRecorder()
	undoHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("continue undo status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	errs, _ := resp["undo_errors"].([]any)
	if len(errs) != 1 {
		t.Errorf("undo_errors=%v", resp["undo_errors"])
	}
	other := moves[0]
	if _, err := os.Stat(other.From); err != nil {
		t.Errorf("surviving move not restored: %v", err)
	}
	if _, err := os.Stat(other.To); err == nil {
		t.Error("surviving move still at organized path")
	}
}

// TestUndoProgressStatus verifies that undoing an organize operation exposes
// per-file progress via /api/undo/progress (one step per moved file).
func TestUndoProgressStatus(t *testing.T) {
	a, _ := setupTestApp(t, map[string][]byte{
		"歌手/专辑1/a.flac": testFLAC("歌A", "歌手", "专辑1", "1"),
		"歌手/专辑2/b.mp3":  testMP3("歌B", "歌手", "专辑2"),
	})
	body := `{"template":"{artist}/{album}/{title}.{ext}"}`
	req := httptest.NewRequest("POST", "/api/organize/apply", strings.NewReader(body))
	w := httptest.NewRecorder()
	organizeApplyHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("apply status=%d body=%s", w.Code, w.Body.String())
	}
	ops, _ := dbListOperations(a.DB, 10)
	var op *Operation
	for i := range ops {
		if ops[i].Type == "organize" {
			cp := ops[i]
			op = &cp
			break
		}
	}
	if op == nil {
		t.Fatal("no organize operation recorded")
	}
	// Undo the organize operation (2 moves -> 2 undo steps).
	req = httptest.NewRequest("POST", "/api/undo?id="+strconv.FormatInt(op.ID, 10), nil)
	w = httptest.NewRecorder()
	undoHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("undo status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/undo/progress", nil)
	w = httptest.NewRecorder()
	undoProgressHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("progress status=%d body=%s", w.Code, w.Body.String())
	}
	var st undoJobStatus
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Done || st.Running || st.Total != 2 || st.Processed != 2 || st.Errors != 0 {
		t.Errorf("status=%+v", st)
	}
}

func jsonNumber(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestFLACRoundtripKeepsAudio(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.flac")
	orig := testFLAC("歌名", "", "专辑", "1")
	if err := os.WriteFile(p, orig, 0644); err != nil {
		t.Fatal(err)
	}
	tag, _, err := readFLAC(p)
	if err != nil {
		t.Fatal(err)
	}
	if tag.Title != "歌名" || tag.Album != "专辑" || tag.Track != "1" {
		t.Fatalf("readFLAC=%+v", tag)
	}
	tag.Artist = "歌手"
	if err := writeFLAC(p, tag); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(p)
	if !bytes.HasSuffix(after, []byte{0xFF, 0xF8, 0x69, 0x08, 0x00, 0x01, 0x02, 0x03}) {
		t.Errorf("FLAC audio tail lost")
	}
	tag2, _, err := readFLAC(p)
	if err != nil || tag2.Artist != "歌手" || tag2.Title != "歌名" {
		t.Errorf("after writeFLAC=%+v err=%v", tag2, err)
	}
}

func TestWriteFLACRejectsInvalidFile(t *testing.T) {
	dir := t.TempDir()
	// Corrupted file: high-entropy bytes without the fLaC header must not be
	// silently "saved" as success.
	p := filepath.Join(dir, "broken.flac")
	garbage := bytes.Repeat([]byte{0xE8, 0x6C, 0x3D, 0xD2, 0x1A, 0x84, 0x34, 0x06}, 4096)
	if err := os.WriteFile(p, garbage, 0644); err != nil {
		t.Fatal(err)
	}
	err := writeFLAC(p, Tag{Title: "傻瓜与野丫头", SupportedWrite: true})
	if err == nil {
		t.Fatal("writeFLAC on non-FLAC file returned nil (silent success)")
	}
	after, _ := os.ReadFile(p)
	if !bytes.Equal(after, garbage) {
		t.Errorf("corrupted file was modified by writeFLAC")
	}
	// Empty file should also fail instead of silently succeeding.
	empty := filepath.Join(dir, "empty.flac")
	if err := os.WriteFile(empty, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeFLAC(empty, Tag{Title: "x"}); err == nil {
		t.Fatal("writeFLAC on empty file returned nil")
	}
}

func TestStandardDSFWriteRead(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "18.dsf")
	payload := []byte("DSD-format-payload-without-id3")
	hdr := make([]byte, 28)
	copy(hdr[:4], "DSD ")
	binary.LittleEndian.PutUint64(hdr[4:12], 28)
	binary.LittleEndian.PutUint64(hdr[12:20], uint64(28+len(payload)))
	binary.LittleEndian.PutUint64(hdr[20:28], 0)
	orig := append(hdr, payload...)
	if err := os.WriteFile(p, orig, 0644); err != nil {
		t.Fatal(err)
	}
	tag, _, err := readDSFStandard(p)
	if err != nil {
		t.Fatal(err)
	}
	if tag.Title != "" || !tag.SupportedWrite {
		t.Fatalf("initial tag=%+v", tag)
	}
	lyrics := "[00:00.00]18 - G.E.M. 邓紫棋\n[00:01.00]词：G.E.M. 邓紫棋\n[00:02.00]曲：G.E.M. 邓紫棋\n[00:03.00]OP：蜂鸟音乐"
	cover := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0xFF, 0xD9}
	newTag := Tag{Title: "18", Artist: "G.E.M.邓紫棋", Album: "18...", Year: "2009", Lyrics: lyrics, Cover: cover, CoverMime: "image/jpeg"}
	if err := writeDSFStandard(p, newTag); err != nil {
		t.Fatal(err)
	}
	got, _, err := readDSFStandard(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "18" || got.Artist != "G.E.M.邓紫棋" || got.Album != "18..." || got.Year != "2009" {
		t.Fatalf("read back=%+v", got)
	}
	if got.Lyrics != lyrics {
		t.Errorf("lyrics mismatch: got %q want %q", got.Lyrics, lyrics)
	}
	if !bytes.Equal(got.Cover, cover) || got.CoverMime != "image/jpeg" {
		t.Errorf("cover mismatch: len=%d mime=%q prefix=% x", len(got.Cover), got.CoverMime, got.Cover)
	}
	after, _ := os.ReadFile(p)
	if len(after) < 28+len(payload) || !bytes.Equal(after[28:28+len(payload)], payload) {
		t.Errorf("DSF payload changed")
	}
	// rewrite existing tag with new artist (in-place/streaming path)
	newTag.Artist = "邓紫棋"
	if err := writeDSFStandard(p, newTag); err != nil {
		t.Fatal(err)
	}
	got2, _, _ := readDSFStandard(p)
	if got2.Artist != "邓紫棋" || got2.Title != "18" {
		t.Errorf("after rewrite=%+v", got2)
	}
	if got2.Lyrics != lyrics || !bytes.Equal(got2.Cover, cover) {
		t.Errorf("after rewrite lyrics/cover mismatch: lyrics=%q coverLen=%d", got2.Lyrics, len(got2.Cover))
	}
}

// TestDSFDurationRead builds a standard DSF with a fmt chunk (DSD64 stereo,
// 60s per channel) and verifies both readers report the correct duration.
func TestDSFDurationRead(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "dur.dsf")
	const rate = 2822400
	const seconds = 60
	payload := []byte("0123456789abcdef")
	dataChunk := make([]byte, 12)
	copy(dataChunk[:4], "data")
	binary.LittleEndian.PutUint64(dataChunk[4:12], uint64(12+len(payload)))
	dataChunk = append(dataChunk, payload...)
	fmtChunk := make([]byte, 52)
	copy(fmtChunk[:4], "fmt ")
	binary.LittleEndian.PutUint64(fmtChunk[4:12], 52)
	binary.LittleEndian.PutUint32(fmtChunk[12:16], 1) // format version
	binary.LittleEndian.PutUint32(fmtChunk[16:20], 0) // format id: DSD raw
	binary.LittleEndian.PutUint32(fmtChunk[20:24], 1) // channel type
	binary.LittleEndian.PutUint32(fmtChunk[24:28], 2) // channel num
	binary.LittleEndian.PutUint32(fmtChunk[28:32], rate)
	binary.LittleEndian.PutUint32(fmtChunk[32:36], 1) // bits per sample
	binary.LittleEndian.PutUint64(fmtChunk[36:44], uint64(rate*seconds))
	binary.LittleEndian.PutUint32(fmtChunk[44:48], 4096) // block size per channel
	hdr := make([]byte, 28)
	copy(hdr[:4], "DSD ")
	binary.LittleEndian.PutUint64(hdr[4:12], 28)
	binary.LittleEndian.PutUint64(hdr[12:20], uint64(28+len(fmtChunk)+len(dataChunk)))
	binary.LittleEndian.PutUint64(hdr[20:28], 28)
	if err := os.WriteFile(p, append(hdr, append(fmtChunk, dataChunk...)...), 0644); err != nil {
		t.Fatal(err)
	}
	_, dur, err := readDSFStandard(p)
	if err != nil {
		t.Fatal(err)
	}
	if dur < 59.9 || dur > 60.1 {
		t.Errorf("readDSFStandard duration=%v want 60", dur)
	}
	_, dur2, err := readDSFStandardLite(p)
	if err != nil {
		t.Fatal(err)
	}
	if dur2 < 59.9 || dur2 > 60.1 {
		t.Errorf("readDSFStandardLite duration=%v want 60", dur2)
	}
	if d3 := dsfFileDuration(p); d3 < 59.9 || d3 > 60.1 {
		t.Errorf("dsfFileDuration=%v want 60", d3)
	}
	// A DSF without a fmt chunk reports zero duration instead of failing.
	p2 := filepath.Join(dir, "nofmt.dsf")
	if err := os.WriteFile(p2, append(hdr[:20], append(hdr[20:28], payload...)...), 0644); err != nil {
		t.Fatal(err)
	}
	if _, dur3, err := readDSFStandard(p2); err != nil || dur3 != 0 {
		t.Errorf("nofmt duration=%v err=%v want 0/nil", dur3, err)
	}
}

// TestPrefixedID3DSFCompat covers nonstandard DSF rippers that put a leading
// ID3v2 tag before the DSD chunk: both readers/writers must locate the tag
// and the DSD stream correctly.
func TestPrefixedID3DSFCompat(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "prefixed.dsf")
	payload := []byte("DSD-format-payload-without-id3")
	hdr := make([]byte, 28)
	copy(hdr[:4], "DSD ")
	binary.LittleEndian.PutUint64(hdr[4:12], 28)
	binary.LittleEndian.PutUint64(hdr[12:20], uint64(28+len(payload)))
	binary.LittleEndian.PutUint64(hdr[20:28], 0)
	id3 := buildID3([]ID3Frame{encodeID3TextFrame("TIT2", "18"), encodeID3TextFrame("TPE1", "G.E.M.邓紫棋")})
	if err := os.WriteFile(p, append(id3, append(hdr, payload...)...), 0644); err != nil {
		t.Fatal(err)
	}
	tag, _, err := readDSFStandard(p)
	if err != nil {
		t.Fatal(err)
	}
	if tag.Title != "18" || tag.Artist != "G.E.M.邓紫棋" {
		t.Fatalf("read=%+v", tag)
	}
	newTag := Tag{Title: "18", Artist: "邓紫棋", Album: "18", SupportedWrite: true}
	if err := writeDSFStandard(p, newTag); err != nil {
		t.Fatal(err)
	}
	got, _, err := readDSFStandard(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "18" || got.Artist != "邓紫棋" {
		t.Fatalf("after write=%+v", got)
	}
	after, _ := os.ReadFile(p)
	if !bytes.Contains(after, payload) {
		t.Error("DSF payload lost after write")
	}
}

func TestWriteFLACKeepsStreamInfoFirst(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.flac")
	orig := testFLAC("歌名", "歌手", "专辑", "1")
	if err := os.WriteFile(p, orig, 0644); err != nil {
		t.Fatal(err)
	}
	tag, _, err := readFLAC(p)
	if err != nil {
		t.Fatal(err)
	}
	tag.Artist = "新歌手"
	if err := writeFLAC(p, tag); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 8 || string(data[:4]) != "fLaC" || data[4]&0x7f != 0 {
		t.Fatalf("STREAMINFO is not the first metadata block: % x", data[:8])
	}
	if flacNeedsRepair(p) {
		t.Fatal("freshly written FLAC should not need repair")
	}
}

func TestParseLegacyUSLTAndAPIC(t *testing.T) {
	body, enc := encodeID3Text("中文歌词测试")
	legacy := ID3Frame{ID: "USLT", Data: append([]byte{enc, 'x', 'x', 'x', 0}, body...)}
	if got := parseUSLT(legacy); got.Text != "中文歌词测试" {
		t.Fatalf("legacy USLT parse=%q", got.Text)
	}
	cur := encodeID3USLTFrame("中文歌词测试")
	if got := parseUSLT(cur); got.Text != "中文歌词测试" {
		t.Fatalf("USLT parse=%q", got.Text)
	}
	img := []byte{0xFF, 0xD8, 0xFF, 0xE0, 1, 2, 3, 0xFF, 0xD9}
	apic := encodeID3APICFrame(img, "image/jpeg")
	gotImg, mime := parseAPIC(apic)
	if mime != "image/jpeg" || !bytes.Equal(gotImg, img) {
		t.Fatalf("APIC parse mime=%q img=% x", mime, gotImg)
	}
}

func TestJSLiteralToJSON(t *testing.T) {
	in := []byte("{'abslist':[{'MUSICRID':'MUSIC_123','SONGNAME':'Don\\'t Cry','ARTIST':'A','ALBUM':'B'}]}")
	var m map[string]any
	if err := json.Unmarshal(jsLiteralToJSON(in), &m); err != nil {
		t.Fatalf("json: %v", err)
	}
	list := getList(m, "abslist")
	if len(list) != 1 || firstString(list[0], "SONGNAME") != "Don't Cry" {
		t.Fatalf("unexpected: %#v", m)
	}
}

func TestFLACPictureBlockRoundtrip(t *testing.T) {
	img := append([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, make([]byte, 200)...)
	img = append(img, 0xFF, 0xD8, 0xFF, 0xE0) // inner bytes that look like JPEG must not confuse parser
	block := makePictureBlock(img, "image/png")
	got, mime := parseFLACPictureBlock(block)
	if mime != "image/png" || !bytes.Equal(got, img) {
		t.Fatalf("picture block parse mismatch mime=%q len=%d", mime, len(got))
	}
	if beUint32(block[0:4]) != 3 {
		t.Fatalf("picture type not front cover: % x", block[:8])
	}
}

func TestMislabeledMP3AsFLACReadWriteMetadata(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "晚安·吾爱.flac")
	orig := testMP3("原歌名", "原歌手", "原专辑")
	if err := os.WriteFile(p, orig, 0644); err != nil {
		t.Fatal(err)
	}
	if got := contentFormat(p); got != "mp3" {
		t.Fatalf("contentFormat=%q, want mp3", got)
	}
	tag, _, err := readSongFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if tag.Title != "原歌名" || tag.Artist != "原歌手" || tag.Album != "原专辑" {
		t.Fatalf("readSongFile=%+v", tag)
	}
	if !tag.SupportedWrite {
		t.Fatal("mislabeled MP3 should report SupportedWrite=true")
	}
	upd := tag
	upd.Title = "晚安·吾爱"
	upd.Artist = "测试歌手"
	upd.Album = "测试专辑"
	upd.Year = "2024"
	upd.Lyrics = "[00:00.00]测试歌词"
	if err := applyTagsFile(p, upd); err != nil {
		t.Fatalf("applyTagsFile: %v", err)
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(after, []byte{0xFF, 0xFB, 0x90, 0x64, 1, 2, 3, 4}) {
		t.Error("MP3 audio payload lost after writing metadata")
	}
	if len(after) >= 4 && string(after[:4]) == "fLaC" {
		t.Error("mislabeled MP3 was rewritten as FLAC")
	}
	got, _, err := readSongFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "晚安·吾爱" || got.Artist != "测试歌手" || got.Album != "测试专辑" ||
		got.Year != "2024" || got.Lyrics != "[00:00.00]测试歌词" {
		t.Fatalf("after write=%+v", got)
	}
}
