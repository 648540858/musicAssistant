package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func tagFieldValue(t Tag, field string) string {
	switch field {
	case "title":
		return t.Title
	case "artist":
		return t.Artist
	case "album":
		return t.Album
	case "year":
		return t.Year
	case "track":
		return t.Track
	case "disc":
		return t.Disc
	case "lyrics":
		return t.Lyrics
	}
	return ""
}

func setTagField(t *Tag, field, value string) {
	switch field {
	case "title":
		t.Title = value
	case "artist":
		t.Artist = value
	case "album":
		t.Album = value
	case "year":
		t.Year = value
	case "track":
		t.Track = value
	case "disc":
		t.Disc = value
	case "lyrics":
		t.Lyrics = value
	}
}

func recordMetadataOperation(a *App, opType, source, path string, before, after Tag, changed []string, beforeSources map[string]string) int64 {
	if a == nil || a.DB == nil {
		return 0
	}
	details := map[string]any{
		"changed_fields": changed,
		"before_sources": beforeSources,
	}
	id, err := dbRecordOperation(a.DB, Operation{
		Type: opType, Time: time.Now().Unix(), Path: path, Source: source,
		Before: &before, After: &after, Details: details,
	})
	if err != nil {
		return 0
	}
	return id
}

func historyHandler(a *App, w http.ResponseWriter, req *http.Request) {
	limit := parseIntSafe(queryValue(req, "limit"), 50)
	if limit < 1 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := parseIntSafe(queryValue(req, "offset"), 0)
	if offset < 0 {
		offset = 0
	}
	ops, err := dbListOperationsPaged(a.DB, limit, offset)
	if err != nil {
		sendError(w, 500, fmt.Sprintf("读取历史失败: %v", err))
		return
	}
	// Hide huge cover bytes from API responses.
	for i := range ops {
		if ops[i].Before != nil {
			ops[i].Before.Cover = nil
		}
		if ops[i].After != nil {
			ops[i].After.Cover = nil
		}
	}
	total := 0
	if n, err := dbCountOperations(a.DB); err == nil {
		total = n
	}
	sendJson(w, 200, map[string]any{"operations": ops, "total": total, "has_more": offset+len(ops) < total})
}

// undoJobStatus mirrors the organize job status pattern so the frontend can
// poll real progress while /api/undo is in flight (a big organize-undo has one
// step per moved file).
type undoJobStatus struct {
	Running    bool   `json:"running"`
	Done       bool   `json:"done"`
	Total      int    `json:"total"`
	Processed  int    `json:"processed"`
	Errors     int    `json:"errors"`
	Finalizing bool   `json:"finalizing"`
	Current    string `json:"current,omitempty"`
	StartedAt  int64  `json:"started_at,omitempty"`
	FinishedAt int64  `json:"finished_at,omitempty"`
}

type undoJobManager struct {
	mu      sync.Mutex
	running bool
	status  undoJobStatus
}

var undoJobs = &undoJobManager{}

func undoProgressHandler(a *App, w http.ResponseWriter, req *http.Request) {
	undoJobs.mu.Lock()
	st := undoJobs.status
	undoJobs.mu.Unlock()
	sendJson(w, 200, st)
}

// begin claims the single undo slot; false when one is already running.
func (m *undoJobManager) begin(total int) bool {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return false
	}
	m.running = true
	m.status = undoJobStatus{Running: true, Total: total, StartedAt: time.Now().Unix()}
	m.mu.Unlock()
	return true
}

func (m *undoJobManager) update(fn func(s *undoJobStatus)) {
	m.mu.Lock()
	fn(&m.status)
	m.mu.Unlock()
}

func (m *undoJobManager) finish() {
	m.mu.Lock()
	m.running = false
	m.status.Running = false
	m.status.Done = true
	m.status.FinishedAt = time.Now().Unix()
	m.mu.Unlock()
}

// deleteUndoMoves 解析删除操作中的「回收站 → 原路径」还原列表。
// 新版删除记录带 moves（批量）或 trash_path（单个）；旧版永久删除
// 记录没有这些信息，返回空列表。
func deleteUndoMoves(op *Operation) []MovePair {
	if op == nil || op.Details == nil {
		return nil
	}
	if moves := movesFromOperation(op); len(moves) > 0 {
		return moves
	}
	trashPath, _ := op.Details["trash_path"].(string)
	root, _ := op.Details["root"].(string)
	if strings.TrimSpace(trashPath) == "" || strings.TrimSpace(root) == "" {
		return nil
	}
	return []MovePair{{From: trashPath, To: op.Path}}
}

// deleteOpUndoable 判断一条删除记录是否可撤销（新版移入回收站的记录）。
func deleteOpUndoable(op *Operation) bool {
	return len(deleteUndoMoves(op)) > 0
}

// undoStepCount reports how many discrete steps an undo performs so the
// progress bar can show real file-level progress.
func undoStepCount(op *Operation) int {
	if op == nil {
		return 1
	}
	switch op.Type {
	case "organize":
		return len(movesFromOperation(op))
	case "delete":
		if moves := deleteUndoMoves(op); len(moves) > 0 {
			return len(moves)
		}
		return 1
	}
	return 1
}

// restoreFieldSources 从操作记录中恢复字段来源（刮削/本地标记）。
func restoreFieldSources(a *App, path string, raw any) {
	if a == nil || a.DB == nil || raw == nil {
		return
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return
	}
	upd := map[string]string{}
	for f, v := range m {
		if sv, ok := v.(string); ok {
			upd[f] = sv
		}
	}
	if len(upd) > 0 {
		_ = dbSetFieldSources(a.DB, path, upd)
	}
}

// restoreDeleteFieldSources 恢复删除操作的字段来源。details 里的
// field_sources 有两种结构：批量删除是 原路径→{字段:来源}，
// 单文件删除是 {字段:来源}。
func restoreDeleteFieldSources(a *App, path string, raw any, moveCount int) {
	if a == nil || a.DB == nil || raw == nil {
		return
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return
	}
	if sub, ok := m[path]; ok {
		restoreFieldSources(a, path, sub)
		return
	}
	if moveCount == 1 {
		flat := true
		for _, v := range m {
			if _, isStr := v.(string); !isStr {
				flat = false
				break
			}
		}
		if flat {
			restoreFieldSources(a, path, m)
		}
	}
}

func undoHandler(a *App, w http.ResponseWriter, req *http.Request) {
	id := int64(parseIntSafe(queryValue(req, "id"), 0))
	var op *Operation
	var err error
	if id > 0 {
		op, err = dbGetOperation(a.DB, id)
	} else {
		op, err = dbLatestUndoableOperation(a.DB)
	}
	if err != nil {
		sendError(w, 404, "没有可撤销的操作")
		return
	}
	if op.Undone {
		sendError(w, 400, "该操作已经撤销过")
		return
	}
	continueOnError := queryValue(req, "continue_error") != ""
	if !undoJobs.begin(undoStepCount(op)) {
		sendError(w, 409, "撤销正在进行中，请稍候再试")
		return
	}
	defer undoJobs.finish()
	failures, err := undoOperation(a, op, continueOnError)
	if err != nil {
		sendError(w, 500, err.Error())
		return
	}
	_ = dbMarkOperationUndone(a.DB, op.ID)
	resp := map[string]any{"ok": true, "operation": op}
	if len(failures) > 0 {
		resp["undo_errors"] = failures
		resp["failed_count"] = len(failures)
	}
	sendJson(w, 200, resp)
}

// undoOperation restores one operation. When continueOnError is set, multi
// step undos (organize moves) keep going after a failed step and return
// the failure messages instead of aborting.
func undoOperation(a *App, op *Operation, continueOnError bool) ([]string, error) {
	switch op.Type {
	case "metadata", "edit", "scrape":
		if op.Before == nil {
			return nil, fmt.Errorf("缺少原始标签快照，无法撤销")
		}
		cur, _, err := readSongFile(op.Path)
		if err != nil {
			return nil, fmt.Errorf("读取当前文件失败: %v", err)
		}
		_ = cur
		restore := *op.Before
		restore.Exact = true
		if err := applyTagsFile(op.Path, restore); err != nil {
			return nil, fmt.Errorf("恢复标签失败: %v", err)
		}
		oldSong := a.songByPath(op.Path)
		if oldSong.Path == "" {
			oldSong = Song{Path: op.Path}
		}
		ns := makeSongEntry(op.Path, oldSong)
		a.persistSong(ns)
		// Restore provenance for changed fields when available.
		changed := []string{}
		if v, ok := op.Details["changed_fields"]; ok {
			if arr, ok := v.([]any); ok {
				for _, x := range arr {
					if f, ok := x.(string); ok {
						changed = append(changed, f)
					}
				}
			} else if arr, ok := v.([]string); ok {
				changed = append(changed, arr...)
			}
		}
		beforeSources := map[string]string{}
		if v, ok := op.Details["before_sources"]; ok {
			if m, ok := v.(map[string]any); ok {
				for k, vv := range m {
					if sv, ok := vv.(string); ok {
						beforeSources[k] = sv
					}
				}
			}
		}
		if len(changed) > 0 {
			upd := map[string]string{}
			for _, f := range changed {
				if src, ok := beforeSources[f]; ok {
					upd[f] = src
				} else {
					upd[f] = "local"
				}
			}
			_ = dbSetFieldSources(a.DB, op.Path, upd)
		}
		undoJobs.update(func(s *undoJobStatus) { s.Processed = 1; s.Current = op.Path })
		a.refreshCatalog()
		return nil, nil
	case "repair":
		backup := ""
		if op.Details != nil {
			if v, ok := op.Details["backup_path"].(string); ok {
				backup = strings.TrimSpace(v)
			}
		}
		if backup == "" {
			return nil, fmt.Errorf("缺少原文件备份路径，无法撤销修复")
		}
		if _, err := os.Stat(backup); err != nil {
			return nil, fmt.Errorf("回收站中找不到原文件备份，无法恢复: %s", backup)
		}
		if _, err := os.Stat(op.Path); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("读取当前文件失败: %v", err)
		}
		// Move the repaired file aside first so a failed restore can be rolled back.
		curTmp := ""
		if pathOccupied(op.Path) {
			f, err := os.CreateTemp(filepath.Dir(op.Path), ".undo-repair-*")
			if err != nil {
				return nil, fmt.Errorf("创建撤销临时文件失败: %v", err)
			}
			curTmp = f.Name()
			_ = f.Close()
			_ = os.Remove(curTmp)
			if err := os.Rename(op.Path, curTmp); err != nil {
				return nil, fmt.Errorf("移动当前修复文件失败: %v", err)
			}
		}
		if err := restoreFromTrash(backup, op.Path); err != nil {
			if curTmp != "" {
				_ = os.Rename(curTmp, op.Path)
			}
			return nil, fmt.Errorf("恢复原文件失败: %v", err)
		}
		if curTmp != "" {
			_ = os.Remove(curTmp)
		}
		oldSong := a.songByPath(op.Path)
		if oldSong.Path == "" {
			oldSong = Song{Path: op.Path}
		}
		ns := makeSongEntry(op.Path, oldSong)
		a.persistSong(ns)
		changed := []string{}
		if op.Details != nil {
			if v, ok := op.Details["changed_fields"]; ok {
				if arr, ok := v.([]any); ok {
					for _, x := range arr {
						if f, ok := x.(string); ok {
							changed = append(changed, f)
						}
					}
				} else if arr, ok := v.([]string); ok {
					changed = append(changed, arr...)
				}
			}
			beforeSources := map[string]string{}
			if v, ok := op.Details["before_sources"]; ok {
				if m, ok := v.(map[string]any); ok {
					for k, vv := range m {
						if sv, ok := vv.(string); ok {
							beforeSources[k] = sv
						}
					}
				}
			}
			if len(changed) > 0 {
				upd := map[string]string{}
				for _, f := range changed {
					if src, ok := beforeSources[f]; ok {
						upd[f] = src
					} else {
						upd[f] = "local"
					}
				}
				_ = dbSetFieldSources(a.DB, op.Path, upd)
			}
		}
		undoJobs.update(func(s *undoJobStatus) { s.Processed = 1; s.Current = op.Path })
		a.refreshCatalog()
		return nil, nil
	case "delete":
		moves := deleteUndoMoves(op)
		if len(moves) == 0 {
			return nil, fmt.Errorf("旧版永久删除记录无法恢复（文件已被永久删除）")
		}
		// 逆序恢复：把回收站中的文件移回原路径，并重新入库。
		failures := []string{}
		var fieldSourcesRaw any
		if op.Details != nil {
			fieldSourcesRaw = op.Details["field_sources"]
		}
		for i := len(moves) - 1; i >= 0; i-- {
			mv := moves[i]
			undoJobs.update(func(s *undoJobStatus) { s.Current = mv.From })
			var err error
			if _, e := os.Stat(mv.From); e != nil {
				err = fmt.Errorf("回收站中文件已不存在，无法恢复: %s", mv.From)
			} else if pathOccupied(mv.To) {
				err = fmt.Errorf("原路径已被占用，无法恢复: %s", mv.To)
			} else if e := os.MkdirAll(filepath.Dir(mv.To), 0755); e != nil {
				err = e
			} else if e := moveFileTo(mv.From, mv.To); e != nil {
				err = e
			}
			if err != nil {
				if !continueOnError {
					return nil, err
				}
				failures = append(failures, err.Error())
				undoJobs.update(func(s *undoJobStatus) { s.Processed++; s.Errors++ })
				continue
			}
			undoJobs.update(func(s *undoJobStatus) { s.Processed++ })
			ns := makeSongEntry(mv.To, Song{Path: mv.To})
			a.persistSong(ns)
			restoreDeleteFieldSources(a, mv.To, fieldSourcesRaw, len(moves))
		}
		undoJobs.update(func(s *undoJobStatus) { s.Finalizing = true })
		a.refreshCatalog()
		_ = saveIndex(a.DataDir, a.Index)
		return failures, nil
	case "organize":
		moves := movesFromOperation(op)
		if len(moves) == 0 {
			return nil, fmt.Errorf("没有可撤销的移动记录")
		}
		// Undo in reverse order.
		failures := []string{}
		for i := len(moves) - 1; i >= 0; i-- {
			mv := moves[i]
			undoJobs.update(func(s *undoJobStatus) { s.Current = mv.To })
			var err error
			if _, e := os.Stat(mv.To); e != nil {
				err = fmt.Errorf("目标文件不存在，无法撤销: %s", mv.To)
			} else if _, e := os.Stat(mv.From); e == nil {
				err = fmt.Errorf("原路径已被占用，无法撤销: %s", mv.From)
			} else if e := os.MkdirAll(filepath.Dir(mv.From), 0755); e != nil {
				err = e
			} else if e := os.Rename(mv.To, mv.From); e != nil {
				err = e
			}
			if err != nil {
				if !continueOnError {
					return nil, err
				}
				failures = append(failures, err.Error())
				undoJobs.update(func(s *undoJobStatus) { s.Processed++; s.Errors++ })
				continue
			}
			undoJobs.update(func(s *undoJobStatus) { s.Processed++ })
			if a.DB != nil {
				_ = dbMoveSongs(a.DB, []MovePair{{From: mv.To, To: mv.From}})
			}
			a.idxMu.Lock()
			if s, ok := a.Index.Songs[mv.To]; ok {
				delete(a.Index.Songs, mv.To)
				s.Path = mv.From
				s.PathNormalized = filepath.Clean(mv.From)
				s.CoverCacheKey = s.Path + ":" + fmt.Sprintf("%d", s.MTime) + ":" + fmt.Sprintf("%d", s.Size)
				a.Index.Songs[mv.From] = s
			}
			a.idxMu.Unlock()
		}
		// Moves reverted; flag the slower index/DB bookkeeping so the progress
		// bar doesn't look stuck at 100%.
		undoJobs.update(func(s *undoJobStatus) { s.Finalizing = true })
		a.refreshCatalog()
		_ = saveIndex(a.DataDir, a.Index)
		return failures, nil
	default:
		return nil, fmt.Errorf("不支持撤销的操作类型: %s", op.Type)
	}
}

// historyClearHandler 处理 POST /api/history/clear：清空全部操作
// 记录（仅记录；回收站文件由保留期策略或手动「清空回收站」处理）。
func historyClearHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	var removed int64
	var err error
	if a != nil && a.DB != nil {
		removed, err = dbDeleteAllOperations(a.DB)
	}
	if err != nil {
		sendError(w, 500, "清空操作历史失败: "+err.Error())
		return
	}
	logApp("操作历史已清空: 删除 %d 条记录", removed)
	sendJson(w, 200, map[string]any{"ok": true, "deleted_operations": removed})
}

func movesFromOperation(op *Operation) []MovePair {
	out := []MovePair{}
	if op == nil || op.Details == nil {
		return out
	}
	v, ok := op.Details["moves"]
	if !ok {
		return out
	}
	b, err := json.Marshal(v)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out
	}
	return out
}

var _ = strings.TrimSpace
