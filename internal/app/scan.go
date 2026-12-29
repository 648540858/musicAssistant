package app

import (
	"database/sql"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

func supportedExtensions() map[string]bool {
	out := map[string]bool{}
	for _, ext := range []string{".mp3", ".flac", ".ogg", ".oga", ".m4a", ".m4b", ".m4p", ".mp4", ".wav", ".dsf", ".dff", ".ape", ".wma", ".aif", ".aiff"} {
		out[ext] = true
	}
	return out
}

func makeSongEntry(p string, old Song) Song {
	st, err := os.Stat(p)
	if err != nil {
		return old
	}
	readStart := time.Now()
	logScan("START file=%s size=%d format=%s", p, st.Size(), formatName(p))
	tag, dur, readErr := safeReadSongFileLite(p)
	readElapsed := time.Since(readStart)
	if readErr != nil {
		logScan("READ-ERROR file=%s err=%v", p, readErr)
	}
	logScan("END file=%s duration_ms=%d hasCover=%v hasLyrics=%v", p, readElapsed.Milliseconds(), len(tag.Cover) > 0 || tag.CoverPresent, tag.Lyrics != "")
	if readElapsed > 300*time.Millisecond {
		logScan("SLOW file=%s duration_ms=%d", p, readElapsed.Milliseconds())
	}
	now := int64(time.Now().Unix())
	s := Song{
		Path:           p,
		Title:          tag.Title,
		Artist:         tag.Artist,
		Album:          tag.Album,
		Year:           tag.Year,
		Track:          tag.Track,
		Disc:           tag.Disc,
		Lyrics:         tag.Lyrics,
		HasCover:       len(tag.Cover) > 0 || tag.CoverPresent,
		HasLyrics:      tag.Lyrics != "",
		Duration:       dur,
		Size:           st.Size(),
		MTime:          int64(st.ModTime().Unix()),
		Format:         contentFormat(p),
		UnknownArtist:  false,
		Updated:        now,
		ScrapeStatus:   old.ScrapeStatus,
		CoverCacheKey:  p + ":" + strconv.FormatInt(int64(st.ModTime().Unix()), 10) + ":" + strconv.FormatInt(st.Size(), 10),
		PathNormalized: path.Clean(p),
	}
	s.Artist = normalizeArtist(s.Artist)
	s.UnknownArtist = isUnknown(s.Artist)
	if spec, ok := readAudioSpec(p); ok {
		s.SampleRate = spec.SampleRate
		s.BitDepth = spec.BitDepth
	} else {
		// 解析失败/不支持：用 -1 哨兵避免旧索引回填逻辑反复重扫该文件。
		s.SampleRate = -1
	}
	if s.Title == "" {
		guess := Tag{}
		guessNameFromFile(p, Tag{}, &guess)
		s.Title = guess.Title
	}
	return s
}

func scanRoots(roots []string, existing map[string]Song) map[string]Song {
	out := map[string]Song{}
	exts := supportedExtensions()
	for _, root := range roots {
		scanOne(root, root, exts, existing, out)
	}
	return out
}

func scanOne(current string, root string, exts map[string]bool, existing map[string]Song, out map[string]Song) {
	dir := path.Clean(current)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		p := path.Join(dir, name)
		if entry.IsDir() {
			scanOne(p, root, exts, existing, out)
			continue
		}
		st, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if st.Mode()&os.ModeSymlink != 0 {
			continue
		}
		ext := strings.ToLower(path.Ext(p))
		if !exts[ext] {
			continue
		}
		old := existing[p]
		// size/mtime 未变时复用旧索引；但旧索引缺采样率且该格式支持解析时刷新，
		// 以便回填音频质量信息（旧库升级后无需全量重扫）。
		if old.Path != "" && old.Size == st.Size() && old.MTime == int64(st.ModTime().Unix()) &&
			!audioSpecBackfillNeeded(old.SampleRate, formatName(p)) {
			out[p] = old
		} else {
			out[p] = makeSongEntry(p, old)
		}
	}
}

type ScanStats struct {
	Total     int   `json:"total"`
	Added     int   `json:"added"`
	Updated   int   `json:"updated"`
	Unchanged int   `json:"unchanged"`
	Removed   int   `json:"removed"`
	Started   int64 `json:"started"`
	Finished  int64 `json:"finished"`
}

func songFieldSources(s Song) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(s.Title) != "" {
		out["title"] = "local"
	}
	if strings.TrimSpace(s.Artist) != "" {
		out["artist"] = "local"
	}
	if strings.TrimSpace(s.Album) != "" {
		out["album"] = "local"
	}
	if strings.TrimSpace(s.Year) != "" {
		out["year"] = "local"
	}
	if strings.TrimSpace(s.Track) != "" {
		out["track"] = "local"
	}
	if strings.TrimSpace(s.Disc) != "" {
		out["disc"] = "local"
	}
	if strings.TrimSpace(s.Lyrics) != "" {
		out["lyrics"] = "local"
	}
	if s.HasCover {
		out["cover"] = "local"
	}
	return out
}

func scanLibraryCore(roots []string, existing map[string]Song, db *sql.DB, dataDir string, progress func(done int, current string) error) (ScanStats, map[string]Song, error) {
	stats := ScanStats{Started: time.Now().Unix()}
	logScan("WALK START roots=%v existing=%d", roots, len(existing))
	exts := supportedExtensions()
	working := make(map[string]Song, len(existing))
	for k, v := range existing {
		working[k] = v
	}
	seen := map[string]bool{}
	type pendingSong struct {
		Song  Song
		IsNew bool
	}
	pending := []pendingSong{}
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		t0 := time.Now()
		songs := make([]Song, 0, len(pending))
		for _, p := range pending {
			songs = append(songs, p.Song)
		}
		if db != nil {
			srcs := make([]map[string]string, len(pending))
			for i, p := range pending {
				srcs[i] = songFieldSources(p.Song)
			}
			if err := dbUpsertSongsWithSources(db, songs, srcs); err != nil {
				logScan("DB-FLUSH-ERROR count=%d err=%v", len(pending), err)
				return err
			}
		}
		ms := time.Since(t0).Milliseconds()
		logScan("DB-FLUSH count=%d duration_ms=%d", len(pending), ms)
		pending = pending[:0]
		return nil
	}
	walkStart := time.Now()
	rootSeen := map[string]bool{}
	for _, root := range roots {
		root = filepath.Clean(root)
		st, err := os.Stat(root)
		if err != nil || !st.IsDir() {
			logScan("ROOT-SKIP %s err=%v", root, err)
			continue
		}
		rootSeen[root] = true
		logScan("ROOT-WALK %s", root)
		err = filepath.WalkDir(root, func(p string, de fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				logScan("WALK-ERROR path=%s err=%v", p, walkErr)
				return nil
			}
			if de.Type()&os.ModeSymlink != 0 {
				if de.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if de.IsDir() {
				if p != root && strings.HasPrefix(de.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasPrefix(de.Name(), ".") {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(p))
			if !exts[ext] {
				return nil
			}
			p = filepath.Clean(p)
			seen[p] = true
			stats.Total++
			if progress != nil {
				if err := progress(stats.Total, p); err != nil {
					return err
				}
			}
			fi, err := de.Info()
			if err != nil || !fi.Mode().IsRegular() {
				return nil
			}
			old, existed := working[p]
			// 同 scanOne：旧索引缺采样率且格式支持解析时刷新，回填质量信息。
			if existed && old.Size == fi.Size() && old.MTime == fi.ModTime().Unix() &&
				!audioSpecBackfillNeeded(old.SampleRate, formatName(p)) {
				stats.Unchanged++
				return nil
			}
			s := makeSongEntry(p, old)
			working[p] = s
			pending = append(pending, pendingSong{Song: s, IsNew: !existed || old.Path == ""})
			if existed && old.Path != "" {
				stats.Updated++
			} else {
				stats.Added++
			}
			if len(pending) >= 50 {
				if err := flush(); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return stats, working, err
		}
	}
	if err := flush(); err != nil {
		return stats, working, err
	}
	logScan("WALK DONE files=%d added=%d updated=%d unchanged=%d duration_ms=%d", stats.Total, stats.Added, stats.Updated, stats.Unchanged, time.Since(walkStart).Milliseconds())
	// Remove songs not seen in this complete scan.
	t0 := time.Now()
	removed := []string{}
	for p := range working {
		if !seen[p] {
			underSeen := false
			for r := range rootSeen {
				if rel, err := filepath.Rel(r, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					underSeen = true
					break
				}
			}
			if underSeen {
				removed = append(removed, p)
			}
		}
	}
	for _, p := range removed {
		delete(working, p)
	}
	if len(removed) > 0 && db != nil {
		if err := dbDeleteSongs(db, removed); err != nil {
			return stats, working, err
		}
	}
	logScan("REMOVE stale=%d duration_ms=%d", len(removed), time.Since(t0).Milliseconds())
	stats.Removed = len(removed)
	stats.Finished = time.Now().Unix()
	if db != nil {
		t1 := time.Now()
		_ = dbSaveRoots(db, roots)
		_ = dbSetMeta(db, "updated", strconv.FormatInt(stats.Finished, 10))
		logScan("DB-META duration_ms=%d", time.Since(t1).Milliseconds())
		t2 := time.Now()
		if err := dbSyncCatalog(db, stats.Finished); err != nil {
			logScan("DB-CATALOG-ERROR err=%v", err)
			return stats, working, err
		}
		logScan("DB-CATALOG duration_ms=%d", time.Since(t2).Milliseconds())
	}
	logScan("CORE DONE total=%d added=%d updated=%d unchanged=%d removed=%d", stats.Total, stats.Added, stats.Updated, stats.Unchanged, stats.Removed)
	return stats, working, nil
}

// ---- 删除墓碑与扫描结果合并 ----
//
// 扫描分为「读取快照 → 遍历磁盘 → 合并结果」三个阶段，删除操作可能在任意时刻
// 发生。删除路径会记录一个递增序号（墓碑），扫描开始时记录起始序号，合并时把
// 序号大于起始序号的墓碑从扫描结果中剔除并清理数据库，避免扫描结束后把已被
// 删除（或移入回收站）的文件重新写回索引/数据库。
func (a *App) currentDeleteSeqLocked() int64 {
	a.delMu.Lock()
	defer a.delMu.Unlock()
	return a.delSeq
}

func (a *App) markDeletedPaths(paths ...string) {
	if a == nil || len(paths) == 0 {
		return
	}
	a.delMu.Lock()
	defer a.delMu.Unlock()
	if a.delTombstones == nil {
		a.delTombstones = map[string]int64{}
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		a.delSeq++
		a.delTombstones[p] = a.delSeq
	}
}

func pathUnderAnyRoot(roots []string, p string) bool {
	for _, r := range roots {
		if r == "" {
			continue
		}
		r = filepath.Clean(r)
		rel, err := filepath.Rel(r, p)
		if err != nil {
			continue
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// applyScanResult 在写锁保护下合并扫描结果：剔除扫描期间被删除的路径（墓碑）与
// 已不属于任何音乐库目录的歌曲，清理数据库记录，再替换内存索引。
// 调用方必须保证调用前未持有 writeMu / idxMu / delMu。
func (a *App) applyScanResult(roots []string, newSongs map[string]Song, scanSeq int64, stats *ScanStats) []string {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	effRoots := append([]string{}, roots...)
	if len(a.Roots) > 0 {
		effRoots = append([]string{}, a.Roots...)
	}

	dropped := []string{}
	a.delMu.Lock()
	for p, seq := range a.delTombstones {
		if seq > scanSeq {
			if _, ok := newSongs[p]; ok {
				delete(newSongs, p)
				dropped = append(dropped, p)
				logScan("DROP-TOMBSTONE path=%s seq=%d scanSeq=%d", p, seq, scanSeq)
			}
		} else {
			delete(a.delTombstones, p)
		}
	}
	a.delMu.Unlock()

	if len(effRoots) > 0 {
		for p := range newSongs {
			if !pathUnderAnyRoot(effRoots, p) {
				delete(newSongs, p)
				dropped = append(dropped, p)
				logScan("DROP-OUT-OF-ROOT path=%s roots=%v", p, effRoots)
			}
		}
	}

	if len(dropped) > 0 && a.DB != nil {
		if err := dbDeleteSongs(a.DB, dropped); err != nil {
			logScan("DB-DELETE-DROPPED-ERROR count=%d err=%v", len(dropped), err)
		} else if err := dbSyncCatalog(a.DB, time.Now().Unix()); err != nil {
			logScan("DB-CATALOG-DROPPED-ERROR err=%v", err)
		}
	}
	if stats != nil && len(dropped) > 0 {
		stats.Removed += len(dropped)
	}

	a.idxMu.Lock()
	a.Index.Songs = newSongs
	a.Index.Roots = effRoots
	if stats != nil {
		a.Index.Updated = stats.Finished
	}
	a.idxMu.Unlock()
	return dropped
}

// scanLibraryIncremental is the synchronous wrapper used by CLI/tests and
// legacy callers.
func scanLibraryIncremental(a *App, progress func(done int, current string)) (ScanStats, error) {
	stats := ScanStats{Started: time.Now().Unix()}
	if a == nil {
		return stats, nil
	}
	a.writeMu.Lock()
	scanSeq := a.currentDeleteSeqLocked()
	a.idxMu.RLock()
	snapshot := make(map[string]Song, len(a.Index.Songs))
	for k, v := range a.Index.Songs {
		snapshot[k] = v
	}
	a.idxMu.RUnlock()
	roots := append([]string{}, a.Roots...)
	a.writeMu.Unlock()
	wrapped := func(done int, current string) error {
		if progress != nil {
			progress(done, current)
		}
		return nil
	}
	stats, songs, err := scanLibraryCore(roots, snapshot, a.DB, a.DataDir, wrapped)
	if err != nil {
		return stats, err
	}
	a.applyScanResult(roots, songs, scanSeq, &stats)
	return stats, nil
}

var errStopWalk = fmt.Errorf("stop-walk")

func firstAudioFileInRoot(root string) string {
	exts := supportedExtensions()
	found := ""
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if exts[strings.ToLower(filepath.Ext(p))] {
			found = p
			return errStopWalk
		}
		return nil
	})
	return found
}

var errScanBusy = fmt.Errorf("扫描正在进行中，请稍候")
var errScanCancelled = fmt.Errorf("扫描已取消")

func scanCancelHandler(a *App, w http.ResponseWriter, req *http.Request) {
	a.scanMu.Lock()
	running := a.scanRunning
	if running {
		a.scanCancel = true
		a.scanPhase = "正在取消..."
	}
	a.scanMu.Unlock()
	logApp("收到取消扫描请求 running=%v", running)
	sendJson(w, 200, map[string]any{"ok": true, "cancelling": running})
}

func startLibraryScan(a *App) error {
	a.scanMu.Lock()
	if a.scanRunning {
		a.scanMu.Unlock()
		return errScanBusy
	}
	a.scanRunning = true
	a.scanErr = ""
	a.scanFiles = 0
	a.scanTotal = 0
	a.scanCurrent = "准备扫描..."
	a.scanPhase = "准备扫描"
	a.scanCancel = false
	a.scanStats = ScanStats{}
	a.scanMu.Unlock()

	scanLogPath := beginScanLog()
	a.writeMu.Lock()
	rootsSnapshot := append([]string{}, a.Roots...)
	a.writeMu.Unlock()
	logApp("开始扫描, roots=%v scanLog=%s", rootsSnapshot, scanLogPath)
	logScan("SCAN START roots=%v", rootsSnapshot)

	go func() {
		finished := false
		defer func() {
			if rec := recover(); rec != nil {
				stack := string(debug.Stack())
				logApp("扫描 panic: %v\n%s", rec, stack)
				logScan("PANIC %v\n%s", rec, stack)
				a.scanMu.Lock()
				if !finished {
					a.scanRunning = false
					a.scanErr = fmt.Sprintf("扫描异常: %v", rec)
					a.scanCurrent = ""
					a.scanPhase = ""
					a.scanCancel = false
					a.scanTotal = 0
				}
				a.scanMu.Unlock()
				closeScanLog()
			}
		}()
		setErr := func(err error) {
			logApp("扫描失败: %v", err)
			logScan("SCAN ERROR: %v", err)
			closeScanLog()
			a.scanMu.Lock()
			a.scanRunning = false
			finished = true
			a.scanErr = err.Error()
			a.scanCurrent = ""
			a.scanPhase = ""
			a.scanCancel = false
			a.scanTotal = 0
			a.scanMu.Unlock()
		}

		roots := append([]string{}, rootsSnapshot...)
		logScan("ROOTS %v", roots)
		if len(roots) == 0 {
			setErr(fmt.Errorf("未配置音乐库目录，请先在应用内「设置 → 音乐库目录」选择音乐库目录"))
			return
		}
		validRoot := false
		permissionDenied := false
		for _, r := range roots {
			if st, err := os.Stat(r); err == nil && st.IsDir() {
				if df, derr := os.Open(r); derr != nil {
					logScan("ROOT PERMISSION DENIED %s err=%v", r, derr)
					logApp("音乐库目录无读取权限: %s (%v)。请到 应用中心 -> 音乐助手 -> 设置 -> 授权目录 授权该目录读写", r, derr)
					permissionDenied = true
					continue
				} else {
					_, _ = df.Readdirnames(1)
					df.Close()
				}
				if sample := firstAudioFileInRoot(r); sample != "" {
					sf, serr := os.Open(sample)
					if serr != nil {
						logScan("ROOT FILE PERMISSION DENIED %s err=%v", sample, serr)
						logApp("音乐库文件无读取权限: %s (%v)。uid=%d accessible=%s。请确认已授权并在应用中心手动停止再启动应用", sample, serr, os.Getuid(), os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS"))
						permissionDenied = true
						continue
					}
					sf.Close()
					logScan("SAMPLE FILE OK %s", sample)
				}
				validRoot = true
				logScan("ROOT OK %s", r)
				break
			} else {
				logScan("ROOT INVALID %s err=%v", r, err)
			}
		}
		if !validRoot {
			if permissionDenied {
				setErr(fmt.Errorf("音乐库目录无读取权限: %s。请在 飞牛「应用中心 → 音乐助手 → 设置 → 授权目录」中添加该目录并授予读写权限，然后重启应用", strings.Join(roots, ", ")))
			} else {
				setErr(fmt.Errorf("音乐库目录不存在或无法访问: %s", strings.Join(roots, ", ")))
			}
			return
		}
		db := a.DB
		dataDir := a.DataDir
		snapshot := map[string]Song{}
		tSnapshot := time.Now()
		// 与删除操作串行地记录扫描起始序号并读取快照：此后发生的删除都会得到
		// 大于 scanSeq 的墓碑序号，合并结果时会被剔除，不会重新出现在曲库中。
		a.writeMu.Lock()
		scanSeq := a.currentDeleteSeqLocked()
		if db != nil {
			if songs, err := dbLoadSongs(db); err == nil {
				snapshot = songs
			} else {
				logScan("DB-SNAPSHOT-ERROR err=%v", err)
			}
		}
		if len(snapshot) == 0 {
			a.idxMu.RLock()
			for k, v := range a.Index.Songs {
				snapshot[k] = v
			}
			a.idxMu.RUnlock()
		}
		a.writeMu.Unlock()
		logScan("DB-SNAPSHOT count=%d duration_ms=%d scanSeq=%d", len(snapshot), time.Since(tSnapshot).Milliseconds(), scanSeq)

		// 统计音频文件总数：作为「读取标签并写入数据库」阶段进度条的分母。
		// 只遍历目录结构、不读取文件内容，开销远小于主扫描。
		a.scanMu.Lock()
		a.scanCurrent = "统计音频文件中..."
		a.scanMu.Unlock()
		logScan("COUNT START roots=%v", roots)
		countExts := supportedExtensions()
		audioCount := 0
		for _, r := range roots {
			r = filepath.Clean(r)
			_ = filepath.WalkDir(r, func(p string, de fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if de.Type()&os.ModeSymlink != 0 {
					if de.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if de.IsDir() {
					if p != r && strings.HasPrefix(de.Name(), ".") {
						return filepath.SkipDir
					}
					return nil
				}
				if strings.HasPrefix(de.Name(), ".") {
					return nil
				}
				if countExts[strings.ToLower(filepath.Ext(p))] {
					audioCount++
				}
				return nil
			})
		}
		a.scanMu.Lock()
		a.scanTotal = audioCount
		a.scanMu.Unlock()
		logScan("COUNT DONE files=%d", audioCount)

		progress := func(done int, current string) error {
			a.scanMu.Lock()
			if a.scanCancel {
				a.scanMu.Unlock()
				return errScanCancelled
			}
			a.scanFiles = done
			a.scanCurrent = current
			a.scanPhase = "读取标签并写入数据库"
			a.scanMu.Unlock()
			if done%100 == 0 {
				logScan("PROGRESS files=%d current=%s", done, current)
			}
			return nil
		}
		stats, newSongs, err := scanLibraryCore(roots, snapshot, db, dataDir, progress)
		if err != nil {
			setErr(err)
			return
		}
		a.scanMu.Lock()
		a.scanPhase = "切换曲库索引"
		a.scanMu.Unlock()
		logScan("SWAP INDEX songs=%d (acquiring index lock)", len(newSongs))
		dropped := a.applyScanResult(roots, newSongs, scanSeq, &stats)
		if len(dropped) > 0 {
			logScan("APPLY RESULT dropped=%d", len(dropped))
		}
		a.idxMu.RLock()
		songsCount := len(a.Index.Songs)
		a.idxMu.RUnlock()
		logScan("INDEX SWAP DONE songs=%d", songsCount)

		a.scanMu.Lock()
		a.scanRunning = false
		finished = true
		a.scanStats = stats
		a.LastScan = stats
		a.scanSongs = songsCount
		a.scanCurrent = ""
		a.scanPhase = ""
		a.scanErr = ""
		a.scanCancel = false
		a.scanTotal = 0
		a.scanMu.Unlock()
		logApp("扫描完成: 共 %d 首，新增 %d，更新 %d，未变 %d，移除 %d", songsCount, stats.Added, stats.Updated, stats.Unchanged, stats.Removed)
		logScan("SCAN COMPLETE songs=%d total=%d added=%d updated=%d unchanged=%d removed=%d duration_ms=%d", songsCount, stats.Total, stats.Added, stats.Updated, stats.Unchanged, stats.Removed, time.Since(time.Unix(stats.Started, 0)).Milliseconds())
		closeScanLog()
		// 扫描完成后异步清理过期操作记录与回收站文件（保留期为 0 时跳过）。
		purgeExpiredDataAsync(a)
		if a.fingerprintBgEnabled {
			startFingerprintBackground(a)
		}
	}()
	return nil
}

func getScanStatus(a *App) map[string]any {
	a.scanMu.Lock()
	defer a.scanMu.Unlock()
	return map[string]any{
		"running":    a.scanRunning,
		"stats":      a.scanStats,
		"error":      a.scanErr,
		"songs":      a.scanSongs,
		"files":      a.scanFiles,
		"total":      a.scanTotal,
		"current":    a.scanCurrent,
		"phase":      a.scanPhase,
		"cancelling": a.scanCancel,
	}
}
