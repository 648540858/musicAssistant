package app

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// trashDirName 是旧版应用回收站在每个音乐库根目录下的目录名。
// 新版本回收站已移出音乐库目录，放到 DataDir/trash/<root-hash>，避免
// 飞牛音乐等扫描同一音乐目录时把回收站歌曲重新扫入曲库。
const trashDirName = ".musicassistant-trash"

// trashRootFor 返回音乐库根目录 root 对应的回收站目录。
// 回收站放在应用数据目录下，与音乐库根目录彻底分离；没有 DataDir 时
// 回退到旧行为（库内隐藏目录）。
func trashRootFor(a *App, root string) string {
	rootClean := filepath.Clean(root)
	if a == nil || strings.TrimSpace(a.DataDir) == "" {
		return filepath.Join(rootClean, trashDirName)
	}
	sum := sha1.Sum([]byte(rootClean))
	return filepath.Join(a.DataDir, "trash", hex.EncodeToString(sum[:]))
}

func legacyTrashRootFor(root string) string {
	return filepath.Join(filepath.Clean(root), trashDirName)
}

// trashRootsFor 返回 root 的回收站目录候选：新位置 + 旧版库内隐藏目录
// （兼容升级前已移入回收站的文件）。
func trashRootsFor(a *App, root string) []string {
	newRoot := filepath.Clean(trashRootFor(a, root))
	legacy := filepath.Clean(legacyTrashRootFor(root))
	if newRoot == legacy {
		return []string{newRoot}
	}
	return []string{newRoot, legacy}
}

// uniqueTrashDest 计算原库内文件 orig 移入回收站后的目标路径：
// 保持相对目录结构不变；若同名文件已占用（此前移入过且未清空），
// 在扩展名前追加 " (N)" 避免覆盖。
func uniqueTrashDest(a *App, root, orig string) (string, error) {
	rootClean := filepath.Clean(root)
	clean := filepath.Clean(orig)
	rel, err := filepath.Rel(rootClean, clean)
	if err != nil || rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径不在音乐库目录内，无法移入回收站: %s", clean)
	}
	dest := filepath.Join(trashRootFor(a, rootClean), rel)
	for i := 1; i <= 1000; i++ {
		if !pathOccupied(dest) {
			return dest, nil
		}
		dest = insertNameSuffix(dest, i)
	}
	return "", fmt.Errorf("回收站同名文件过多，无法生成不冲突的路径: %s", clean)
}

// copyFileTo 复制文件内容并保留权限位（跨设备回退使用）。
func copyFileTo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, srcInfo.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// moveFileTo 优先同卷 rename；跨设备（EXDEV）时回退为复制+删除。
// 失败时不破坏源文件。
func moveFileTo(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err := copyFileTo(src, dst); err != nil {
		_ = os.Remove(dst) // 清理不完整的副本
		return err
	}
	return os.Remove(src)
}

// moveToTrash 把音乐库文件移入应用级回收站，并把回收站副本的
// mtime 设为当前时间，使保留期从「移入回收站」的时刻开始计算。
func moveToTrash(a *App, orig, root string) (string, error) {
	dst, err := uniqueTrashDest(a, root, orig)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return "", err
	}
	if err := moveFileTo(orig, dst); err != nil {
		return "", err
	}
	now := time.Now()
	if err := os.Chtimes(dst, now, now); err != nil {
		// mtime 标记失败不致命：仅影响保留期计时的精度。
		logApp("回收站副本时间标记失败: %s (%v)", dst, err)
	}
	return dst, nil
}

// restoreFromTrash 把回收站文件移回原路径；原路径已被占用时报错。
func restoreFromTrash(trashPath, orig string) error {
	if pathOccupied(orig) {
		return fmt.Errorf("原路径已被占用，无法恢复: %s", orig)
	}
	if err := os.MkdirAll(filepath.Dir(orig), 0755); err != nil {
		return err
	}
	return moveFileTo(trashPath, orig)
}

// trashEntryForPath 判断回收站路径 trashPath 属于哪个音乐库根目录，
// 并返回其相对回收站根目录的相对路径（用于推算原路径）。
func trashEntryForPath(a *App, trashPath string) (root, rel string, err error) {
	clean := filepath.Clean(trashPath)
	for _, r := range a.currentLibraryRoots() {
		for _, trashRoot := range trashRootsFor(a, r) {
			if !strings.HasPrefix(clean, trashRoot+string(filepath.Separator)) {
				continue
			}
			r2, e := filepath.Rel(trashRoot, clean)
			if e != nil || r2 == "." || r2 == "" || r2 == ".." || strings.HasPrefix(r2, ".."+string(filepath.Separator)) {
				continue
			}
			return r, r2, nil
		}
	}
	return "", "", fmt.Errorf("不是应用回收站内的文件: %s", trashPath)
}

// trashPreviewSong 为回收站内的受支持音频文件构造临时 Song 信息，
// 仅供试听（/api/audio）与标签展示（/api/song）使用；不写入索引与数据库。
// 路径必须位于某个音乐库根目录的应用回收站内，防止越权读取任意路径。
func trashPreviewSong(a *App, p string) (Song, bool) {
	if a == nil || !supportedFormat(p) {
		return Song{}, false
	}
	if _, _, err := trashEntryForPath(a, p); err != nil {
		return Song{}, false
	}
	clean := filepath.Clean(p)
	st, err := os.Stat(clean)
	if err != nil || st.IsDir() {
		return Song{}, false
	}
	s := Song{
		Path:   clean,
		Title:  strings.TrimSuffix(filepath.Base(clean), filepath.Ext(clean)),
		Size:   st.Size(),
		MTime:  st.ModTime().Unix(),
		Format: formatName(clean),
	}
	return s, true
}

type trashEntry struct {
	Root     string `json:"root"`
	Path     string `json:"path"`      // 回收站中的实际路径
	OrigPath string `json:"orig_path"` // 恢复后将回到原库内路径
	Size     int64  `json:"size"`
	MTime    int64  `json:"mtime"` // 移入回收站的时间
}

// listTrashFiles 列出各音乐库根目录下回收站内的文件（不含子目录）。
// limit<=0 表示不限制；返回总文件数、总字节数与是否被截断。
func listTrashFiles(a *App, limit int) ([]trashEntry, int, int64, bool) {
	entries := []trashEntry{}
	totalFiles, totalBytes := 0, int64(0)
	truncated := false
	for _, root := range a.currentLibraryRoots() {
		for _, trashRoot := range trashRootsFor(a, root) {
			_ = filepath.WalkDir(trashRoot, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil // 不存在的回收站目录直接跳过
				}
				if d.IsDir() || !d.Type().IsRegular() {
					return nil
				}
				info, e := d.Info()
				if e != nil {
					return nil
				}
				totalFiles++
				totalBytes += info.Size()
				if limit > 0 && len(entries) >= limit {
					truncated = true
					return fs.SkipAll
				}
				rel, rerr := filepath.Rel(trashRoot, p)
				if rerr != nil {
					return nil
				}
				entries = append(entries, trashEntry{
					Root:     root,
					Path:     p,
					OrigPath: filepath.Join(root, rel),
					Size:     info.Size(),
					MTime:    info.ModTime().Unix(),
				})
				return nil
			})
		}
	}
	sortTrashEntries(entries)
	return entries, totalFiles, totalBytes, truncated
}

// trashTotals 只统计回收站文件数量与总大小（设置页展示用）。
func trashTotals(a *App) (int, int64) {
	_, files, bytes, _ := listTrashFiles(a, 0)
	return files, bytes
}

// purgeTrashDir 删除回收站目录中 mtime 早于 cutoff 的文件，
// 并自底向上清理空目录。cutoff 取未来时间时只清理空目录。
func purgeTrashDir(dir string, cutoff int64) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, nil // 目录不存在或不可读：跳过
	}
	removed := 0
	empty := true
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		if e.IsDir() {
			n, _ := purgeTrashDir(full, cutoff)
			removed += n
			// 递归后子目录可能已变空并被递归自身删除（ReadDir 报错）；
			// 仅当子目录仍有内容时才标记当前目录不可删除。
			if rest, rerr := os.ReadDir(full); rerr == nil && len(rest) > 0 {
				empty = false
			}
			_ = os.Remove(full) // 尽力删除空目录（已被递归删除则为空操作）
		} else {
			if !e.Type().IsRegular() {
				empty = false
				continue
			}
			info, e2 := e.Info()
			if e2 != nil {
				empty = false
				continue
			}
			if info.ModTime().Unix() < cutoff {
				if rerr := os.Remove(full); rerr == nil {
					removed++
				} else {
					empty = false
					logApp("回收站过期文件删除失败: %s (%v)", full, rerr)
				}
			} else {
				empty = false
			}
		}
	}
	if empty {
		_ = os.Remove(dir)
	}
	return removed, nil
}

// purgeExpiredTrashFiles 清理各音乐库回收站中超过保留期的文件。
func purgeExpiredTrashFiles(a *App, cutoff int64) (int, []string) {
	removed := 0
	errs := []string{}
	for _, root := range a.currentLibraryRoots() {
		for _, trashRoot := range trashRootsFor(a, root) {
			n, err := purgeTrashDir(trashRoot, cutoff)
			removed += n
			if err != nil {
				errs = append(errs, err.Error())
			}
		}
	}
	return removed, errs
}

// removeAllTrashFiles 永久删除所有音乐库回收站内的文件与空目录。
func removeAllTrashFiles(a *App) (int, []string) {
	removed := 0
	errs := []string{}
	for _, root := range a.currentLibraryRoots() {
		for _, trashRoot := range trashRootsFor(a, root) {
			n, es := removeAllInDir(trashRoot)
			removed += n
			errs = append(errs, es...)
			_ = os.Remove(trashRoot)
		}
	}
	return removed, errs
}

func removeAllInDir(dir string) (int, []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, nil
	}
	removed := 0
	errs := []string{}
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		if e.IsDir() {
			n, es := removeAllInDir(full)
			removed += n
			errs = append(errs, es...)
			_ = os.Remove(full)
		} else if err := os.Remove(full); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", full, err))
		} else {
			removed++
		}
	}
	return removed, errs
}

func purgeEmptyTrashDirsForRoot(a *App, root string) {
	for _, trashRoot := range trashRootsFor(a, root) {
		_, _ = purgeTrashDir(trashRoot, 0)
	}
}

// migrateLegacyTrash 把旧版位于音乐库根目录下的 .musicassistant-trash
// 迁移到新的 DataDir 回收站目录，并同步更新操作历史中的回收站路径，
// 保证历史撤销仍然可用。
func migrateLegacyTrash(a *App) {
	if a == nil {
		return
	}
	for _, root := range a.currentLibraryRoots() {
		root = filepath.Clean(root)
		legacy := legacyTrashRootFor(root)
		destRoot := filepath.Clean(trashRootFor(a, root))
		if legacy == destRoot {
			continue
		}
		st, err := os.Stat(legacy)
		if err != nil || !st.IsDir() {
			continue
		}
		moved := map[string]string{}
		_ = filepath.WalkDir(legacy, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || !d.Type().IsRegular() {
				return nil
			}
			rel, relErr := filepath.Rel(legacy, p)
			if relErr != nil {
				return nil
			}
			info, infoErr := d.Info()
			orig := filepath.Join(root, rel)
			dst, dstErr := uniqueTrashDest(a, root, orig)
			if dstErr != nil {
				logApp("迁移旧回收站文件失败: %s (%v)", p, dstErr)
				return nil
			}
			if mkErr := os.MkdirAll(filepath.Dir(dst), 0755); mkErr != nil {
				logApp("迁移旧回收站目录失败: %s (%v)", dst, mkErr)
				return nil
			}
			if mvErr := moveFileTo(p, dst); mvErr != nil {
				logApp("迁移旧回收站文件失败: %s -> %s (%v)", p, dst, mvErr)
				return nil
			}
			// 保持移入回收站时间，避免迁移改变保留期计算（跨设备复制时 rename 不会保留 mtime）。
			if infoErr == nil {
				_ = os.Chtimes(dst, info.ModTime(), info.ModTime())
			}
			moved[filepath.Clean(p)] = filepath.Clean(dst)
			return nil
		})
		if len(moved) > 0 {
			rewriteTrashPathsInOperations(a, moved)
			logApp("旧回收站已迁移: %s -> %s files=%d", legacy, destRoot, len(moved))
		}
		removeEmptyDirs(legacy)
	}
}

func removeEmptyDirs(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	empty := true
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if removeEmptyDirs(full) {
				_ = os.Remove(full)
			} else {
				empty = false
			}
		} else {
			empty = false
		}
	}
	if empty {
		_ = os.Remove(dir)
		return true
	}
	return false
}

func rewriteTrashPathsInOperations(a *App, moved map[string]string) {
	if a == nil || a.DB == nil || len(moved) == 0 {
		return
	}
	rows, err := a.DB.Query(`SELECT id, details_json FROM operations WHERE details_json LIKE ?`, "%musicassistant-trash%")
	if err != nil {
		return
	}
	type opRow struct {
		id  int64
		raw string
	}
	recs := []opRow{}
	for rows.Next() {
		var r opRow
		if err := rows.Scan(&r.id, &r.raw); err == nil {
			recs = append(recs, r)
		}
	}
	rows.Close()
	for _, r := range recs {
		var v any
		if json.Unmarshal([]byte(r.raw), &v) != nil {
			continue
		}
		changed := false
		replaceTrashPaths(&v, moved, &changed)
		if !changed {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		if _, err := a.DB.Exec(`UPDATE operations SET details_json=? WHERE id=?`, string(b), r.id); err != nil {
			logApp("更新旧回收站操作历史失败: id=%d (%v)", r.id, err)
		}
	}
}

func replaceTrashPaths(v *any, moved map[string]string, changed *bool) {
	switch x := (*v).(type) {
	case map[string]any:
		for k, val := range x {
			replaceTrashPaths(&val, moved, changed)
			x[k] = val
		}
	case []any:
		for i := range x {
			replaceTrashPaths(&x[i], moved, changed)
		}
	case string:
		if np, ok := moved[filepath.Clean(x)]; ok {
			*v = np
			*changed = true
		}
	}
}

// purgeExpiredData 按「操作历史自动清理」设置清理过期数据：
// operations 表中早于保留期的记录 + 回收站中超过保留期的文件。
// 保留期为 0 时不做任何清理。
func purgeExpiredData(a *App) {
	if a == nil {
		return
	}
	days := a.currentHistoryRetentionDays()
	if days <= 0 {
		return
	}
	// 刚保存过清理设置时延迟执行，避免误选保留期导致立即清理。
	a.settingsMu.RLock()
	notBefore := a.Settings.CleanupNotBefore
	a.settingsMu.RUnlock()
	if notBefore > 0 && time.Now().Unix() < notBefore {
		return
	}
	cutoff := time.Now().Add(-time.Duration(days) * 24 * time.Hour).Unix()
	opsRemoved := int64(0)
	if a.DB != nil {
		n, err := dbDeleteOperationsBefore(a.DB, cutoff)
		if err != nil {
			logApp("清理过期操作记录失败: %v", err)
		} else {
			opsRemoved = n
		}
	}
	filesRemoved, errs := purgeExpiredTrashFiles(a, cutoff)
	if opsRemoved > 0 || filesRemoved > 0 {
		logApp("自动清理完成: 过期操作记录 %d 条，回收站文件 %d 个（保留期 %d 天）%s",
			opsRemoved, filesRemoved, days, strings.Join(errs, "; "))
	}
}

// purgeExpiredDataAsync 在后台执行自动清理并兜住 panic，
// 供启动与扫描完成后的钩子使用。
func purgeExpiredDataAsync(a *App) {
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				logApp("自动清理 panic: %v", rec)
			}
		}()
		purgeExpiredData(a)
	}()
}

func trashListHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	qv := req.URL.Query()
	page := parseIntSafe(qv.Get("page"), 1)
	if page < 1 {
		page = 1
	}
	size := parseIntSafe(qv.Get("size"), 50)
	if size < 1 {
		size = 1
	}
	if size > 500 {
		size = 500
	}
	q := strings.TrimSpace(qv.Get("q"))
	entries, totalFiles, totalBytes, _ := listTrashFiles(a, 0)
	if q != "" {
		lq := strings.ToLower(q)
		filtered := make([]trashEntry, 0, len(entries))
		for _, e := range entries {
			name := strings.ToLower(filepath.Base(e.Path))
			if strings.Contains(name, lq) || strings.Contains(strings.ToLower(e.OrigPath), lq) || strings.Contains(strings.ToLower(e.Root), lq) {
				filtered = append(filtered, e)
			}
		}
		entries = filtered
	}
	matched := len(entries)
	totalPages := 0
	if matched > 0 {
		totalPages = (matched + size - 1) / size
	}
	if page > totalPages {
		page = totalPages
	}
	start := (page - 1) * size
	if start < 0 {
		start = 0
	}
	if start > matched {
		start = matched
	}
	end := start + size
	if end > matched {
		end = matched
	}
	sendJson(w, 200, map[string]any{
		"ok":            true,
		"entries":       entries[start:end],
		"page":          page,
		"size":          size,
		"matched_total": matched,
		"total_files":   totalFiles,
		"total_bytes":   totalBytes,
		"total_pages":   totalPages,
	})
}

func trashRestoreHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	var body struct {
		Paths []string `json:"paths"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<20))
	if err := dec.Decode(&body); err != nil {
		sendError(w, 400, "invalid JSON: "+err.Error())
		return
	}
	if len(body.Paths) == 0 {
		sendError(w, 400, "没有选择要恢复的文件")
		return
	}
	seen := map[string]bool{}
	restored := []string{}
	errorsList := []map[string]any{}
	for _, p := range body.Paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		root, rel, err := trashEntryForPath(a, p)
		if err != nil {
			errorsList = append(errorsList, map[string]any{"path": p, "error": err.Error()})
			continue
		}
		orig := filepath.Join(root, rel)
		if _, err := os.Lstat(p); err != nil {
			errorsList = append(errorsList, map[string]any{"path": p, "error": "回收站中文件不存在: " + err.Error()})
			continue
		}
		if err := restoreFromTrash(p, orig); err != nil {
			errorsList = append(errorsList, map[string]any{"path": p, "error": err.Error()})
			continue
		}
		// 重新入库：重建曲目录目并持久化。
		ns := makeSongEntry(orig, Song{Path: orig})
		a.persistSong(ns)
		// 清理回收站中的空目录（cutoff=0：不删除任何文件，仅剪枝空目录）。
		purgeEmptyTrashDirsForRoot(a, root)
		restored = append(restored, orig)
		logApp("回收站文件已恢复: %s -> %s", p, orig)
	}
	if len(restored) > 0 {
		a.refreshCatalog()
	}
	sendJson(w, 200, map[string]any{"ok": true, "restored": restored, "errors": errorsList})
}

// trashRestoreAllHandler 把各音乐库回收站内的全部文件恢复到各自的原位置。
// 逐个恢复：单个文件失败（如原路径已被占用）不影响其余文件，
// 失败原因在 errors 中逐条返回。
func trashRestoreAllHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	entries, _, _, _ := listTrashFiles(a, 0)
	if len(entries) == 0 {
		sendJson(w, 200, map[string]any{"ok": true, "restored": []string{}, "errors": []map[string]any{}})
		return
	}
	restored := []string{}
	errorsList := []map[string]any{}
	for _, e := range entries {
		if err := restoreFromTrash(e.Path, e.OrigPath); err != nil {
			errorsList = append(errorsList, map[string]any{"path": e.Path, "error": err.Error()})
			continue
		}
		// 重新入库：重建曲目录目并持久化。
		ns := makeSongEntry(e.OrigPath, Song{Path: e.OrigPath})
		a.persistSong(ns)
		// 清理回收站中的空目录（cutoff=0：不删除任何文件，仅剪枝空目录）。
		purgeEmptyTrashDirsForRoot(a, e.Root)
		restored = append(restored, e.OrigPath)
		logApp("回收站文件已恢复（全部恢复）: %s -> %s", e.Path, e.OrigPath)
	}
	if len(restored) > 0 {
		a.refreshCatalog()
	}
	sendJson(w, 200, map[string]any{"ok": true, "restored": restored, "errors": errorsList})
}

// trashDeleteHandler 彻底删除回收站内指定文件：文件直接移除，
// 不再可恢复（与 restore 对称；单个失败不影响其余，成功后剪枝空目录）。
func trashDeleteHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	var body struct {
		Paths []string `json:"paths"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<20))
	if err := dec.Decode(&body); err != nil {
		sendError(w, 400, "invalid JSON: "+err.Error())
		return
	}
	if len(body.Paths) == 0 {
		sendError(w, 400, "没有选择要彻底删除的文件")
		return
	}
	seen := map[string]bool{}
	removed := []string{}
	errorsList := []map[string]any{}
	roots := map[string]bool{}
	for _, p := range body.Paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		root, _, err := trashEntryForPath(a, p)
		if err != nil {
			errorsList = append(errorsList, map[string]any{"path": p, "error": err.Error()})
			continue
		}
		if _, err := os.Lstat(p); err != nil {
			errorsList = append(errorsList, map[string]any{"path": p, "error": "回收站中文件不存在: " + err.Error()})
			continue
		}
		if err := os.Remove(p); err != nil {
			errorsList = append(errorsList, map[string]any{"path": p, "error": "彻底删除失败: " + err.Error()})
			continue
		}
		roots[root] = true
		removed = append(removed, p)
		logApp("已彻底删除回收站文件: %s", p)
	}
	for root := range roots {
		purgeEmptyTrashDirsForRoot(a, root)
	}
	sendJson(w, 200, map[string]any{"ok": true, "removed": removed, "errors": errorsList})
}

func trashEmptyHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	removed, errs := removeAllTrashFiles(a)
	logApp("清空回收站: 删除 %d 个文件", removed)
	sendJson(w, 200, map[string]any{"ok": true, "removed": removed, "errors": errs})
}

func sortTrashEntries(entries []trashEntry) {
	// 新近移入的排在前面（按 mtime 降序）。
	for i := 1; i < len(entries); i++ {
		for j := i; j > 0 && entries[j].MTime > entries[j-1].MTime; j-- {
			entries[j], entries[j-1] = entries[j-1], entries[j]
		}
	}
}
