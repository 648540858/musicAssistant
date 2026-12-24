package main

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

func deleteSongHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	// Ensure the target is inside one of the configured roots.
	clean := filepath.Clean(s.Path)
	root := rootForPath(a.Roots, clean)
	if root == "" {
		sendError(w, 403, "拒绝删除：文件不在已配置的音乐库目录内")
		return
	}
	st, err := os.Lstat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			// File already missing: remove stale index entry.
			a.writeMu.Lock()
			derr := deleteSongFromLibrary(a, clean)
			a.writeMu.Unlock()
			if derr != nil {
				sendError(w, 500, "文件已不存在，但清理曲库数据库失败: "+derr.Error())
				return
			}
			dupCacheRemovePaths([]string{clean})
			sendJson(w, 200, map[string]any{"ok": true, "already_gone": true, "path": clean})
			return
		}
		sendError(w, 500, "无法访问文件: "+err.Error())
		return
	}
	if !st.Mode().IsRegular() {
		sendError(w, 400, "目标不是普通文件，拒绝删除")
		return
	}
	absClean, _ := filepath.Abs(clean)
	absRoot, _ := filepath.Abs(root)
	if rel, err := filepath.Rel(absRoot, absClean); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		sendError(w, 403, "拒绝删除：路径越界")
		return
	}
	// 删除 = 移入应用级回收站（库根目录下的 .musicassistant-trash），
	// 可通过操作历史撤销；失败时不删除原文件。
	var fieldSources map[string]string
	if a.DB != nil {
		fieldSources = dbGetFieldSources(a.DB, clean)
	}
	trashPath, err := moveToTrash(a, clean, root)
	if err != nil {
		if os.IsPermission(err) {
			sendError(w, 500, "无权限删除文件: "+friendlyReadError(clean, err))
			return
		}
		sendError(w, 500, "移入回收站失败: "+err.Error())
		return
	}
	a.writeMu.Lock()
	derr := deleteSongFromLibrary(a, clean)
	if derr != nil {
		a.writeMu.Unlock()
		sendError(w, 500, "文件已移入回收站，但更新曲库数据库失败: "+derr.Error())
		return
	}
	logApp("已移入回收站: %s -> %s", clean, trashPath)
	if a.DB != nil {
		details := map[string]any{"deleted": true, "trash_path": trashPath, "root": root}
		if len(fieldSources) > 0 {
			details["field_sources"] = fieldSources
		}
		if _, rerr := dbRecordOperation(a.DB, Operation{
			Type: "delete", Time: time.Now().Unix(), Path: clean, Source: "user",
			Details: details,
		}); rerr != nil {
			logApp("记录删除操作失败: %s: %v", clean, rerr)
		}
	}
	a.writeMu.Unlock()
	dupCacheRemovePaths([]string{clean})
	sendJson(w, 200, map[string]any{"ok": true, "path": clean, "trash_path": trashPath})
}

// deleteSongFromLibrary 从内存索引和 SQLite 曲库中移除指定路径，并记录删除墓碑。
// 调用方必须已持有 a.writeMu，以确保墓碑序号与扫描起始序号处于同一临界区。
// 返回数据库清理错误；内存索引仍会被移除。
func deleteSongFromLibrary(a *App, p string) error {
	a.markDeletedPaths(p)
	a.idxMu.Lock()
	delete(a.Index.Songs, p)
	a.idxMu.Unlock()
	if a.DB != nil {
		if err := dbDeleteSongs(a.DB, []string{p}); err != nil {
			logApp("删除曲库数据库记录失败: %s: %v", p, err)
			return err
		}
		if err := dbSyncCatalog(a.DB, time.Now().Unix()); err != nil {
			logApp("刷新曲库统计失败: %v", err)
			return err
		}
	}
	return nil
}

var _ = fmt.Sprintf

type deleteBatchRequest struct {
	Paths []string `json:"paths"`
}

func deleteBatchHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	var body deleteBatchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<20))
	if err := dec.Decode(&body); err != nil {
		sendError(w, 400, "invalid JSON: "+err.Error())
		return
	}
	if len(body.Paths) == 0 {
		sendError(w, 400, "没有选择要删除的文件")
		return
	}
	deleted, errorsList := deleteBatchCore(a, body.Paths)
	sendJson(w, 200, map[string]any{"ok": true, "deleted": deleted, "errors": errorsList})
}

// deleteJobStatus 批量移入回收站进度状态：删除期间由前端轮询
// /api/deleteBatch/progress 展示按钮 loading 与进度条。
type deleteJobStatus struct {
	Running    bool   `json:"running"`
	Done       bool   `json:"done"`
	Total      int    `json:"total"`
	Processed  int    `json:"processed"`
	Deleted    int    `json:"deleted"`
	Errors     int    `json:"errors"`
	Finalizing bool   `json:"finalizing"`
	Current    string `json:"current,omitempty"`
	StartedAt  int64  `json:"started_at,omitempty"`
	FinishedAt int64  `json:"finished_at,omitempty"`
}

type deleteJobManager struct {
	mu     sync.Mutex
	status deleteJobStatus
}

var deleteJobs = &deleteJobManager{}

func deleteProgressHandler(a *App, w http.ResponseWriter, req *http.Request) {
	deleteJobs.mu.Lock()
	st := deleteJobs.status
	deleteJobs.mu.Unlock()
	sendJson(w, 200, st)
}

func (m *deleteJobManager) begin(total int) {
	m.mu.Lock()
	m.status = deleteJobStatus{Running: true, Total: total, StartedAt: time.Now().Unix()}
	m.mu.Unlock()
}

func (m *deleteJobManager) update(fn func(s *deleteJobStatus)) {
	m.mu.Lock()
	fn(&m.status)
	m.mu.Unlock()
}

func (m *deleteJobManager) finish() {
	m.mu.Lock()
	m.status.Running = false
	m.status.Done = true
	m.status.Finalizing = false
	m.status.FinishedAt = time.Now().Unix()
	m.mu.Unlock()
}

// deleteBatchCore 把 paths 逐个移入回收站并清理曲库索引/数据库记录，
// 返回成功删除的路径与逐条错误。重复检测的批量删除（全部推荐项 / 勾选项 / 逐首）
// 均复用此逻辑，保证回收站/撤销行为一致；删除成功后同步维护重复检测内存缓存。
func deleteBatchCore(a *App, paths []string) ([]string, []map[string]any) {
	deleted := []string{}
	trashPaths := []string{}
	moves := []MovePair{}
	fieldSourcesMap := map[string]map[string]string{}
	errorsList := []map[string]any{}
	uniq := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		uniq = append(uniq, p)
	}
	deleteJobs.begin(len(uniq))
	defer deleteJobs.finish()
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	for _, p := range uniq {
		p := p
		func() {
			deleteJobs.update(func(s *deleteJobStatus) { s.Current = p })
			defer func() {
				deleteJobs.update(func(s *deleteJobStatus) {
					s.Processed++
					s.Deleted = len(deleted)
					s.Errors = len(errorsList)
				})
			}()
			s := getSong(a, p)
			if s.Path == "" {
				errorsList = append(errorsList, map[string]any{"path": p, "error": "歌曲不在曲库中"})
				return
			}
			clean := filepath.Clean(s.Path)
			root := rootForPath(a.Roots, clean)
			if root == "" {
				errorsList = append(errorsList, map[string]any{"path": clean, "error": "不在已配置的音乐库目录内"})
				return
			}
			absClean, _ := filepath.Abs(clean)
			absRoot, _ := filepath.Abs(root)
			if rel, err := filepath.Rel(absRoot, absClean); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				errorsList = append(errorsList, map[string]any{"path": clean, "error": "路径越界"})
				return
			}
			st, err := os.Lstat(clean)
			if err != nil {
				if os.IsNotExist(err) {
					deleted = append(deleted, clean)
					return
				}
				errorsList = append(errorsList, map[string]any{"path": clean, "error": err.Error()})
				return
			}
			if !st.Mode().IsRegular() {
				errorsList = append(errorsList, map[string]any{"path": clean, "error": "目标不是普通文件"})
				return
			}
			// 删除 = 移入应用级回收站，可通过操作历史撤销。
			var sources map[string]string
			if a.DB != nil {
				sources = dbGetFieldSources(a.DB, clean)
			}
			trashPath, err := moveToTrash(a, clean, root)
			if err != nil {
				msg := err.Error()
				if os.IsPermission(err) {
					msg = friendlyReadError(clean, err)
				}
				errorsList = append(errorsList, map[string]any{"path": clean, "error": msg})
				return
			}
			deleted = append(deleted, clean)
			trashPaths = append(trashPaths, trashPath)
			moves = append(moves, MovePair{From: trashPath, To: clean})
			if len(sources) > 0 {
				fieldSourcesMap[clean] = sources
			}
		}()
	}
	if len(deleted) > 0 {
		deleteJobs.update(func(s *deleteJobStatus) { s.Finalizing = true })
		a.markDeletedPaths(deleted...)
		a.idxMu.Lock()
		for _, p := range deleted {
			delete(a.Index.Songs, p)
		}
		a.idxMu.Unlock()
		if a.DB != nil {
			if err := dbDeleteSongs(a.DB, deleted); err != nil {
				logApp("批量删除曲库数据库记录失败: count=%d err=%v", len(deleted), err)
				errorsList = append(errorsList, map[string]any{"path": "", "error": "更新曲库数据库失败，重启后可能恢复: " + err.Error()})
			} else if err := dbSyncCatalog(a.DB, time.Now().Unix()); err != nil {
				logApp("批量刷新曲库统计失败: %v", err)
			}
			if len(moves) > 0 {
				details := map[string]any{"count": len(moves), "paths": deleted, "trash_paths": trashPaths, "moves": moves}
				if len(fieldSourcesMap) > 0 {
					details["field_sources"] = fieldSourcesMap
				}
				if _, rerr := dbRecordOperation(a.DB, Operation{
					Type: "delete", Time: time.Now().Unix(), Path: deleted[0], Source: "user",
					Details: details,
				}); rerr != nil {
					logApp("批量记录删除操作失败: %v", rerr)
				}
			}
		}
		dupCacheRemovePaths(deleted)
		logApp("批量移入回收站: %d 个（成功移动 %d）", len(deleted), len(moves))
	}
	return deleted, errorsList
}
