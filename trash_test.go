package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDeleteMovesToTrashAndUndoRestores 验证：删除 = 移入应用级回收站，
// 扫描器不会把回收站内容当作曲库文件，撤销删除可完整恢复文件与索引。
func TestDeleteMovesToTrashAndUndoRestores(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
		"歌手B/专辑2/b.mp3":  testMP3("歌B", "歌手B", "专辑2"),
	})
	p := filepath.Join(root, "歌手A/专辑1/a.flac")
	req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(p), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	trashPath, _ := resp["trash_path"].(string)
	if trashPath == "" {
		t.Fatalf("delete response missing trash_path: %s", w.Body.String())
	}
	// 原文件已不在，回收站副本存在。
	if _, err := os.Stat(p); err == nil {
		t.Error("original file should be gone after delete")
	}
	if _, err := os.Stat(trashPath); err != nil {
		t.Fatalf("trash copy missing: %v", err)
	}
	// 索引与数据库已移除该歌曲。
	if _, ok := a.Index.Songs[p]; ok {
		t.Error("song still in memory index")
	}
	songs, err := dbLoadSongs(a.DB)
	if err != nil || len(songs) != 1 {
		t.Fatalf("db songs=%d err=%v", len(songs), err)
	}
	// 重新扫描：回收站（. 开头目录）不应被当作新增歌曲。
	stats, err := scanLibraryIncremental(a, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Added != 0 || len(a.Index.Songs) != 1 {
		t.Fatalf("rescan stats=%+v songs=%d (trash leaked into library)", stats, len(a.Index.Songs))
	}
	// 操作历史记录 delete，且带回收站路径（可撤销）。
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
		t.Fatal("no delete operation recorded")
	}
	if !deleteOpUndoable(delOp) {
		t.Fatalf("delete op should be undoable: %+v", delOp.Details)
	}
	// 撤销删除：文件回到原位，重新入库，回收站副本消失，空目录被剪枝。
	req = httptest.NewRequest("POST", "/api/undo?id="+strconv.FormatInt(delOp.ID, 10), nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("undo status=%d body=%s", w.Code, w.Body.String())
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("file not restored: %v", err)
	}
	if !bytes.Contains(data, []byte("歌A")) {
		t.Error("restored file content mismatch")
	}
	if _, err := os.Stat(trashPath); err == nil {
		t.Error("trash copy should be gone after restore")
	}
	if _, ok := a.Index.Songs[p]; !ok {
		t.Error("song missing from index after restore")
	}
	songs, err = dbLoadSongs(a.DB)
	if err != nil || len(songs) != 2 {
		t.Fatalf("db songs after restore=%d err=%v", len(songs), err)
	}
}

// TestTrashCollisionSuffix 验证：同名文件再次移入回收站时追加 " (N)"
// 后缀，不覆盖已有回收站副本。
func TestTrashCollisionSuffix(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
	})
	p := filepath.Join(root, "歌手A/专辑1/a.flac")
	// 第一次删除。
	req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(p), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("first delete status=%d", w.Code)
	}
	var resp1 map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp1)
	first, _ := resp1["trash_path"].(string)
	// 通过文件管理器重新放回原路径，再删除一次。
	os.MkdirAll(filepath.Dir(p), 0755)
	os.WriteFile(p, testFLAC("歌A", "歌手A", "专辑1", "1"), 0644)
	if _, err := scanLibraryIncremental(a, nil); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest("POST", "/api/delete?path="+queryEscape(p), nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("second delete status=%d", w.Code)
	}
	var resp2 map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp2)
	second, _ := resp2["trash_path"].(string)
	if second == first {
		t.Fatalf("second delete should not reuse occupied trash path (%s)", second)
	}
	if !strings.HasSuffix(second, " (1).flac") {
		t.Errorf("expected collision suffix, got %s", second)
	}
	if _, err := os.Stat(first); err != nil {
		t.Errorf("first trash copy lost: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Errorf("second trash copy missing: %v", err)
	}
}

// TestTrashRestoreBlockedByOccupiedTarget 验证：原路径已被占用时拒绝恢复。
func TestTrashRestoreBlockedByOccupiedTarget(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
	})
	p := filepath.Join(root, "歌手A/专辑1/a.flac")
	req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(p), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	trashPath, _ := resp["trash_path"].(string)
	// 占用原路径。
	os.WriteFile(p, testMP3("其他歌", "其他歌手", "其他专辑"), 0644)
	body, _ := json.Marshal(map[string]any{"paths": []string{trashPath}})
	req = httptest.NewRequest("POST", "/api/trash/restore", bytes.NewReader(body))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("restore status=%d body=%s", w.Code, w.Body.String())
	}
	var rres map[string]any
	json.Unmarshal(w.Body.Bytes(), &rres)
	if len(rres["restored"].([]any)) != 0 {
		t.Errorf("restore should be blocked: %s", w.Body.String())
	}
	errs, _ := rres["errors"].([]any)
	if len(errs) == 0 {
		t.Error("expected an error entry for occupied target")
	}
	// 回收站副本仍在。
	if _, err := os.Stat(trashPath); err != nil {
		t.Error("trash copy should remain after blocked restore")
	}
	// 非回收站路径应被拒绝。
	body, _ = json.Marshal(map[string]any{"paths": []string{p}})
	req = httptest.NewRequest("POST", "/api/trash/restore", bytes.NewReader(body))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	json.Unmarshal(w.Body.Bytes(), &rres)
	if len(rres["errors"].([]any)) == 0 {
		t.Error("non-trash path should be rejected")
	}
}

// TestTrashListAndEmpty 验证回收站列表与手动清空。
func TestTrashListAndEmpty(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
		"歌手B/专辑2/b.mp3":  testMP3("歌B", "歌手B", "专辑2"),
	})
	pa := filepath.Join(root, "歌手A/专辑1/a.flac")
	pb := filepath.Join(root, "歌手B/专辑2/b.mp3")
	for _, p := range []string{pa, pb} {
		req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(p), nil)
		w := httptest.NewRecorder()
		serveApp(a, w, req)
		if w.Code != 200 {
			t.Fatalf("delete %s status=%d", p, w.Code)
		}
	}
	req := httptest.NewRequest("GET", "/api/trash", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("trash list status=%d body=%s", w.Code, w.Body.String())
	}
	var lst struct {
		Entries    []trashEntry `json:"entries"`
		TotalFiles int          `json:"total_files"`
		TotalBytes int64        `json:"total_bytes"`
	}
	json.Unmarshal(w.Body.Bytes(), &lst)
	if len(lst.Entries) != 2 || lst.TotalFiles != 2 {
		t.Fatalf("trash list=%+v", lst)
	}
	orig := map[string]bool{}
	for _, e := range lst.Entries {
		orig[e.OrigPath] = true
	}
	if !orig[pa] || !orig[pb] {
		t.Errorf("orig paths missing: %v", orig)
	}
	// 手动清空。
	req = httptest.NewRequest("POST", "/api/trash/empty", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("trash empty status=%d body=%s", w.Code, w.Body.String())
	}
	var emp map[string]any
	json.Unmarshal(w.Body.Bytes(), &emp)
	if n, _ := emp["removed"].(float64); n != 2 {
		t.Errorf("removed=%v want 2", emp["removed"])
	}
	if _, err := os.Stat(filepath.Join(root, trashDirName, "歌手A", "专辑1", "a.flac")); err == nil {
		t.Error("trashed file should be gone after empty")
	}
	req = httptest.NewRequest("GET", "/api/trash", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	json.Unmarshal(w.Body.Bytes(), &lst)
	if lst.TotalFiles != 0 {
		t.Errorf("trash should be empty after clear: %+v", lst)
	}
}

// TestTrashPurgeFollowsRetention 验证自动清理：回收站文件与操作记录
// 按同一保留期清理；保留期为 0 时不清理。
func TestTrashPurgeFollowsRetention(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
		"歌手B/专辑2/b.mp3":  testMP3("歌B", "歌手B", "专辑2"),
	})
	pa := filepath.Join(root, "歌手A/专辑1/a.flac")
	req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(pa), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	trashPath, _ := resp["trash_path"].(string)
	// 造一条过期操作记录（10 天前）。
	oldTime := time.Now().Add(-10 * 24 * time.Hour).Unix()
	if _, err := dbRecordOperation(a.DB, Operation{Type: "delete", Time: oldTime, Path: pa, Source: "user", Details: map[string]any{"deleted": true}}); err != nil {
		t.Fatal(err)
	}
	// 保留期 7 天：过期记录与回收站文件都应被清理。
	if err := a.saveHistoryRetention(7); err != nil {
		t.Fatal(err)
	}
	// 模拟保存后 2 小时延迟已过：清除延迟门，验证清理逻辑本身。
	a.Settings.CleanupNotBefore = 0
	// 把回收站副本的 mtime 调整为 10 天前（模拟早已移入）。
	os.Chtimes(trashPath, time.Now().Add(-10*24*time.Hour), time.Now().Add(-10*24*time.Hour))
	purgeExpiredData(a)
	if _, err := os.Stat(trashPath); err == nil {
		t.Error("expired trash file should be purged")
	}
	// 过期记录被清理，但删除 API 产生的新记录（今天）应保留。
	n, err := dbCountOperations(a.DB)
	if err != nil || n != 1 {
		t.Errorf("expired operations should be purged, fresh kept: n=%d err=%v", n, err)
	}
	// 保留期 0：不清理任何内容。
	pb := filepath.Join(root, "歌手B/专辑2/b.mp3")
	req = httptest.NewRequest("POST", "/api/delete?path="+queryEscape(pb), nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	json.Unmarshal(w.Body.Bytes(), &resp)
	trashPath2, _ := resp["trash_path"].(string)
	os.Chtimes(trashPath2, time.Now().Add(-365*24*time.Hour), time.Now().Add(-365*24*time.Hour))
	if _, err := dbRecordOperation(a.DB, Operation{Type: "delete", Time: oldTime, Path: pb, Source: "user"}); err != nil {
		t.Fatal(err)
	}
	if err := a.saveHistoryRetention(0); err != nil {
		t.Fatal(err)
	}
	a.Settings.CleanupNotBefore = 0
	purgeExpiredData(a)
	if _, err := os.Stat(trashPath2); err != nil {
		t.Errorf("retention=0 must not purge trash: %v", err)
	}
	// 3 条记录：pa 的新删除记录 + pb 的新删除记录 + pb 的过期记录，均保留。
	if n, _ := dbCountOperations(a.DB); n != 3 {
		t.Errorf("retention=0 must not purge operations: n=%d", n)
	}
}

// TestPurgeDelayedAfterRetentionSave 验证保存清理设置后延迟执行：
// 保存保留期后 2 小时延迟窗口内 purge 不执行，截止过后正常清理，
// 避免误选保留期导致回收站文件被立即清理。
func TestPurgeDelayedAfterRetentionSave(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
	})
	pa := filepath.Join(root, "歌手A/专辑1/a.flac")
	req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(pa), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	trashPath, _ := resp["trash_path"].(string)
	oldTime := time.Now().Add(-10 * 24 * time.Hour).Unix()
	if _, err := dbRecordOperation(a.DB, Operation{Type: "delete", Time: oldTime, Path: pa, Source: "user", Details: map[string]any{"deleted": true}}); err != nil {
		t.Fatal(err)
	}
	if err := a.saveHistoryRetention(7); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(trashPath, time.Now().Add(-10*24*time.Hour), time.Now().Add(-10*24*time.Hour))
	// 延迟窗口内：不清理任何内容。
	purgeExpiredData(a)
	if _, err := os.Stat(trashPath); err != nil {
		t.Error("保存后延迟窗口内不应清理回收站文件")
	}
	if n, _ := dbCountOperations(a.DB); n != 2 {
		t.Errorf("延迟窗口内不应清理过期操作记录: n=%d", n)
	}
	// 延迟截止已过：正常清理。
	a.Settings.CleanupNotBefore = time.Now().Add(-time.Second).Unix()
	purgeExpiredData(a)
	if _, err := os.Stat(trashPath); err == nil {
		t.Error("延迟截止后应清理过期的回收站文件")
	}
	if n, _ := dbCountOperations(a.DB); n != 1 {
		t.Errorf("延迟截止后应清理过期操作记录: n=%d", n)
	}
}

// TestDeleteBatchMovesAndUndo 验证批量删除移入回收站、撤销批量恢复，
// 以及 continue_error 在部分回收站文件缺失时的行为。
func TestDeleteBatchMovesAndUndo(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
		"歌手B/专辑2/b.mp3":  testMP3("歌B", "歌手B", "专辑2"),
	})
	pa := filepath.Join(root, "歌手A/专辑1/a.flac")
	pb := filepath.Join(root, "歌手B/专辑2/b.mp3")
	body, _ := json.Marshal(map[string]any{"paths": []string{pa, pb}})
	req := httptest.NewRequest("POST", "/api/deleteBatch", bytes.NewReader(body))
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("batch delete status=%d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	if del, _ := resp["deleted"].([]any); len(del) != 2 {
		t.Fatalf("deleted=%v", resp["deleted"])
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
		t.Fatal("no batch delete operation recorded")
	}
	moves := deleteUndoMoves(delOp)
	if len(moves) != 2 {
		t.Fatalf("moves=%+v", moves)
	}
	if undoStepCount(delOp) != 2 {
		t.Errorf("undoStepCount=%d want 2", undoStepCount(delOp))
	}
	// 破坏第一个恢复目标（逆序恢复时最后处理）的回收站副本。
	victim := moves[len(moves)-1]
	os.Remove(victim.From)
	// 严格撤销应报错。
	req = httptest.NewRequest("POST", "/api/undo?id="+strconv.FormatInt(delOp.ID, 10), nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 500 {
		t.Fatalf("strict undo status=%d body=%s", w.Code, w.Body.String())
	}
	// continue_error：其余文件仍恢复。
	req = httptest.NewRequest("POST", "/api/undo?id="+strconv.FormatInt(delOp.ID, 10)+"&continue_error=1", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("continue undo status=%d body=%s", w.Code, w.Body.String())
	}
	var ures map[string]any
	json.Unmarshal(w.Body.Bytes(), &ures)
	errs, _ := ures["undo_errors"].([]any)
	if len(errs) != 1 {
		t.Errorf("undo_errors=%v", ures["undo_errors"])
	}
	other := moves[0]
	if _, err := os.Stat(other.To); err != nil {
		t.Errorf("other file not restored: %v", err)
	}
	if _, ok := a.Index.Songs[other.To]; !ok {
		t.Error("restored song missing from index")
	}
}

// TestHistoryClearKeepsTrash 验证「清空操作历史」只删除记录，
// 回收站文件不受影响。
func TestHistoryClearKeepsTrash(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"歌手A/专辑1/a.flac": testFLAC("歌A", "歌手A", "专辑1", "1"),
	})
	p := filepath.Join(root, "歌手A/专辑1/a.flac")
	req := httptest.NewRequest("POST", "/api/delete?path="+queryEscape(p), nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	var resp map[string]any
	json.Unmarshal(w.Body.Bytes(), &resp)
	trashPath, _ := resp["trash_path"].(string)
	req = httptest.NewRequest("POST", "/api/history/clear", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("history clear status=%d body=%s", w.Code, w.Body.String())
	}
	var cres map[string]any
	json.Unmarshal(w.Body.Bytes(), &cres)
	if n, _ := cres["deleted_operations"].(float64); n < 1 {
		t.Errorf("deleted_operations=%v", cres["deleted_operations"])
	}
	if n, err := dbCountOperations(a.DB); err != nil || n != 0 {
		t.Errorf("operations remain after clear: n=%d err=%v", n, err)
	}
	// 回收站文件仍在。
	if _, err := os.Stat(trashPath); err != nil {
		t.Error("trash file should survive history clear")
	}
	// GET 方法应被拒绝。
	req = httptest.NewRequest("GET", "/api/history/clear", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 405 {
		t.Errorf("GET history/clear status=%d", w.Code)
	}
}

// TestHistoryRetentionSettings 验证保留期设置的读取、保存、校验与持久化，
// 以及其它设置保存不会丢失该字段（回归）。
func TestHistoryRetentionSettings(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("晴天", "周杰伦", "叶惠美"),
	})
	// GET 默认值：30 天 + 可选项。
	req := httptest.NewRequest("GET", "/api/settings/history", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("retention get status=%d body=%s", w.Code, w.Body.String())
	}
	var got map[string]any
	json.Unmarshal(w.Body.Bytes(), &got)
	if d, _ := got["history_retention_days"].(float64); d != 30 {
		t.Errorf("default retention=%v want 30", got["history_retention_days"])
	}
	opts, _ := got["history_retention_options"].([]any)
	if len(opts) != 5 {
		t.Errorf("retention options=%v", got["history_retention_options"])
	}
	// 保存 7 天。
	req = httptest.NewRequest("POST", "/api/settings/history", strings.NewReader(`{"history_retention_days":7}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("retention post status=%d body=%s", w.Code, w.Body.String())
	}
	if a.currentHistoryRetentionDays() != 7 {
		t.Errorf("retention after save=%d want 7", a.currentHistoryRetentionDays())
	}
	// 保存其它设置不得丢失保留期（回归：saveAppSettings 曾丢失字段）。
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"providers":["qq","kuwo"],"score_weights":{"title":50,"artist":30,"cover":10,"lyrics":10}}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("settings post status=%d", w.Code)
	}
	if a.currentHistoryRetentionDays() != 7 {
		t.Errorf("retention wiped by scrape save=%d", a.currentHistoryRetentionDays())
	}
	if err := persistLibraryRoots(a, []string{root}); err != nil {
		t.Fatalf("persistLibraryRoots: %v", err)
	}
	if a.currentHistoryRetentionDays() != 7 {
		t.Errorf("retention wiped by library-root save=%d", a.currentHistoryRetentionDays())
	}
	// 落盘的 settings.json 携带保留期。
	raw, err := os.ReadFile(filepath.Join(a.DataDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	json.Unmarshal(raw, &stored)
	if d, _ := stored["history_retention_days"].(float64); d != 7 {
		t.Errorf("persisted retention=%v", stored["history_retention_days"])
	}
	// 重启后从磁盘恢复。
	a2 := initApp([]string{root}, a.DataDir, []string{"qq", "kugou"}, "", "missing", "")
	if a2.currentHistoryRetentionDays() != 7 {
		t.Errorf("retention after re-init=%d want 7", a2.currentHistoryRetentionDays())
	}
	// 显式 0（不自动清理）也应持久化。
	req = httptest.NewRequest("POST", "/api/settings/history", strings.NewReader(`{"history_retention_days":0}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("retention=0 post status=%d body=%s", w.Code, w.Body.String())
	}
	a3 := initApp([]string{root}, a.DataDir, []string{"qq", "kugou"}, "", "missing", "")
	if a3.currentHistoryRetentionDays() != 0 {
		t.Errorf("retention=0 after re-init=%d want 0", a3.currentHistoryRetentionDays())
	}
	// 非法值应拒绝。
	req = httptest.NewRequest("POST", "/api/settings/history", strings.NewReader(`{"history_retention_days":45}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Errorf("invalid retention status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestDuplicateRecommendations 验证重复检测的智能推荐：
// 歌曲组按 flac→元数据→大小 推荐保留；专辑组推荐保留歌曲最多的目录。
func TestDuplicateRecommendations(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"目录T/歌X.flac": testFLAC("歌X", "歌手X", "专辑T", "1"),
		"目录T2/歌X.mp3": testMP3("歌X", "歌手X", "专辑T"),
		"目录A/歌1.flac": testFLAC("歌1", "歌手A", "专辑A", "1"),
		"目录A/歌2.flac": testFLAC("歌2", "歌手A", "专辑A", "2"),
		"目录B/歌1.flac": testFLAC("歌1", "歌手A", "专辑A", "1"),
	})
	req := httptest.NewRequest("GET", "/api/duplicates", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("duplicates status=%d body=%s", w.Code, w.Body.String())
	}
	// 明细列表由后端内存缓存分页提供，推荐校验基于明细端点。
	req2 := httptest.NewRequest("GET", "/api/duplicates/detail?page=1&page_size=100", nil)
	w2 := httptest.NewRecorder()
	dupDetailHandler(a, w2, req2)
	if w2.Code != 200 {
		t.Fatalf("duplicates detail status=%d body=%s", w2.Code, w2.Body.String())
	}
	var resp struct {
		Groups []struct {
			Kind    string      `json:"kind"`
			Songs   []SongBrief `json:"songs"`
			Keep    string      `json:"keep"`
			KeepDir string      `json:"keep_dir"`
			Delete  []string    `json:"delete"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// 歌曲组（歌X）：flac 推荐保留，mp3 推荐删除。
	var trackFound bool
	for _, g := range resp.Groups {
		if g.Kind != "track" {
			continue
		}
		hasSongX := false
		for _, s := range g.Songs {
			if s.Title == "歌X" && s.Album == "专辑T" {
				hasSongX = true
			}
		}
		if !hasSongX {
			continue
		}
		trackFound = true
		flacPath := filepath.Join(root, "目录T/歌X.flac")
		mp3Path := filepath.Join(root, "目录T2/歌X.mp3")
		if g.Keep != flacPath {
			t.Errorf("track keep=%s want %s", g.Keep, flacPath)
		}
		if len(g.Delete) != 1 || g.Delete[0] != mp3Path {
			t.Errorf("track delete=%v want [%s]", g.Delete, mp3Path)
		}
	}
	if !trackFound {
		t.Error("expected a duplicate track group")
	}
	// 专辑组（专辑A）：保留歌曲最多的目录（目录A，2 首），删除目录B 的文件。
	var albumFound bool
	for _, g := range resp.Groups {
		if g.Kind != "album" {
			continue
		}
		hasAlbumA := false
		for _, s := range g.Songs {
			if s.Album == "专辑A" && s.Artist == "歌手A" {
				hasAlbumA = true
			}
		}
		if !hasAlbumA {
			continue
		}
		albumFound = true
		dirA := filepath.Join(root, "目录A")
		if g.KeepDir != dirA {
			t.Errorf("album keep_dir=%s want %s", g.KeepDir, dirA)
		}
		want := filepath.Join(root, "目录B/歌1.flac")
		found := false
		for _, d := range g.Delete {
			if d == want {
				found = true
			}
		}
		if !found {
			t.Errorf("album delete=%v should contain %s", g.Delete, want)
		}
	}
	if !albumFound {
		t.Error("expected a duplicate album group")
	}
}

func queryEscape(p string) string {
	return url.QueryEscape(p)
}
