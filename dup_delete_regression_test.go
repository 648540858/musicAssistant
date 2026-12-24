package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dupRegFetch(t *testing.T, a *App) map[string]any {
	t.Helper()
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	duplicatesHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("duplicates status=%d body=%s", w.Code, w.Body.String())
	}
	// 明细列表由后端内存缓存分页提供；这里取足够大的页以覆盖全部结果。
	req2 := httptest.NewRequest("GET", "/api/duplicates/detail?page=1&page_size=200", nil)
	w2 := httptest.NewRecorder()
	dupDetailHandler(a, w2, req2)
	if w2.Code != 200 {
		t.Fatalf("duplicates detail status=%d body=%s", w2.Code, w2.Body.String())
	}
	var j map[string]any
	if err := json.Unmarshal(w2.Body.Bytes(), &j); err != nil {
		t.Fatalf("decode duplicates detail: %v body=%s", err, w2.Body.String())
	}
	return j
}

func dupRegDeleteBatch(t *testing.T, a *App, paths []string) map[string]any {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"paths": paths})
	req := httptest.NewRequest("POST", "/api/deleteBatch", strings.NewReader(string(b)))
	w := httptest.NewRecorder()
	deleteBatchHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("deleteBatch status=%d body=%s", w.Code, w.Body.String())
	}
	var j map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &j); err != nil {
		t.Fatalf("decode deleteBatch: %v", err)
	}
	return j
}

func dupRegPaths(j map[string]any) []string {
	seen := map[string]bool{}
	out := []string{}
	collect := func(key string) {
		arr, _ := j[key].([]any)
		for _, g := range arr {
			gm, _ := g.(map[string]any)
			dels, _ := gm["delete"].([]any)
			for _, d := range dels {
				p, _ := d.(string)
				if p != "" && !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
	}
	collect("groups")
	return out
}

func dupRegContains(j map[string]any, path string) bool {
	arr, _ := j["groups"].([]any)
	for _, g := range arr {
		gm, _ := g.(map[string]any)
		songs, _ := gm["songs"].([]any)
		for _, s := range songs {
			sm, _ := s.(map[string]any)
			if p, _ := sm["path"].(string); p == path {
				return true
			}
		}
	}
	return false
}

func dupRegDBPaths(t *testing.T, a *App) map[string]bool {
	t.Helper()
	songs, err := dbLoadSongs(a.DB)
	if err != nil {
		t.Fatalf("dbLoadSongs: %v", err)
	}
	out := map[string]bool{}
	for p := range songs {
		out[p] = true
	}
	return out
}

// 核心回归：重复检测弹窗批量移入回收站后，刷新/重新扫描不应再出现已删除文件。
func TestDeleteDuplicatesThenRescanDoesNotReappear(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手X/专辑A/歌1.mp3":   testMP3("歌1", "歌手X", "专辑A"),
		"歌手X/专辑A/歌2.mp3":   testMP3("歌2", "歌手X", "专辑A"),
		"歌手X/专辑A副本/歌1.mp3": testMP3("歌1", "歌手X", "专辑A"),
		"歌手X/专辑A副本/歌2.mp3": testMP3("歌2", "歌手X", "专辑A"),
	})
	j := dupRegFetch(t, a)
	paths := dupRegPaths(j)
	if len(paths) == 0 {
		t.Fatalf("expected duplicates, got %+v", j)
	}
	resp := dupRegDeleteBatch(t, a, paths)
	if errorsList, _ := resp["errors"].([]any); len(errorsList) > 0 {
		t.Fatalf("delete errors: %v", resp["errors"])
	}
	// 删除后立即：内存索引与数据库都不应包含被删路径。
	dbPaths := dupRegDBPaths(t, a)
	for _, p := range paths {
		if _, ok := a.Index.Songs[p]; ok {
			t.Fatalf("deleted path still in memory index: %s", p)
		}
		if dbPaths[p] {
			t.Fatalf("deleted path still in db right after delete: %s", p)
		}
	}
	// 刷新（重新扫描）后：不复活，重复检测不再返回这些路径。
	if _, err := scanLibraryIncremental(a, nil); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	dbPaths = dupRegDBPaths(t, a)
	for _, p := range paths {
		if _, ok := a.Index.Songs[p]; ok {
			t.Fatalf("deleted path resurrected in index after rescan: %s", p)
		}
		if dbPaths[p] {
			t.Fatalf("deleted path resurrected in db after rescan: %s", p)
		}
	}
	j2 := dupRegFetch(t, a)
	for _, p := range paths {
		if dupRegContains(j2, p) {
			t.Fatalf("deleted path still returned by duplicates after rescan: %s", p)
		}
	}
	// 剩余文件仍应存在于索引中。
	remain := filepath.Join(root, "歌手X/专辑A/歌1.mp3")
	if _, ok := a.Index.Songs[remain]; !ok {
		for p := range a.Index.Songs {
			t.Logf("remaining index path: %s", p)
		}
		t.Fatalf("non-deleted path missing after delete+rescan: %s", remain)
	}
}

// 扫描过程中发生删除：墓碑应阻止扫描结果把已删路径写回索引/数据库。
func TestScanTombstoneDropsConcurrentlyDeletedPath(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.mp3": testMP3("歌A", "歌手A", "专辑1"),
		"歌手A/专辑1/b.mp3": testMP3("歌B", "歌手A", "专辑1"),
	})
	p := filepath.Join(root, "歌手A/专辑1/a.mp3")
	other := filepath.Join(root, "歌手A/专辑1/b.mp3")

	// 模拟扫描开始：记录起始删除序号并读取快照。
	a.writeMu.Lock()
	scanSeq := a.currentDeleteSeqLocked()
	a.writeMu.Unlock()

	// 扫描进行中用户删除 a.mp3。
	req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(p), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body.String())
	}

	// 模拟扫描结束，合并的是扫描开始时读到的旧快照（仍包含 a.mp3）。
	newSongs := map[string]Song{
		p:     a.Index.Songs[p], // 旧快照中的条目（删除前读取）
		other: a.Index.Songs[other],
	}
	newSongs[p] = Song{Path: p, Title: "歌A", Artist: "歌手A", Album: "专辑1"}
	stats := ScanStats{}
	dropped := a.applyScanResult(a.Roots, newSongs, scanSeq, &stats)
	found := false
	for _, d := range dropped {
		if d == p {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected deleted path to be dropped by tombstone, dropped=%v", dropped)
	}
	if _, ok := a.Index.Songs[p]; ok {
		t.Fatalf("deleted path resurrected in index by stale scan")
	}
	if dbPaths := dupRegDBPaths(t, a); dbPaths[p] {
		t.Fatalf("deleted path resurrected in db by stale scan")
	}
	if _, ok := a.Index.Songs[other]; !ok {
		t.Fatalf("non-deleted path lost during scan merge")
	}
}

// 批量删除中混有已不存在的文件时，撤销移动列表应对齐且不应 panic。
func TestBatchDeleteMissingFileKeepsUndoMovesAligned(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.mp3": testMP3("歌A", "歌手A", "专辑1"),
		"歌手A/专辑1/b.mp3": testMP3("歌B", "歌手A", "专辑1"),
	})
	pa := filepath.Join(root, "歌手A/专辑1/a.mp3")
	pb := filepath.Join(root, "歌手A/专辑1/b.mp3")
	if err := os.Remove(pa); err != nil {
		t.Fatal(err)
	}
	resp := dupRegDeleteBatch(t, a, []string{pa, pb})
	if deleted, _ := resp["deleted"].([]any); len(deleted) != 2 {
		t.Fatalf("expected 2 deleted, got %v", resp)
	}
	ops, _ := dbListOperations(a.DB, 10)
	var delOp *Operation
	for i := range ops {
		if ops[i].Type == "delete" {
			cp := ops[i]
			delOp = &cp
			break
		}
	}
	if delOp == nil {
		t.Fatal("missing delete operation")
	}
	moves := deleteUndoMoves(delOp)
	if len(moves) != 1 || moves[0].To != pb {
		t.Fatalf("undo moves misaligned: %+v", moves)
	}
	// 撤销应恢复 b.mp3 且不 panic。
	req := httptest.NewRequest("POST", "/api/undo?id="+strings.TrimSpace(jsonInt(delOp.ID)), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("undo status=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(pb); err != nil {
		t.Fatalf("restored file missing: %v", err)
	}
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// 已初始化的数据库在清空全部歌曲后重启，不得从陈旧的 index.json 复活歌曲。
func TestInitAppDoesNotReimportStaleIndexAfterDeleteAll(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.mp3": testMP3("歌A", "歌手A", "专辑1"),
	})
	p := filepath.Join(root, "歌手A/专辑1/a.mp3")
	stale := Index{Songs: map[string]Song{p: a.Index.Songs[p]}, Roots: []string{root}, Updated: 1}
	// 删除全部歌曲。
	resp := dupRegDeleteBatch(t, a, []string{p})
	if deleted, _ := resp["deleted"].([]any); len(deleted) != 1 {
		t.Fatalf("delete failed: %v", resp)
	}
	if len(a.Index.Songs) != 0 {
		t.Fatalf("expected empty index, got %d", len(a.Index.Songs))
	}
	// 写回陈旧 index.json 并模拟重启。
	if err := saveIndex(a.DataDir, stale); err != nil {
		t.Fatal(err)
	}
	b := initApp([]string{root}, a.DataDir, []string{"qq"}, "", "missing", "")
	defer func() {
		if b.DB != nil {
			b.DB.Close()
		}
	}()
	if len(b.Index.Songs) != 0 {
		t.Fatalf("stale index.json resurrected %d songs after restart", len(b.Index.Songs))
	}
	if dbSongs, err := dbLoadSongs(b.DB); err != nil || len(dbSongs) != 0 {
		t.Fatalf("db songs=%d err=%v after restart", len(dbSongs), err)
	}
}

// 移出配置目录的旧歌曲应在下次扫描后从索引和数据库清理。
func TestScanPrunesSongsOutsideCurrentRoots(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"dirA/a.mp3": testMP3("歌A", "歌手A", "专辑1"),
		"dirB/b.mp3": testMP3("歌B", "歌手B", "专辑2"),
	})
	newRoot := filepath.Join(root, "dirA")
	removedDir := filepath.Join(root, "dirB")
	a.writeMu.Lock()
	a.Roots = []string{newRoot}
	a.writeMu.Unlock()
	if _, err := scanLibraryIncremental(a, nil); err != nil {
		t.Fatal(err)
	}
	for p := range a.Index.Songs {
		if strings.HasPrefix(p, removedDir) {
			t.Fatalf("out-of-root song kept in index: %s", p)
		}
	}
	if len(a.Index.Songs) != 1 {
		t.Fatalf("index songs=%d want 1", len(a.Index.Songs))
	}
	for p := range dupRegDBPaths(t, a) {
		if strings.HasPrefix(p, removedDir) {
			t.Fatalf("out-of-root song kept in db: %s", p)
		}
	}
}
