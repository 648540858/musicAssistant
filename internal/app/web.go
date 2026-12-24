package app

import (
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type App struct {
	Roots         []string
	DataDir       string
	Providers     []string
	Proxy         string
	Overwrite     string
	BaseURL       string
	Index         Index
	DB            *sql.DB
	FFmpeg        string
	LastScan      ScanStats
	scanMu        sync.Mutex
	scanRunning   bool
	scanStats     ScanStats
	scanErr       string
	scanSongs     int
	scanFiles     int
	scanTotal     int
	scanCurrent   string
	scanPhase     string
	scanCancel    bool
	idxMu         sync.RWMutex
	writeMu       sync.Mutex
	delMu         sync.Mutex
	delSeq        int64
	delTombstones map[string]int64
	settingsMu    sync.RWMutex
	Settings      AppSettings
	settingsPath  string
	FnMusic       *FnMusicService
}

var globalApp *App

type WebHandler struct {
	App *App
}

func (h *WebHandler) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	// 大 JSON/HTML 响应（歌手列表、歌曲列表、主页面）在慢速移动网络下传输耗时
	// 可达数秒；gzip 通常能压缩 5-10 倍。流式/二进制端点除外（见 gzipResponseEligible）。
	if clientWantsGzip(req) && gzipResponseEligible(req.URL.Path) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		zw := gzip.NewWriter(w)
		serveApp(h.App, &gzipResponseWriter{ResponseWriter: w, zw: zw}, req)
		_ = zw.Close()
		return
	}
	serveApp(h.App, w, req)
}

func clientWantsGzip(req *http.Request) bool {
	return strings.Contains(strings.ToLower(req.Header.Get("Accept-Encoding")), "gzip")
}

// gzipResponseEligible 判断该路径的响应是否适合 gzip 压缩。
// 音频流/文件下载/封面图片等端点排除：它们要么已是压缩格式，
// 要么依赖 Range 请求或流式传输。
func gzipResponseEligible(p string) bool {
	if p == "/" || p == "/trim-web-app.js" || strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/assets/") {
		switch {
		case strings.HasPrefix(p, "/api/audio"):
			return false
		case strings.HasPrefix(p, "/api/download"):
			return false
		case strings.HasPrefix(p, "/api/cover"):
			return false
		case strings.HasPrefix(p, "/api/fnmusic/cover"):
			return false
		case strings.HasPrefix(p, "/api/logs/download"):
			return false
		}
		return true
	}
	return false
}

type gzipResponseWriter struct {
	http.ResponseWriter
	zw *gzip.Writer
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) { return g.zw.Write(p) }
func (g *gzipResponseWriter) WriteHeader(code int)        { g.ResponseWriter.WriteHeader(code) }
func (g *gzipResponseWriter) Flush() {
	_ = g.zw.Flush()
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func normalizeBase(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || s == "/" {
		return ""
	}
	s = "/" + strings.Trim(s, "/")
	if s == "/" {
		return ""
	}
	return s
}

func initApp(roots []string, dataDir string, providers []string, proxy string, overwrite string, baseUrl string) App {
	initAppLogging(configuredLogDir)
	uname := ""
	if u, e := user.Current(); e == nil {
		uname = u.Username
	}
	logApp("应用启动: uid=%d euid=%d user=%s roots=%v dataDir=%s logDir=%s accessible=%s", os.Getuid(), os.Geteuid(), uname, roots, dataDir, configuredLogDir, os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS"))
	idx, err := loadIndex(dataDir) // legacy index.json fallback/migration source
	if err != nil {
		idx = newIndex()
	}
	if idx.Songs == nil {
		idx.Songs = map[string]Song{}
	}
	db, dbErr := openLibraryDB(dataDir)
	if dbErr != nil {
		fmt.Println("sqlite init warning:", dbErr)
	}
	if db != nil {
		songs, err := dbLoadSongs(db)
		if err == nil && len(songs) > 0 {
			idx.Songs = songs
			if r := dbLoadRoots(db); len(r) > 0 {
				idx.Roots = r
			}
			if up := dbGetMeta(db, "updated"); up != "" {
				var v int64
				if _, e := fmt.Sscanf(up, "%d", &v); e == nil {
					idx.Updated = v
				}
			}
			_ = dbSetMeta(db, "catalog_initialized", "1")
		} else if err == nil && len(idx.Songs) > 0 && dbGetMeta(db, "catalog_initialized") == "" && dbGetMeta(db, "updated") == "" {
			// Migrate legacy index.json into SQLite once. If the database was
			// already initialized (or the user deleted all songs), the stale
			// index.json must not re-import deleted entries.
			list := make([]Song, 0, len(idx.Songs))
			for _, s := range idx.Songs {
				list = append(list, s)
			}
			if err := dbUpsertSongs(db, list); err == nil {
				for _, s := range list {
					_ = dbSetFieldSources(db, s.Path, songFieldSources(s))
				}
				_ = dbSaveRoots(db, idx.Roots)
				_ = dbSyncCatalog(db, idx.Updated)
				_ = dbSetMeta(db, "catalog_initialized", "1")
			}
		} else if err == nil {
			// Database is authoritative and empty; do not resurrect stale
			// index.json entries.
			idx.Songs = map[string]Song{}
			_ = dbSetMeta(db, "catalog_initialized", "1")
		}
	}
	if providers == nil || len(providers) == 0 {
		providers = searchProviderOrder()
	}
	settingsPath := ""
	if strings.TrimSpace(dataDir) != "" {
		settingsPath = path.Join(dataDir, "settings.json")
	}
	appSettings := AppSettings{Providers: normalizeProviderIDs(providers), ScoreWeights: defaultScoreWeights(), HistoryRetentionDays: defaultHistoryRetentionDays, DuplicatePriority: defaultDuplicatePriority}
	if stored, err := loadStoredAppSettings(settingsPath); err == nil {
		if stored.Providers != nil {
			appSettings.Providers = normalizeProviderIDs(stored.Providers)
		}
		if stored.ScoreWeights != nil {
			if w, werr := sanitizeScoreWeights(*stored.ScoreWeights); werr == nil {
				appSettings.ScoreWeights = w
			}
		}
		if len(stored.LibraryRoots) > 0 {
			appSettings.LibraryRoots = normalizeLibraryRoots(stored.LibraryRoots)
		}
		if stored.PreviewBitrate > 0 && validPreviewBitrate(stored.PreviewBitrate) {
			appSettings.PreviewBitrate = stored.PreviewBitrate
		}
		if stored.TranscodeFormats != nil {
			appSettings.TranscodeFormats = normalizeTranscodeFormats(*stored.TranscodeFormats)
		}
		if stored.HistoryRetentionDays != nil && validHistoryRetentionDays(*stored.HistoryRetentionDays) {
			appSettings.HistoryRetentionDays = *stored.HistoryRetentionDays
		}
		if stored.CleanupNotBefore > 0 {
			appSettings.CleanupNotBefore = stored.CleanupNotBefore
		}
		if validDuplicatePriority(stored.DuplicatePriority) {
			appSettings.DuplicatePriority = stored.DuplicatePriority
		}
	}
	// 音乐库目录优先级：应用内选择的音乐库目录（settings.json）优先于命令行 --root
	var merged []string
	if len(appSettings.LibraryRoots) > 0 {
		merged = append([]string{}, appSettings.LibraryRoots...)
		logApp("音乐库目录使用应用内配置: %v（忽略命令行 roots %v）", merged, roots)
	} else {
		merged = append([]string{}, idx.Roots...)
		for _, r := range roots {
			r = path.Clean(r)
			if r == "." || r == "" {
				continue
			}
			if !contains(merged, r) {
				merged = append(merged, r)
			}
		}
	}
	if overwrite == "" {
		overwrite = "missing"
	}
	idx.Roots = merged
	if db != nil {
		_ = dbSaveRoots(db, merged)
	}
	return App{
		Roots:        merged,
		DataDir:      dataDir,
		Providers:    providers,
		Proxy:        proxy,
		Overwrite:    overwrite,
		BaseURL:      normalizeBase(baseUrl),
		Index:        idx,
		DB:           db,
		FnMusic:      newFnMusicService(dataDir),
		Settings:     appSettings,
		settingsPath: settingsPath,
	}
}

func refreshIndex(a *App) error {
	if len(a.Roots) == 0 {
		return nil
	}
	stats, err := scanLibraryIncremental(a, nil)
	if err == nil {
		a.LastScan = stats
	}
	return err
}

func (a *App) persistSong(s Song) {
	a.idxMu.Lock()
	if a.Index.Songs == nil {
		a.Index.Songs = map[string]Song{}
	}
	a.Index.Songs[s.Path] = s
	a.idxMu.Unlock()
	if a.DB != nil {
		_ = dbUpsertSong(a.DB, s)
	}
}

func (a *App) songByPath(p string) Song {
	a.idxMu.RLock()
	s := a.Index.Songs[path.Clean(strings.TrimSpace(p))]
	a.idxMu.RUnlock()
	return s
}

func (a *App) snapshotSongs() []Song {
	a.idxMu.RLock()
	out := make([]Song, 0, len(a.Index.Songs))
	for _, s := range a.Index.Songs {
		out = append(out, s)
	}
	a.idxMu.RUnlock()
	return out
}

func (a *App) deleteSongByPath(p string) {
	a.idxMu.Lock()
	delete(a.Index.Songs, p)
	a.idxMu.Unlock()
}

func (a *App) refreshCatalog() {
	if a.DB != nil {
		_ = dbSyncCatalog(a.DB, time.Now().Unix())
	}
}

func pathpkgDir(p string) string {
	idx := strings.LastIndex(p, "/")
	if idx <= 0 {
		return "/"
	}
	return p[:idx]
}

func friendlyReadError(path string, err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if os.IsPermission(err) || strings.Contains(strings.ToLower(msg), "permission denied") {
		uname := ""
		if u, e := user.Current(); e == nil {
			uname = u.Username
		}
		accessible := os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS")
		groups, _ := os.Getgroups()
		fileInfo := ""
		if fi, e2 := os.Stat(path); e2 == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				fileInfo = fmt.Sprintf("文件属主 uid=%d gid=%d 权限=%o", st.Uid, st.Gid, fi.Mode().Perm())
			}
		}
		dirInfo := ""
		if fi, e2 := os.Stat(pathpkgDir(path)); e2 == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				dirInfo = fmt.Sprintf("目录属主 uid=%d gid=%d 权限=%o", st.Uid, st.Gid, fi.Mode().Perm())
			}
		}
		logApp("读取权限不足: path=%s uid=%d euid=%d gid=%d user=%s groups=%v err=%v accessible=%s %s %s", path, os.Getuid(), os.Geteuid(), os.Getgid(), uname, groups, err, accessible, fileInfo, dirInfo)
		return fmt.Sprintf("无权限访问文件: %s（%s，%s）。该文件/文件夹权限与已授权目录不一致，请在飞牛文件管理中找到该文件夹 → 属性 → 权限，确保应用用户 musicassistant 可读写并应用到子文件夹/文件；或重新授权音乐库目录后停止/启动应用。运行身份 uid=%d user=%s，已授权路径=%s，原始错误: %s", path, firstNonEmpty(fileInfo, "文件信息未知"), firstNonEmpty(dirInfo, "目录信息未知"), os.Getuid(), uname, firstNonEmpty(accessible, "无"), msg)
	}
	return msg
}

func getSong(a *App, p string) Song {
	key := path.Clean(strings.TrimSpace(p))
	a.idxMu.RLock()
	s := a.Index.Songs[key]
	a.idxMu.RUnlock()
	if s.Path != "" {
		return s
	}
	return Song{}
}

func songToMap(a *App, s Song) map[string]any {
	return songToMapWithSources(a, s, dbGetFieldSources(a.DB, s.Path))
}

func songToMapWithSources(a *App, s Song, sources map[string]string) map[string]any {
	artist := s.Artist
	if isUnknown(artist) {
		artist = "未知歌手"
	}
	return map[string]any{
		"path":          s.Path,
		"title":         s.Title,
		"artist":        artist,
		"album":         s.Album,
		"year":          s.Year,
		"track":         s.Track,
		"disc":          s.Disc,
		"duration":      s.Duration,
		"size":          s.Size,
		"format":        s.Format,
		"sampleRate":    s.SampleRate,
		"mtime":         s.MTime,
		"hasCover":      s.HasCover,
		"hasLyrics":     s.HasLyrics,
		"unknownArtist": isUnknown(s.Artist),
		"scrapeStatus":  s.ScrapeStatus,
		"sources":       sources,
		"updated":       s.Updated,
	}
}

func songPass(s Song, q string, artist string) bool {
	if q != "" {
		key := normKey(q)
		hay := normKey(s.Title + " " + s.Artist + " " + s.Album + " " + path.Base(s.Path))
		if !strings.Contains(hay, key) {
			return false
		}
	}
	if artist != "" {
		if artist == "__unknown__" || strings.EqualFold(artist, "未知歌手") {
			if !isUnknown(s.Artist) {
				return false
			}
		} else {
			ak := normKey(artist)
			sa := normKey(s.Artist)
			if ak != sa && !strings.Contains(sa, ak) {
				return false
			}
		}
	}
	return true
}

func songSortKey(s Song, mode string) string {
	switch mode {
	case "artist":
		return normDisplay(s.Artist)
	case "album":
		return normDisplay(s.Album)
	case "path":
		return s.Path
	case "time":
		return fmt.Sprintf("%020d", s.MTime)
	default:
		return normDisplay(s.Title)
	}
}

func songMissingWeight(s Song) int {
	score := 0
	if strings.TrimSpace(s.Title) == "" {
		score += 40
	}
	if s.UnknownArtist || isUnknown(s.Artist) {
		score += 30
	}
	if !s.HasCover {
		score += 16
	}
	if !s.HasLyrics {
		score += 14
	}
	return score
}

func songMissingExtraCount(s Song) int {
	c := 0
	if strings.TrimSpace(s.Album) == "" {
		c++
	}
	if strings.TrimSpace(s.Year) == "" {
		c++
	}
	if strings.TrimSpace(s.Track) == "" {
		c++
	}
	if strings.TrimSpace(s.Disc) == "" {
		c++
	}
	return c
}

func sortSongs(songs []Song, mode string, desc bool) {
	if mode == "incomplete" || mode == "missing" {
		sort.SliceStable(songs, func(i, j int) bool {
			wi, wj := songMissingWeight(songs[i]), songMissingWeight(songs[j])
			if wi != wj {
				return wi > wj
			}
			ei, ej := songMissingExtraCount(songs[i]), songMissingExtraCount(songs[j])
			if ei != ej {
				return ei > ej
			}
			return songs[i].Path < songs[j].Path
		})
		return
	}
	type sortItem struct {
		song Song
		key  string
	}
	items := make([]sortItem, len(songs))
	for i, s := range songs {
		items[i] = sortItem{song: s, key: songSortKey(s, mode)}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].key == items[j].key {
			return items[i].song.Path < items[j].song.Path
		}
		if desc {
			return items[i].key > items[j].key
		}
		return items[i].key < items[j].key
	})
	for i := range items {
		songs[i] = items[i].song
	}
}

func compareSong(a Song, b Song, sort string) int {
	av := ""
	bv := ""
	switch sort {
	case "artist":
		av = normDisplay(a.Artist)
		bv = normDisplay(b.Artist)
	case "album":
		av = normDisplay(a.Album)
		bv = normDisplay(b.Album)
	case "path":
		av = a.Path
		bv = b.Path
	case "incomplete", "missing":
		aw := songMissingWeight(a)*100 + songMissingExtraCount(a)
		bw := songMissingWeight(b)*100 + songMissingExtraCount(b)
		if aw > bw {
			return -1
		}
		if aw < bw {
			return 1
		}
		return 0
	default:
		av = normDisplay(a.Title)
		bv = normDisplay(b.Title)
	}
	if av < bv {
		return -1
	}
	if av > bv {
		return 1
	}
	return 0
}

func songPassFilter(s Song, filter string) bool {
	filter = strings.ToLower(strings.TrimSpace(filter))
	if filter == "" || filter == "all" {
		return true
	}
	if filter == "incomplete" || filter == "missing" {
		for _, f := range []string{"title", "artist", "album", "year", "track", "disc", "lyrics", "cover"} {
			if statFieldMissing(s, f) {
				return true
			}
		}
		return false
	}
	return statFieldMissing(s, filter)
}

func listSongs(a *App, q string, artist string, sort string, desc bool, limit int, offset int, folder string, filter string) []any {
	songs := []Song{}
	a.idxMu.RLock()
	for _, s := range a.Index.Songs {
		if songPass(s, q, artist) && songInFolder(s, folder) && songPassFilter(s, filter) {
			songs = append(songs, s)
		}
	}
	a.idxMu.RUnlock()
	sortSongs(songs, sort, desc)
	out := []any{}
	if limit <= 0 {
		limit = len(songs)
	}
	allSources := dbLoadAllFieldSources(a.DB)
	for i := offset; i < offset+limit && i < len(songs); i++ {
		src := allSources[songs[i].Path]
		if src == nil {
			src = map[string]string{}
		}
		out = append(out, songToMapWithSources(a, songs[i], src))
	}
	return out
}

func providerLabel(name string) string {
	switch name {
	case "qq":
		return "QQ音乐"
	case "kugou":
		return "酷狗音乐"
	case "netease":
		return "网易音乐"
	case "kuwo":
		return "酷我音乐"
	case "lrclib":
		return "LRCLIB 歌词库"
	case "itunes":
		return "iTunes 音乐库"
	}
	return name
}

type ArtistStat struct {
	Name      string `json:"name"`
	Key       string `json:"key"`
	Songs     int    `json:"songs"`
	Albums    int    `json:"albums"`
	CoverPath string `json:"coverPath,omitempty"`
	CoverT    int64  `json:"coverT,omitempty"`
}

// artistStats aggregates per-artist song/album counts plus a representative
// cover (the most recently updated song that has one) for the artist list.
func artistStats(a *App) []ArtistStat {
	type agg struct {
		songs     int
		albums    map[string]bool
		coverPath string
		coverT    int64
	}
	byKey := map[string]*agg{}
	keys := []string{}
	a.idxMu.RLock()
	for _, s := range a.Index.Songs {
		key := strings.TrimSpace(s.Artist)
		if key == "" || isUnknown(s.Artist) {
			key = "__unknown__"
		}
		g := byKey[key]
		if g == nil {
			g = &agg{albums: map[string]bool{}}
			byKey[key] = g
			keys = append(keys, key)
		}
		g.songs++
		al := strings.TrimSpace(s.Album)
		if al == "" {
			al = "未知专辑"
		}
		g.albums[al] = true
		if s.HasCover && s.Updated > g.coverT {
			g.coverPath = s.Path
			g.coverT = s.Updated
		}
	}
	a.idxMu.RUnlock()
	out := make([]ArtistStat, 0, len(keys))
	for _, k := range keys {
		g := byKey[k]
		out = append(out, ArtistStat{Name: artistNameOfKey(k), Key: k, Songs: g.songs, Albums: len(g.albums), CoverPath: g.coverPath, CoverT: g.coverT})
	}
	sort.Slice(out, func(i, j int) bool {
		ui := out[i].Key == "__unknown__"
		uj := out[j].Key == "__unknown__"
		if ui != uj {
			return !ui
		}
		if out[i].Songs != out[j].Songs {
			return out[i].Songs > out[j].Songs
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func artistNameOfKey(key string) string {
	if key == "__unknown__" {
		return "未知歌手"
	}
	return key
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func queryValue(req *http.Request, key string) string {
	q := ""
	if req.URL != nil {
		q = req.URL.RawQuery
	}
	vals, err := url.ParseQuery(strings.TrimSpace(q))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(vals.Get(key))
}

func relativePath(a *App, p string) string {
	if a.BaseURL == "" {
		if p == "" {
			return "/"
		}
		if strings.HasPrefix(p, "/") {
			return p
		}
		return "/" + p
	}
	if p == a.BaseURL {
		return "/"
	}
	if strings.HasPrefix(p, a.BaseURL) {
		p = p[len(a.BaseURL):]
		if p == "" {
			return "/"
		}
		if strings.HasPrefix(p, "/") {
			return p
		}
		return "/" + p
	}
	return ""
}

func sendJson(w http.ResponseWriter, status int, v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte("{}")
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
	return len(b)
}

func sendError(w http.ResponseWriter, status int, msg string) {
	sendJson(w, status, map[string]any{"error": msg})
}

func serveApp(a *App, w http.ResponseWriter, req *http.Request) {
	p := ""
	if req.URL != nil {
		p = req.URL.Path
	}
	rel := relativePath(a, p)
	if rel == "" {
		sendError(w, 404, "not found")
		return
	}
	switch rel {
	case "/":
		// 优先托管新版 Vue 前端（嵌入构建产物 webdist）；产物缺失时回退旧版页面
		if !serveWebDist(w, "/") {
			sendHtml(w, indexHtml(a))
		}
	case "/api/health":
		sendJson(w, 200, map[string]any{"ok": true})
	case "/api/settings":
		settingsHandler(a, w, req)
	case "/api/audioSettings":
		audioSettingsHandler(a, w, req)
	case "/api/library-root":
		setLibraryRootHandler(a, w, req)
	case "/api/library-dir-options":
		libraryDirOptionsHandler(a, w, req)
	case "/api/config":
		a.idxMu.RLock()
		updatedAt := a.Index.Updated
		a.idxMu.RUnlock()
		sendJson(w, 200, map[string]any{
			"roots":     a.Roots,
			"dataDir":   a.DataDir,
			"providers": providerLabels(a.currentProviders()),
			"overwrite": a.Overwrite,
			"proxy":     a.Proxy,
			"baseUrl":   a.BaseURL,
			"updatedAt": updatedAt,
		})
	case "/api/scan":
		logApp("收到 /api/scan 请求")
		if err := startLibraryScan(a); err != nil {
			logApp("/api/scan 启动失败: %v", err)
			if err == errScanBusy {
				sendJson(w, 200, map[string]any{"started": true, "already": true})
				return
			}
			sendError(w, 400, err.Error())
			return
		}
		sendJson(w, 200, map[string]any{"started": true})
	case "/api/scanStatus":
		sendJson(w, 200, getScanStatus(a))
	case "/api/scanCancel":
		scanCancelHandler(a, w, req)
	case "/api/stats":
		statsHandler(a, w, req)
	case "/api/statsSongs":
		statsSongsHandler(a, w, req)
	case "/api/folders":
		foldersHandler(a, w, req)
	case "/api/logs":
		logsHandler(a, w, req)
	case "/api/logs/download":
		logDownloadHandler(a, w, req)
	case "/api/song":
		p := queryValue(req, "path")
		s := getSong(a, p)
		fromIndex := s.Path != ""
		if !fromIndex {
			// 回收站内的音频文件：仅展示信息用于试听，不落库。
			if ts, ok := trashPreviewSong(a, p); ok {
				s = ts
			} else {
				sendError(w, 404, "song not found")
				return
			}
		}
		tag, dur, err := safeReadSongFileLite(s.Path)
		if err != nil {
			sendError(w, 500, "读取标签失败: "+friendlyReadError(s.Path, err))
			return
		}
		if dur > 0 && s.Duration <= 0 && fromIndex {
			s.Duration = dur
			a.persistSong(s)
		}
		sendJson(w, 200, map[string]any{"ok": true, "song": songToMap(a, s), "tag": tagToMap(tag), "sources": dbGetFieldSources(a.DB, s.Path), "preview_bitrate": a.currentPreviewBitrate(), "preview_transcoded": a.transcodeFormatSelected(s.Path)})
	case "/api/songs":
		q := queryValue(req, "q")
		artist := queryValue(req, "artist")
		sort := queryValue(req, "sort")
		desc := queryValue(req, "dir") == "desc"
		folder := queryValue(req, "folder")
		filter := queryValue(req, "filter")
		limit := parseIntSafe(queryValue(req, "limit"), 0)
		offset := parseIntSafe(queryValue(req, "offset"), 0)
		total := 0
		a.idxMu.RLock()
		for _, s := range a.Index.Songs {
			if songPass(s, q, artist) && songInFolder(s, folder) && songPassFilter(s, filter) {
				total++
			}
		}
		a.idxMu.RUnlock()
		rows := listSongs(a, q, artist, sort, desc, limit, offset, folder, filter)
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
		sendJson(w, 200, rows)
	case "/api/songOffset":
		p := queryValue(req, "path")
		q := queryValue(req, "q")
		artist := queryValue(req, "artist")
		sort := queryValue(req, "sort")
		desc := queryValue(req, "dir") == "desc"
		folder := queryValue(req, "folder")
		filter := queryValue(req, "filter")
		a.idxMu.RLock()
		list := []Song{}
		for _, s := range a.Index.Songs {
			if s.Path == p || (songPass(s, q, artist) && songInFolder(s, folder) && songPassFilter(s, filter)) {
				list = append(list, s)
			}
		}
		a.idxMu.RUnlock()
		sortSongs(list, sort, desc)
		offset := -1
		for i := range list {
			if list[i].Path == p {
				offset = i
				break
			}
		}
		sendJson(w, 200, map[string]any{"offset": offset, "total": len(list)})
	case "/api/artists":
		t0 := time.Now()
		list := artistStats(a)
		n := sendJson(w, 200, list)
		logApp("API /api/artists artists=%d resp_bytes=%d ms=%d", len(list), n, time.Since(t0).Milliseconds())
	case "/api/edit":
		editHandler(a, w, req)
	case "/api/delete":
		deleteSongHandler(a, w, req)
	case "/api/deleteBatch":
		deleteBatchHandler(a, w, req)
	case "/api/audio":
		audioStreamHandler(a, w, req)
	case "/api/audioError":
		sendJson(w, 200, map[string]any{"error": getAudioError(queryValue(req, "path"))})
	case "/api/permissionProblems":
		permissionProblemsHandler(a, w, req)
	case "/api/download":
		audioDownloadHandler(a, w, req)
	case "/api/coverPreview":
		coverPreviewHandler(a, w, req)
	case "/api/cover":
		coverGetHandler(a, w, req)
	case "/api/cover/candidate":
		candidateCoverGetHandler(a, w, req)
	case "/api/cover/upload":
		coverUploadHandler(a, w, req)
	case "/api/metadata/candidates":
		candidateHandler(a, w, req)
	case "/api/metadata/candidatesJob/start":
		candidateJobStartHandler(a, w, req)
	case "/api/metadata/candidatesJob/status":
		candidateJobStatusHandler(a, w, req)
	case "/api/metadata/candidatesJob/cancel":
		candidateJobCancelHandler(a, w, req)
	case "/api/metadata/apply":
		metadataApplyHandler(a, w, req)
	case "/api/history":
		historyHandler(a, w, req)
	case "/api/undo":
		undoHandler(a, w, req)
	case "/api/undo/progress":
		undoProgressHandler(a, w, req)
	case "/api/organize/preview":
		organizePreviewHandler(a, w, req)
	case "/api/organize/apply":
		organizeApplyHandler(a, w, req)
	case "/api/organize/progress":
		organizeProgressHandler(a, w, req)
	case "/api/duplicates":
		duplicatesHandler(a, w, req)
	case "/api/duplicates/detail":
		dupDetailHandler(a, w, req)
	case "/api/duplicates/deleteAll":
		dupDeleteAllHandler(a, w, req)
	case "/api/duplicates/progress":
		dupDetectProgressHandler(a, w, req)
	case "/api/deleteBatch/progress":
		deleteProgressHandler(a, w, req)
	case "/api/settings/history":
		historyRetentionHandler(a, w, req)
	case "/api/history/clear":
		historyClearHandler(a, w, req)
	case "/api/trash":
		trashListHandler(a, w, req)
	case "/api/trash/restore":
		trashRestoreHandler(a, w, req)
	case "/api/trash/restoreAll":
		trashRestoreAllHandler(a, w, req)
	case "/api/trash/empty":
		trashEmptyHandler(a, w, req)
	case "/api/scrape":
		scrapeHandler(a, w, req)
	case "/api/scrapeBatch":
		scrapeBatchHandler(a, w, req)
	case "/api/missingTags":
		missingTagsHandler(a, w, req)
	case "/api/scrapeJob/start":
		scrapeJobStartHandler(a, w, req)
	case "/api/scrapeJob/status":
		scrapeJobStatusHandler(a, w, req)
	case "/api/scrapeJob/cancel":
		scrapeJobCancelHandler(a, w, req)
	case "/api/fnmusic/status":
		fnmusicStatusHandler(a, w, req)
	case "/api/fnmusic/config":
		fnmusicConfigHandler(a, w, req)
	case "/api/fnmusic/favorites":
		fnmusicFavoritesHandler(a, w, req)
	case "/api/fnmusic/favorites/add":
		fnmusicFavoriteToggleHandler(a, w, req, true)
	case "/api/fnmusic/favorites/remove":
		fnmusicFavoriteToggleHandler(a, w, req, false)
	case "/api/fnmusic/playlists":
		fnmusicPlaylistsHandler(a, w, req)
	case "/api/fnmusic/playlists/create":
		fnmusicPlaylistCreateHandler(a, w, req)
	case "/api/fnmusic/playlists/delete":
		fnmusicPlaylistDeleteHandler(a, w, req)
	case "/api/fnmusic/playlists/tracks":
		fnmusicPlaylistTracksHandler(a, w, req)
	case "/api/fnmusic/playlists/tracks/add":
		fnmusicPlaylistAddTracksHandler(a, w, req)
	case "/api/fnmusic/playlists/tracks/remove":
		fnmusicPlaylistRemoveTracksHandler(a, w, req)
	case "/api/fnmusic/playlists/export":
		fnmusicPlaylistsExportHandler(a, w, req)
	case "/api/fnmusic/playlists/import":
		fnmusicPlaylistsImportHandler(a, w, req)
	case "/api/fnmusic/favorites/export":
		fnmusicFavoritesExportHandler(a, w, req)
	case "/api/fnmusic/favorites/import":
		fnmusicFavoritesImportHandler(a, w, req)
	case "/api/fnmusic/import/progress":
		fnmusicImportProgressHandler(a, w, req)
	case "/api/fnmusic/cover":
		fnmusicCoverHandler(a, w, req)
	case "/trim-web-app.js":
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Write(trimWebAppSDK)
	case "/favicon.ico":
		if !serveWebDist(w, "/favicon.ico") {
			sendHtml(w, "")
		}
	default:
		// 其余路径：先在前端构建产物中查找对应文件（js/css/静态资源），未命中才 404
		if !serveWebDist(w, rel) {
			sendError(w, 404, "not found")
		}
	}
}

func providerLabels(list []string) []string {
	out := []string{}
	for _, p := range list {
		out = append(out, providerLabel(p))
	}
	return out
}

func parseIntSafe(s string, fallback int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fallback
	}
	return int(n)
}

func sendHtml(w http.ResponseWriter, s string) {
	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(200)
	w.Write([]byte(s))
}

func indexHtml(a *App) string {
	title := "音乐库"
	if len(a.Roots) > 0 {
		title = "音乐库 - " + path.Base(a.Roots[0])
	}
	return "<!doctype html><html><head><meta charset='utf-8'><meta name='viewport' content='width=device-width, initial-scale=1, viewport-fit=cover'><meta name='color-scheme' content='dark light'><title>" + escapeHtml(title) + "</title><script>try{document.documentElement.dataset.theme=(window.matchMedia&&window.matchMedia('(prefers-color-scheme: light)').matches)?'light':'dark';}catch(e){document.documentElement.dataset.theme='dark';}</script><style>" + css() + "</style></head><body>" + body() + "</body></html>"
}

func css() string {
	return `
:root{
  color-scheme:dark;
  --bg:#17181f; --bg-elev:#20212b; --panel:#242530; --panel2:#1f2029; --panel3:#2b2d3a; --panel-deep:#15161d;
  --input:#272936; --border:rgba(255,255,255,.08); --border2:rgba(255,255,255,.11); --border3:rgba(255,255,255,.16); --border-soft:rgba(255,255,255,.055);
  --text:#eef0f6; --text-strong:#f8f9fc; --text-soft:#c9cdd9; --muted:#9a9fb0; --muted2:#b3b8c8; --muted3:#858a9d;
  --brand:#eef2ff; --accent:#7b8cff; --accent-bg:#5b6ee8; --accent-border:#6f80f2;
  --row-hi:rgba(123,140,255,.10); --row-hi-strong:rgba(123,140,255,.20);
  --button:#2a2c39; --button-hover:#343747; --edit-btn:#2c3144; --edit-btn-hover:#363c53; --edit-border:rgba(255,255,255,.14);
  --modal-bg:#22232d; --modal-border:rgba(255,255,255,.12); --overlay:rgba(7,9,16,.72); --shadow:rgba(0,0,0,.45);
  --warn:#ffb3a7; --ok:#7de0b0; --unknown:#ffb36b; --placeholder:#aab7d8;
  --cover-gradient:linear-gradient(135deg,#2a3158,#332a57);
  --player-bg:#12131a; --player-border:rgba(255,255,255,.1);
  --scrollbar-thumb:rgba(255,255,255,.20); --scrollbar-thumb-hover:rgba(255,255,255,.34);
}
html[data-theme="light"]{
  color-scheme:light;
  --bg:#f4f6f9; --bg-elev:#ffffff; --panel:#ffffff; --panel2:#f7f8fb; --panel3:#eef2f7; --panel-deep:#f0f3f7;
  --input:#ffffff; --border:#e4e8ef; --border2:#e5e9f0; --border3:#d5dce8; --border-soft:#edf0f5;
  --text:#202632; --text-strong:#111827; --text-soft:#3d4758; --muted:#6b7385; --muted2:#4d5669; --muted3:#7b8496;
  --brand:#1f2937; --accent:#2f6fed; --accent-bg:#2f6fed; --accent-border:#2a63d4;
  --row-hi:rgba(47,111,237,.07); --row-hi-strong:rgba(47,111,237,.15);
  --button:#f5f7fb; --button-hover:#e9eef7; --edit-btn:#eff4ff; --edit-btn-hover:#dfe9ff; --edit-border:#d5e0f5;
  --modal-bg:#ffffff; --modal-border:#e2e7ef; --overlay:rgba(15,23,42,.36); --shadow:rgba(15,23,42,.16);
  --warn:#c2410c; --ok:#0f8a61; --unknown:#b96a14; --placeholder:#8090ad;
  --cover-gradient:linear-gradient(135deg,#e8eefb,#efe9fb);
  --scrollbar-thumb:rgba(17,24,39,.26); --scrollbar-thumb-hover:rgba(17,24,39,.42);
}
html{background:var(--bg)}
html.trim-host, html.trim-host body{background:transparent!important}
::-webkit-scrollbar{width:8px;height:8px}
::-webkit-scrollbar-track{background:transparent}
::-webkit-scrollbar-thumb{background:var(--scrollbar-thumb);border-radius:4px}
::-webkit-scrollbar-thumb:hover{background:var(--scrollbar-thumb-hover)}
::-webkit-scrollbar-corner{background:transparent}
*{box-sizing:border-box}
body{font-family:system-ui,-apple-system,"Segoe UI","Noto Sans CJK SC",sans-serif;background:var(--bg);color:var(--text);margin:0;padding:14px 18px;transition:background .2s,color .2s;font-size:14px}
html.trim-host body{background:transparent}
.hdr{position:sticky;top:10px;z-index:5;display:flex;gap:10px;align-items:center;padding:9px 11px;background:var(--bg-elev);border:1px solid var(--border);border-radius:16px;margin-bottom:12px;box-shadow:0 4px 18px rgba(0,0,0,.06)}
.search-wrap{position:relative;display:flex;align-items:center;flex:1;min-width:120px}
.search-wrap .input{width:100%;padding-left:34px;padding-right:44px}
.search-wrap .search-icon{position:absolute;left:10px;width:16px;height:16px;color:var(--muted);pointer-events:none;z-index:1;display:flex;align-items:center;justify-content:center}
.search-wrap .search-icon svg{width:16px;height:16px;display:block;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
.hdr-folder-btn{flex:none;display:inline-flex;align-items:center;justify-content:center;width:34px;height:34px;padding:0;border-radius:10px;border:1px solid var(--border3);background:var(--button);color:var(--text);cursor:pointer;transition:background .15s,border-color .15s,color .15s}
.hdr-folder-btn:hover{background:var(--button-hover)}
.hdr-folder-btn .iconfont{font-size:15px;line-height:1;margin:0;vertical-align:0}
.hdr-folder-btn.active{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
.scroll-top-btn{position:absolute;right:5px;width:32px;height:32px;border-radius:50%;border:1px solid var(--accent-border);background:var(--accent-bg);color:#fff;cursor:pointer;display:inline-flex;align-items:center;justify-content:center;padding:0;z-index:5;box-shadow:0 4px 12px rgba(0,0,0,.25);transition:transform .15s,filter .15s}
.scroll-top-btn svg{width:18px;height:18px;display:block;fill:none;stroke:currentColor;stroke-width:2.8;stroke-linecap:round;stroke-linejoin:round}
.scroll-top-btn:hover{background:var(--accent-bg);color:#fff;filter:brightness(1.12);transform:translateY(-1px)}
.scroll-top-btn:active{background:var(--accent-bg);color:#fff;transform:translateY(0) scale(.94)}
.scroll-top-btn:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
.scroll-top-btn.hidden{display:none}
.sort-control,.filter-control{position:relative;display:inline-flex;align-items:center;flex:none}
.hdr-filters{display:contents}
.sort-control .sort-icon,.filter-control .filter-icon{position:absolute;left:8px;width:14px;height:14px;color:var(--muted2);pointer-events:none;z-index:1}
.sort-control select{padding-left:27px}
.filter-control select{padding-left:27px}
.custom-select-trigger{display:flex;align-items:center;width:100%;min-width:120px;min-height:34px;padding:7px 28px 7px 27px;border:1px solid var(--border3);border-radius:10px;background:var(--input);color:var(--text);font-size:13px;cursor:pointer;text-align:left;line-height:1.2;touch-action:manipulation;-webkit-tap-highlight-color:transparent}
.custom-select-trigger:hover{background:var(--panel3);border-color:var(--border3)}
.custom-select-label{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.custom-select-arrow{position:absolute;right:8px;width:14px;height:14px;color:var(--muted2);pointer-events:none;z-index:2;transition:transform .15s}
.custom-select.open .custom-select-arrow{transform:rotate(180deg)}
.custom-select-menu{position:fixed;z-index:400;min-width:170px;max-width:calc(100vw - 16px);max-height:min(340px,60vh);overflow-y:auto;-webkit-overflow-scrolling:touch;overscroll-behavior:contain;background:var(--bg-elev);border:1px solid var(--border2);border-radius:12px;box-shadow:0 12px 32px var(--shadow);padding:6px;display:flex;flex-direction:column;gap:2px}
.custom-select-menu.hidden{display:none}
.custom-select-option{display:flex;align-items:center;justify-content:flex-start;gap:8px;width:100%;min-height:36px;padding:8px 10px;border:0;border-radius:8px;background:transparent;color:var(--text);font-size:13px;cursor:pointer;text-align:left;line-height:1.25;white-space:nowrap;touch-action:manipulation;-webkit-tap-highlight-color:transparent}
.custom-select-option:hover,.custom-select-option:focus{background:var(--panel3);color:var(--text-strong)}
.custom-select-option.selected{background:transparent;color:var(--text)}
.custom-select-option.selected::after{content:'✓';margin-left:auto;font-weight:700;font-size:12px}
.custom-select-divider{height:1px;min-height:1px;background:var(--border2);margin:3px 0;flex:0 0 auto;pointer-events:none}
.brand{font-weight:800;color:var(--brand);letter-spacing:0.05em}
.input{border:none;background:transparent;color:var(--text-strong);width:min(50vw,100%);padding:8px;font-size:15px;outline:none;flex:1;min-width:120px}
select,input[type=text],textarea{background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:10px;padding:7px 9px;font-size:13px;outline:none}
select:focus,input[type=text]:focus,textarea:focus{border-color:var(--accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--accent) 18%,transparent)}
textarea{width:100%;min-height:90px;resize:vertical}
.toolbar{position:sticky;z-index:4;display:flex;gap:8px;margin:0 0 12px;flex-wrap:wrap;align-items:center;background:var(--bg-elev);border:1px solid var(--border);border-radius:16px;padding:8px 11px;box-shadow:0 4px 18px rgba(0,0,0,.06)}
.toolbar button{display:inline-flex;align-items:center;justify-content:center;gap:4px;line-height:1.2;white-space:nowrap}
.toolbar button .iconfont{margin-right:0;vertical-align:0;line-height:1;font-size:14px;position:relative;top:0}
button{border:1px solid var(--border3);border-radius:10px;color:var(--text);background:var(--button);padding:7px 13px;cursor:pointer;font-size:13px;display:inline-flex;align-items:center;justify-content:center;gap:5px;line-height:1.2;transition:background .15s,border-color .15s,color .15s}
button:hover{background:var(--button-hover)}
button.primary{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
button.danger,button.red{background:#a33a48;border-color:#bd4b5a;color:#fff}
button:disabled{opacity:.5;cursor:not-allowed}
.status{color:var(--muted);font-size:12px;margin:8px 0;white-space:pre-wrap;line-height:1.6}
.scan-progress{display:flex;flex-direction:column;gap:5px;margin:8px 12px 2px}
.scan-progress.hidden{display:none}
.scan-progress-info{display:flex;justify-content:space-between;align-items:baseline;gap:10px;font-size:12px;color:var(--muted);min-width:0}
.scan-progress-info .scan-progress-phase{white-space:nowrap;overflow:hidden;text-overflow:ellipsis;font-weight:600;color:var(--text-strong)}
.scan-progress-info .scan-progress-pct{flex:1;min-width:0;text-align:right;font-weight:600;color:var(--text-strong)}
.scan-progress-track{height:6px;border-radius:999px;background:var(--panel3);overflow:hidden}
.scan-progress-fill{height:100%;width:0;border-radius:999px;background:var(--accent);transition:width .25s ease}
.scan-progress-fill.indeterminate{width:40%;animation:scanIndet 1.4s linear infinite}
@keyframes scanIndet{0%{transform:translateX(-110%)}100%{transform:translateX(260%)}}
.pager{display:flex;justify-content:center;align-items:center;flex-wrap:wrap;gap:10px;padding:18px 0}

.cards{display:grid;grid-template-columns:repeat(auto-fill,minmax(205px,1fr));gap:14px;align-content:start}
.cards > .ma-loading{grid-column:1/-1;min-height:180px}
.card{border:1px solid var(--border2);border-radius:16px;background:var(--panel);overflow:hidden;display:flex;flex-direction:column;transition:transform .16s,border-color .16s,box-shadow .16s;min-width:0;box-shadow:0 2px 10px rgba(0,0,0,.045);content-visibility:auto;contain-intrinsic-size:auto 300px;contain:layout style}
.card:hover{border-color:var(--accent-border);transform:translateY(-2px);box-shadow:0 10px 26px var(--shadow)}
.card.selected{border-color:var(--accent);box-shadow:0 0 0 2px var(--accent),0 8px 24px var(--shadow)}
.card-cover{position:relative;width:100%;aspect-ratio:1/1;background:var(--cover-gradient);display:flex;align-items:center;justify-content:center;overflow:hidden;cursor:pointer}
.card-cover img{width:100%;height:100%;object-fit:cover;display:block;transition:transform .25s}
.card:hover .card-cover img{transform:scale(1.035)}
.card-cover .cover-play-btn{position:absolute;left:50%;top:50%;transform:translate(-50%,-50%);width:56px;height:56px;border-radius:50%;border:none;background:rgba(255,255,255,.92);color:#111827;display:flex;align-items:center;justify-content:center;padding:0;cursor:pointer;z-index:3;opacity:0;transition:opacity .18s,transform .18s;box-shadow:0 8px 28px rgba(0,0,0,.38);backdrop-filter:blur(8px)}
.card-cover .cover-play-btn .iconfont{font-size:30px;margin:0;vertical-align:0;line-height:1}
.card-cover:hover .cover-play-btn{opacity:1}
.card-cover .cover-play-btn:hover{transform:translate(-50%,-50%) scale(1.06)}
@media(hover:none){.card-cover .cover-play-btn{opacity:.92}}
.card-cover .fmt-pill,.card-cover .lyrics-pill{z-index:4}
.card-cover .cover-placeholder{font-size:44px;color:var(--unknown);opacity:.9}
.card .missing{color:var(--unknown)!important;font-weight:600}
.card-cover .cover-loading{position:absolute;inset:0;display:flex;align-items:center;justify-content:center;color:var(--placeholder);z-index:0}
.card-cover .cover-loading .ma-spinner{width:28px;height:28px;border-width:3px}
.card-cover img{position:relative;z-index:1}
.ma-loading{display:flex;align-items:center;justify-content:center;gap:8px;color:var(--muted);font-size:12px;padding:18px 8px}
.ma-loading-inline{display:inline-flex;align-items:center;gap:5px;vertical-align:middle}
.ma-spinner{width:18px;height:18px;border:2px solid currentColor;border-right-color:transparent;border-radius:50%;display:inline-block;vertical-align:middle;animation:ma-spin .75s linear infinite;flex:0 0 auto}
.ma-loading-inline .ma-spinner{width:13px;height:13px;border-width:2px}
.player-loading .ma-loading{color:#dce7fa;padding:0}
.player-state-box{position:relative;z-index:2;margin:auto;padding:64px 28px 28px;max-width:820px;font-size:13px;line-height:1.8;word-break:break-word;text-align:left}
.player-state-box .ma-loading{color:#dce7fa;padding:0;justify-content:flex-start}
.player-error-text{color:#ffb0a6}
.scrape-modal{position:fixed;inset:0;z-index:100;background:var(--overlay);display:flex;align-items:center;justify-content:center;padding:20px}
.scrape-modal.hidden{display:none}
.scrape-box{background:var(--modal-bg);border:1px solid var(--modal-border);border-radius:18px;width:min(920px,95vw);max-height:86vh;display:flex;flex-direction:column;box-shadow:0 24px 70px var(--shadow)}
.scrape-box .modal-body{padding:14px 16px;overflow:auto}
.scrape-box .scrape-results{max-height:none;min-height:120px}
.player-topbar button.save-scrape{background:rgba(50,105,200,.85);border-color:rgba(120,170,255,.65);color:#fff;margin-left:5px}
.scrape-field-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(180px,1fr));gap:8px;margin-bottom:4px}
.scrape-field{display:flex;flex-direction:column;gap:3px;font-size:12px;color:var(--muted)}
.scrape-field input{width:100%;box-sizing:border-box}
.scrape-field .input-clear-wrap{position:relative;display:flex;width:100%;min-width:0}
.scrape-field .input-clear-wrap input{padding-right:32px!important}
.input-clear-btn{position:absolute;right:4px;top:50%;transform:translateY(-50%);width:22px;height:22px;min-width:0;padding:0;border-radius:50%;border:1px solid transparent;background:transparent;color:var(--muted2);display:inline-flex;align-items:center;justify-content:center;cursor:pointer;opacity:0;pointer-events:none;transition:opacity .15s,background .15s,color .15s}
.input-clear-btn.visible{opacity:.82;pointer-events:auto}
.input-clear-btn:hover{opacity:1;background:var(--panel3);color:var(--text-strong)}
.input-clear-btn:active{transform:translateY(-50%) scale(.92)}
.input-clear-btn .iconfont{font-size:12px;margin:0;vertical-align:0}
.card-cover .fmt-pill{position:absolute;left:8px;top:8px;background:rgba(15,18,28,.55);border:1px solid rgba(255,255,255,.16);color:#f0f4ff;border-radius:6px;padding:2px 7px;font-size:10px;font-weight:700;letter-spacing:.03em;backdrop-filter:blur(8px)}
.card-cover .lyrics-pill{position:absolute;right:8px;top:8px;background:rgba(35,112,88,.72);border:1px solid rgba(170,255,220,.28);color:#f0fff9;border-radius:6px;padding:2px 7px;font-size:10px;backdrop-filter:blur(8px)}
.card-cover .lyrics-pill.no-lyrics{background:rgba(185,105,25,.85);border-color:rgba(255,205,140,.34);color:#fff4e2}
.card-info{padding:12px 13px 12px;display:flex;flex-direction:column;gap:3px;min-width:0;flex:1}
.card .ti{font-size:14px;font-weight:700;color:var(--text-strong);white-space:normal;overflow:visible;text-overflow:clip;word-break:break-word;overflow-wrap:anywhere;line-height:1.35}
.card .ar{font-size:12px;color:var(--text-soft);white-space:normal;overflow:visible;text-overflow:clip;word-break:break-word;overflow-wrap:anywhere;line-height:1.4}
.card .al{font-size:11px;color:var(--muted2);white-space:normal;overflow:visible;text-overflow:clip;word-break:break-word;overflow-wrap:anywhere;line-height:1.4}
.card .yr{font-size:11px;color:var(--muted);}
.card .src{font-size:10px;color:var(--accent);white-space:normal;overflow:visible;text-overflow:clip;word-break:break-word;overflow-wrap:anywhere}
.card-foot{display:flex;align-items:center;justify-content:flex-end;gap:5px;flex-wrap:nowrap;margin-top:auto;padding-top:8px;min-width:0}
.card-foot .unknown{display:none}
.card-foot .edit-btn{margin-left:0;background:var(--edit-btn);border:1px solid var(--edit-border);border-radius:8px;padding:5px 8px;font-size:11px;color:var(--text);cursor:pointer;white-space:nowrap;display:inline-flex;align-items:center;gap:3px}
.card-foot .edit-btn:hover{background:var(--edit-btn-hover);border-color:var(--accent)}
.card-foot .edit-btn.del-btn{background:rgba(163,58,72,.16);border-color:rgba(189,75,90,.45);color:#ff9aa8}
.card-foot .edit-btn.del-btn:hover{background:rgba(163,58,72,.3);border-color:#bd4b5a;color:#ffb3bf}
.card-foot .download-btn{background:var(--edit-btn);border:1px solid var(--edit-border);border-radius:8px;padding:5px 8px;font-size:11px;color:var(--text);cursor:pointer;white-space:nowrap;text-decoration:none;display:inline-flex;align-items:center;gap:3px}
.card-foot .download-btn:hover{background:var(--edit-btn-hover);border-color:var(--accent)}
.card-foot .play-btn{background:var(--edit-btn);border:1px solid var(--edit-border);border-radius:8px;padding:5px 8px;font-size:11px;color:var(--text);cursor:pointer;white-space:nowrap;display:inline-flex;align-items:center;gap:3px}
.card-foot .play-btn:hover{background:var(--edit-btn-hover);border-color:var(--accent)}
.card-foot button .iconfont,.card-foot a .iconfont{font-size:12px;margin-right:1px}
.dup-play-btn{padding:3px 8px;font-size:11px;border-radius:6px;white-space:nowrap}
.dup-del-btn{padding:3px 8px;font-size:11px;border-radius:6px;white-space:nowrap;background:rgba(163,58,72,.16);border:1px solid rgba(189,75,90,.45);color:#ff9aa8;margin-left:2px}
.dup-del-btn:hover{background:rgba(163,58,72,.32);border-color:rgba(189,75,90,.7)}
.dup-toolbar{display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin:2px 0 10px}
.dup-toolbar .muted{font-size:11px}
.dup-stats-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(116px,1fr));gap:8px;margin:10px 0}
.dup-stat{padding:10px 8px;border:1px solid var(--border2);border-radius:12px;background:var(--panel2);text-align:center}
.dup-stat-num{font-size:20px;font-weight:700;line-height:1.25;color:var(--text);white-space:nowrap}
.dup-stat-cap{font-size:11px;color:var(--muted);margin-top:3px}
.modal{position:fixed;inset:0;background:var(--overlay);z-index:95;display:flex;align-items:center;justify-content:center;padding:20px}
.modal.hidden{display:none}
.modal-box{background:var(--modal-bg);border:1px solid var(--modal-border);border-radius:18px;width:min(980px,96vw);max-height:88vh;display:flex;flex-direction:column;box-shadow:0 24px 70px var(--shadow)}
.modal-box.modal-wide{width:min(1280px,96vw)}
.modal-head{display:flex;align-items:center;justify-content:space-between;padding:12px 16px;border-bottom:1px solid var(--border);font-weight:700}
.modal-body{padding:14px 16px;overflow:auto;overscroll-behavior:contain}
.modal-head button{padding:2px 9px}
.modal-head .modal-close-x{padding:0;width:30px;height:30px;display:inline-flex;align-items:center;justify-content:center;border-radius:7px}
.modal-head .modal-close-x .iconfont{font-size:16px;margin:0;vertical-align:0}
.cand{border:1px solid var(--border2);border-radius:8px;padding:9px 11px;margin:7px 0;background:var(--panel2);cursor:pointer}
.cand:hover{background:var(--panel3)}
.cand.sel{border-color:var(--accent);background:var(--panel3)}
.cand .ct{font-weight:700}
.cand .cm{font-size:12px;color:var(--muted2);margin-top:2px}
.badge{display:inline-block;font-size:10px;border-radius:5px;padding:1px 5px;margin-left:5px;border:1px solid var(--border3);color:var(--muted2)}
.badge.high{color:var(--ok);border-color:#2c7a55}
.badge.medium{color:#b7791f;border-color:#b7791f}
.badge.low{color:#c53030;border-color:#c53030}
.fields{display:grid;grid-template-columns:repeat(auto-fit,minmax(190px,1fr));gap:7px;margin:10px 0}
.fields label{display:flex;gap:6px;align-items:center;font-size:13px;background:var(--panel2);border:1px solid var(--border);border-radius:7px;padding:6px 8px}
.formrow{display:grid;grid-template-columns:90px 1fr;gap:8px;align-items:center;margin:6px 0;font-size:13px}
.formrow input[type=text],.formrow select,.formrow textarea{width:100%}
.modal-actions{display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-top:12px}
@keyframes ma-fade-in{from{opacity:0;transform:translateY(6px)}to{opacity:1;transform:none}}
.app-layout{display:flex;gap:14px;align-items:flex-start;animation:ma-fade-in .35s ease-out}
.main-content{flex:1;min-width:0}
.folder-backdrop{display:none}
.folder-sidebar{width:290px;flex:0 0 290px;position:sticky;top:10px;max-height:calc(100vh - 20px);display:flex;flex-direction:column;background:var(--bg-elev);border:1px solid var(--border);border-radius:16px;overflow:hidden;box-shadow:0 4px 18px rgba(0,0,0,.07)}
.folder-side-head{display:flex;align-items:center;justify-content:space-between;gap:6px;padding:10px 12px;border-bottom:1px solid var(--border);font-weight:700;font-size:13px}
.folder-side-head>span{display:inline-flex;align-items:center;gap:5px;white-space:nowrap}
.folder-head-actions{display:inline-flex;align-items:center;gap:4px}
.folder-side-head button{padding:4px 7px;min-width:0;font-size:11px;border-radius:8px}
.folder-back-btn{padding:4px 8px!important}
.folder-breadcrumb{display:flex;flex-wrap:wrap;align-items:center;gap:3px;padding:8px 10px;border-bottom:1px solid var(--border-soft);font-size:11px;max-height:110px;overflow:auto;background:var(--bg-elev)}
.folder-crumb{border:none;background:transparent;color:var(--accent);padding:1px 3px;cursor:pointer;font-size:11px}
.folder-crumb:hover{text-decoration:underline}
.folder-crumb.current{color:var(--text-strong);font-weight:700;cursor:default;text-decoration:none}
.folder-crumb-sep{color:var(--muted)}
.folder-list{flex:1;overflow:auto;padding:6px}
.folder-section-title{font-size:11px;color:var(--muted);padding:8px 8px 4px;font-weight:700}
.folder-row{display:flex;align-items:flex-start;gap:7px;padding:7px 8px;border-radius:7px;cursor:pointer;font-size:12px;border:1px solid transparent;min-width:0;content-visibility:auto;contain-intrinsic-size:auto 34px}
.folder-row:has(.f-meta){contain-intrinsic-size:auto 46px}
.folder-row:hover{background:var(--panel3);border-color:var(--border2)}
.folder-row:active{background:var(--accent-bg);color:#fff}
.folder-row:active .f-name{color:#fff}
.folder-row .f-icon{font-size:15px;color:var(--accent);flex:none;display:inline-flex;align-items:center;justify-content:center;width:17px;height:17px;line-height:17px;margin-top:0}
.folder-row .f-icon .iconfont{line-height:1;vertical-align:0;margin:0;font-size:15px}
.folder-row .f-main{flex:1;min-width:0;line-height:1.4}
.folder-row .f-name{color:var(--text);word-break:break-word;line-height:1.4}
.folder-row .f-meta{font-size:10px;color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;margin-top:1px}
.folder-file-actions{display:flex;gap:4px;flex:none}
.folder-file-actions button{padding:2px 6px;font-size:10px;border-radius:6px}
.folder-empty{font-size:12px;color:var(--muted);padding:18px 8px;text-align:center}
.folder-load-hint{font-size:11px;color:var(--muted);padding:6px 8px;text-align:center}
.hdr-artist-btn svg{width:15px;height:15px;display:block;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
.artist-sidebar{width:290px;flex:0 0 290px;position:sticky;top:10px;max-height:calc(100vh - 20px);display:flex;flex-direction:column;background:var(--bg-elev);border:1px solid var(--border);border-radius:16px;overflow:hidden;box-shadow:0 4px 18px rgba(0,0,0,.07)}
@media(max-width:900px){.artist-sidebar{position:fixed;inset:0;width:auto;max-height:none;border:none;border-radius:0;box-shadow:none;z-index:61}}
.artist-side-head{display:flex;align-items:center;justify-content:space-between;gap:6px;padding:10px 12px;border-bottom:1px solid var(--border);font-weight:700;font-size:13px}
.artist-side-head>span{display:inline-flex;align-items:center;gap:5px;white-space:nowrap}
.artist-side-head>span svg{width:15px;height:15px;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
.artist-side-count{font-style:normal;font-weight:600;font-size:11px;color:var(--muted)}
.artist-side-head-btns{display:inline-flex;gap:6px;flex:none}
.artist-side-head button{padding:4px 7px;min-width:0;font-size:11px;border-radius:8px}
.artist-side-search{position:relative;display:flex;align-items:center;padding:8px 10px;border-bottom:1px solid var(--border-soft)}
.artist-side-search .search-icon{position:absolute;left:19px;width:14px;height:14px;color:var(--muted);pointer-events:none;display:flex;align-items:center;justify-content:center;z-index:1}
.artist-side-search .search-icon svg{width:14px;height:14px;display:block;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
.artist-side-search input{flex:1;min-width:0;background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:9px;padding:6px 9px 6px 26px;font-size:12px}
.artist-side-search input:focus{border-color:var(--accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--accent) 18%,transparent)}
.artist-side-list{flex:1;overflow:auto;padding:6px}
.artist-item{display:flex;align-items:center;gap:9px;padding:7px 8px;border-radius:9px;cursor:pointer;border:1px solid transparent;min-width:0;content-visibility:auto;contain-intrinsic-size:auto 50px}
.artist-item:hover{background:var(--panel3);border-color:var(--border2)}
.artist-item.selected{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
.artist-item.selected .artist-item-name{color:#fff}
.artist-item.selected .artist-item-meta{color:rgba(255,255,255,.85)}
.artist-avatar{flex:none;width:36px;height:36px;border-radius:50%;overflow:hidden;background:var(--panel2);border:1px solid var(--border2);display:inline-flex;align-items:center;justify-content:center}
.artist-avatar img{width:100%;height:100%;object-fit:cover;display:block}
.artist-avatar .iconfont{font-size:16px;color:var(--muted)}
.artist-item.selected .artist-avatar .iconfont{color:#fff}
.artist-item-main{flex:1;min-width:0;line-height:1.35}
.artist-item-name{font-size:13px;font-weight:600;color:var(--text-strong);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;display:block}
.artist-item-meta{font-size:11px;color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;margin-top:1px;display:block}
/* 歌手筛选标签：选中歌手后展示，带关闭按钮可清除筛选 */
.artist-chip{display:inline-flex;align-items:center;gap:6px;padding:6px 10px;border-radius:999px;background:var(--accent-bg);border:1px solid var(--accent-border);color:var(--text-strong);font-size:12px;line-height:1.2;flex:none}
.artist-chip svg{width:14px;height:14px;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round;flex:none}
.artist-chip-name{max-width:160px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.artist-chip button{background:transparent;border:none;padding:0;min-width:0;width:20px;height:20px;border-radius:50%;display:inline-flex;align-items:center;justify-content:center;color:var(--muted2);cursor:pointer}
.artist-chip button:hover{color:var(--text-strong);background:var(--panel3)}
.artist-chip button .iconfont{font-size:12px;margin:0;vertical-align:0;line-height:1}
.artist-empty{font-size:12px;color:var(--muted);padding:16px 8px;text-align:center}
@media(max-width:900px){.folder-sidebar{position:fixed;left:10px;top:10px;bottom:10px;z-index:40;width:min(320px,86vw);max-height:none;box-shadow:0 18px 50px var(--shadow)}}
.scrape-hint{font-size:12px;color:var(--muted);margin-left:6px}
.items{max-height:360px;overflow:auto;overscroll-behavior:contain;border:1px solid var(--border);border-radius:8px;padding:8px;background:var(--panel2)}
.item{font-size:12px;padding:5px 0;border-bottom:1px solid var(--border-soft);word-break:break-word;line-height:1.5}
.item:last-child{border-bottom:none}
.warn{color:var(--warn)}.ok{color:var(--ok)}.muted{color:var(--muted)}
.hidden{display:none!important}
.toast{position:fixed;top:calc(20px + env(safe-area-inset-top));left:50%;transform:translateX(-50%);z-index:200;background:rgba(35,45,65,.96);color:#fff;border:1px solid var(--border3);border-radius:9px;padding:10px 20px;font-size:13px;font-weight:600;box-shadow:0 10px 30px var(--shadow);pointer-events:none;opacity:0;transition:opacity .18s;max-width:calc(100vw - 32px);text-align:center}
.toast.show{opacity:1}
.stats-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(150px,1fr));gap:10px;margin:10px 0}
.stats-grid.stats-top-grid{grid-template-columns:repeat(4,minmax(0,1fr))}
@media(max-width:900px){.stats-grid.stats-top-grid{grid-template-columns:repeat(2,minmax(0,1fr))}}
@media(max-width:620px){.stats-grid.stats-top-grid{grid-template-columns:1fr}}
.stat-card{background:var(--panel2);border:1px solid var(--border);border-radius:14px;padding:12px 14px}
.stat-card .num{font-size:22px;font-weight:800;color:var(--text-strong)}
.stat-card .lbl{font-size:12px;color:var(--muted);margin-top:2px}
.stat-card.clickable{cursor:pointer;transition:border-color .15s,transform .15s}
.stat-card.clickable:hover{border-color:var(--accent);transform:translateY(-1px)}
.stat-charts{display:grid;grid-template-columns:repeat(auto-fit,minmax(240px,1fr));gap:12px;margin:12px 0}
.stat-chart-panel{background:var(--panel2);border:1px solid var(--border);border-radius:10px;padding:12px;display:flex;align-items:center;gap:16px;cursor:pointer}
.stat-chart-panel:hover{border-color:var(--accent)}
.stat-donut{width:96px;height:96px;border-radius:50%;display:flex;align-items:center;justify-content:center;flex-shrink:0;position:relative}
.stat-donut::after{content:"";position:absolute;inset:14px;border-radius:50%;background:var(--panel2)}
.stat-donut .pct{position:relative;z-index:1;font-size:17px;font-weight:800;color:var(--text-strong)}
.stat-chart-info{min-width:0;flex:1}
.stat-chart-title{font-weight:700;font-size:13px;margin-bottom:4px}
.stat-chart-line{font-size:12px;color:var(--muted);line-height:1.7}
.stat-chart-dot{display:inline-block;width:9px;height:9px;border-radius:50%;margin-right:5px;vertical-align:middle}
.stat-missing-list{display:flex;flex-direction:column;gap:7px;margin-top:8px}
.stat-missing-row{border:1px solid var(--border);background:var(--panel2);border-radius:8px;padding:8px 10px;cursor:pointer}
.stat-missing-row:hover{border-color:var(--accent);background:var(--panel3)}
.stat-missing-head{display:flex;justify-content:space-between;gap:10px;font-size:12px;margin-bottom:5px}
.stat-bar{height:7px;border-radius:4px;background:var(--panel-deep);overflow:hidden}
.stat-bar > span{display:block;height:100%;border-radius:4px;transition:width .75s cubic-bezier(.2,.8,.2,1)}
.stat-song-row{display:flex;gap:10px;align-items:flex-start;justify-content:space-between;padding:8px 0;border-bottom:1px solid var(--border-soft);font-size:12px}
.stat-song-main{min-width:0;flex:1}
.stat-song-title{font-weight:700;color:var(--text-strong);font-size:13px;word-break:break-word}
.stat-song-meta{color:var(--muted2);margin-top:2px;line-height:1.6;word-break:break-word}
.stat-song-actions{display:flex;gap:6px;flex-shrink:0;flex-wrap:wrap;justify-content:flex-end}
.stat-list-head{display:flex;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:8px}
.stat-list-head #statRefreshBtn{margin-left:auto}
.stat-list-title{font-weight:800;font-size:15px}
.hist-toolbar{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:10px}
.hist-search{flex:1;min-width:180px;background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:8px;padding:7px 10px;font-size:13px}
.hist-tabs{display:flex;gap:6px;flex-wrap:wrap}
.hist-tab{padding:5px 10px;border-radius:999px;font-size:12px;background:var(--button);border:1px solid var(--border3);color:var(--muted2);cursor:pointer}
.hist-tab.active{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
.hist-summary{display:grid;grid-template-columns:repeat(auto-fit,minmax(110px,1fr));gap:8px;margin-bottom:10px}
.hist-summary-card{background:var(--panel2);border:1px solid var(--border);border-radius:9px;padding:8px 10px}
.hist-summary-card .n{font-size:19px;font-weight:800;color:var(--text-strong)}
.hist-summary-card .l{font-size:11px;color:var(--muted);margin-top:1px}
.hist-list{display:flex;flex-direction:column;gap:9px}
.trash-sticky{position:sticky;top:0;z-index:3;background:var(--modal-bg);border-bottom:1px solid var(--border)}
.trash-sticky .hist-toolbar{margin-bottom:6px}
.trash-pager{justify-content:center;margin-bottom:8px}
.stat-pager{justify-content:center;margin-bottom:8px}
.hist-card{border:1px solid var(--border);border-left:4px solid var(--border3);background:var(--panel2);border-radius:14px;padding:11px 13px}
.hist-card.kind-edit{border-left-color:#4d86d8}
.hist-card.kind-scrape,.hist-card.kind-metadata{border-left-color:#9b6cf5}
.hist-card.kind-organize{border-left-color:#d99a2b}
.hist-card.kind-delete{border-left-color:#c94b5a}
.hist-card.undone{opacity:.62}
.hist-card-top{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:7px}
.hist-type{display:inline-flex;align-items:center;gap:4px;font-size:12px;font-weight:700;padding:3px 8px;border-radius:6px;background:var(--panel3);border:1px solid var(--border2)}
.hist-type .iconfont{font-size:13px;margin:0}
.hist-id{font-size:11px;color:var(--muted);font-family:ui-monospace,Menlo,Consolas,monospace}
.hist-time{font-size:11px;color:var(--muted2)}
.hist-source{font-size:11px;color:var(--muted);margin-left:auto}
.hist-undo-btn{padding:4px 10px;font-size:12px;border-radius:7px}
.hist-state{font-size:11px;padding:2px 7px;border-radius:999px;background:var(--panel3);border:1px solid var(--border2);color:var(--muted2)}
.hist-state.undone{color:var(--ok);border-color:#2c7a55}
.hist-state.permanent{color:#ffb0a6;border-color:#7a3b44}
.hist-path{font-size:12px;line-height:1.6;color:var(--text-soft);background:var(--panel-deep);border:1px solid var(--border-soft);border-radius:7px;padding:7px 9px;word-break:break-all;font-family:ui-monospace,Menlo,Consolas,monospace}
.hist-path .arrow{color:var(--ok);margin:0 5px}
.hist-chips{display:flex;gap:5px;flex-wrap:wrap;margin-top:7px}
.hist-chip{font-size:11px;padding:2px 7px;border-radius:5px;background:var(--panel3);border:1px solid var(--border2);color:var(--muted2)}
.hist-details{margin-top:7px;font-size:12px;color:var(--muted2)}
.hist-details summary{cursor:pointer;color:var(--accent);font-size:12px}
.hist-move-line{font-size:11px;font-family:ui-monospace,Menlo,Consolas,monospace;color:var(--muted2);word-break:break-all;padding:3px 0}
.hist-empty{text-align:center;padding:34px 10px;color:var(--muted)}
.hist-empty .iconfont{font-size:34px;display:block;margin-bottom:8px;opacity:.6}
.bt-progress-wrap{margin-top:10px}
.bt-progressbar{height:10px;border-radius:999px;background:var(--panel-deep);border:1px solid var(--border);overflow:hidden}
.bt-progressfill{display:block;height:100%;width:0;border-radius:999px;background:linear-gradient(90deg,#4d86d8,#8bb4ff);transition:width .25s ease}
.stat-section-title{font-size:13px;font-weight:700;margin:14px 0 6px}
.fmt-row{display:flex;justify-content:space-between;padding:4px 0;border-bottom:1px solid var(--border-soft);font-size:12px}
.edit-path{font-size:12px;color:var(--muted2);background:var(--panel2);border:1px solid var(--border);border-radius:10px;padding:9px 11px;margin:0 0 10px;word-break:break-all;font-family:ui-monospace,Menlo,Consolas,monospace;line-height:1.5}
.edit-path b{color:var(--text);font-family:system-ui,sans-serif;margin-right:6px}
.logview{background:var(--panel-deep);border:1px solid var(--border);border-radius:8px;padding:10px;max-height:420px;overflow:auto;overscroll-behavior:contain;font-size:11px;line-height:1.55;white-space:pre-wrap;word-break:break-all;color:var(--text)}
.scrape-results{display:grid;grid-template-columns:repeat(auto-fill,minmax(132px,1fr));gap:10px;max-height:300px;overflow-y:auto;overscroll-behavior:contain;background:var(--panel-deep);border:1px solid var(--border);border-radius:8px;padding:10px;margin:4px 0 12px;min-height:64px}
.cand-card{border:1px solid var(--border2);border-radius:12px;background:var(--panel2);padding:9px;cursor:pointer;display:flex;flex-direction:column;gap:4px;min-width:0;transition:border-color .15s,background .15s,transform .15s}
.cand-card:hover{transform:translateY(-1px);border-color:var(--accent-border)}
.cand-card:hover{background:var(--panel3)}
.cand-card.selected{border-color:var(--accent);box-shadow:0 0 0 1px var(--accent) inset;background:var(--panel3)}
.cand-card .thumb{width:100%;aspect-ratio:1/1;background:var(--panel-deep);border-radius:6px;overflow:hidden;display:flex;align-items:center;justify-content:center;color:var(--muted);font-size:28px}
.cand-card .thumb img{width:100%;height:100%;object-fit:cover;display:block}
.cand-card .ct{font-size:12px;font-weight:700;color:var(--text-strong);word-break:break-word;line-height:1.4}
.cand-card .ca{font-size:11px;color:var(--muted2);word-break:break-word;line-height:1.4}
.cand-card .cl{font-size:10px;margin-top:2px}
.cand-card .cl.yes{color:var(--ok)}
.cand-card .cl.no{color:var(--muted)}
.edit-layout{display:grid;grid-template-columns:minmax(200px,300px) 1fr;gap:16px;align-items:start;margin:2px 0 14px}
.edit-left{display:flex;flex-direction:column;gap:10px;min-width:0}
.edit-cover{width:100%;aspect-ratio:1/1;border:1px solid var(--modal-border);border-radius:12px;background:var(--panel-deep);display:flex;align-items:center;justify-content:center;overflow:hidden;cursor:pointer}
.edit-cover img{width:100%;height:100%;object-fit:cover;display:block}
.edit-cover-empty{display:flex;flex-direction:column;align-items:center;gap:10px;color:var(--muted2);font-size:12px}
.edit-cover-upload{color:var(--accent);font-size:12px;text-decoration:underline;cursor:pointer}
.edit-cover-input{position:absolute;width:1px;height:1px;opacity:0;margin:-1px;pointer-events:none}
.edit-cover-wrap{position:relative;width:100%;align-self:start}
.edit-cover-wrap .edit-reset-btn{position:absolute;right:8px;bottom:8px;top:auto;transform:none;width:30px;height:30px;border-radius:8px;background:var(--panel3);border:1px solid var(--border3);color:var(--text-strong);opacity:.85}
.edit-cover-wrap .edit-reset-btn:hover{opacity:1;background:var(--border3)}
.edit-cover-hint{font-size:11px}
.edit-info{display:flex;flex-direction:column;gap:6px;font-size:12px}
.edit-info-row{display:flex;gap:8px;align-items:baseline}
.edit-info-k{color:var(--muted);flex:0 0 60px}
.edit-info-v{flex:1;min-width:0;color:var(--text-soft);word-break:break-all;line-height:1.5}
.edit-info-copy{flex:0 0 auto;width:24px;height:24px;padding:0;display:inline-flex;align-items:center;justify-content:center;border:1px solid transparent;border-radius:7px;background:transparent;color:var(--muted);cursor:pointer}
.edit-info-copy:hover{background:var(--panel3);border-color:var(--border2);color:var(--text-strong)}
.edit-info-copy .iconfont{font-size:13px;margin:0}
.edit-right{display:flex;flex-direction:column;gap:8px;min-width:0}
.edit-field{display:flex;align-items:center;gap:10px;border:1px solid var(--border2);border-radius:10px;background:var(--panel2);padding:9px 12px;font-size:13px}
.edit-field .edit-k{color:var(--muted);font-size:12px;flex:0 0 auto}
.edit-field input[type=text]{flex:1;min-width:0;background:transparent;border:0;outline:none;color:var(--text);font-size:13px;text-align:right;padding:0}
.edit-field input[type=text]:focus{color:var(--text-strong)}
.edit-field textarea{flex:1;min-width:0;background:transparent;border:0;outline:none;color:var(--text);font-size:13px;min-height:90px;text-align:left;padding:0}
.edit-field-area{align-items:flex-start}
.edit-field .edit-reset-btn{position:static;transform:none;width:26px;height:26px}
.edit-bottom{margin-top:2px}
@media(max-width:800px){.edit-layout{grid-template-columns:1fr;gap:10px}.edit-cover{max-width:260px;margin:0 auto}}
#sharedAudio{display:none}
.player-modal{position:fixed;inset:0;z-index:90;background:var(--overlay);display:flex;align-items:center;justify-content:center;padding:0}
.player-modal.hidden{display:none}
.player-box{width:100vw;height:100dvh;max-height:100dvh;background:var(--player-bg);border:none;border-radius:0;overflow:hidden;display:flex}
.player-box .player-view{width:100%;height:100%}
.player-box .player-loading{color:#dce7fa;font-size:14px;margin:auto}
.player-view{position:relative;width:100%;height:100%;min-height:560px;overflow:hidden;display:flex;color:#fff}
.player-bg{position:absolute;inset:-70px;background-size:cover;background-position:center;filter:blur(64px) brightness(.38) saturate(1.28);transform:scale(1.18);z-index:0;background-color:#1b2140}
.player-bg.fallback{background:linear-gradient(135deg,#16224e 0%,#2c1f56 52%,#0e1324 100%)}
.player-overlay{position:absolute;inset:0;z-index:1;background:radial-gradient(ellipse at 24% 32%,rgba(74,92,140,.26),rgba(6,9,16,.84) 72%),linear-gradient(180deg,rgba(6,9,16,.30),rgba(6,9,16,.66))}
.player-content{position:relative;z-index:2;width:100%;max-width:1080px;height:100%;margin:0 auto;display:grid;grid-template-columns:minmax(260px,390px) minmax(0,1fr);gap:clamp(32px,4vw,72px);padding:68px clamp(24px,4vw,52px) 36px;color:#fff;overflow:hidden;align-items:center}
.player-topbar{position:absolute;top:18px;right:22px;z-index:5;display:flex;gap:8px;flex-wrap:wrap;justify-content:flex-end;max-width:calc(100% - 84px)}
.player-topbar button{background:rgba(255,255,255,.08);border:1px solid rgba(255,255,255,.14);color:#f1f4ff;border-radius:999px;padding:7px 13px;font-size:12px;backdrop-filter:blur(16px);cursor:pointer;transition:background .15s,border-color .15s,color .15s}
.player-topbar button:hover{background:rgba(255,255,255,.16);border-color:rgba(255,255,255,.28)}
.player-topbar button.player-delete-btn:hover{background:rgba(163,58,72,.78);border-color:rgba(230,90,110,.72);color:#fff}
.player-topbar button.player-cancel-btn{background:rgba(240,170,80,.18);border-color:rgba(240,170,80,.48);color:#ffd9a3;margin-right:5px}
.player-topbar button.player-cancel-btn:hover{background:rgba(240,170,80,.32);border-color:rgba(255,195,120,.7);color:#fff}
.player-left{display:flex;flex-direction:column;min-width:0;width:100%;max-width:390px;justify-content:center;margin:0 auto}
.player-cover{width:min(100%,clamp(220px,43vh,390px));aspect-ratio:1/1;border-radius:18px;overflow:hidden;background:rgba(10,14,22,.55);box-shadow:0 28px 72px rgba(0,0,0,.55);display:flex;align-items:center;justify-content:center;color:#8b9bb5;font-size:64px;margin:0 0 22px 0}
.player-cover img{width:100%;height:100%;object-fit:cover;display:block}
.player-title{font-size:clamp(22px,2vw,27px);font-weight:700;line-height:1.35;word-break:break-word;letter-spacing:.01em}
.player-sub{font-size:14px;color:rgba(255,255,255,.56);margin-top:6px;line-height:1.5;word-break:break-word}
.player-badges{display:flex;gap:6px;flex-wrap:wrap;margin-top:10px}
.player-badge{font-size:10px;border:none;border-radius:6px;padding:3px 7px;color:rgba(255,255,255,.72);background:rgba(255,255,255,.09)}
.player-badge.bad{background:rgba(185,32,45,.6);color:#ffd9dc}
.player-progress{margin-top:20px}
.player-progress input[type=range]{width:100%;height:22px;margin:0;padding:0;background:transparent;-webkit-appearance:none;appearance:none;cursor:pointer;display:block;--seek-pct:0%}
.player-progress input[type=range]::-webkit-slider-runnable-track{height:4px;border-radius:999px;background:linear-gradient(to right,rgba(255,255,255,.88) var(--seek-pct),rgba(255,255,255,.20) var(--seek-pct))}
.player-progress input[type=range]::-webkit-slider-thumb{-webkit-appearance:none;width:12px;height:12px;border-radius:50%;background:#fff;margin-top:-4px;box-shadow:0 2px 8px rgba(0,0,0,.4);opacity:0;transition:opacity .15s}
.player-progress:hover input[type=range]::-webkit-slider-thumb,.player-progress input[type=range]:focus-visible::-webkit-slider-thumb{opacity:1}
.player-progress input[type=range]::-moz-range-track{height:4px;border-radius:999px;background:rgba(255,255,255,.20)}
.player-progress input[type=range]::-moz-range-progress{height:4px;border-radius:999px;background:rgba(255,255,255,.88)}
.player-progress input[type=range]::-moz-range-thumb{width:12px;height:12px;border:none;border-radius:50%;background:#fff}
.player-times{display:flex;justify-content:space-between;font-size:12px;color:rgba(255,255,255,.52);margin-top:4px;font-variant-numeric:tabular-nums;letter-spacing:.02em}
.player-controls{display:flex;align-items:center;justify-content:center;gap:clamp(4px,1vw,12px);margin-top:14px;flex-wrap:wrap}
.player-controls button{background:transparent;border:none;color:rgba(255,255,255,.86);font-size:18px;padding:0;border-radius:50%;width:44px;height:44px;min-width:44px;display:inline-flex;align-items:center;justify-content:center;cursor:pointer;transition:background .15s,color .15s,transform .12s}
.player-controls button:hover{background:rgba(255,255,255,.10);color:#fff}
.player-controls button:active{transform:scale(.94)}
.player-controls button .iconfont{font-size:20px;margin:0;vertical-align:0;line-height:1}
.player-controls button.play-btn{width:60px;height:60px;min-width:60px;background:transparent;color:#fff;border:none}
.player-controls button.play-btn:hover{background:rgba(255,255,255,.10)}
.player-controls button.play-btn .iconfont{font-size:44px;margin-right:0;vertical-align:0;line-height:1}
.player-controls button:disabled{opacity:.32}
.player-controls button.play-btn.loading{opacity:1}
.player-controls button.play-btn.loading .iconfont{display:none}
.player-controls button.play-btn.loading::after{content:"";width:24px;height:24px;border:3px solid rgba(255,255,255,.22);border-top-color:#fff;border-radius:50%;animation:ma-spin .8s linear infinite;display:block}
@keyframes ma-spin{to{transform:rotate(360deg)}}
.player-volume{display:inline-flex;align-items:center;gap:6px;margin-left:4px;color:rgba(255,255,255,.55);font-size:12px}
.player-volume .iconfont{font-size:18px}
.player-volume input[type=range]{width:76px;accent-color:rgba(255,255,255,.85);cursor:pointer}
.player-right{min-width:0;height:100%;display:flex;flex-direction:column;justify-content:center;overflow:hidden;position:relative;align-self:stretch}
.player-tabs{position:absolute;top:4px;right:0;z-index:3;display:flex;gap:2px;margin:0;padding:4px;border-radius:999px;background:rgba(255,255,255,.06);border:1px solid rgba(255,255,255,.08);backdrop-filter:blur(12px);flex-shrink:0;opacity:.62;transition:opacity .15s}
.player-right:hover .player-tabs,.player-tabs:focus-within{opacity:1}
.player-tabs button{background:transparent;border:none;color:rgba(255,255,255,.52);padding:5px 11px;border-radius:999px;font-size:12px;cursor:pointer;transition:background .15s,color .15s}
.player-tabs button:hover{color:rgba(255,255,255,.82);background:rgba(255,255,255,.07)}
.player-tabs button.active{background:rgba(255,255,255,.14);color:#fff}
.player-lyric-area{display:flex;flex:1;min-height:0;gap:12px}
.player-lyric-tools{display:flex;flex-direction:column;align-items:center;justify-content:center;gap:8px;flex-shrink:0;opacity:.6;transition:opacity .15s}
.player-lyric-area:hover .player-lyric-tools{opacity:1}
.player-lyric-tools button{width:36px;height:36px;min-width:0;padding:0;border-radius:50%;background:rgba(255,255,255,.08);border:1px solid rgba(255,255,255,.12);color:#f4f6ff;display:inline-flex;align-items:center;justify-content:center;backdrop-filter:blur(12px);cursor:pointer;transition:background .15s,border-color .15s,transform .12s}
.player-lyric-tools button:hover{background:rgba(255,255,255,.18);border-color:rgba(255,255,255,.28)}
.player-lyric-tools button:active{transform:scale(.92)}
.player-lyric-tools button .iconfont{font-size:15px;margin:0;vertical-align:0}
.player-lyric-offset-label{font-size:10px;color:#c6d2e6;white-space:nowrap;min-height:12px;line-height:1.2;text-shadow:0 1px 4px rgba(0,0,0,.5)}
.player-lyric-offset-label:empty{display:none}
.player-lyrics{flex:1;overflow-y:auto;padding:24px 0;line-height:1.8;font-size:clamp(20px,1.9vw,28px);scroll-behavior:smooth;min-height:0;scrollbar-width:none;-ms-overflow-style:none;overscroll-behavior:contain;-webkit-overflow-scrolling:touch;touch-action:pan-y;-webkit-mask-image:linear-gradient(to bottom,transparent 0,#000 12%,#000 88%,transparent 100%);mask-image:linear-gradient(to bottom,transparent 0,#000 12%,#000 88%,transparent 100%)}
.player-lyrics.has-timed{padding:clamp(160px,45vh,520px) 0}
.player-lyrics::-webkit-scrollbar{display:none;width:0;height:0}
.player-line{color:rgba(255,255,255,.34);padding:6px 0;cursor:pointer;transition:color .22s,opacity .22s;word-break:break-word;line-height:1.65}
.player-line.timed:hover{color:rgba(255,255,255,.72)}
.player-line.active{color:#fff;font-weight:600;text-shadow:0 0 22px rgba(255,255,255,.16)}
.player-lyrics .muted{font-size:14px;color:rgba(255,255,255,.5);padding-top:20px}
.player-tags{flex:1;overflow-y:auto;display:grid;grid-template-columns:repeat(auto-fit,minmax(220px,1fr));gap:8px 18px;align-content:start;padding:56px 4px 24px 0;overscroll-behavior:contain}
.player-tag{border-bottom:1px solid rgba(255,255,255,.08);padding:7px 0;min-width:0}
.player-tag .k{font-size:11px;color:rgba(255,255,255,.45);margin-bottom:2px}
.player-tag .v{font-size:13px;color:rgba(255,255,255,.88);word-break:break-all;white-space:pre-wrap}
.player-tag.full{grid-column:1/-1}
.player-tag.full .v{max-height:160px;overflow:auto;background:rgba(255,255,255,.06);border-radius:8px;padding:8px 10px;overscroll-behavior:contain}
.player-hint{font-size:11px;color:rgba(255,255,255,.4);margin-top:10px;line-height:1.5;text-align:center;min-height:16px}
/* 播放窗口左上角最小化按钮 */
.player-min-btn{position:absolute;top:18px;left:22px;z-index:6;display:inline-flex;align-items:center;justify-content:center;width:40px;height:40px;padding:0;background:rgba(255,255,255,.08);border:1px solid rgba(255,255,255,.14);border-radius:50%;color:rgba(255,255,255,.82);font-size:16px;cursor:pointer;backdrop-filter:blur(16px);transition:background .15s,border-color .15s,color .15s}
.player-min-btn:hover{background:rgba(255,255,255,.16);border-color:rgba(255,255,255,.28);color:#fff}
.player-min-btn .iconfont{font-size:18px;width:18px;height:18px;margin:0;vertical-align:0;line-height:1}
/* ---- 底部播放状态条 ---- */
.playbar{position:fixed;left:50%;bottom:calc(14px + env(safe-area-inset-bottom));transform:translateX(-50%);z-index:96;display:flex;align-items:center;gap:10px;max-width:min(720px,92vw);background:rgba(17,22,34,.55);border:1px solid rgba(255,255,255,.16);border-radius:999px;padding:8px 16px;box-shadow:0 14px 44px rgba(0,0,0,.35);backdrop-filter:blur(14px)}
.playbar.hidden{display:none}
.playbar-controls{display:flex;align-items:center;gap:6px;flex:0 0 auto}
.playbar-controls button,.playbar-actions button{background:rgba(255,255,255,.08);border:1px solid rgba(255,255,255,.14);color:#f1f4ff;border-radius:50%;width:36px;height:36px;display:inline-flex;align-items:center;justify-content:center;padding:0;cursor:pointer;transition:background .15s,border-color .15s,transform .12s}
.playbar-controls button:hover,.playbar-actions button:hover{background:rgba(255,255,255,.18);border-color:rgba(255,255,255,.36)}
.playbar-controls button:active,.playbar-actions button:active{transform:scale(.92)}
.playbar-controls button:disabled{opacity:.35;cursor:default}
.playbar-controls button.pb-play-btn{width:44px;height:44px;background:rgba(255,255,255,.92);color:#111622;border-color:transparent}
.playbar-controls button.pb-play-btn.loading .iconfont{display:none}
.playbar-controls button.pb-play-btn.loading::after{content:"";width:18px;height:18px;border:3px solid rgba(17,22,34,.22);border-top-color:#111622;border-radius:50%;animation:ma-spin .8s linear infinite;display:block}
.playbar-info{display:flex;align-items:center;gap:10px;min-width:0;flex:1 1 auto}
.playbar-cover{width:40px;height:40px;border-radius:8px;overflow:hidden;background:rgba(10,14,22,.6);display:flex;align-items:center;justify-content:center;color:#8b9bb5;flex:0 0 auto}
.playbar-cover img{width:100%;height:100%;object-fit:cover;display:block}
.playbar-cover .iconfont{font-size:20px}
.playbar-text{min-width:0;display:flex;flex-direction:column;gap:1px}
.pb-title{font-size:13px;font-weight:700;color:#fff;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:240px}
.pb-sub{font-size:11px;color:#b9c5d9;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:240px}
.playbar-actions{display:flex;align-items:center;gap:6px;flex:0 0 auto}
/* ---- 右侧播放列表面板 ---- */
.playlist-panel{position:fixed;top:0;right:0;height:100%;width:min(300px,88vw);z-index:92;background:var(--bg-elev);border-left:1px solid var(--border);box-shadow:-12px 0 40px rgba(0,0,0,.4);display:flex;flex-direction:column;overflow:hidden}
.playlist-panel.hidden{display:none}
.playlist-head{display:flex;align-items:center;gap:8px;padding:14px 12px;border-bottom:1px solid var(--border)}
.playlist-head-title{font-size:14px;font-weight:700;color:var(--text-strong);margin-right:auto}
.playlist-head-title em{font-style:normal;font-size:11px;color:var(--muted);margin-left:6px}
.playlist-head button{background:transparent;border:none;color:var(--muted2);width:30px;height:30px;display:inline-flex;align-items:center;justify-content:center;border-radius:8px;padding:0;cursor:pointer}
.playlist-head button:hover{color:#fff;background:var(--accent-bg)}
.playlist-list{flex:1;overflow-y:auto;overscroll-behavior:contain;padding:6px 0}
.playlist-row{display:flex;align-items:center;gap:10px;padding:8px 12px;margin:0 6px;cursor:pointer;border-radius:8px}
.playlist-row:hover{background:var(--row-hi)}
.playlist-row.active{background:var(--row-hi-strong);outline:1px solid var(--accent-border)}
.playlist-row .pl-cover{width:38px;height:38px;border-radius:6px;overflow:hidden;background:var(--cover-gradient);display:flex;align-items:center;justify-content:center;color:var(--placeholder);flex:0 0 auto}
.playlist-row .pl-cover img{width:100%;height:100%;object-fit:cover;display:block}
.playlist-row .pl-cover .iconfont{font-size:18px}
.playlist-row .pl-main{flex:1;min-width:0}
.playlist-row .pl-title{font-size:13px;font-weight:600;color:var(--text-strong);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.playlist-row .pl-sub{font-size:11px;color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.playlist-row .pl-playing{color:var(--accent);flex:0 0 auto;display:inline-flex}
.playlist-row .pl-playing .iconfont{font-size:14px}
.playlist-row .pl-dur{font-size:11px;color:var(--muted2);flex:0 0 auto}
.playlist-empty{padding:20px 14px;font-size:12px;color:var(--muted)}
@media(max-width:768px){.playbar{max-width:calc(100vw - 20px);padding:7px 10px;gap:6px}.pb-title,.pb-sub{max-width:120px}.playlist-panel{width:min(260px,92vw)}.player-min-btn{left:44px}}
@media(max-width:960px) and (min-width:769px){.player-content{grid-template-columns:minmax(220px,320px) minmax(0,1fr);gap:32px;padding:60px 28px 28px}.player-cover{margin-bottom:16px}.player-title{font-size:22px}.player-controls{gap:4px}.player-controls button{width:40px;height:40px;min-width:40px}.player-controls button.play-btn{width:54px;height:54px;min-width:54px}.player-controls button.play-btn .iconfont{font-size:38px}.player-volume input[type=range]{width:62px}}
@media(max-width:800px){.player-content{grid-template-columns:1fr;grid-template-rows:auto minmax(160px,1fr);gap:16px;padding:52px 20px calc(18px + env(safe-area-inset-bottom));overflow-y:auto;height:100%;align-items:start}.player-left{max-width:420px;margin:0 auto}.player-cover{width:min(52vw,200px);margin:0 auto 14px}.player-right{height:auto;flex:1;min-height:0;justify-content:flex-start}.player-lyrics.has-timed{padding:22vh 0}.player-lyrics{max-height:none}.player-tags{max-height:none;overflow-y:auto;-webkit-overflow-scrolling:touch;touch-action:pan-y}}

/* ---- Mobile adaptation ---- */
@media(max-width:768px){
  html,body{max-width:100%;overflow-x:hidden}
  body{padding:8px 10px calc(12px + env(safe-area-inset-bottom));padding-top:calc(8px + env(safe-area-inset-top))}
  select,input[type=text],textarea,.hist-search,.scrape-field input,.input{font-size:16px}
  .hdr{top:6px;flex-wrap:wrap;gap:7px;padding:7px 8px;border-radius:9px}
  .hdr .hdr-folder-btn{flex:none;width:40px;height:40px;border-radius:9px}
  .hdr .search-wrap{flex:1 1 0;min-width:0;width:auto}
  .hdr .input{width:100%;padding:7px 44px 7px 34px}
  .hdr select{flex:1 1 120px;min-width:0;width:100%}
  .hdr-filters{display:flex;width:100%;flex:none;gap:7px}
  .hdr-filters .sort-control,.hdr-filters .filter-control{flex:1 1 0;min-width:0}
  .custom-select-trigger{font-size:16px;min-height:40px;padding:9px 30px 9px 27px}
  .custom-select-menu{max-height:min(46vh,340px)}
  .custom-select-option{min-height:44px;padding:10px 12px;font-size:15px}
  .input-clear-btn{width:28px;height:28px}
  .toolbar{flex-wrap:nowrap;overflow-x:auto;gap:6px;padding:2px 0 5px;-webkit-overflow-scrolling:touch;scrollbar-width:none}
  .toolbar::-webkit-scrollbar{display:none}
  .toolbar button{flex:0 0 auto;white-space:nowrap;min-height:36px}
  .cards{grid-template-columns:repeat(2,minmax(0,1fr));gap:9px}
  .card{contain-intrinsic-size:auto 250px;transition:none;box-shadow:0 1px 4px rgba(0,0,0,.04)}
  .card:hover{transform:none;border-color:var(--border2);box-shadow:0 1px 4px rgba(0,0,0,.04)}
  .card-cover img{transition:none}
  .card:hover .card-cover img{transform:none}
  .card-cover .cover-play-btn{backdrop-filter:none;box-shadow:0 4px 14px rgba(0,0,0,.28)}
  .card-info{padding:8px 8px 9px;gap:2px}
  .card .ti{font-size:13px}
  .card .ar{font-size:11px}
  .card .al,.card .yr{font-size:10px}
  .card-foot{gap:4px}
  .card-foot .edit-btn,.card-foot .download-btn,.card-foot .play-btn{padding:4px 5px;font-size:10px;gap:1px;border-radius:6px}
  .card-foot button .iconfont,.card-foot a .iconfont{font-size:11px;margin-right:0}
  .card-cover .cover-play-btn{width:46px;height:46px;opacity:.92}
  .card-cover .cover-play-btn .iconfont{font-size:24px}
  .app-layout{gap:0}
  .folder-sidebar{position:fixed;left:0;top:0;bottom:0;z-index:60;width:min(310px,86vw);max-height:none;border-radius:0 12px 12px 0;box-shadow:0 18px 50px var(--shadow)}
  .artist-side-list{padding:10px 8px}
  .artist-item{padding:10px 10px;border-radius:12px}
  .artist-avatar{width:44px;height:44px}
  .artist-item-name{font-size:15px}
  .artist-item-meta{font-size:12px}
  .hdr .hdr-artist-btn{flex:none;width:40px;height:40px;border-radius:9px}
  .folder-backdrop:not(.hidden){display:block;position:fixed;inset:0;background:var(--overlay);z-index:35}
  .modal{padding:8px}
  .modal-box{width:100%;max-height:94dvh;border-radius:10px}
  .modal-head{padding:10px 12px}
  .modal-body{padding:10px 12px}
  .modal-box.modal-fixed{width:100%;height:94dvh}
  .modal-box.modal-fixed .modal-body{padding:0;flex-direction:column}
  .modal-box.modal-trash{height:94dvh}
  .fn-manager-head{padding:10px 12px}
  .fn-manager-tabs{padding:8px 12px}
  .fn-manager-body{padding:10px 12px}
  .settings-nav{width:100%;padding:8px 8px;flex-direction:row;flex-wrap:wrap;gap:6px;border-right:none;border-bottom:1px solid var(--border)}
  .settings-nav button{width:auto;flex:0 0 auto;padding:8px 10px;font-size:12px;gap:6px}
  .settings-content{padding:12px 10px}
  .scrape-modal{padding:8px}
  .scrape-box{width:100%;max-height:94dvh;border-radius:10px}
  .scrape-field-grid{grid-template-columns:repeat(2,minmax(0,1fr));gap:7px}
  .scrape-results{grid-template-columns:repeat(2,minmax(0,1fr));max-height:none}
  .formrow{grid-template-columns:1fr;gap:3px;align-items:start;margin:8px 0}
  .formrow > .muted{font-size:12px}
  .fields{grid-template-columns:repeat(2,minmax(0,1fr));gap:6px}
  .fields label{padding:7px 8px}
  .modal-actions{gap:7px}
  .modal-actions button{min-height:36px}
  .edit-path{font-size:11px;padding:7px 8px}
  .stats-grid.stats-top-grid{grid-template-columns:1fr}
  .stat-charts{grid-template-columns:1fr}
  .stat-chart-panel{padding:10px}
  .stat-donut{width:84px;height:84px}
  .stat-song-row{flex-wrap:wrap}
  .stat-song-actions{width:100%;justify-content:flex-end}
  .hist-toolbar{flex-wrap:wrap}
  .hist-search{flex:1 1 100%;width:100%}
  .hist-summary{grid-template-columns:repeat(2,minmax(0,1fr))}
  .hist-card{padding:9px 10px}
  .hist-card-top{gap:5px}
  .hist-source{margin-left:0;flex:1 1 100%;order:5}
  .hist-undo-btn{min-height:34px}
  .player-modal{padding:0}
  .player-box{width:100vw;height:100dvh;max-height:100dvh;border-radius:0;border:none}
  .player-view{min-height:0;height:100%}
  .player-content{grid-template-columns:1fr;grid-template-rows:auto minmax(160px,1fr);gap:14px;padding:52px 16px calc(16px + env(safe-area-inset-bottom));overflow-y:auto;height:100%;align-items:start}
  .player-topbar{top:10px;right:10px;gap:6px;max-width:calc(100% - 64px)}
  .player-topbar button{padding:6px 10px;min-height:34px}
  .player-min-btn{top:10px;left:10px;width:36px;height:36px}
  .player-left{max-width:420px;margin:0 auto;align-items:center;text-align:center}
  .player-cover{width:min(48vw,180px);border-radius:14px;margin-bottom:12px}
  .player-title{font-size:19px}
  .player-sub{font-size:12px}
  .player-badges{justify-content:center}
  .player-progress{margin-top:12px;width:100%}
  .player-controls{gap:4px;justify-content:center;margin-top:8px}
  .player-controls button{width:38px;height:38px;min-width:38px;padding:0}
  .player-controls button .iconfont{font-size:18px}
  .player-controls button.play-btn{width:50px;height:50px;min-width:50px}
  .player-controls button.play-btn .iconfont{font-size:36px}
  .player-volume input[type=range]{width:58px}
  .player-right{height:auto;padding-top:0;overflow:visible;min-height:0;flex:1;justify-content:flex-start}
  .player-tabs{position:static;align-self:center;justify-content:center;flex-shrink:0;margin:0 0 2px 0;opacity:.85}
  .player-lyric-area{min-height:180px}
  .player-lyric-tools button{width:34px;height:34px}
  .player-lyrics{font-size:16px;line-height:1.9;min-height:0;max-height:none;padding:10px 2px;-webkit-overflow-scrolling:touch;touch-action:pan-y;-webkit-mask-image:none;mask-image:none}
  .player-lyrics.has-timed{padding:16vh 8px 10px}
  .player-tags{grid-template-columns:1fr;padding:8px 2px 16px;max-height:none;flex:1;min-height:0;overflow-y:auto;-webkit-overflow-scrolling:touch;touch-action:pan-y}
  .player-hint{text-align:center}
}
@media(max-width:380px){
  .cards{grid-template-columns:1fr}
  .scrape-field-grid{grid-template-columns:1fr}
  .fields{grid-template-columns:1fr}
}
.card-foot{flex-wrap:wrap}
body:not(.fn-ready) .fn-player-fav-badge{display:none}
.fn-fav-btn,.fn-addpl-btn{display:none;background:var(--edit-btn);border:1px solid var(--edit-border);border-radius:8px;padding:5px 7px;font-size:11px;color:var(--text);cursor:pointer;white-space:nowrap;align-items:center;gap:3px;line-height:1.2}
body.fn-ready .fn-fav-btn,body.fn-ready .fn-addpl-btn{display:inline-flex}
.fn-fav-btn:hover,.fn-addpl-btn:hover{background:var(--edit-btn-hover);border-color:var(--accent)}
.fn-fav-btn.active{color:#ff6b81;border-color:rgba(255,107,129,.55);background:rgba(255,107,129,.12)}
.fn-fav-btn.active:hover{background:rgba(255,107,129,.2)}
.fn-fav-btn .fn-heart{font-size:13px;line-height:1}
.fn-edit-actions{display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-top:0;margin-bottom:8px}
.fn-config-form{display:flex;flex-direction:column;gap:8px;max-width:560px}
.fn-config-form label{display:flex;flex-direction:column;gap:4px;font-size:12px;color:var(--muted)}
.fn-config-form input{width:100%;background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:10px;padding:8px 10px;font-size:13px;outline:none}
.fn-config-note{font-size:12px;color:var(--muted);line-height:1.6}
.fn-modal-head{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:10px}
.fn-modal-head .fn-status-text{font-size:12px;color:var(--muted);flex:1;min-width:160px}
.fn-pl-form{display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-bottom:12px}
.fn-pl-form input{flex:1;min-width:160px;max-width:320px;background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:10px;padding:7px 9px;font-size:13px;outline:none}
.fn-pl-list{display:grid;grid-template-columns:repeat(auto-fill,minmax(250px,1fr));gap:10px}
.fn-pl-card{display:flex;gap:10px;align-items:center;padding:9px;border:1px solid var(--border2);border-radius:12px;background:var(--panel2);min-width:0}
.fn-pl-card:hover{border-color:var(--accent-border);background:var(--panel3)}
.fn-pl-cover{width:58px;height:58px;flex:0 0 58px;border-radius:10px;overflow:hidden;background:var(--cover-gradient);display:flex;align-items:center;justify-content:center;color:var(--placeholder);cursor:pointer}
.fn-pl-cover img{width:100%;height:100%;object-fit:cover;display:block}
.fn-pl-cover .iconfont{font-size:24px}
.fn-pl-main{flex:1;min-width:0;cursor:pointer}
.fn-pl-name{font-size:13px;font-weight:700;color:var(--text-strong);word-break:break-word;line-height:1.35}
.fn-pl-meta{font-size:11px;color:var(--muted);margin-top:3px}
.fn-pl-actions{display:flex;flex-direction:column;gap:5px;align-items:stretch}
.fn-pl-actions button{padding:4px 8px;font-size:11px;border-radius:8px}
.fn-detail-head{display:flex;gap:12px;align-items:center;margin-bottom:12px}
.fn-detail-cover{width:76px;height:76px;flex:0 0 76px;border-radius:12px;overflow:hidden;background:var(--cover-gradient);display:flex;align-items:center;justify-content:center;color:var(--placeholder)}
.fn-detail-cover img{width:100%;height:100%;object-fit:cover;display:block}
.fn-detail-cover .iconfont{font-size:30px}
.fn-detail-title{font-size:16px;font-weight:700;color:var(--text-strong);word-break:break-word}
.fn-detail-meta{font-size:12px;color:var(--muted);margin-top:4px}
.fn-song-list{display:flex;flex-direction:column}
.fn-song-head,.fn-song-row{display:grid;grid-template-columns:24px 40px minmax(0,1.5fr) minmax(0,1.2fr) 48px 64px 44px auto;gap:10px;align-items:center}
.fn-song-head{padding:6px 4px 8px;font-size:11px;color:var(--muted);border-bottom:1px solid var(--border)}
.fn-song-row{padding:7px 4px;border-bottom:1px solid var(--border-soft);border-radius:8px;transition:background .15s}
.fn-song-row:hover{background:var(--panel3)}
.fn-song-idx{font-size:12px;color:var(--muted);text-align:center}
.fn-song-cover{width:40px;height:40px;border-radius:8px;overflow:hidden;background:var(--cover-gradient);display:flex;align-items:center;justify-content:center;color:var(--placeholder)}
.fn-song-cover img{width:100%;height:100%;object-fit:cover;display:block}
.fn-song-cover .iconfont{font-size:18px}
.fn-song-main{min-width:0}
.fn-song-title{font-size:13px;font-weight:600;color:var(--text-strong);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.fn-song-meta{font-size:11px;color:var(--muted);margin-top:2px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.fn-song-album{min-width:0;font-size:12px;color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.fn-song-dur,.fn-song-size{font-size:11px;color:var(--muted);white-space:nowrap;text-align:right}
.fn-song-fmt{font-size:11px;color:var(--muted);white-space:nowrap;text-align:center}
.fn-song-actions{display:flex;gap:6px;align-items:center;justify-content:flex-end}
.fn-song-row button{padding:4px 8px;font-size:11px;border-radius:8px;white-space:nowrap}
.fn-song-row .fn-song-play-btn,.fn-song-row .fn-song-rm-btn{width:30px;height:30px;flex:0 0 auto;display:inline-flex;align-items:center;justify-content:center;padding:0;border-radius:9px;background:var(--edit-btn);border:1px solid var(--edit-border);color:var(--text);cursor:pointer}
.fn-song-row .fn-song-play-btn:hover{background:var(--edit-btn-hover);border-color:var(--accent)}
.fn-song-row .fn-song-rm-btn:hover{background:rgba(163,58,72,.16);border-color:rgba(189,75,90,.5);color:#ff9aa8}
.fn-song-row button:disabled{opacity:.45;cursor:not-allowed}
.fn-song-play-btn .iconfont,.fn-song-rm-btn .iconfont{font-size:14px;margin:0;vertical-align:0}
.fn-pager{display:flex;align-items:center;gap:10px;margin-top:10px;padding:8px 12px;border:1px solid var(--border2);border-radius:12px;background:var(--panel2)}
.fn-pager button{padding:6px 12px;font-size:12px;border-radius:10px;display:inline-flex;align-items:center;gap:5px}
.fn-pager button:disabled{opacity:.5;cursor:default}
.fn-pager .fn-pager-info{flex:1;text-align:center;font-size:12px;color:var(--muted)}
.fn-icon-flip{transform:scaleX(-1)}
.fn-tab-count{display:inline-block;margin-left:5px;padding:1px 7px;border-radius:999px;background:rgba(123,140,255,.16);border:1px solid rgba(123,140,255,.32);font-size:11px;color:var(--accent)}
.fn-detail-main{flex:1;min-width:0}
.fn-pick-card{display:flex;gap:10px;align-items:center;padding:8px 10px;border:1px solid var(--border2);border-radius:10px;background:var(--panel2);cursor:pointer;margin:6px 0}
.fn-pick-card:hover{border-color:var(--accent-border);background:var(--panel3)}
.fn-empty{padding:18px 8px;text-align:center;color:var(--muted);font-size:13px}
.fn-error{padding:10px 12px;border-radius:10px;border:1px solid rgba(255,120,120,.35);background:rgba(255,80,80,.1);color:var(--warn);font-size:12px;margin-bottom:10px;word-break:break-word}
.player-topbar button.fn-player-fav.active{background:rgba(255,107,129,.2);border-color:rgba(255,107,129,.55);color:#ffb3c0}
.settings-section{border:1px solid var(--border2);border-radius:12px;padding:12px;margin-bottom:12px;background:var(--panel2)}
.settings-title{font-size:13px;font-weight:700;color:var(--text-strong);margin-bottom:8px}
.settings-grid,.settings-weights{display:grid;grid-template-columns:repeat(auto-fit,minmax(140px,1fr));gap:8px}
.settings-grid label,.settings-weights label{display:flex;flex-direction:column;gap:4px;font-size:12px;color:var(--muted)}
.settings-grid input,.settings-weights input{width:100%;background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:10px;padding:7px 9px;font-size:13px;outline:none}
.settings-grid input:focus,.settings-weights input:focus{border-color:var(--accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--accent) 18%,transparent)}
.set-lib-row{display:flex;gap:8px;align-items:center;flex-wrap:wrap}
.set-lib-row input{flex:1;min-width:160px;background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:10px;padding:7px 9px;font-size:13px;outline:none}
.set-lib-row input:focus{border-color:var(--accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--accent) 18%,transparent)}
.settings-check-list{display:flex;gap:8px 14px;flex-wrap:wrap}
.settings-check{display:inline-flex;align-items:center;gap:5px;font-size:13px;color:var(--text);cursor:pointer}
.settings-hint{font-size:12px;color:var(--muted);margin-top:8px}
.modal-box.modal-fixed{width:min(880px,94vw);height:min(600px,86vh);max-height:none}
.modal-box.modal-fixed .modal-body{padding:0;overflow:hidden;display:flex;flex:1;min-height:0}
.modal-body:has(> .ma-loading:only-child){display:flex;align-items:center;justify-content:center}
.modal-box.modal-full{width:100vw;max-width:100vw;height:100dvh;max-height:100dvh;border-radius:0;box-shadow:none}
.modal-box.modal-trash{height:min(640px,86vh);max-height:none}
.fn-split-body{display:flex;flex:1;min-height:0;padding:0;overflow:hidden}
.fn-split-left{flex:0 0 auto;width:min(320px,38vw);display:flex;flex-direction:column;min-height:0;border-right:1px solid var(--border);background:var(--panel2);overflow:hidden}
.fn-left-search{flex:0 0 auto;padding:8px 8px 6px;border-bottom:1px solid var(--border)}
.fn-left-search input{width:100%;background:var(--input);color:var(--text);border:1px solid var(--border3);border-radius:10px;padding:7px 9px;font-size:13px;outline:none}
.fn-left-search input:focus{border-color:var(--accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--accent) 18%,transparent)}
.fn-left-actions{flex:0 0 auto;display:flex;justify-content:flex-end;align-items:center;gap:8px;padding:8px 8px 6px;border-bottom:1px solid var(--border)}
.fn-left-actions button.iconbtn{width:32px;height:32px;padding:0;display:inline-flex;align-items:center;justify-content:center;border-radius:9px}
.fn-left-actions button.iconbtn .iconfont{font-size:15px;margin:0;vertical-align:0;line-height:1}
.fn-split-list{flex:1;min-height:0;overflow:auto;overscroll-behavior:contain;display:flex;flex-direction:column;gap:4px;padding:8px}
.fn-split-item{display:flex;align-items:center;gap:8px;width:100%;padding:9px 10px;border:1px solid transparent;border-radius:10px;background:transparent;color:var(--muted2);cursor:pointer;font-size:13px;text-align:left;line-height:1.2}
.fn-split-item:hover{background:var(--panel3);color:var(--text)}
.fn-split-item.active{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
.fn-split-item .fn-split-icon{flex:0 0 auto;width:16px;font-size:15px;text-align:center;margin:0;vertical-align:0;line-height:1}
.fn-split-item .fn-split-name{flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-weight:600}
.fn-split-item .fn-split-count{flex:0 0 auto;font-size:11px;padding:1px 7px;border-radius:999px;background:rgba(123,140,255,.14);border:1px solid rgba(123,140,255,.28);color:var(--accent);line-height:1.35}
.fn-split-item.active .fn-split-count{background:rgba(255,255,255,.16);border-color:rgba(255,255,255,.32);color:#fff}
.fn-split-empty{padding:12px 10px;font-size:12px;color:var(--muted);text-align:center;word-break:break-word}
.fn-split-right{flex:1;min-width:0;display:flex;flex-direction:column;min-height:0;overflow:hidden}
.fn-split-right-head{flex:0 0 auto;display:flex;align-items:center;gap:12px;padding:12px 16px}
.fn-split-right-headrow{display:flex;align-items:center;gap:12px;border-bottom:1px solid var(--border)}
.fn-split-right-tools{display:flex;gap:6px;align-items:center;flex-wrap:wrap;margin-left:auto;padding:12px 16px 12px 0}
.fn-split-right-tools button{padding:6px 10px;font-size:12px;border-radius:10px;white-space:nowrap}
.fn-split-right-tools button.iconbtn{width:32px;height:32px;padding:0;display:inline-flex;align-items:center;justify-content:center;border-radius:9px}
.fn-split-right-tools button.iconbtn .iconfont{font-size:15px;margin:0;vertical-align:0}
.fn-split-search{flex:0 0 auto;padding:10px 16px;border-bottom:1px solid var(--border)}
.fn-split-search .fn-pl-form{margin-bottom:0}
.fn-split-right-body{flex:1;min-height:0;overflow:auto;overscroll-behavior:contain;padding:10px 16px 16px}
@media(max-width:768px){
  .fn-split-left{width:min(220px,42vw)}
  .fn-split-right-head{padding:10px 12px;gap:8px}
  .fn-split-right-tools{padding:10px 12px 10px 0}
  .fn-split-search{padding:8px 10px}
  .fn-split-right-body{padding:8px 10px 12px}
  .fn-left-search{padding:8px 8px 6px}
}
@media(max-width:620px){
  .fn-split-body{flex-direction:column}
  .fn-split-left{width:auto;max-height:44dvh;border-right:none;border-bottom:1px solid var(--border)}
}
.settings-nav{flex:0 0 auto;width:140px;display:flex;flex-direction:column;gap:4px;padding:12px 10px;border-right:1px solid var(--border);background:var(--panel2);overflow:auto;overscroll-behavior:contain}
.settings-nav button{display:flex;align-items:center;justify-content:flex-start;gap:8px;width:100%;padding:9px 10px;font-size:13px;border-radius:9px;border:1px solid transparent;background:transparent;color:var(--muted2);cursor:pointer;white-space:nowrap;text-align:left}
.settings-nav button:hover{background:var(--panel3);color:var(--text)}
.settings-nav button.active{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
.settings-nav button .iconfont{flex:0 0 18px;width:18px;text-align:center;font-size:15px;margin:0;vertical-align:0;line-height:1}
.settings-content{flex:1;min-width:0;overflow:auto;overscroll-behavior:contain;padding:14px 16px}
.fn-modal-head{padding:10px 12px;border:1px solid var(--border2);border-radius:14px;background:linear-gradient(135deg,rgba(123,140,255,.10),rgba(255,255,255,.02))}
.fn-status-text{display:flex;align-items:center;gap:6px;flex-wrap:wrap}
.fn-status-dot{width:8px;height:8px;border-radius:50%;background:var(--ok);display:inline-block;box-shadow:0 0 0 3px rgba(125,224,176,.16);flex:0 0 auto}
.fn-status-dot.off{background:var(--muted3);box-shadow:0 0 0 3px rgba(133,138,157,.16)}
.fn-head-actions{display:flex;gap:6px;flex-wrap:wrap;align-items:center}
.fn-head-actions button{padding:5px 9px;font-size:12px;border-radius:9px}
.fn-pl-toolbar{display:flex;justify-content:space-between;align-items:center;gap:10px;flex-wrap:wrap;margin-bottom:12px}
.fn-pl-toolbar .fn-pl-form{margin-bottom:0;flex:1;min-width:200px}
.fn-pl-count{font-size:12px;color:var(--muted);white-space:nowrap}
.fn-pl-tools{display:flex;gap:6px;align-items:center;flex-wrap:wrap;margin-left:auto}
.fn-tabs{display:flex;gap:6px;margin-bottom:12px}
.fn-tabs button{padding:6px 13px;font-size:13px;border-radius:10px;border:1px solid var(--border2);background:var(--panel2);color:var(--muted2);cursor:pointer}
.fn-tabs button:hover{background:var(--panel3);color:var(--text)}
.fn-tabs button.active{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
.fn-manager{flex:1;display:flex;flex-direction:column;width:100%;min-width:0}
.fn-manager-head{flex:0 0 auto;display:flex;align-items:center;gap:10px;flex-wrap:wrap;padding:10px 14px;border-bottom:1px solid var(--border);background:linear-gradient(135deg,rgba(123,140,255,.12),rgba(255,255,255,.02))}
.fn-manager-head .fn-status-text{flex:1;min-width:140px;font-size:13px;color:var(--muted)}
.fn-manager-head .fn-head-actions button{padding:6px 12px;font-size:12px;border-radius:10px}
.fn-manager-tabs{flex:0 0 auto;display:flex;gap:6px;padding:10px 14px;border-bottom:1px solid var(--border)}
.fn-manager-tabs button{padding:7px 16px;font-size:13px;border-radius:10px;border:1px solid var(--border2);background:var(--panel2);color:var(--muted2);cursor:pointer}
.fn-manager-tabs button:hover{background:var(--panel3);color:var(--text)}
.fn-manager-tabs button.active{background:var(--accent-bg);border-color:var(--accent-border);color:#fff}
.fn-manager-body{flex:1;min-width:0;overflow:auto;padding:14px 16px}
.fn-pl-list{gap:12px;grid-template-columns:repeat(auto-fill,minmax(270px,1fr))}
.fn-pl-card{padding:12px;border:1px solid var(--border2);border-radius:16px;background:linear-gradient(145deg,var(--panel2),var(--panel));box-shadow:0 2px 10px rgba(0,0,0,.06);transition:transform .15s,border-color .15s,box-shadow .15s}
.fn-pl-card:hover{transform:translateY(-2px);border-color:var(--accent-border);box-shadow:0 10px 26px var(--shadow);background:linear-gradient(145deg,var(--panel3),var(--panel2))}
.fn-pl-cover{width:64px;height:64px;flex:0 0 64px;border-radius:12px;box-shadow:0 6px 16px rgba(0,0,0,.18)}
.fn-pl-name{font-size:14px;line-height:1.4}
.fn-pl-meta{display:flex;gap:6px;align-items:center;flex-wrap:wrap;margin-top:5px}
.fn-pl-badge{display:inline-flex;align-items:center;font-size:11px;padding:2px 8px;border-radius:999px;background:rgba(123,140,255,.14);border:1px solid rgba(123,140,255,.28);color:var(--accent);line-height:1.35}
.fn-pl-actions{flex-direction:row;gap:5px;align-items:center}
.fn-pl-actions button{padding:5px 9px;font-size:11px;border-radius:9px}
.fn-pl-btn-view{background:var(--edit-btn);border-color:var(--edit-border)}
.fn-pl-btn-view:hover{background:var(--edit-btn-hover);border-color:var(--accent)}
.fn-empty{padding:26px 12px;border:1px dashed var(--border2);border-radius:14px;background:var(--panel2)}
.dup-group{padding:12px!important;border-radius:14px!important;background:var(--panel2)!important;margin:10px 0!important}
.dup-group-head{display:flex;gap:8px;justify-content:space-between;align-items:center;flex-wrap:wrap;margin-bottom:8px}
.dup-diff-badges{display:flex;gap:5px;flex-wrap:wrap}
.dup-diff-badge{font-size:11px;padding:2px 8px;border-radius:999px;background:rgba(255,179,167,.14);border:1px solid rgba(255,179,167,.35);color:var(--warn);line-height:1.35}
.dup-diff-badge.same{background:rgba(125,224,176,.12);border-color:rgba(125,224,176,.3);color:var(--ok)}
.dup-row{display:flex!important;gap:10px;align-items:flex-start;margin:8px 0!important;padding:9px 10px;border:1px solid var(--border2);border-radius:12px;background:var(--panel);transition:border-color .15s,background .15s}
.dup-row:hover{border-color:var(--border3)}
.dup-check-wrap{display:flex;align-items:center;padding-top:2px;cursor:pointer}
.dup-main{flex:1;min-width:0}
.dup-path{font-size:11px;color:var(--muted);word-break:break-all;margin-bottom:6px}
.dup-fields{display:grid;grid-template-columns:repeat(auto-fit,minmax(118px,1fr));gap:5px}
.dup-field{display:flex;gap:4px;align-items:baseline;font-size:11px;border:1px solid var(--border-soft);border-radius:8px;padding:4px 6px;background:var(--panel2);min-width:0}
.dup-field .k{color:var(--muted);flex:0 0 auto}
.dup-field .v{color:var(--text-soft);word-break:break-word;min-width:0}
.dup-field.diff{border-color:rgba(255,179,167,.45);background:rgba(255,179,167,.10)}
.dup-field.diff .v{color:var(--warn);font-weight:600}
.dup-album-row{display:flex;gap:8px;align-items:flex-start;margin:6px 0;padding:6px 8px;border:1px solid var(--border-soft);border-radius:10px;background:var(--panel)}
.dup-album-row:hover{border-color:var(--border3)}
.dup-album-text{flex:1;min-width:0;font-size:11px;color:var(--muted);word-break:break-all}
.dup-keep-badge{font-size:11px;padding:2px 7px;border-radius:999px;background:rgba(125,224,176,.12);border:1px solid rgba(125,224,176,.3);color:var(--ok);margin-left:6px;flex:0 0 auto}
@media(max-width:640px){.dup-row{flex-wrap:wrap}.dup-row .dup-play-btn,.dup-row .dup-del-btn{margin-left:24px}}
.card-foot{flex-wrap:nowrap;gap:4px;justify-content:flex-end}
.card-foot .fn-fav-btn,.card-foot .fn-addpl-btn,.card-foot .download-btn,.card-foot .edit-btn{width:28px;height:28px;padding:0;justify-content:center;border-radius:8px;flex:0 0 auto}
.card-foot .fn-fav-btn .iconfont,.card-foot .fn-addpl-btn .iconfont,.card-foot .download-btn .iconfont,.card-foot .edit-btn .iconfont{font-size:14px;margin:0;vertical-align:0}
.fn-modal-head{padding:14px 16px;border-radius:16px;background:linear-gradient(135deg,rgba(123,140,255,.16),rgba(255,255,255,.025))}
.fn-modal-head .fn-status-text{font-size:13px}
.fn-head-actions button{padding:7px 12px;font-size:12px;border-radius:10px}
.fn-pl-toolbar{margin-bottom:16px;gap:12px}
.fn-pl-toolbar .fn-pl-form{max-width:540px;gap:8px}
.fn-pl-form input{padding:10px 12px;border-radius:12px;font-size:13px}
.fn-pl-form button{padding:9px 16px;border-radius:12px}
.fn-pl-list{grid-template-columns:repeat(auto-fill,minmax(320px,1fr));gap:16px}
.fn-pl-card{flex-direction:column;align-items:stretch;gap:14px;padding:16px;border-radius:18px;background:linear-gradient(150deg,var(--panel3),var(--panel));box-shadow:0 4px 18px rgba(0,0,0,.08)}
.fn-pl-card-top{display:flex;gap:14px;align-items:center;min-width:0}
.fn-pl-cover{width:78px;height:78px;flex:0 0 78px;border-radius:14px;box-shadow:0 8px 20px rgba(0,0,0,.22)}
.fn-pl-main{flex:1;min-width:0}
.fn-pl-name{font-size:16px;font-weight:700}
.fn-pl-badge{font-size:12px;padding:3px 10px}
.fn-pl-card-actions{display:flex;gap:8px;align-items:center;justify-content:flex-end;margin-top:auto}
.fn-pl-icon-btn{width:34px;height:34px;padding:0!important;display:inline-flex;align-items:center;justify-content:center;border-radius:10px;background:var(--edit-btn);border:1px solid var(--edit-border);color:var(--text);cursor:pointer}
.fn-pl-icon-btn .iconfont{font-size:16px;margin:0;vertical-align:0}
.fn-pl-icon-btn:hover{background:var(--edit-btn-hover);border-color:var(--accent)}
.fn-pl-icon-btn.danger{background:rgba(163,58,72,.18);border-color:rgba(189,75,90,.42);color:#ff9aa8}
.fn-pl-icon-btn.danger:hover{background:rgba(163,58,72,.32);border-color:#bd4b5a;color:#fff}
.fn-detail-head{padding:12px;border:1px solid var(--border2);border-radius:16px;background:linear-gradient(150deg,var(--panel2),var(--panel))}
.fn-detail-cover{width:88px;height:88px;flex:0 0 88px}
.fn-empty{padding:32px 14px;font-size:13px}
.modal-box,.scrape-box,.player-box{will-change:transform}
.modal-head,.fn-modal-head,.player-topbar{cursor:grab;user-select:none;touch-action:none}
.modal-head:active,.fn-modal-head:active,.player-topbar:active,.modal-dragging{cursor:grabbing}
body.modal-drag-active{user-select:none!important}
body.modal-drag-active iframe,body.modal-drag-active *{user-select:none!important}
.modal-box.modal-dragging,.scrape-box.modal-dragging,.player-box.modal-dragging{transition:none!important}
.edit-reset-btn{position:absolute;right:5px;top:50%;transform:translateY(-50%);width:26px;height:26px;padding:0;min-width:0;display:inline-flex;align-items:center;justify-content:center;border:1px solid transparent;border-radius:7px;background:transparent;color:var(--muted);cursor:pointer;opacity:.75;transition:background .15s,color .15s,border-color .15s,opacity .15s}
.edit-reset-btn:hover{background:var(--panel3);border-color:var(--border2);color:var(--text-strong);opacity:1}
.edit-reset-btn:active{transform:translateY(-50%) scale(.94)}
.edit-reset-btn .iconfont{font-size:14px;margin:0;vertical-align:0}
.cover-reset-btn{position:static;transform:none;margin-left:6px;background:var(--button);border-color:var(--border3);opacity:.9}
.cover-reset-btn:hover{background:var(--button-hover);border-color:var(--accent)}
.cover-reset-btn:active{transform:scale(.94)}
@media(max-width:640px){.edit-reset-btn{width:30px;height:30px}}
.cand-card{position:relative}
.cand-edit-btn{position:absolute;right:6px;top:6px;z-index:3;width:26px;height:26px;padding:0;min-width:0;display:inline-flex;align-items:center;justify-content:center;border-radius:8px;background:rgba(15,18,28,.58);border:1px solid rgba(255,255,255,.22);color:#f0f4ff;cursor:pointer;backdrop-filter:blur(8px);opacity:.88;transition:background .15s,border-color .15s,opacity .15s}
.cand-edit-btn:hover{background:rgba(91,110,232,.85);border-color:rgba(140,160,255,.75);opacity:1}
.cand-edit-btn .iconfont{font-size:14px;margin:0;vertical-align:0}
.cand-editor-modal{z-index:120}
.cand-editor-box{width:min(760px,96vw)}
.cand-edit-head-info{font-size:12px;color:var(--muted);margin-bottom:10px;line-height:1.7}
.cand-edit-toolbar{display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-bottom:10px;font-size:12px}
.cand-edit-list{display:flex;flex-direction:column;gap:8px}
.cand-edit-field{display:flex;gap:9px;align-items:flex-start;padding:8px 10px;border:1px solid var(--border2);border-radius:10px;background:var(--panel2);cursor:pointer}
.cand-edit-field:hover{border-color:var(--border3);background:var(--panel3)}
.cand-edit-field input[type=checkbox]{margin-top:3px;flex:0 0 auto}
.cand-edit-field .cand-edit-k{width:58px;flex:0 0 58px;font-size:12px;color:var(--muted)}
.cand-edit-field .cand-edit-v{flex:1;min-width:0;font-size:13px;color:var(--text-strong);word-break:break-word;white-space:pre-wrap;line-height:1.5}
.cand-edit-field.disabled{opacity:.5;cursor:default}
.cand-edit-field.disabled:hover{border-color:var(--border2);background:var(--panel2)}
.cand-edit-lyrics{max-height:160px;overflow:auto;white-space:pre-wrap;font-family:inherit;font-size:12px;color:var(--text-soft);background:var(--panel-deep);border:1px solid var(--border-soft);border-radius:8px;padding:8px;margin:0;width:100%}
.cand-edit-cover{display:flex;gap:10px;align-items:flex-start;min-width:0}
.cand-edit-cover img{width:72px;height:72px;border-radius:8px;object-fit:cover;flex:0 0 72px;background:var(--panel-deep);display:block}
.cand-edit-cover-url{font-size:11px;color:var(--muted);word-break:break-all;line-height:1.5}
.app-dialog-modal{z-index:600}
.app-dialog-box{width:min(460px,94vw)}
.app-dialog-message{white-space:pre-wrap;word-break:break-word;line-height:1.7;font-size:13px;color:var(--text);min-height:24px}
.app-dialog-checkrow{margin:10px 0 0;font-size:13px;color:var(--text);display:flex;align-items:center;gap:6px}
.app-dialog-checkrow.hidden{display:none}
.app-dialog-checkrow input[type=checkbox]{accent-color:#fff;cursor:pointer;width:14px;height:14px}
.app-dialog-actions{justify-content:flex-end;margin-top:16px}
.app-dialog-actions button{min-width:82px;justify-content:center}
.gateway-auth-box{width:min(430px,94vw)}
.gateway-auth-icon{width:42px;height:42px;border-radius:50%;background:rgba(255,179,167,.16);border:1px solid rgba(255,179,167,.4);color:var(--warn);display:flex;align-items:center;justify-content:center;font-size:20px;font-weight:800;flex:0 0 auto}
.gateway-auth-body{display:flex;gap:12px;align-items:flex-start}
@media(max-width:640px){.cand-edit-field .cand-edit-k{width:48px;flex-basis:48px}}
` + iconFontCSS()
}

func body() string {
	return `
<div class="app-layout">
<aside id="folderSidebar" class="folder-sidebar hidden">
  <div class="folder-side-head"><span><i class="iconfont ri-folder-settings-line"></i> 文件浏览</span><div class="folder-head-actions"><button id="folderBackBtn" class="folder-back-btn" title="返回上一个位置" disabled><i class="iconfont ri-arrow-left-line"></i> 返回</button><button id="folderCloseBtn" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div></div>
  <div id="folderBreadcrumb" class="folder-breadcrumb"></div>
  <div id="folderList" class="folder-list"></div>
</aside>
<aside id="artistSidebar" class="artist-sidebar hidden">
  <div class="artist-side-head"><span><svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="8" r="4"/><path d="M4 20c0-3.3 3.6-6 8-6s8 2.7 8 6"/></svg> 歌手<em id="artistSideCount" class="artist-side-count"></em></span><span class="artist-side-head-btns"><button id="artistSideRefreshBtn" type="button" title="刷新歌手列表" aria-label="刷新歌手列表"><i class="iconfont ri-refresh-line"></i></button><button id="artistSideCloseBtn" type="button" title="关闭" aria-label="关闭歌手列表"><i class="iconfont ri-close-line"></i></button></span></div>
  <div class="artist-side-search">
    <span class="search-icon"><svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></svg></span>
    <input id="artistSideQ" type="text" placeholder="搜索歌手" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false">
  </div>
  <div id="artistSideList" class="artist-side-list"><div class="ma-loading"><span class="ma-spinner"></span><span>正在加载歌手列表…</span></div></div>
</aside>
<div id="folderBackdrop" class="folder-backdrop hidden"></div>
<div class="main-content">
<div class="hdr">
  <button id="artistBtn" class="hdr-folder-btn hdr-artist-btn" type="button" title="打开/关闭左侧歌手列表" aria-label="歌手列表" aria-pressed="false"><svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="8" r="4"/><path d="M4 20c0-3.3 3.6-6 8-6s8 2.7 8 6"/></svg></button>
  <button id="folderBtn" class="hdr-folder-btn" type="button" title="打开/关闭左侧文件浏览" aria-label="文件浏览" aria-pressed="false"><i class="iconfont ri-folder-settings-line"></i></button>
  <div class="search-wrap">
    <span class="search-icon"><svg viewBox="0 0 24 24"><circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/></svg></span>
    <input id="q" class="input" placeholder="搜索歌 / 歌手 / 专辑 / 路径" />
    <button id="scrollTopBtn" class="scroll-top-btn hidden" title="回到顶部" aria-label="回到顶部"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 19V5"/><path d="m5 12 7-7 7 7"/></svg></button>
  </div>
  <div class="hdr-filters">
  <span class="sort-control custom-select" id="sortControl" title="排序方式"><svg class="sort-icon" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m21 16-4 4-4-4"/><path d="M17 20V4"/><path d="m3 8 4-4 4 4"/><path d="M7 4v16"/></svg><button type="button" class="custom-select-trigger" id="sortTrigger" aria-haspopup="listbox" aria-expanded="false"><span class="custom-select-label" id="sortLabel">歌名 · 升序</span><svg class="custom-select-arrow" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg></button><div class="custom-select-menu hidden" id="sortMenu" role="listbox"><button type="button" class="custom-select-option selected" data-value="title" data-group="field" role="option" aria-selected="true">歌名</button><button type="button" class="custom-select-option" data-value="time" data-group="field" role="option" aria-selected="false">时间</button><div class="custom-select-divider" role="separator"></div><button type="button" class="custom-select-option selected" data-value="asc" data-group="dir" role="option" aria-selected="true">升序</button><button type="button" class="custom-select-option" data-value="desc" data-group="dir" role="option" aria-selected="false">降序</button></div></span>
  <span class="filter-control custom-select" id="filterControl" title="筛选歌曲"><svg class="filter-icon" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 4h18l-7 8.2V19l-4 2v-8.8L3 4z"/></svg><button type="button" class="custom-select-trigger" id="filterTrigger" aria-haspopup="listbox" aria-expanded="false"><span class="custom-select-label" id="filterLabel">全部</span><svg class="custom-select-arrow" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg></button><div class="custom-select-menu hidden" id="filterMenu" role="listbox"><button type="button" class="custom-select-option selected" data-value="" role="option" aria-selected="true">全部</button><button type="button" class="custom-select-option" data-value="incomplete" role="option" aria-selected="false">元数据缺失</button><button type="button" class="custom-select-option" data-value="title" role="option" aria-selected="false">缺歌名</button><button type="button" class="custom-select-option" data-value="artist" role="option" aria-selected="false">缺歌手</button><button type="button" class="custom-select-option" data-value="lyrics" role="option" aria-selected="false">缺歌词</button><button type="button" class="custom-select-option" data-value="cover" role="option" aria-selected="false">缺封面</button><button type="button" class="custom-select-option" data-value="album" role="option" aria-selected="false">缺专辑</button><button type="button" class="custom-select-option" data-value="year" role="option" aria-selected="false">缺年份</button><button type="button" class="custom-select-option" data-value="track" role="option" aria-selected="false">缺曲目号</button><button type="button" class="custom-select-option" data-value="disc" role="option" aria-selected="false">缺碟号</button></div></span>
  </div>
  <span id="artistChip" class="artist-chip hidden" title="当前歌手筛选"><svg viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="8" r="4"/><path d="M4 20c0-3.3 3.6 6 8-6s8 2.7 8 6"/></svg><span id="artistChipName" class="artist-chip-name"></span><button id="artistChipClose" type="button" title="清除歌手筛选" aria-label="清除歌手筛选"><i class="iconfont ri-close-line"></i></button></span>
</div>
<div class="toolbar">
  <button id="scanBtn" title="增量扫描音乐库"><i class="iconfont ri-refresh-line"></i> 扫描更新</button>
  <button id="cancelScanBtn" class="hidden red" title="取消当前扫描">取消扫描</button>
  <button id="batchBtn" title="按勾选的标签增量补充缺失字段"><i class="iconfont ri-price-tag-3-line"></i> 刮削元数据</button>
  <button id="organizeBtn" title="按模板整理目录"><i class="iconfont ri-folder-settings-line"></i> 整理归档</button>
  <button id="toolsBtn" title="检测重复歌曲与重复专辑"><i class="iconfont ri-file-copy-2-line"></i> 重复检测</button>
  <button id="fnPlaylistBtn" title="打开飞牛音乐（歌单与收藏）"><i class="iconfont ri-music-2-fill"></i> 飞牛音乐</button>
  <button id="statsBtn" title="查看曲库统计"><i class="iconfont ri-bar-chart-box-line"></i> 曲库统计</button>
  <button id="trashBtn" title="回收站（查看 / 搜索 / 试听已删除的文件）"><i class="iconfont ri-delete-bin-line"></i> 回收站</button>
  <button id="settingsBtn" title="设置"><i class="iconfont ri-settings-3-line"></i> 设置</button>
</div>
<div id="scanProgress" class="scan-progress hidden">
  <div class="scan-progress-info"><span id="scanProgressPhase" class="scan-progress-phase"></span><span id="scanProgressPct" class="scan-progress-pct"></span></div>
  <div class="scan-progress-track"><div id="scanProgressFill" class="scan-progress-fill"></div></div>
</div>
<div id="status" class="status"></div>
<div id="cards" class="cards"></div>
<div id="pager" class="pager hidden"><span id="pagerInfo" class="muted"></span></div>
</div>
</div>
<audio id="sharedAudio" preload="auto"></audio>
<div id="playbar" class="playbar hidden">
  <div class="playbar-controls">
    <button id="pbPrev" title="上一首" aria-label="上一首"><i class="iconfont ri-skip-back-fill"></i></button>
    <button id="pbPlayBtn" class="pb-play-btn" title="播放/暂停" aria-label="播放/暂停"><i class="iconfont ri-play-fill"></i></button>
    <button id="pbNext" title="下一首" aria-label="下一首"><i class="iconfont ri-skip-forward-fill"></i></button>
  </div>
  <div class="playbar-info">
    <div class="playbar-cover" id="pbCover"><i class="iconfont ri-music-2-fill"></i></div>
    <div class="playbar-text"><div class="pb-title" id="pbTitle">未在播放</div><div class="pb-sub" id="pbSub"></div></div>
  </div>
  <div class="playbar-actions">
    <button id="pbPlaylistBtn" title="播放列表" aria-label="播放列表" aria-pressed="false"><i class="iconfont ri-play-list-add-line"></i></button>
    <button id="pbRestoreBtn" class="hidden" title="恢复播放窗口" aria-label="恢复播放窗口"><i class="iconfont ri-arrow-up-line"></i></button>
    <button id="pbCloseBtn" title="停止并关闭播放" aria-label="停止并关闭播放"><i class="iconfont ri-close-line"></i></button>
  </div>
</div>
<div id="playlistPanel" class="playlist-panel hidden">
  <div class="playlist-head">
    <span class="playlist-head-title">播放列表<em id="playlistCount">0</em></span>
    <button id="playlistRefreshBtn" title="刷新列表" aria-label="刷新列表"><i class="iconfont ri-refresh-line"></i></button>
    <button id="playlistClearBtn" title="清空列表" aria-label="清空列表"><i class="iconfont ri-delete-bin-line"></i></button>
    <button id="playlistCloseBtn" title="关闭列表" aria-label="关闭列表"><i class="iconfont ri-close-line"></i></button>
  </div>
  <div id="playlistList" class="playlist-list"></div>
</div>
<div id="toast" class="toast"></div>
<div id="modal" class="modal hidden">
  <div class="modal-box">
    <div class="modal-head"><span id="modalTitle"></span><button id="modalClose" class="modal-close-x" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div>
    <div class="modal-body" id="modalBody"></div>
  </div>
</div>
<div id="playerModal" class="player-modal hidden">
  <div class="player-box" id="playerBody"></div>
</div>
<div id="scrapeModal" class="scrape-modal hidden">
  <div class="scrape-box">
    <div class="modal-head"><span id="scrapeModalTitle">刮削结果</span><button id="scrapeModalClose" class="modal-close-x" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div>
    <div class="modal-body" id="scrapeModalBody"></div>
  </div>
</div>
<div id="candEditorModal" class="modal cand-editor-modal hidden">
  <div class="modal-box cand-editor-box">
    <div class="modal-head"><span id="candEditorTitle">编辑候选元数据</span><button id="candEditorClose" class="modal-close-x" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div>
    <div class="modal-body" id="candEditorBody"></div>
  </div>
</div>
<div id="logModal" class="modal log-modal hidden">
  <div class="modal-box">
    <div class="modal-head"><span id="logModalTitle">运行日志</span><button id="logModalClose" class="modal-close-x" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div>
    <div class="modal-body" id="logModalBody"></div>
  </div>
</div>
<div id="historyModal" class="modal history-modal hidden">
  <div class="modal-box">
    <div class="modal-head"><span id="historyModalTitle">操作历史</span><button id="historyModalClose" class="modal-close-x" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div>
    <div class="modal-body" id="historyModalBody"></div>
  </div>
</div>
<div id="appDialogModal" class="modal app-dialog-modal hidden">
  <div class="modal-box app-dialog-box">
    <div class="modal-head"><span id="appDialogTitle">确认</span><button id="appDialogClose" class="modal-close-x" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div>
    <div class="modal-body">
      <div id="appDialogMessage" class="app-dialog-message"></div>
      <div id="appDialogCheckRow" class="app-dialog-checkrow hidden"><input type="checkbox" id="appDialogCheck"><span id="appDialogCheckText"></span></div>
      <div class="modal-actions app-dialog-actions">
        <button id="appDialogCancel">取消</button>
        <button id="appDialogOk" class="primary">确认</button>
      </div>
    </div>
  </div>
</div>
<div id="gatewayAuthModal" class="modal gateway-auth-modal hidden" style="z-index:700">
  <div class="modal-box gateway-auth-box">
    <div class="modal-head"><span>登录状态已失效</span></div>
    <div class="modal-body">
      <div class="gateway-auth-body">
        <div class="gateway-auth-icon">!</div>
        <div id="gatewayAuthMessage" class="app-dialog-message">飞牛登录状态已失效，当前页面的请求无法继续。请刷新页面后重新使用。</div>
      </div>
      <div class="modal-actions app-dialog-actions">
        <button id="gatewayAuthReloadBtn" class="primary">刷新页面</button>
      </div>
    </div>
  </div>
</div>
<script>` + js() + `</script>
`
}

func js() string {
	return `
var base = window.location.pathname.replace(/\/$/, '');
var songCache = {};
var candCache = null;
var pageSize = 200;
var loadedCount = 0;
var totalCount = 0;
var listLoading = false;
var listSeq = 0;
var gatewayAuthExpiredShown=false;
function showGatewayAuthExpired(){
  if(gatewayAuthExpiredShown) return;
  gatewayAuthExpiredShown=true;
  var m=document.getElementById('gatewayAuthModal');
  if(!m) return;
  if(m.classList.contains('hidden')) resetModalDrag(m.querySelector('.modal-box'));
  m.classList.remove('hidden');
}
function reloadAfterGatewayAuthExpired(){
  try{
    if(window.top && window.top!==window && window.top.location && window.top.location.origin===window.location.origin){
      window.top.location.reload();
      return;
    }
  }catch(e){}
  try{ window.location.reload(); }catch(e){ window.location.href=window.location.href; }
}
function api(path, opts){
  return fetch(base+path, Object.assign({cache:'no-store'}, opts||{})).then(function(r){
    var ct='';
    try{ ct=(r.headers.get('content-type')||'').toLowerCase(); }catch(e){}
    if(ct.indexOf('application/json')>=0) return r;
    return r.clone().text().then(function(txt){
      var t=String(txt||'').trim();
      if(/^invalid token$/i.test(t) || (/invalid token/i.test(t) && t.length<4096)){
        showGatewayAuthExpired();
        return new Promise(function(){});
      }
      var msg='服务响应异常（HTTP '+r.status+'）';
      if(r.ok) msg='服务返回了非 JSON 响应（HTTP '+r.status+'）';
      return new Response(JSON.stringify({error:msg}),{
        status:r.ok?502:r.status,
        statusText:r.statusText||'',
        headers:{'Content-Type':'application/json; charset=utf-8'}
      });
    });
  });
}
function setStatus(t){ document.getElementById('status').textContent = String(t); }
var toastTimer=null;
function showToast(msg){
  var el=document.getElementById('toast'); if(!el) return;
  el.textContent=String(msg||'');
  el.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer=setTimeout(function(){ el.classList.remove('show'); }, 2200);
}
function esc(s){ return String(s==null?'':s).replace(/[&<>"]/g,function(c){return c==='&'?'&amp;':c==='<'?'&lt;':c==='>'?'&gt;':'&quot;';}); }
function loadingHtml(text){ return '<div class="ma-loading"><span class="ma-spinner"></span><span>'+esc(text||'加载中...')+'</span></div>'; }
function loadingInline(text){ return '<span class="ma-loading-inline"><span class="ma-spinner"></span><span>'+esc(text||'加载中...')+'</span></span>'; }
/* 弹窗层级：后打开的弹窗永远盖在先打开的上面（确认框/登录失效框保持更高层级） */
var modalZTop = 90;
function raiseModalOverlay(el){
  if(!el || !el.classList || el.classList.contains('hidden')) return;
  if(modalZTop >= 590) modalZTop = 90; // 保持在确认框(600)/登录失效框(700)之下
  modalZTop++;
  el.style.zIndex = String(modalZTop);
}
function openModal(title, html, boxClass){
  var md=document.getElementById('modal');
  var wasHidden=!md || md.classList.contains('hidden');
  document.getElementById('modalTitle').textContent = title;
  document.getElementById('modalBody').innerHTML = html;
  var box=md?md.querySelector('.modal-box'):null;
  if(box){
    box.classList.toggle('modal-fixed', boxClass==='modal-fixed');
    box.classList.toggle('modal-full', boxClass==='modal-full');
    box.classList.toggle('modal-wide', boxClass==='modal-wide');
    box.classList.toggle('modal-trash', boxClass==='modal-trash');
    if(wasHidden) resetModalDrag(box);
  }
  if(md){
    md.classList.remove('hidden');
    raiseModalOverlay(md);
  }
}
function closeModal(){
  var a=document.getElementById('sharedAudio');
  if(a && !playerOpen){ try{ a.pause(); a.removeAttribute('src'); a.load(); }catch(e){} }
  currentEditData=null;
  var md=document.getElementById('modal');
  if(md){
    resetModalDrag(md.querySelector('.modal-box'));
    md.classList.add('hidden');
  }
}
document.getElementById('modalClose').onclick = closeModal;
document.getElementById('scrapeModalClose').onclick = closeScrapeModal;
document.getElementById('candEditorClose').onclick = closeCandEditorModal;
/* 弹窗打开时阻止滚动事件穿透到主页面：遮罩背景与弹窗内不可滚动区域上的
   滚轮/触摸滚动一律拦截；可滚动区域靠 overscroll-behavior:contain 在边界处截断。 */
(function(){
  function modalScrollChain(e){
    var ov=e.target.closest&&e.target.closest('.modal:not(.hidden),.player-modal:not(.hidden),.scrape-modal:not(.hidden),.playlist-panel:not(.hidden)');
    if(!ov) return;
    var el=e.target, scrollable=false;
    while(el && el!==document.body){
      var oy=getComputedStyle(el).overflowY;
      if(oy==='auto'||oy==='scroll'){ scrollable=true; break; }
      el=el.parentElement;
    }
    if(!scrollable) e.preventDefault();
  }
  document.addEventListener('wheel', modalScrollChain, {passive:false});
  document.addEventListener('touchmove', modalScrollChain, {passive:false});
})();
document.getElementById('logModalClose').onclick = closeLogs;
document.getElementById('historyModalClose').onclick = closeHistory;
/* 弹窗不响应空白区域点击：只能通过关闭按钮或内部操作关闭 */

/* 弹窗拖动：统一支持主弹窗、刮削弹窗与播放窗口 */
var modalDragState = null;
var modalDragMargin = 8;
function resetModalDrag(box){
  if(!box) return;
  box._dragDx=0; box._dragDy=0;
  box.style.transform='';
  box.classList.remove('modal-dragging');
}
function clampModalDrag(box, dx, dy){
  if(!box) return {dx:0,dy:0};
  var prev=box.style.transform;
  box.style.transform='none';
  var rect=box.getBoundingClientRect();
  box.style.transform=prev;
  if(!rect || rect.width<=0 || rect.height<=0) return {dx:dx,dy:dy};
  var vw=window.innerWidth||document.documentElement.clientWidth||0;
  var vh=window.innerHeight||document.documentElement.clientHeight||0;
  var m=modalDragMargin;
  var left=rect.left+dx, top=rect.top+dy;
  if(rect.width<=vw-m*2){
    if(left<m) left=m;
    if(left+rect.width>vw-m) left=vw-m-rect.width;
  }else{
    left=(vw-rect.width)/2;
  }
  if(rect.height<=vh-m*2){
    if(top<m) top=m;
    if(top+rect.height>vh-m) top=vh-m-rect.height;
  }else{
    top=(vh-rect.height)/2;
  }
  return {dx:left-rect.left, dy:top-rect.top};
}
function applyModalDrag(box, dx, dy){
  var c=clampModalDrag(box,dx,dy);
  box._dragDx=c.dx; box._dragDy=c.dy;
  box.style.transform=(c.dx===0&&c.dy===0)?'':'translate('+c.dx+'px,'+c.dy+'px)';
  return c;
}
function clampAllModalDrags(){
  var ids=['modal','scrapeModal','playerModal','candEditorModal','logModal','historyModal','appDialogModal','gatewayAuthModal'];
  for(var i=0;i<ids.length;i++){
    var overlay=document.getElementById(ids[i]);
    if(!overlay || overlay.classList.contains('hidden')) continue;
    var box=overlay.querySelector('.modal-box,.scrape-box,.player-box');
    if(!box) continue;
    var dx=Number(box._dragDx)||0, dy=Number(box._dragDy)||0;
    if(dx!==0 || dy!==0) applyModalDrag(box,dx,dy);
  }
}
function onModalDragMove(ev){
  var st=modalDragState; if(!st) return;
  if(st.pointerId!==undefined && ev.pointerId!==undefined && ev.pointerId!==st.pointerId) return;
  var ndx=st.baseDx + (ev.clientX-st.startX);
  var ndy=st.baseDy + (ev.clientY-st.startY);
  applyModalDrag(st.box, ndx, ndy);
  if(ev.cancelable) ev.preventDefault();
}
function onModalDragEnd(ev){
  var st=modalDragState; if(!st) return;
  if(ev && st.pointerId!==undefined && ev.pointerId!==undefined && ev.pointerId!==st.pointerId) return;
  try{ if(st.handle && st.handle.releasePointerCapture) st.handle.releasePointerCapture(st.pointerId); }catch(e){}
  st.box.classList.remove('modal-dragging');
  document.body.classList.remove('modal-drag-active');
  modalDragState=null;
  window.removeEventListener('pointermove', onModalDragMove);
  window.removeEventListener('pointerup', onModalDragEnd);
  window.removeEventListener('pointercancel', onModalDragEnd);
}
document.addEventListener('pointerdown', function(ev){
  if(!ev || (ev.button!==undefined && ev.button!==0)) return;
  var target=ev.target;
  if(!target || !target.closest) return;
  if(target.closest('button,input,select,textarea,a,label,summary,[data-no-drag]')) return;
  var handle=target.closest('.modal-head,.fn-modal-head,.player-topbar');
  if(!handle) return;
  var box=handle.closest('.modal-box,.scrape-box,.player-box');
  if(!box) return;
  var overlay=box.closest('.modal,.scrape-modal,.player-modal');
  if(!overlay || overlay.classList.contains('hidden')) return;
  var baseDx=Number(box._dragDx)||0, baseDy=Number(box._dragDy)||0;
  var c=applyModalDrag(box,baseDx,baseDy);
  if(ev.cancelable) ev.preventDefault();
  modalDragState={box:box,handle:handle,pointerId:ev.pointerId,startX:ev.clientX,startY:ev.clientY,baseDx:c.dx,baseDy:c.dy};
  box.classList.add('modal-dragging');
  document.body.classList.add('modal-drag-active');
  try{ if(handle.setPointerCapture) handle.setPointerCapture(ev.pointerId); }catch(e){}
  window.addEventListener('pointermove', onModalDragMove, {passive:false});
  window.addEventListener('pointerup', onModalDragEnd);
  window.addEventListener('pointercancel', onModalDragEnd);
}, {passive:false});
window.addEventListener('resize', clampAllModalDrags);

var appDialogResolve=null;
var appDialogMode='confirm';
var appDialogChecked=false;
function openAppDialog(opts){
  opts=opts||{};
  return new Promise(function(resolve){
    if(appDialogResolve){ var prev=appDialogResolve; appDialogResolve=null; prev(false); }
    appDialogResolve=resolve;
    appDialogMode=opts.mode||'confirm';
    var titleEl=document.getElementById('appDialogTitle');
    var msgEl=document.getElementById('appDialogMessage');
    var okBtn=document.getElementById('appDialogOk');
    var cancelBtn=document.getElementById('appDialogCancel');
    var closeBtn=document.getElementById('appDialogClose');
    var modal=document.getElementById('appDialogModal');
    if(titleEl) titleEl.textContent=opts.title||'确认';
    if(msgEl) msgEl.textContent=String(opts.message||'');
    if(okBtn){
      okBtn.textContent=opts.okText||'确认';
      okBtn.classList.toggle('danger', !!opts.danger);
      okBtn.classList.toggle('primary', !opts.danger);
    }
    if(cancelBtn){ cancelBtn.textContent=opts.cancelText||'取消'; cancelBtn.style.display=(appDialogMode==='alert')?'none':''; }
    if(closeBtn) closeBtn.style.display=(appDialogMode==='alert')?'none':'';
    var checkRow=document.getElementById('appDialogCheckRow');
    var checkEl=document.getElementById('appDialogCheck');
    var checkText=document.getElementById('appDialogCheckText');
    appDialogChecked=false;
    if(checkRow&&checkEl){
      if(opts.checkbox){
        if(checkText) checkText.textContent=opts.checkbox.label||'';
        checkEl.checked=!!opts.checkbox.checked;
        checkRow.classList.remove('hidden');
      }else{
        checkEl.checked=false;
        checkRow.classList.add('hidden');
      }
    }
    if(modal){
      if(modal.classList.contains('hidden')) resetModalDrag(modal.querySelector('.modal-box'));
      modal.classList.remove('hidden');
      if(okBtn){ try{ okBtn.focus(); }catch(e){} }
    }
  });
}
function closeAppDialog(result){
  var checkEl=document.getElementById('appDialogCheck');
  if(checkEl) appDialogChecked=checkEl.checked;
  var modal=document.getElementById('appDialogModal');
  if(modal){
    resetModalDrag(modal.querySelector('.modal-box'));
    modal.classList.add('hidden');
  }
  var r=appDialogResolve; appDialogResolve=null;
  if(r) r(!!result);
}
function appConfirm(message, opts){
  opts=opts||{};
  return openAppDialog({mode:'confirm',title:opts.title||'确认',message:message,okText:opts.okText||'确认',cancelText:opts.cancelText||'取消',danger:!!opts.danger,checkbox:opts.checkbox});
}
function appAlert(message, opts){
  opts=opts||{};
  return openAppDialog({mode:'alert',title:opts.title||'提示',message:message,okText:opts.okText||'知道了'});
}
(function initAppDialog(){
  var modal=document.getElementById('appDialogModal');
  if(!modal) return;
  var ok=document.getElementById('appDialogOk');
  var cancel=document.getElementById('appDialogCancel');
  var close=document.getElementById('appDialogClose');
  if(ok) ok.onclick=function(){ closeAppDialog(true); };
  if(cancel) cancel.onclick=function(){ closeAppDialog(false); };
  if(close) close.onclick=function(){ closeAppDialog(false); };
  var gwReload=document.getElementById('gatewayAuthReloadBtn');
  if(gwReload) gwReload.onclick=function(){ reloadAfterGatewayAuthExpired(); };
  document.addEventListener('keydown', function(ev){
    if(!ev || modal.classList.contains('hidden')) return;
    if(ev.key==='Escape'){ ev.preventDefault(); closeAppDialog(false); }
    else if(ev.key==='Enter' && (!ev.target || ev.target.tagName!=='BUTTON')){ ev.preventDefault(); closeAppDialog(true); }
  });
})();

var fnStatus={configured:false,logged_in:false,url:'',username:'',server_name:'',error:''};
var fnFavPaths={};
var fnFavBusy={};
var fnFavItems=[];
var fnPlaylistsCache=[];
/* 飞牛音乐：当前选择（fav=收藏，pl=歌单）；歌单歌曲状态复用下方 fnPlDetail* 变量 */
var fnSelKind='fav';
var fnSelGuid='';
/* 飞牛音乐列表：分页与播放辅助状态 */
var FN_PAGE_SIZE=50;
var fnFavPage=0;
var fnFavQuery='';
var fnPlDetailGuid='';
var fnPlDetailInfo={};
var fnPlDetailTracks=[];
var fnPlDetailPage=0;
var fnPlDetailQuery='';
var fnPlQuery='';
var fnSectionDelegationDone=false;
function fnTrackPlayPath(t){ return String((t&&(t.localPath||t.path))||''); }
function fnSongRowHtml(t, rmAttr, rmLabel, idx){
  var p=fnTrackPlayPath(t);
  var size=(t.size&&Number(t.size)>0)?fmtBytes(Number(t.size)):'—';
  return '<div class="fn-song-row">'
    +'<span class="fn-song-idx">'+((idx&&idx<10)?('0'+idx):String(idx||''))+'</span>'
    +'<div class="fn-song-cover">'+fnCoverHtml(t.coverId)+'</div>'
    +'<div class="fn-song-main"><div class="fn-song-title">'+esc(t.title||'(无标题)')+'</div><div class="fn-song-meta">'+esc(t.artist||'')+'</div></div>'
    +'<div class="fn-song-album">'+esc(t.album||'—')+'</div>'
    +'<span class="fn-song-dur">'+esc(fmtAudioTime(Number(t.duration)||0))+'</span>'
    +'<span class="fn-song-size">'+size+'</span>'
    +'<span class="fn-song-fmt">'+esc(t.format||'—')+'</span>'
    +'<div class="fn-song-actions">'
    +'<button type="button" class="fn-song-play-btn" data-fn-play="'+esc(p)+'" title="播放" aria-label="播放"'+(p?'':' disabled')+'><i class="iconfont ri-play-fill"></i></button>'
    +'<button type="button" class="fn-song-rm-btn" data-fn-title="'+esc(t.title||'')+'" title="'+esc(rmLabel)+'" aria-label="'+esc(rmLabel)+'" '+rmAttr+'="'+esc(String(t.guid||''))+'"><i class="iconfont ri-delete-bin-line"></i></button>'
    +'</div>'
    +'</div>';
}
function fnPagerHtml(prefix, page, total){
  var pages=Math.max(1, Math.ceil(total/FN_PAGE_SIZE));
  var cur=Math.min(Math.max(page,0), pages-1);
  var start=cur*FN_PAGE_SIZE+1;
  var end=Math.min(total,(cur+1)*FN_PAGE_SIZE);
  return '<div class="fn-pager">'
    +'<button type="button" id="'+prefix+'PrevBtn"'+(cur<=0?' disabled':'')+'><i class="iconfont ri-arrow-left-line"></i> 上一页</button>'
    +'<span class="fn-pager-info">'+(total?('第 '+(cur+1)+' / '+pages+' 页 · 显示 '+start+'-'+end+'，共 '+total+' 首'):'暂无歌曲')+'</span>'
    +'<button type="button" id="'+prefix+'NextBtn"'+(cur>=pages-1?' disabled':'')+'><i class="iconfont ri-arrow-left-line fn-icon-flip"></i> 下一页</button>'
    +'</div>';
}
function fnFilterTracks(items, query){
  var q=String(query||'').trim().toLowerCase();
  if(!q) return items;
  var out=[];
  for(var i=0;i<items.length;i++){
    var t=items[i]||{};
    var hay=(String(t.title||'')+' '+String(t.artist||'')+' '+String(t.album||'')).toLowerCase();
    if(hay.indexOf(q)>=0) out.push(t);
  }
  return out;
}
function fnQueuePushFromTrack(t){
  var p=fnTrackPlayPath(t);
  if(!p) return false;
  for(var i=0;i<playQueue.length;i++){ if(playQueue[i].path===p) return true; }
  var coverSrc=t.coverId?fnCoverUrl(t.coverId,200):'';
  playQueue.push({path:p, title:t.title||'(无标题)', artist:t.artist||'未知歌手', album:t.album||'', duration:Number(t.duration)||0, hasCover:!!t.coverId, coverSrc:coverSrc||null});
  return true;
}
function fnPlayAllFromScope(scope){
  var items=null, label='';
  if(scope==='fav'){ items=fnFilterTracks(fnFavItems, fnFavQuery); label='收藏列表'; }
  else if(scope==='pl'){ items=fnFilterTracks(fnPlDetailTracks, fnPlDetailQuery); label='歌单《'+(fnPlDetailInfo.name||'')+'》'; }
  if(!items || !items.length){ showToast('列表中暂无歌曲'); return; }
  var first='', added=0, skipped=0;
  for(var i=0;i<items.length;i++){
    var t=items[i]||{};
    if(!fnTrackPlayPath(t)){ skipped++; continue; }
    if(fnQueuePushFromTrack(t)){ added++; if(!first) first=fnTrackPlayPath(t); }
  }
  if(!first){
    showToast(skipped?('无法播放：'+skipped+' 首歌曲不在本地曲库中'):'列表中暂无歌曲');
    return;
  }
  renderPlaylist();
  openPlayer(first);
  var msg=label+' 开始播放';
  if(added) msg+='，'+added+' 首已加入右侧播放列表';
  if(skipped) msg+='，'+skipped+' 首不在本地曲库，已跳过';
  showToast(msg);
}
function renderFnRightPane(){
  var box=document.getElementById('fnRightListBody');
  if(!box) return;
  var isFav=fnSelKind==='fav';
  var items=isFav?fnFilterTracks(fnFavItems, fnFavQuery):fnFilterTracks(fnPlDetailTracks, fnPlDetailQuery);
  var query=isFav?fnFavQuery:fnPlDetailQuery;
  var page=isFav?fnFavPage:fnPlDetailPage;
  var total=items.length;
  var pages=Math.max(1, Math.ceil(total/FN_PAGE_SIZE));
  if(page>pages-1) page=pages-1;
  if(page<0) page=0;
  var html='';
  if(!total){
    html='<div class="fn-empty">'+(query?('没有匹配“'+esc(query)+'”的'+(isFav?'收藏歌曲':'歌曲')):(isFav?'还没有收藏歌曲，可在歌曲卡片上点击 ♡ 收藏到飞牛音乐':'歌单里还没有歌曲，可在歌曲卡片或编辑页点击“+ 歌单”添加'))+'</div>';
  }else{
    html+='<div class="fn-song-list">';
    html+='<div class="fn-song-head"><span></span><span></span><span>歌曲</span><span>专辑</span><span>时长</span><span>大小</span><span>格式</span><span></span></div>';
    for(var i=page*FN_PAGE_SIZE;i<Math.min(total,(page+1)*FN_PAGE_SIZE);i++){
      html+=fnSongRowHtml(items[i],isFav?'data-fn-rmfav':'data-fn-rm',isFav?'移出收藏':'从歌单移出',i+1);
    }
    html+='</div>';
    html+=fnPagerHtml(isFav?'fnFav':'fnPl',page,total);
  }
  box.innerHTML=html;
  var prev=document.getElementById((isFav?'fnFav':'fnPl')+'PrevBtn');
  var next=document.getElementById((isFav?'fnFav':'fnPl')+'NextBtn');
  if(prev) prev.onclick=function(){ if(isFav){ if(fnFavPage>0){ fnFavPage--; renderFnRightPane(); } } else if(fnPlDetailPage>0){ fnPlDetailPage--; renderFnRightPane(); } };
  if(next) next.onclick=function(){ if(isFav){ if(fnFavPage<pages-1){ fnFavPage++; renderFnRightPane(); } } else if(fnPlDetailPage<pages-1){ fnPlDetailPage++; renderFnRightPane(); } };
  var meta=document.getElementById('fnRightMeta');
  if(meta){
    if(isFav) meta.textContent=(query&&total<fnFavItems.length)?('匹配 '+total+' 首收藏'):('共 '+total+' 首收藏');
    else meta.textContent=(query&&total<fnPlDetailTracks.length)?('匹配 '+total+' 首歌曲'):(String(fnPlDetailTracks.length)+' 首歌曲');
  }
}
function fnRenderRightHead(){
  var head=document.getElementById('fnSplitRightHead');
  var tools=document.getElementById('fnSplitRightTools');
  if(!head || !tools) return;
  var isFav=fnSelKind==='fav';
  var nm=isFav?'收藏':String(fnPlDetailInfo.name||'歌单');
  var cover=isFav?'<i class="iconfont ri-heart-fill"></i>':fnCoverHtml(fnPlDetailInfo.coverId);
  var meta=isFav?('共 '+String(fnFavItems.length)+' 首收藏'):(fnPlDetailInfo.trackCount!=null?(String(fnPlDetailInfo.trackCount)+' 首歌曲'):'');
  head.innerHTML='<div class="fn-detail-cover">'+cover+'</div><div class="fn-detail-main"><div class="fn-detail-title">'+esc(nm)+'</div><div class="fn-detail-meta" id="fnRightMeta">'+esc(meta)+'</div></div>';
  var th='';
  th+='<button type="button" id="fnRightPlayAllBtn" data-fn-playall="'+(isFav?'fav':'pl')+'" title="'+(isFav?'将收藏歌曲加入右侧播放列表并播放第一首':'将歌单歌曲加入右侧播放列表并播放第一首')+'"><i class="iconfont ri-play-fill"></i> 播放全部</button>';
  if(isFav){
    th+='<button type="button" id="fnRightExportBtn" class="iconbtn" title="导出收藏列表备份"><i class="iconfont ri-download-2-line"></i></button>';
    th+='<button type="button" id="fnRightImportBtn" class="iconbtn" title="从备份 JSON 导入收藏"><i class="iconfont ri-upload-2-line"></i></button>';
  }else{
    th+='<button type="button" id="fnRightExportBtn" class="iconbtn" title="导出该歌单"><i class="iconfont ri-download-2-line"></i></button>';
    th+='<button type="button" id="fnRightDelBtn" class="danger iconbtn" title="删除该歌单"><i class="iconfont ri-delete-bin-line"></i></button>';
  }
  tools.innerHTML=th;
  var exp=document.getElementById('fnRightExportBtn');
  if(exp) exp.onclick=function(){
    if(isFav) fnExportFavoritesBackup(exp);
    else fnExportPlaylistBackup(fnSelGuid, String(fnPlDetailInfo.name||''), exp);
  };
  var imp=document.getElementById('fnRightImportBtn');
  var ffile=document.getElementById('fnFavImportFile');
  if(imp && ffile) imp.onclick=function(){ ffile.value=''; ffile.click(); };
  var del=document.getElementById('fnRightDelBtn');
  if(del) del.onclick=function(){
    var guid=fnSelGuid, nm2=String(fnPlDetailInfo.name||'');
    if(!guid) return;
    appConfirm('确认删除飞牛歌单“'+nm2+'”？\n删除后歌单内歌曲不会从曲库删除，但无法恢复该歌单。',{title:'删除歌单',danger:true,okText:'删除'}).then(function(ok){
      if(!ok) return;
      del.disabled=true;
      fnApiJson('/api/fnmusic/playlists/delete',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({guid:guid})}).then(function(){
        showToast('歌单已删除');
        fnReloadFnMusicManager();
      }).catch(function(e){ del.disabled=false; showToast('删除歌单失败: '+(e.message||e)); });
    });
  };
}
function fnRenderSplitList(){
  var box=document.getElementById('fnSplitList');
  if(!box) return;
  var q=String(fnPlQuery||'').trim().toLowerCase();
  var favOn=(fnSelKind==='fav');
  var h='<button type="button" class="fn-split-item'+(favOn?' active':'')+'" data-fn-sel="fav" title="收藏列表"><i class="iconfont ri-heart-fill fn-split-icon"></i><span class="fn-split-name">收藏</span><span class="fn-split-count">'+esc(String(fnFavItems.length))+'</span></button>';
  var shown=0;
  for(var j=0;j<fnPlaylistsCache.length;j++){
    var pl2=fnPlaylistsCache[j]||{};
    if(q && String(pl2.name||'').toLowerCase().indexOf(q)<0) continue;
    var on=(fnSelKind==='pl'&&String(pl2.guid||'')===fnSelGuid);
    h+='<button type="button" class="fn-split-item'+(on?' active':'')+'" data-fn-sel="pl" data-fn-guid="'+esc(String(pl2.guid||''))+'" data-fn-name="'+esc(String(pl2.name||''))+'" title="'+esc(String(pl2.name||'未命名歌单'))+'"><i class="iconfont ri-music-2-fill fn-split-icon"></i><span class="fn-split-name">'+esc(pl2.name||'未命名歌单')+'</span><span class="fn-split-count">'+esc(String(pl2.trackCount||0))+'</span></button>';
    shown++;
  }
  if(!shown){
    h+='<div class="fn-split-empty">'+(fnStatus&&fnStatus.configured?(q?('没有匹配“'+esc(q)+'”的歌单'):'还没有歌单，可点击上方“新建歌单”图标'):'暂无歌单列表')+'</div>';
  }
  box.innerHTML=h;
}
function fnOpenNewPlaylistPrompt(){
  var h='<div class="formrow"><span class="muted">歌单名称</span><input type="text" id="fnNewPlNameInput" maxlength="100" placeholder="输入新歌单名称"></div><div class="modal-actions"><button class="primary" id="fnNewPlGoBtn"><i class="iconfont ri-play-list-add-line"></i> 创建</button></div>';
  openModal('新建歌单', h);
  var inp=document.getElementById('fnNewPlNameInput');
  if(inp) inp.focus();
  var go=document.getElementById('fnNewPlGoBtn');
  if(go) go.onclick=function(){
    var name=inp?String(inp.value||'').trim():'';
    if(!name){ showToast('请输入歌单名称'); return; }
    go.disabled=true;
    fnCreatePlaylist(name,'',function(){ fnReloadFnMusicManager(); });
  };
}
function fnLoadSelectedPlaylistTracks(guid){
  var box=document.getElementById('fnRightListBody');
  if(!box) return;
  if(!guid){ fnPlDetailTracks=[]; renderFnRightPane(); return; }
  box.innerHTML='<div class="fn-empty">加载歌单歌曲...</div>';
  fnApiJson('/api/fnmusic/playlists/tracks?guid='+encodeURIComponent(guid)).then(function(j){
    if(fnSelKind!=='pl' || fnSelGuid!==guid) return; /* 选择已切换，丢弃过期响应 */
    fnPlDetailInfo=j.playlist||fnPlDetailInfo;
    fnPlDetailTracks=(j&&j.tracks)||[];
    renderFnRightPane();
  }).catch(function(e){
    if(fnSelKind!=='pl' || fnSelGuid!==guid) return;
    var b=document.getElementById('fnRightListBody');
    if(b) b.innerHTML='<div class="fn-error">加载歌单歌曲失败: '+esc(e.message||e)+'</div><div class="modal-actions"><button type="button" id="fnRetryPlBtn">重试</button></div>';
    var rb=document.getElementById('fnRetryPlBtn'); if(rb) rb.onclick=function(){ fnLoadSelectedPlaylistTracks(guid); };
  });
}
function fnSelectFnItem(kind,guid){
  fnSelKind=(kind==='pl')?'pl':'fav';
  fnSelGuid=(fnSelKind==='pl')?String(guid||''):'';
  fnPlDetailGuid=fnSelGuid;
  if(fnSelKind==='pl'){
    fnPlDetailQuery=''; fnPlDetailPage=0;
    var found=null;
    for(var i=0;i<fnPlaylistsCache.length;i++){
      var pl=fnPlaylistsCache[i]||{};
      if(String(pl.guid||'')===fnSelGuid){ found=pl; break; }
    }
    if(found) fnPlDetailInfo=found;
  }else{
    fnPlDetailInfo={};
  }
  var items=document.querySelectorAll('#fnSplitList .fn-split-item');
  for(var x=0;x<items.length;x++){
    var it=items[x];
    var k=it.getAttribute('data-fn-sel')||'';
    var g=it.getAttribute('data-fn-guid')||'';
    var on=(fnSelKind==='pl')?(k==='pl'&&g===fnSelGuid):(k==='fav');
    it.classList.toggle('active', on);
  }
  var search=document.getElementById('fnRightSearch');
  if(search) search.value=fnSelKind==='fav'?fnFavQuery:fnPlDetailQuery;
  fnRenderRightHead();
  if(fnSelKind==='fav') renderFnRightPane();
  else fnLoadSelectedPlaylistTracks(fnSelGuid);
}
function fnReloadPlaylistDetail(){ fnLoadSelectedPlaylistTracks(fnPlDetailGuid); }
function bindFnSectionDelegation(){
  var body=document.getElementById('modalBody');
  if(!body || fnSectionDelegationDone) return;
  fnSectionDelegationDone=true;
  body.addEventListener('click', function(ev){
    var btn=ev.target && ev.target.closest ? ev.target.closest('button') : null;
    if(!btn) return;
    if(btn.hasAttribute('data-fn-sel')){
      fnSelectFnItem(btn.getAttribute('data-fn-sel')||'', btn.getAttribute('data-fn-guid')||'');
      return;
    }
    if(btn.hasAttribute('data-fn-play')){
      var p=btn.getAttribute('data-fn-play')||'';
      if(p) openPlayer(p);
      return;
    }
    if(btn.hasAttribute('data-fn-playall')){
      fnPlayAllFromScope(btn.getAttribute('data-fn-playall')||'');
      return;
    }
    if(btn.hasAttribute('data-fn-rmfav')){
      var tg=btn.getAttribute('data-fn-rmfav')||'';
      var title=btn.getAttribute('data-fn-title')||'';
      if(!tg) return;
      appConfirm('确认取消收藏“'+(title||'(无标题)')+'”？',{title:'移出收藏',okText:'移出'}).then(function(ok){
        if(!ok) return;
        btn.disabled=true;
        fnApiJson('/api/fnmusic/favorites/remove',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({trackGuid:tg})}).then(function(){
          showToast('已移出收藏');
          fnReloadFnMusicManager();
        }).catch(function(e){ btn.disabled=false; showToast('移出收藏失败: '+(e.message||e)); });
      });
      return;
    }
    if(btn.hasAttribute('data-fn-rm')){
      var tg2=btn.getAttribute('data-fn-rm')||'';
      var title2=btn.getAttribute('data-fn-title')||'';
      if(!tg2 || !fnPlDetailGuid) return;
      appConfirm('确认从歌单移除“'+(title2||'(无标题)')+'”？',{title:'移出歌曲',okText:'移出'}).then(function(ok){
        if(!ok) return;
        btn.disabled=true;
        fnApiJson('/api/fnmusic/playlists/tracks/remove',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({guid:fnPlDetailGuid,trackGUIDs:[tg2]})}).then(function(){
          showToast('已从歌单移出');
          fnReloadPlaylistDetail();
        }).catch(function(e){ btn.disabled=false; showToast('移出失败: '+(e.message||e)); });
      });
      return;
    }
  });
}
function fnPathKey(p){ p=String(p||''); if(!p) return ''; p=p.replace(/\/+/g,'/'); return p; }
function fnIsFavorite(p){ return !!fnFavPaths[fnPathKey(p)]; }
function fnSetFavoriteLocal(p,on,guid){
  var k=fnPathKey(p); if(!k) return;
  if(on) fnFavPaths[k]=guid||'1'; else delete fnFavPaths[k];
  refreshFnFavoriteUI();
}
function fnCoverUrl(coverId,size){
  if(!coverId) return '';
  return base+'/api/fnmusic/cover?coverId='+encodeURIComponent(coverId)+'&size='+encodeURIComponent(String(size||160));
}
function fnApiJson(path, opts){
  return api(path, opts||{}).then(function(r){
    return r.json().catch(function(){ return {}; }).then(function(j){
      if(!r.ok) throw new Error((j&&j.error)||('HTTP '+r.status));
      return j||{};
    });
  });
}
function refreshFnFavoriteUI(){
  var ready=!!fnStatus.configured;
  document.body.classList.toggle('fn-ready', ready);
  var btns=document.querySelectorAll('.fn-fav-btn');
  for(var i=0;i<btns.length;i++){
    var btn=btns[i]; var p=btn.getAttribute('data-path')||'';
    if(!p && currentEditData) p=currentEditData.path||'';
    if(!p) continue;
    var fav=fnIsFavorite(p);
    btn.classList.toggle('active', fav);
    if(btn.id==='fnEditFavBtn'){
      btn.innerHTML='<span class="fn-heart">'+(fav?'♥':'♡')+'</span> '+(fav?'已收藏到飞牛':'收藏到飞牛');
      btn.title=fav?'取消飞牛收藏':'收藏到飞牛音乐';
    }else if(btn.classList.contains('card-fav-btn')){
      btn.innerHTML='<i class="iconfont '+(fav?'ri-heart-fill':'ri-heart-line')+'"></i>';
      btn.title=fav?'取消飞牛收藏':'收藏到飞牛音乐';
    }else{
      btn.innerHTML='<span class="fn-heart">'+(fav?'♥':'♡')+'</span>';
      btn.title=fav?'取消飞牛收藏':'收藏到飞牛音乐';
    }
  }
  var playerBtn=document.getElementById('playerFnFavBtn');
  if(playerBtn && playerData){
    var pfav=fnIsFavorite(playerData.path);
    playerBtn.classList.toggle('active', pfav);
    playerBtn.innerHTML=pfav?'♥ 已收藏':'♡ 收藏';
  }
  var badge=document.getElementById('fnPlayerFavBadge');
  if(badge && playerData){
    var fav2=fnIsFavorite(playerData.path);
    badge.textContent=fav2?'飞牛已收藏':'飞牛未收藏';
  }
}
function loadFnMusicState(force){
  return fnApiJson('/api/fnmusic/status').then(function(st){
    fnStatus=st||{configured:false};
    if(!fnStatus.configured){
      fnFavPaths={};
      fnFavItems=[];
      refreshFnFavoriteUI();
      return null;
    }
    return fnApiJson('/api/fnmusic/favorites'+(force?'?refresh=1':'')).then(function(j){
      fnFavPaths={};
      fnFavItems=(j&&j.items)||[];
      var bp=j.byPath||{};
      for(var k in bp){ if(Object.prototype.hasOwnProperty.call(bp,k)) fnFavPaths[fnPathKey(k)]=bp[k]; }
      fnStatus.logged_in=!!j.logged_in;
      fnStatus.error='';
      refreshFnFavoriteUI();
      return j;
    }).catch(function(e){
      fnStatus.error=e.message||String(e);
      fnFavItems=[];
      refreshFnFavoriteUI();
      return {error:fnStatus.error};
    });
  }).catch(function(e){
    fnStatus={configured:false,logged_in:false,error:e.message||String(e)};
    fnFavPaths={};
    fnFavItems=[];
    refreshFnFavoriteUI();
    return null;
  });
}
function toggleFnFavorite(p){
  if(!p) return;
  if(!fnStatus.configured){ openFnConfigModal(); return; }
  if(fnFavBusy[p]) return;
  var on=!fnIsFavorite(p);
  var oldVal=fnFavPaths[fnPathKey(p)];
  fnFavBusy[p]=true;
  fnSetFavoriteLocal(p,on,on?'1':oldVal);
  fnApiJson(on?'/api/fnmusic/favorites/add':'/api/fnmusic/favorites/remove',{
    method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({path:p})
  }).then(function(j){
    fnSetFavoriteLocal(p,on,j.trackGuid||'1');
    showToast(on?'已收藏到飞牛音乐':'已取消飞牛收藏');
  }).catch(function(e){
    fnSetFavoriteLocal(p,!on);
    showToast((on?'收藏失败: ':'取消收藏失败: ')+(e.message||e));
  }).then(function(){ delete fnFavBusy[p]; });
}
function fnAddPathToPlaylist(guid,p,onDone){
  return fnApiJson('/api/fnmusic/playlists/tracks/add',{
    method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({guid:guid,paths:[p]})
  }).then(function(j){
    var msg='已添加到飞牛歌单';
    if(j && j.unmatched && j.unmatched.length) msg='已添加，但有 '+j.unmatched.length+' 首未匹配';
    showToast(msg);
    if(onDone) onDone(j);
    return true;
  }).catch(function(e){
    showToast('添加到歌单失败: '+(e.message||e));
    return false;
  });
}
function fnCreatePlaylist(name,addPath,onDone){
  name=String(name||'').trim();
  if(!name){ showToast('请输入歌单名称'); return; }
  fnApiJson('/api/fnmusic/playlists/create',{
    method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:name})
  }).then(function(){
    showToast('歌单已创建');
    return fnApiJson('/api/fnmusic/playlists?refresh=1').then(function(j){
      var pls=(j&&j.playlists)||[];
      fnPlaylistsCache=pls;
      if(addPath){
        var found=null;
        for(var i=pls.length-1;i>=0;i--){ if(pls[i] && pls[i].name===name){ found=pls[i]; break; } }
        if(found){
          return fnAddPathToPlaylist(found.guid,addPath,function(){}).then(function(ok){
            if(onDone) onDone(pls,ok);
            return ok;
          });
        }
      }
      if(onDone) onDone(pls);
      return null;
    });
  }).catch(function(e){
    showToast('新建歌单失败: '+(e.message||e));
  });
}
function fnCoverHtml(coverId,iconClass){
  if(coverId) return '<img src="'+esc(fnCoverUrl(coverId,160))+'" alt="">';
  return '<i class="iconfont '+(iconClass||'ri-music-2-fill')+'"></i>';
}
function fnDateStamp(){
  var d=new Date();
  function p(n){ return (n<10?'0':'')+n; }
  return ''+d.getFullYear()+p(d.getMonth()+1)+p(d.getDate())+'-'+p(d.getHours())+p(d.getMinutes());
}
function fnDownloadJson(filename, data){
  var blob=new Blob([JSON.stringify(data,null,2)],{type:'application/json'});
  var url=URL.createObjectURL(blob);
  var a=document.createElement('a');
  a.href=url; a.download=filename;
  document.body.appendChild(a);
  try{ a.click(); }catch(e){}
  setTimeout(function(){ try{ document.body.removeChild(a); URL.revokeObjectURL(url); }catch(e){} }, 1500);
}
function fnReadTextFile(file, cb, errCb){
  if(!file){ if(errCb) errCb(new Error('未选择文件')); return; }
  var reader=new FileReader();
  reader.onload=function(){ cb(String(reader.result||'')); };
  reader.onerror=function(){ if(errCb) errCb(new Error('读取文件失败')); };
  reader.readAsText(file);
}
// fnStartImportProgress shows the shared import progress bar and polls
// /api/fnmusic/import/progress while the import request is in flight (same
// pattern as the undo progress bar). Returns a stop function to call when
// the import request resolves or fails.
function fnStartImportProgress(kind, label){
  var prog=document.getElementById('fnImportProgress');
  if(prog) prog.classList.remove('hidden');
  var f0=document.getElementById('fnImportProgFill'); if(f0) f0.style.width='0%';
  var p0=document.getElementById('fnImportProgPct'); if(p0) p0.textContent='0%';
  var i0=document.getElementById('fnImportProgInfo'); if(i0) i0.textContent=label;
  var stopped=false; var timer=null; var seen=false;
  function stop(){ stopped=true; if(timer){ clearTimeout(timer); timer=null; } }
  function hide(){ var p=document.getElementById('fnImportProgress'); if(p) p.classList.add('hidden'); }
  function updateBar(st){
    var f=document.getElementById('fnImportProgFill'); var pe=document.getElementById('fnImportProgPct'); var inf=document.getElementById('fnImportProgInfo');
    if(!f||!pe||!inf) return;
    var pct=st.total>0?Math.max(0,Math.min(100,Math.round(st.processed*100/st.total))):0;
    f.style.width=pct+'%'; pe.textContent=pct+'%';
    var txt='已处理 '+st.processed+' / '+st.total;
    if(st.errors) txt+='，失败 '+st.errors;
    if(st.current) txt+=' · '+st.current;
    inf.textContent=txt;
  }
  function poll(){
    if(stopped) return;
    api('/api/fnmusic/import/progress?kind='+encodeURIComponent(kind)).then(function(r){return r.json();}).then(function(st){
      if(stopped) return;
      if(st.running){ seen=true; updateBar(st); }
      else if(st.done&&seen){ updateBar(st); stop(); hide(); return; }
      timer=setTimeout(poll,250);
    }).catch(function(){ if(!stopped) timer=setTimeout(poll,600); });
  }
  poll();
  return function(){ stop(); hide(); };
}
function fnImportPlaylistsText(text){
  var box=document.getElementById('fnPlBackupMsg');
  if(box){ box.style.display='block'; box.textContent='正在导入歌单备份...'; }
  var stopProgress=fnStartImportProgress('playlists','正在导入歌单备份...');
  fnApiJson('/api/fnmusic/playlists/import',{method:'POST',headers:{'Content-Type':'application/json'},body:text}).then(function(j){
    stopProgress();
    var msg='导入完成：新建 '+(j.playlists_created||0)+' 个歌单，添加 '+(j.tracks_added||0)+' 首歌曲';
    var un=j.tracks_unmatched||[];
    var errs=j.errors||[];
    if(un.length) msg+='，未匹配 '+un.length+' 首';
    if(errs.length) msg+='，失败 '+errs.length+' 项';
    var detail='';
    if(un.length) detail+='\n未匹配歌曲:\n'+un.slice(0,8).join('\n')+(un.length>8?('\n...还有 '+(un.length-8)+' 首'):'');
    if(errs.length) detail+='\n错误:\n'+errs.slice(0,8).join('\n')+(errs.length>8?('\n...还有 '+(errs.length-8)+' 项'):'');
    if(box){ box.textContent=msg; }
    showToast(msg);
    if(detail) appAlert(msg+'\n'+detail);
    fnReloadFnMusicManager();
  }).catch(function(e){
    stopProgress();
    var msg=e.message||String(e);
    if(box){ box.style.display='block'; box.textContent='导入歌单失败: '+msg; }
    showToast('导入歌单失败: '+msg);
  });
}
function fnExportPlaylistBackup(guid, name, btn){
  if(!guid) return;
  if(btn) btn.disabled=true;
  fnApiJson('/api/fnmusic/playlists/export?guid='+encodeURIComponent(guid)).then(function(j){
    var safe=String(name||'playlist').replace(/[\\/:*?"<>|]/g,'_').replace(/\s+/g,'_').trim()||'playlist';
    fnDownloadJson('fnmusic-playlist-'+safe+'-'+fnDateStamp()+'.json', j);
    showToast('歌单《'+(name||'')+'》已导出');
  }).catch(function(e){
    showToast('导出歌单失败: '+(e.message||e));
  }).then(function(){ if(btn) btn.disabled=false; });
}
function fnExportAllPlaylists(btn){
  if(btn) btn.disabled=true;
  fnApiJson('/api/fnmusic/playlists/export').then(function(j){
    fnDownloadJson('fnmusic-playlists-backup-'+fnDateStamp()+'.json', j);
    showToast('全部歌单已导出');
  }).catch(function(e){
    showToast('导出歌单失败: '+(e.message||e));
  }).then(function(){ if(btn) btn.disabled=false; });
}
function fnImportFavoritesText(text){
  var st=document.getElementById('fnFavBackupMsg');
  if(st) st.textContent='正在导入收藏备份...';
  var stopProgress=fnStartImportProgress('favorites','正在导入收藏备份...');
  fnApiJson('/api/fnmusic/favorites/import',{method:'POST',headers:{'Content-Type':'application/json'},body:text}).then(function(j){
    stopProgress();
    var msg='收藏导入完成：新增 '+(j.added||0)+' 首';
    if(j.skipped_already) msg+='，已存在跳过 '+j.skipped_already+' 首';
    var un=j.unmatched||[]; var errs=j.errors||[];
    if(un.length) msg+='，未匹配 '+un.length+' 首';
    if(errs.length) msg+='，失败 '+errs.length+' 项';
    var detail='';
    if(un.length) detail+='\n未匹配歌曲:\n'+un.slice(0,8).join('\n')+(un.length>8?('\n...还有 '+(un.length-8)+' 首'):'');
    if(errs.length) detail+='\n错误:\n'+errs.slice(0,8).join('\n')+(errs.length>8?('\n...还有 '+(errs.length-8)+' 项'):'');
    if(st) st.textContent=msg;
    showToast(msg);
    if(detail) appAlert(msg+'\n'+detail);
    fnReloadFnMusicManager();
  }).catch(function(e){
    stopProgress();
    var msg=e.message||String(e);
    if(st) st.textContent='导入失败: '+msg;
    showToast('导入收藏失败: '+msg);
  });
}
function fnExportFavoritesBackup(btn){
  if(btn) btn.disabled=true;
  fnApiJson('/api/fnmusic/favorites/export').then(function(j){
    fnDownloadJson('fnmusic-favorites-backup-'+fnDateStamp()+'.json', j);
    showToast('收藏列表已导出');
  }).catch(function(e){
    showToast('导出收藏列表失败: '+(e.message||e));
  }).then(function(){ if(btn) btn.disabled=false; });
}
function fnReloadFnMusicManager(){
  openModal('飞牛音乐', loadingHtml('加载飞牛音乐...'), 'modal-full');
  Promise.all([fnApiJson('/api/fnmusic/playlists?refresh=1'), loadFnMusicState(true)]).then(function(arr){
    fnPlaylistsCache=(arr[0]&&arr[0].playlists)||[];
    renderFnMusicManager();
  }).catch(function(e){
    openModal('飞牛音乐','<div class="fn-manager-body"><div class="fn-error">加载飞牛音乐失败: '+esc(e.message||e)+'</div><div class="modal-actions"><button id="fnRetryFnBtn">重试</button><button id="fnCfgBtn2">配置账号</button></div></div>', 'modal-full');
    bindFnCommonModalButtons();
    var rb=document.getElementById('fnRetryFnBtn'); if(rb) rb.onclick=function(){ fnReloadFnMusicManager(); };
  });
}
function renderFnMusicManager(){
  var st=fnStatus||{};
  /* 保持当前选择；若选中的歌单已不存在则回退到收藏 */
  var selKind='fav', selGuid='', found=null;
  if(fnSelKind==='pl' && fnSelGuid){
    for(var i=0;i<fnPlaylistsCache.length;i++){
      var pl=fnPlaylistsCache[i]||{};
      if(String(pl.guid||'')===String(fnSelGuid)){ found=pl; break; }
    }
    if(found){ selKind='pl'; selGuid=String(found.guid||''); fnPlDetailInfo=found; }
  }
  fnSelKind=selKind; fnSelGuid=selGuid; fnPlDetailGuid=(selKind==='pl')?selGuid:'';
  var h='<div class="fn-manager fn-split-manager">';
  var fnHeadText=st.configured?('飞牛音乐 · '+esc(st.server_name||st.url||'')+' · '+esc(st.username||'')):'飞牛音乐 · 尚未配置账号';
  h+='<div class="fn-manager-head"><div class="fn-status-text"><span class="fn-status-dot'+(st.configured?'':' off')+'"></span>'+fnHeadText+'</div><div class="fn-head-actions"><button id="fnRefreshFnBtn" title="刷新歌单与收藏列表"><i class="iconfont ri-refresh-line"></i> 刷新</button><button id="fnCfgBtn">配置账号</button></div></div>';
  h+='<input type="file" id="fnPlImportFile" accept=".json,application/json" style="display:none">';
  h+='<input type="file" id="fnFavImportFile" accept=".json,application/json" style="display:none">';
  h+='<div class="fn-manager-body fn-split-body">';
  /* 左侧：收藏置顶 + 歌单列表，用不同图标区分类型 */
  h+='<div class="fn-split-left">';
  h+='<div class="fn-left-actions"><button type="button" id="fnLeftNewPlBtn" class="iconbtn" title="新建歌单"><i class="iconfont ri-play-list-add-line"></i></button><button type="button" id="fnLeftExportAllBtn" class="iconbtn" title="导出全部歌单备份"><i class="iconfont ri-download-2-line"></i></button><button type="button" id="fnLeftImportPlBtn" class="iconbtn" title="从备份 JSON 导入歌单"><i class="iconfont ri-upload-2-line"></i></button></div>';
  h+='<div class="fn-left-search"><input id="fnPlSearch" placeholder="搜索歌单名称"></div>';
  h+='<div class="fn-error" id="fnPlBackupMsg" style="display:none"></div>';
  h+='<div class="fn-error" id="fnFavBackupMsg" style="display:none"></div>';
  h+='<div id="fnImportProgress" class="bt-progress-wrap hidden"><div style="display:flex;align-items:center;gap:8px"><div class="bt-progressbar" style="flex:1"><span id="fnImportProgFill" class="bt-progressfill"></span></div><span id="fnImportProgPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">0%</span></div><div id="fnImportProgInfo" class="muted" style="font-size:12px;margin-top:6px">准备中...</div></div>';
  if(st.error) h+='<div class="fn-error">'+esc(st.error)+'</div>';
  if(!st.configured) h+='<div class="fn-split-empty">尚未配置飞牛音乐账号：请点击右上角“配置账号”完成登录。</div>';
  h+='<div class="fn-split-list" id="fnSplitList"></div>';
  h+='</div>';
  /* 右侧：当前选中收藏/歌单的歌曲列表 */
  h+='<div class="fn-split-right">';
  h+='<div class="fn-split-right-headrow"><div class="fn-split-right-head" id="fnSplitRightHead"></div><div class="fn-split-right-tools" id="fnSplitRightTools"></div></div>';
  h+='<div class="fn-split-search"><div class="fn-pl-form"><input id="fnRightSearch" placeholder="搜索歌名 / 歌手 / 专辑"></div></div>';
  h+='<div class="fn-split-right-body" id="fnRightListBody"></div>';
  h+='</div>';
  h+='</div>';
  openModal('飞牛音乐', h, 'modal-full');
  fnRenderSplitList();
  var rb=document.getElementById('fnRefreshFnBtn'); if(rb) rb.onclick=function(){ fnReloadFnMusicManager(); };
  bindFnCommonModalButtons();
  var impf=document.getElementById('fnPlImportFile');
  if(impf){
    impf.onchange=function(){
      var f=impf.files&&impf.files[0];
      if(!f) return;
      fnReadTextFile(f, function(text){ fnImportPlaylistsText(text); }, function(err){ showToast('读取备份文件失败: '+(err.message||err)); });
    };
  }
  var plsearch=document.getElementById('fnPlSearch');
  if(plsearch){
    plsearch.oninput=function(){ fnPlQuery=plsearch.value; fnRenderSplitList(); };
  }
  var lnp=document.getElementById('fnLeftNewPlBtn');
  if(lnp) lnp.onclick=function(){ fnOpenNewPlaylistPrompt(); };
  var lea=document.getElementById('fnLeftExportAllBtn');
  if(lea) lea.onclick=function(){ fnExportAllPlaylists(lea); };
  var lip=document.getElementById('fnLeftImportPlBtn');
  var plif=document.getElementById('fnPlImportFile');
  if(lip && plif) lip.onclick=function(){ plif.value=''; plif.click(); };
  var ffile=document.getElementById('fnFavImportFile');
  if(ffile) ffile.onchange=function(){
    var f=ffile.files&&ffile.files[0];
    if(!f) return;
    fnReadTextFile(f, function(text){ fnImportFavoritesText(text); }, function(err){
      var box=document.getElementById('fnFavBackupMsg'); if(box){ box.style.display='block'; box.textContent='读取备份文件失败: '+(err.message||err); }
      showToast('读取备份文件失败: '+(err.message||err));
    });
  };
  var search=document.getElementById('fnRightSearch');
  if(search){
    search.value=fnSelKind==='fav'?fnFavQuery:fnPlDetailQuery;
    search.oninput=function(){
      if(fnSelKind==='fav'){ fnFavQuery=search.value; fnFavPage=0; renderFnRightPane(); }
      else{ fnPlDetailQuery=search.value; fnPlDetailPage=0; renderFnRightPane(); }
    };
  }
  bindFnSectionDelegation();
  fnRenderRightHead();
  if(fnSelKind==='fav') renderFnRightPane();
  else fnLoadSelectedPlaylistTracks(fnSelGuid);
}
function bindFnCommonModalButtons(){
  var cfg1=document.getElementById('fnCfgBtn'); if(cfg1) cfg1.onclick=function(){ openFnConfigModal(); };
  var cfg2=document.getElementById('fnCfgBtn2'); if(cfg2) cfg2.onclick=function(){ openFnConfigModal(); };
}
function openFnConfigModal(){
  openModal('飞牛音乐配置', loadingHtml('加载配置...'));
  fnApiJson('/api/fnmusic/config').then(function(cfg){
    var h='<div class="fn-config-form">';
    h+='<div class="fn-config-note"><strong>请配置飞牛音乐账户信息</strong></div>';
    h+='<div class="fn-config-note">使用飞牛音乐<strong>独立账号</strong>登录；登录过期后会自动使用保存的账号密码重新登录。</div>';
    h+='<div class="fn-config-note">服务器：<strong>'+esc(cfg.url||'当前服务器')+'</strong>（自动使用当前服务器，无需填写）</div>';
    h+='<label>账号<input id="fnCfgUser" value="'+esc(cfg.username||'')+'" placeholder="飞牛音乐独立账号"></label>';
    h+='<label>密码<input id="fnCfgPass" type="password" value="" placeholder="'+esc(cfg.has_password?'已保存，留空保持不变':'请输入密码')+'"></label>';
    if(cfg.error) h+='<div class="fn-error">最近错误: '+esc(cfg.error)+'</div>';
    h+='<div class="modal-actions"><button class="primary" id="fnCfgSaveBtn"><i class="iconfont ri-save-line"></i> 登录</button><span id="fnCfgHint" class="scrape-hint"></span></div></div>';
    openModal('飞牛音乐配置', h);
    var saveBtn=document.getElementById('fnCfgSaveBtn');
    if(saveBtn) saveBtn.onclick=function(){
      var userEl=document.getElementById('fnCfgUser');
      var passEl=document.getElementById('fnCfgPass');
      var hint=document.getElementById('fnCfgHint');
      var user=userEl?String(userEl.value||'').trim():'';
      var pass=passEl?String(passEl.value||''):'';
      if(!user){ showToast('请输入账号'); return; }
      saveBtn.disabled=true;
      if(hint) hint.textContent='正在登录...';
      fnApiJson('/api/fnmusic/config',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:user,password:pass})}).then(function(j){
        if(!j.ok){
          saveBtn.disabled=false;
          var msg=(j&&j.error)||'登录失败';
          if(hint) hint.textContent=msg;
          showToast('飞牛音乐登录失败: '+msg);
          return;
        }
        showToast('飞牛音乐登录成功');
        loadFnMusicState(true).then(function(){ fnReloadFnMusicManager(); });
      }).catch(function(e){
        saveBtn.disabled=false;
        var msg=e.message||String(e);
        if(hint) hint.textContent=msg;
        showToast('保存配置失败: '+msg);
      });
    };
  }).catch(function(e){
    openModal('飞牛音乐配置','<div class="fn-error">加载配置失败: '+esc(e.message||e)+'</div>');
  });
}
function openFnMusicView(){
  openModal('飞牛音乐', loadingHtml('加载飞牛音乐...'), 'modal-full');
  loadFnMusicState(false).then(function(){
    // 未配置账号时打开独立的飞牛音乐配置页面（带提示），配置完成后再查看歌单与收藏
    if(!fnStatus.configured){ openFnConfigModal(); return; }
    fnReloadFnMusicManager();
  });
}
function openSettings(){
  openModal('设置', loadingHtml('加载设置...'), 'modal-fixed');
  Promise.all([fnApiJson('/api/settings'), fnApiJson('/api/fnmusic/config')]).then(function(arr){
    renderSettingsModal(arr[0]||{}, arr[1]||{});
  }).catch(function(e){
    openModal('设置','<div style="padding:14px 16px"><div class="fn-error">加载设置失败: '+esc(e.message||e)+'</div><div class="modal-actions"><button id="setRetryBtn">重试</button></div></div>', 'modal-fixed');
    var rb=document.getElementById('setRetryBtn'); if(rb) rb.onclick=function(){ openSettings(); };
  });
}
function renderSettingsModal(s, fn){
  s=s||{}; fn=fn||{};
  var providers=s.providers||[];
  var avail=s.available_providers||[];
  var w=s.score_weights||{};
  var pset={};
  for(var pi=0;pi<providers.length;pi++) pset[providers[pi]]=true;
  var h='';
  var libRoots=s.library_roots||[];
  h+='<div class="settings-nav" id="setNav"><button type="button" data-tab="lib" class="active"><i class="iconfont ri-folder-settings-line"></i>音乐库</button><button type="button" data-tab="fn"><i class="iconfont ri-music-2-fill"></i>飞牛音乐</button><button type="button" data-tab="scrape"><i class="iconfont ri-magic-line"></i>刮削</button><button type="button" data-tab="audio"><i class="iconfont ri-volume-up-line"></i>音频</button><button type="button" data-tab="log"><i class="iconfont ri-file-text-line"></i>日志与历史</button></div>';
  h+='<div class="settings-content" id="setContent">';
  h+='<div class="settings-section" data-tab="lib"><div class="settings-title">音乐库目录</div>';
  h+='<div class="set-lib-row"><input id="setLibPath" value="'+esc(libRoots.length?libRoots[0]:'')+'" placeholder="例如 /vol1/1000/音乐"><button id="setLibBrowseBtn" title="弹出飞牛文件选择框，选择音乐库文件夹"><i class="iconfont ri-folder-settings-line"></i> 选择</button><button id="setLibPermBtn" title="检测音乐库目录是否可读写"><i class="iconfont ri-shield-check-line"></i> 授权检测</button><span id="setLibStatus" class="scrape-hint"></span></div>';
  h+='</div>';
  h+='<div class="settings-section" data-tab="fn"><div class="settings-title">飞牛账号配置</div>';
  h+='<div class="settings-grid"><label>账号<input id="setFnUser" value="'+esc(fn.username||'')+'" placeholder="飞牛音乐独立账号"></label><label>密码<input id="setFnPass" type="password" value="" placeholder="'+esc(fn.has_password?'已保存，留空保持不变':'请输入密码')+'"></label></div>';
  h+='<div class="modal-actions" style="margin-top:8px"><button class="primary" id="setFnSaveBtn">登录</button><span id="setFnStatus" class="scrape-hint">'+(fn.logged_in?'状态：已登录':'状态：未登录 / 未配置')+(fn.error?(' · '+esc(fn.error)):'')+'</span></div></div>';
  h+='<div class="settings-section" data-tab="scrape"><div class="settings-title">使用的刮削数据库</div><div class="settings-check-list">';
  for(var ai=0;ai<avail.length;ai++){
    var p=avail[ai]||{};
    h+='<label class="settings-check"><input type="checkbox" class="set-provider" value="'+esc(p.id||'')+'"'+(pset[p.id]?' checked':'')+'> '+esc(p.label||p.id||'')+'</label>';
  }
  h+='</div></div>';
  h+='<div class="settings-section" data-tab="scrape"><div class="settings-title">歌词 / 元数据打分权重</div>';
  h+='<div class="settings-weights">';
  h+='<label>标题权重<input type="number" id="setWTitle" min="0" step="1" value="'+esc(String(w.title!=null?w.title:40))+'"></label>';
  h+='<label>歌手权重<input type="number" id="setWArtist" min="0" step="1" value="'+esc(String(w.artist!=null?w.artist:30))+'"></label>';
  h+='<label>封面权重<input type="number" id="setWCover" min="0" step="1" value="'+esc(String(w.cover!=null?w.cover:16))+'"></label>';
  h+='<label>歌词权重<input type="number" id="setWLyrics" min="0" step="1" value="'+esc(String(w.lyrics!=null?w.lyrics:14))+'"></label>';
  h+='</div><div class="settings-hint" id="setWeightSum"></div>';
  h+='<div class="modal-actions" style="margin-top:10px"><span id="setScrapeStatus" class="scrape-hint">修改后自动保存</span></div></div>';
  var pbit=(s.preview_bitrate>0?s.preview_bitrate:96);
  var popts=(s.preview_bitrate_options&&s.preview_bitrate_options.length?s.preview_bitrate_options:[64,96,128,192]);
  var tfmts=s.transcode_formats||[];
  var topts=(s.transcode_format_options&&s.transcode_format_options.length?s.transcode_format_options:['mp3','flac','ogg','m4a','wav','dsf','dff','ape','wma','aiff']);
  var tfset={};
  for(var tfi=0;tfi<tfmts.length;tfi++){ tfset[tfmts[tfi]]=true; }
  h+='<div class="settings-section" data-tab="audio"><div class="settings-title">转码播放格式</div><div class="settings-check-list">';
  for(var tfj=0;tfj<topts.length;tfj++){
    var fm=topts[tfj];
    h+='<label class="settings-check"><input type="checkbox" class="set-transcode-fmt" value="'+esc(fm)+'"'+(tfset[fm]?' checked':'')+'> '+esc(String(fm).toUpperCase())+'</label>';
  }
  h+='</div></div>';
  h+='<div class="settings-section" data-tab="audio"><div class="settings-title">播放码率</div><div class="settings-check-list" id="setBitrateList">';
  for(var oi=0;oi<popts.length;oi++){
    var kb=popts[oi];
    h+='<label class="settings-check"><input type="radio" name="setBitrate" class="set-bitrate" value="'+kb+'"'+(kb==pbit?' checked':'')+'> '+kb+' kbps</label>';
  }
  h+='</div><div class="modal-actions" style="margin-top:10px"><span id="setAudioStatus" class="scrape-hint">修改后自动保存</span></div></div>';
  var dprio=(s.duplicate_priority||'quality');
  var dpopts=(s.duplicate_priority_options&&s.duplicate_priority_options.length?s.duplicate_priority_options:['quality','size','metadata']);
  var dplabels=s.duplicate_priority_labels||{'quality':'音质优先','size':'大小优先','metadata':'元数据优先'};
  var dpdesc={'quality':'按音质档（无损>有损）→ 采样率/位深 → 码率（相差<10%视为相近）→ 元数据完整度 → 较小文件预选保留项',
    'size':'按文件从小到大预选保留项（元数据相同时取标签更全的）',
    'metadata':'按元数据完整度预选保留项，相同时再比音质与大小'};
  h+='<div class="settings-section" data-tab="audio"><div class="settings-title">重复保留策略</div><div class="settings-check-list">';
  for(var dpi=0;dpi<dpopts.length;dpi++){
    var dv=dpopts[dpi];
    h+='<label class="settings-check"><input type="radio" name="setDupPriority" class="set-dup-priority" value="'+esc(dv)+'"'+(dv==dprio?' checked':'')+'> '+esc(dplabels[dv]||dv)+'</label>';
  }
  h+='</div><div class="settings-hint" id="setDupPriorityDesc">'+esc(dpdesc[dprio]||'')+'。用于「重复检测」的建议保留推荐，仍可手动调整勾选。</div></div>';
  var retDays=(s.history_retention_days!=null?s.history_retention_days:30);
  var ropts=(s.history_retention_options&&s.history_retention_options.length?s.history_retention_options:[0,7,15,30,90]);
  var rlabels={'0':'不自动清理','7':'7 天','15':'15 天','30':'30 天','90':'90 天'};
  h+='<div class="settings-section" data-tab="log"><div class="settings-title">日志与历史</div><div class="modal-actions" style="margin-top:0"><button id="setLogsBtn"><i class="iconfont ri-file-text-line"></i> 查看日志</button><button id="setHistoryBtn"><i class="iconfont ri-history-line"></i> 操作历史</button></div>';
  h+='<div class="settings-title" style="margin-top:12px">自动清理</div><div class="settings-hint" style="margin-bottom:6px">按「移入回收站 / 记录操作」的时间，自动清理过期的操作记录与回收站文件；选「不自动清理」则永不自动清理。清空操作历史只删除记录，回收站文件不受影响。保存后清理会延后执行，避免误选导致立即清理。</div><div class="settings-check-list">';
  for(var ri=0;ri<ropts.length;ri++){
    var rd=ropts[ri];
    var rl=rlabels[String(rd)]||String(rd)+' 天';
    h+='<label class="settings-check"><input type="radio" name="setHistoryRetention" class="set-hist-retention" value="'+rd+'"'+(rd==retDays?' checked':'')+'> '+esc(rl)+'</label>';
  }
  h+='</div><div class="modal-actions" style="margin-top:10px"><span id="setHistRetentionStatus" class="scrape-hint">修改后自动保存</span></div></div>';
  h+='</div>';
  openModal('设置', h, 'modal-fixed');

  var setContent=document.getElementById('setContent');
  var setTabBtns=document.querySelectorAll('#setNav button');
  var setSections=setContent?Array.prototype.slice.call(setContent.querySelectorAll('[data-tab]')):[];
  function setActiveNavTab(tab){
    for(var i=0;i<setTabBtns.length;i++){ setTabBtns[i].classList.toggle('active', setTabBtns[i].getAttribute('data-tab')===tab); }
  }
  var setScrollTarget=-1;
  var setLockTimer=null;
  function scrollToSectionTab(tab){
    if(!setContent) return;
    var sec=null;
    for(var i=0;i<setSections.length;i++){ if(setSections[i].getAttribute('data-tab')===tab){ sec=setSections[i]; break; } }
    if(!sec) return;
    var top=sec.getBoundingClientRect().top - setContent.getBoundingClientRect().top + setContent.scrollTop - 6;
    var target=Math.max(0,top);
    setScrollTarget=target;
    clearTimeout(setLockTimer);
    setLockTimer=setTimeout(function(){ setScrollTarget=-1; setLockTimer=null; },1000);
    try{ setContent.scrollTo({top:target, behavior:'smooth'}); }catch(e){ setContent.scrollTop=target; setScrollTarget=-1; clearTimeout(setLockTimer); setLockTimer=null; }
    setActiveNavTab(tab);
  }
  for(var sti=0;sti<setTabBtns.length;sti++){ (function(btn){
    btn.onclick=function(){ scrollToSectionTab(btn.getAttribute('data-tab')||''); };
  })(setTabBtns[sti]); }
  /* 滚动跟随：高亮当前可视区域对应的菜单项 */
  var setSpyPending=false;
  if(setContent){
    setContent.addEventListener('scroll', function(){
      if(setScrollTarget>=0){
        if(Math.abs(setContent.scrollTop-setScrollTarget)<=2){ setScrollTarget=-1; }
        else return; /* 平滑滚动进行中：保持点击选中的高亮，避免与旧位置来回闪烁 */
      }
      if(setSpyPending) return;
      setSpyPending=true;
      requestAnimationFrame(function(){
        setSpyPending=false;
        var edge=setContent.getBoundingClientRect().top+70;
        var best='';
        for(var i=0;i<setSections.length;i++){
          var r=setSections[i].getBoundingClientRect();
          if(r.top<=edge) best=setSections[i].getAttribute('data-tab');
        }
        if(setContent.scrollTop>=setContent.scrollHeight-setContent.clientHeight-2 && setSections.length) best=setSections[setSections.length-1].getAttribute('data-tab');
        if(best) setActiveNavTab(best);
      });
    });
  }
  var setLogs=document.getElementById('setLogsBtn');
  if(setLogs) setLogs.onclick=function(){ openLogs(); };
  var setHist=document.getElementById('setHistoryBtn');
  if(setHist) setHist.onclick=function(){ openHistory(); };

  function readWeight(id){
    var el=document.getElementById(id);
    var v=el?parseFloat(el.value):NaN;
    if(!isFinite(v) || v<0) return NaN;
    return v;
  }
  function updateWeightSum(){
    var vals=[readWeight('setWTitle'),readWeight('setWArtist'),readWeight('setWCover'),readWeight('setWLyrics')];
    var sum=0, ok=true;
    for(var i=0;i<vals.length;i++){ if(isNaN(vals[i])){ ok=false; } else { sum+=vals[i]; } }
    var el=document.getElementById('setWeightSum');
    if(el) el.textContent=ok?('权重总和：'+String(Math.round(sum*1000)/1000)):'权重必须为非负数字';
  }
  var wids=['setWTitle','setWArtist','setWCover','setWLyrics'];
  for(var wi=0;wi<wids.length;wi++){ var we=document.getElementById(wids[wi]); if(we) we.oninput=updateWeightSum; }
  updateWeightSum();

  function bindSetFnSave(){
    var btn=document.getElementById('setFnSaveBtn');
    if(!btn) return;
    btn.onclick=function(){
      var userEl=document.getElementById('setFnUser');
      var passEl=document.getElementById('setFnPass');
      var st=document.getElementById('setFnStatus');
      var user=userEl?String(userEl.value||'').trim():'';
      var pass=passEl?String(passEl.value||''):'';
      if(!user){ showToast('请输入飞牛音乐账号'); return; }
      btn.disabled=true;
      if(st) st.textContent='正在登录...';
      fnApiJson('/api/fnmusic/config',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({username:user,password:pass})}).then(function(j){
        btn.disabled=false;
        if(!j.ok){
          var msg=(j&&j.error)||'登录失败';
          if(st) st.textContent=msg;
          showToast('飞牛音乐登录失败: '+msg);
          return;
        }
        if(st) st.textContent='状态：已登录';
        if(passEl){ passEl.value=''; passEl.placeholder='已保存，留空保持不变'; }
        showToast('飞牛音乐登录成功');
        loadFnMusicState(true);
      }).catch(function(e){
        btn.disabled=false;
        var msg=e.message||String(e);
        if(st) st.textContent=msg;
        showToast('飞牛音乐登录失败: '+msg);
      });
    };
  }
  bindSetFnSave();

  function bindSetLibrary(){
    var input=document.getElementById('setLibPath');
    var st=document.getElementById('setLibStatus');
    if(!input) return;
    var lastApplied=String(input.value||'').trim();
    var timer=null, applying=false;
    function applyPath(v, doneMsg, force){
      var val=String(v||'').trim();
      if(!val){ if(force) showToast('请输入音乐库目录路径'); return; }
      if(!force && val===lastApplied) return; /* 与已应用目录相同：不重复触发扫描 */
      if(applying) return;
      applying=true;
      if(st) st.textContent='正在设置...';
      applyLibraryRoots([val], doneMsg||('音乐库目录已更新: '+val), function(ok,msg){
        applying=false;
        if(st && !ok) st.textContent=msg;
        else if(st){ st.textContent=''; lastApplied=val; }
      });
    }
    // 音乐库目录修改后自动保存：输入防抖 1 秒 + 失焦立即应用，无需「应用」按钮
    function schedule(){
      if(timer) clearTimeout(timer);
      timer=setTimeout(function(){ timer=null; applyPath(input.value); }, 1000);
    }
    input.oninput=schedule;
    input.onblur=function(){ if(timer){ clearTimeout(timer); timer=null; } applyPath(input.value); };
    // 归一化文件选择框返回值：宿主可能返回 路径字符串 / 字符串数组 / 对象数组 / {path} / {paths} 等，统一提取第一个有效目录路径
    function pickResultToPath(r){
      if(r==null) return '';
      if(typeof r==='string'){
        var s=r.trim();
        if(!s) return '';
        if(s.charAt(0)==='['||s.charAt(0)==='{'){
          try{ return pickResultToPath(JSON.parse(s)); }catch(e){ return s; }
        }
        return s;
      }
      if(Array.isArray(r)){
        for(var i=0;i<r.length;i++){
          var pa=pickResultToPath(r[i]);
          if(pa) return pa;
        }
        return '';
      }
      if(typeof r==='object'){
        var pk=['path','fullPath','filePath','dir','dirPath'];
        for(var k=0;k<pk.length;k++){
          var v=r[pk[k]];
          if(typeof v==='string'&&v.trim()) return v.trim();
        }
        var ck=['paths','files','data','result','list','selected'];
        for(var c=0;c<ck.length;c++){
          var v2=r[ck[c]];
          if(v2!=null){ var pb=pickResultToPath(v2); if(pb) return pb; }
        }
        return '';
      }
      return '';
    }
    var browseBtn=document.getElementById('setLibBrowseBtn');
    if(browseBtn) browseBtn.onclick=function(){
      if(browseBtn.disabled) return;
      browseBtn.disabled=true;
      setStatus('正在打开飞牛文件选择框...');
      getTrimSDK().then(function(sdk){
        var opts={directory:true, title:'选择音乐库目录', multiple:false};
        var pickPromise = sdk.pickSharedFile ? sdk.pickSharedFile(opts) : sdk.pickFile(opts);
        return pickPromise.catch(function(e1){
          var m1=e1&&e1.message?e1.message:String(e1);
          if(m1==='cancel'||m1==='Cancelled'||!sdk.pickFile) throw e1;
          return sdk.pickFile(opts); // 授权选择框不可用时退回普通文件选择框
        });
      }).then(function(res){
        browseBtn.disabled=false;
        var p=pickResultToPath(res);
        if(!p){
          var raw='';
          try{ raw=JSON.stringify(res); }catch(e){ raw=String(res); }
          if(!raw||raw==='null'||raw==='[]'||raw==='{}'||raw==='""') setStatus('已取消选择');
          else setStatus('选择框返回值未识别，请手动填写路径。原始返回: '+raw.slice(0,160));
          return;
        }
        input.value=p;
        applyPath(p, '音乐库目录已更新: '+p);
      }).catch(function(e){
        browseBtn.disabled=false;
        var msg=e&&e.message?e.message:String(e);
        if(msg==='cancel'||msg==='Cancelled'){ setStatus('已取消选择'); return; }
        showToast('打开飞牛文件选择框失败: '+msg);
        setStatus('文件选择失败: '+msg);
      });
    };
    var permBtn=document.getElementById('setLibPermBtn');
    function checkPerm(){
      if(permBtn) permBtn.disabled=true;
      if(st) st.className='scrape-hint muted'; st.textContent='正在检测目录授权...';
      api('/api/permissionProblems').then(function(r){return r.json();}).then(function(j){
        if(permBtn) permBtn.disabled=false;
        var roots=j.roots||[]; var probs=j.problems||[];
        var unreadable=j.unreadable_files||0, unwritable=j.unwritable_files||0;
        var checked=j.total_files||0;
        var rootBad=false;
        for(var i=0;i<roots.length;i++){ if(!roots[i].readable||!roots[i].writable) rootBad=true; }
        var msg, cls='scrape-hint warn', ico='';
        if(!roots.length){ msg='尚未设置音乐库目录'; }
        else if(!probs.length && !unreadable && !unwritable && !rootBad){ msg='授权正常：已检查 '+checked+' 首歌曲，全部可读写'; cls='scrape-hint ok'; ico='<i class="iconfont ri-check-line"></i> '; }
        else { msg='发现授权问题：不可读 '+unreadable+' 个、不可写 '+unwritable+' 个文件，请在飞牛系统的目录权限设置中为本应用授权'; }
        if(st){ st.className=cls; st.innerHTML=ico+msg; }
      }).catch(function(e){
        if(permBtn) permBtn.disabled=false;
        var msg='授权检测失败: '+(e.message||e);
        if(st){ st.className='scrape-hint warn'; st.textContent=msg; }
      });
    }
    if(permBtn) permBtn.onclick=function(){ checkPerm(); };
  }
  bindSetLibrary();

  // 刮削设置：修改后自动保存（600ms 防抖），无需保存按钮
  function bindScrapeAutoSave(){
    var st=document.getElementById('setScrapeStatus');
    var timer=null, saving=false;
    function schedule(){
      if(timer) clearTimeout(timer);
      timer=setTimeout(function(){ timer=null; doSave(); }, 600);
    }
    function doSave(){
      if(saving){ schedule(); return; }
      var checks=document.querySelectorAll('.set-provider');
      var provs=[];
      for(var i=0;i<checks.length;i++){ if(checks[i].checked) provs.push(checks[i].value); }
      var wt=readWeight('setWTitle'), wa=readWeight('setWArtist'), wc=readWeight('setWCover'), wl=readWeight('setWLyrics');
      if(!provs.length){ if(st) st.textContent='请至少启用一个刮削数据库'; return; }
      if(isNaN(wt)||isNaN(wa)||isNaN(wc)||isNaN(wl)){ if(st) st.textContent='权重必须为非负数字'; return; }
      if(wt+wa+wc+wl<=0){ if(st) st.textContent='权重总和必须大于 0'; return; }
      saving=true;
      if(st) st.textContent='正在保存...';
      fnApiJson('/api/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({providers:provs,score_weights:{title:wt,artist:wa,cover:wc,lyrics:wl}})}).then(function(){
        saving=false;
        if(st) st.textContent='已保存';
      }).catch(function(e){
        saving=false;
        var msg=e.message||String(e);
        if(st) st.textContent='保存失败: '+msg;
        showToast('保存刮削设置失败: '+msg);
      });
    }
    var boxes=document.querySelectorAll('.set-provider');
    for(var i=0;i<boxes.length;i++){ boxes[i].onchange=schedule; }
    var wids=['setWTitle','setWArtist','setWCover','setWLyrics'];
    for(var j=0;j<wids.length;j++){ var el=document.getElementById(wids[j]); if(el) el.oninput=function(){ updateWeightSum(); schedule(); }; }
  }
  bindScrapeAutoSave();
  // 播放设置（码率/转码格式/重复保留策略）：修改后自动保存（600ms 防抖）
  function bindAudioAutoSave(){
    var st=document.getElementById('setAudioStatus');
    var timer=null, saving=false;
    function schedule(){
      if(timer) clearTimeout(timer);
      timer=setTimeout(function(){ timer=null; doSave(); }, 600);
    }
    function doSave(){
      if(saving){ schedule(); return; }
      var radios=document.querySelectorAll('.set-bitrate');
      var sel=null;
      for(var i=0;i<radios.length;i++){ if(radios[i].checked){ sel=parseInt(radios[i].value,10); } }
      var boxes=document.querySelectorAll('.set-transcode-fmt');
      var fmts=[];
      for(var j=0;j<boxes.length;j++){ if(boxes[j].checked) fmts.push(boxes[j].value); }
      var dpRadios=document.querySelectorAll('.set-dup-priority');
      var dp=null;
      for(var k=0;k<dpRadios.length;k++){ if(dpRadios[k].checked){ dp=dpRadios[k].value; } }
      if(!sel){ if(st) st.textContent='请选择一个播放码率'; return; }
      if(dp==null){ if(st) st.textContent='请选择重复保留策略'; return; }
      saving=true;
      if(st) st.textContent='正在保存...';
      fnApiJson('/api/audioSettings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({preview_bitrate:sel,transcode_formats:fmts,duplicate_priority:dp})}).then(function(){
        saving=false;
        if(st) st.textContent='已保存';
        if(playerData) playerData.previewBitrate=sel;
      }).catch(function(e){
        saving=false;
        var msg=e.message||String(e);
        if(st) st.textContent='保存失败: '+msg;
        showToast('保存播放设置失败: '+msg);
      });
    }
    function updateDupPriorityDesc(){
      var desc=document.getElementById('setDupPriorityDesc');
      if(!desc) return;
      var cur=null;
      var rs=document.querySelectorAll('.set-dup-priority');
      for(var i=0;i<rs.length;i++){ if(rs[i].checked){ cur=rs[i].value; break; } }
      var text=dpdesc[cur]||'';
      desc.textContent=text+(text?'。':'')+'用于「重复检测」的建议保留推荐，仍可手动调整勾选。';
    }
    var binders=document.querySelectorAll('.set-bitrate,.set-transcode-fmt,.set-dup-priority');
    for(var b=0;b<binders.length;b++){
      (function(el){
        if(el.classList && el.classList.contains('set-dup-priority')){
          el.onchange=function(){ updateDupPriorityDesc(); schedule(); };
        }else{
          el.onchange=schedule;
        }
      })(binders[b]);
    }
  }
  bindAudioAutoSave();
  // 清理设置：修改后自动保存（600ms 防抖）；后端会延后 2 小时执行清理，避免误选立即清理
  function bindHistoryAutoSave(){
    var st=document.getElementById('setHistRetentionStatus');
    var timer=null, saving=false;
    function schedule(){
      if(timer) clearTimeout(timer);
      timer=setTimeout(function(){ timer=null; doSave(); }, 600);
    }
    function doSave(){
      if(saving){ schedule(); return; }
      var radios=document.querySelectorAll('.set-hist-retention');
      var sel=null;
      for(var i=0;i<radios.length;i++){ if(radios[i].checked){ sel=parseInt(radios[i].value,10); } }
      if(sel==null){ if(st) st.textContent='请选择自动清理保留期'; return; }
      saving=true;
      if(st) st.textContent='正在保存...';
      fnApiJson('/api/settings/history',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({history_retention_days:sel})}).then(function(){
        saving=false;
        if(st) st.textContent='已保存';
        showToast('清理设置已保存；清理将延后执行，避免误选导致立即清理');
      }).catch(function(e){
        saving=false;
        var msg=e.message||String(e);
        if(st) st.textContent='保存失败: '+msg;
        showToast('保存清理设置失败: '+msg);
      });
    }
    var radios=document.querySelectorAll('.set-hist-retention');
    for(var i=0;i<radios.length;i++){ radios[i].onchange=schedule; }
  }
  bindHistoryAutoSave();
}
function openFnPlaylistPicker(p){
  if(!fnStatus.configured){ openFnConfigModal(); return; }
  if(!p) return;
  openModal('添加到飞牛歌单', loadingHtml('加载歌单...'));
  fnApiJson('/api/fnmusic/playlists?refresh=1').then(function(j){
    fnPlaylistsCache=(j&&j.playlists)||[];
    var song=songCache[p]||{};
    var h='<div class="fn-pl-form"><input id="fnNewPlName2" placeholder="新建歌单并添加" maxlength="100"><button class="primary" id="fnCreatePlBtn2">新建并添加</button></div>';
    h+='<div class="fn-config-note" style="margin-bottom:8px">当前歌曲：'+esc(song.title||p)+(song.artist?(' · '+esc(song.artist)):'')+'</div>';
    if(!fnPlaylistsCache.length){
      h+='<div class="fn-empty">还没有歌单，可先在上方新建一个</div>';
    }else{
      for(var i=0;i<fnPlaylistsCache.length;i++){
        var pl=fnPlaylistsCache[i]||{};
        h+='<div class="fn-pick-card" data-fn-pick="'+esc(pl.guid)+'">'
          +'<div class="fn-pl-cover">'+fnCoverHtml(pl.coverId)+'</div>'
          +'<div class="fn-pl-main"><div class="fn-pl-name">'+esc(pl.name||'未命名歌单')+'</div><div class="fn-pl-meta">'+esc(String(pl.trackCount||0))+' 首歌曲</div></div>'
          +'<button class="fn-pick-add" data-fn-pick-add="'+esc(pl.guid)+'">加入</button>'
          +'</div>';
      }
    }
    openModal('添加到飞牛歌单', h);
    var cb=document.getElementById('fnCreatePlBtn2');
    if(cb) cb.onclick=function(){
      var inp=document.getElementById('fnNewPlName2');
      var name=inp?inp.value:'';
      if(!String(name||'').trim()){ showToast('请输入歌单名称'); return; }
      cb.disabled=true;
      fnCreatePlaylist(name,p,function(pls,ok){ if(ok!==false) closeModal(); else cb.disabled=false; });
    };
    var cards=document.querySelectorAll('[data-fn-pick]');
    for(var ci=0;ci<cards.length;ci++){
      (function(el){
        el.onclick=function(ev){
          if(ev&&ev.stopPropagation) ev.stopPropagation();
          var guid=el.getAttribute('data-fn-pick')||'';
          if(!guid) return;
          fnAddPathToPlaylist(guid,p,function(){ closeModal(); });
        };
      })(cards[ci]);
    }
  }).catch(function(e){
    openModal('添加到飞牛歌单','<div class="fn-error">加载歌单失败: '+esc(e.message||e)+'</div><div class="modal-actions"><button id="fnRetryPickBtn">重试</button><button id="fnCfgBtn3">配置账号</button></div>');
    var rb=document.getElementById('fnRetryPickBtn'); if(rb) rb.onclick=function(){ openFnPlaylistPicker(p); };
    var c3=document.getElementById('fnCfgBtn3'); if(c3) c3.onclick=function(){ openFnConfigModal(); };
  });
}
function makeFnFav(p){ return function(ev){ if(ev&&ev.stopPropagation) ev.stopPropagation(); toggleFnFavorite(p); }; }
function makeFnAddPl(p){ return function(ev){ if(ev&&ev.stopPropagation) ev.stopPropagation(); openFnPlaylistPicker(p); }; }
var fnPlaylistBtnEl=document.getElementById('fnPlaylistBtn');
if(fnPlaylistBtnEl) fnPlaylistBtnEl.onclick=function(){ openFnMusicView(); };
var settingsBtnEl=document.getElementById('settingsBtn');
if(settingsBtnEl) settingsBtnEl.onclick=function(){ openSettings(); };
var trashBtnEl=document.getElementById('trashBtn');
if(trashBtnEl) trashBtnEl.onclick=function(){ openTrashModal(); };

function load(){
  initArtistSidebar();
  reloadSongs();
  loadFnMusicState(false);
}
/* ---- 歌手列表侧栏（类似文件浏览） ---- */
var artistSideOpen=false;
var artistSideData=[];
var artistSideLoaded=false;
var selectedArtistKey='';
function isMobileLayout(){ return window.innerWidth<=900; }
function updateArtistBtnState(){
  var b=document.getElementById('artistBtn'); if(!b) return;
  b.classList.toggle('active', artistSideOpen);
  b.setAttribute('aria-pressed', artistSideOpen?'true':'false');
}
function updateSideBackdrop(){
  var bd=document.getElementById('folderBackdrop'); if(!bd) return;
  bd.classList.toggle('hidden', !(folderSidebarOpen||artistSideOpen));
}
function initArtistSidebar(){
  /* PC端默认打开歌手列表（左侧栏样式，非全屏）；手机端默认不打开，手动打开时全屏展示 */
  artistSideOpen=!isMobileLayout();
  var sb=document.getElementById('artistSidebar'); if(sb) sb.classList.toggle('hidden', !artistSideOpen);
  var chipClose=document.getElementById('artistChipClose'); if(chipClose) chipClose.onclick=clearArtistFilter;
  updateArtistBtnState();
  updateArtistChip();
  if(artistSideOpen) loadArtistStats();
  else fetchArtistStats().catch(function(){}); /* 手机端后台预取：点击歌手按钮时立即展示，无需等待网络 */
}
function toggleArtistSidebar(){
  if(artistSideOpen){ closeArtistSidebar(); return; }
  /* 歌手列表与文件浏览互斥：打开其中一个时自动关闭另一个 */
  if(folderSidebarOpen) closeFolderSidebar();
  artistSideOpen=true;
  updateArtistBtnState();
  updateSideBackdrop();
  var sb=document.getElementById('artistSidebar'); if(sb) sb.classList.remove('hidden');
  if(artistSideLoaded){ renderArtistSideList(); updateArtistChip(); } /* 预取已完成：立即展示 */
  else loadArtistStats();
}
function closeArtistSidebar(){
  artistSideOpen=false;
  updateArtistBtnState();
  updateSideBackdrop();
  var sb=document.getElementById('artistSidebar'); if(sb) sb.classList.add('hidden');
  updateArtistChip(); /* 关闭后不回头初始状态：保留当前歌手筛选 */
}
function clearArtistFilter(){
  selectedArtistKey='';
  updateArtistSelectionUI();
  reloadSongs();
  updateArtistChip();
}
function updateArtistChip(){
  var chip=document.getElementById('artistChip'); if(!chip) return;
  var show=!artistSideOpen && selectedArtistKey!=='';
  chip.classList.toggle('hidden', !show);
  if(!show) return;
  var name=selectedArtistKey;
  for(var i=0;i<artistSideData.length;i++){
    var it=artistSideData[i]||{};
    if(String(it.key||it.name||'')===selectedArtistKey){ name=String(it.name||selectedArtistKey); break; }
  }
  var n=document.getElementById('artistChipName'); if(n) n.textContent=name;
}
var artistStatsPromise=null;
function fetchArtistStats(){
  /* 去重：同一时刻只发一次 /api/artists 请求（预取与点击共用同一个 Promise） */
  if(artistStatsPromise) return artistStatsPromise;
  artistStatsPromise=api('/api/artists').then(function(r){return r.json();}).then(function(list){
    artistSideData=Array.isArray(list)?list:[];
    artistSideLoaded=true;
    return true;
  }).catch(function(e){
    artistStatsPromise=null; /* 失败后允许重试 */
    throw e;
  });
  return artistStatsPromise;
}
function refreshArtistStats(){
  /* 强制重新拉取：清掉缓存的 Promise，重新请求最新歌手数据并重渲染 */
  artistStatsPromise=null;
  var box=document.getElementById('artistSideList');
  if(box) box.innerHTML=loadingHtml('正在更新歌手列表...');
  fetchArtistStats().then(function(){
    renderArtistSideList();
    updateArtistChip();
  }).catch(function(e){
    var b=document.getElementById('artistSideList');
    if(b) b.innerHTML='<div class="artist-empty">更新歌手列表失败: '+esc(e.message||e)+'</div>';
  });
}
function loadArtistStats(){
  /* 先展示 loading，再异步请求：避免打开侧栏后“点了没反应”的空白等待 */
  var box=document.getElementById('artistSideList');
  if(!artistSideLoaded && box && !box.querySelector('.ma-loading')){
    box.innerHTML=loadingHtml('正在加载歌手列表...');
  }
  fetchArtistStats().then(function(){
    renderArtistSideList();
    updateArtistChip();
  }).catch(function(e){
    var box=document.getElementById('artistSideList');
    if(box) box.innerHTML='<div class="artist-empty">加载歌手列表失败: '+esc(e.message||e)+'</div>';
  });
}
var artistRenderToken=0;
function wireArtistCoverImgs(box){
  var imgs=box.querySelectorAll('img:not([data-wired])');
  for(var m=0;m<imgs.length;m++){
    imgs[m].setAttribute('data-wired','1');
    imgs[m].onerror=function(){ var p=this.parentNode; if(p) p.innerHTML='<i class="iconfont ri-music-2-fill"></i>'; };
  }
}
function artistRowHtml(it){
  var name=String(it.name||'');
  var key=String(it.key||name);
  var sel=key===selectedArtistKey;
  var coverPath=String(it.coverPath||'');
  var avatar=coverPath
    ? '<img loading="lazy" decoding="async" data-wired="0" src="'+base+'/api/cover?path='+encodeURIComponent(coverPath)+'&t='+encodeURIComponent(String(it.coverT||'0'))+'" alt="">'
    : '<i class="iconfont ri-music-2-fill"></i>';
  return '<div class="artist-item'+(sel?' selected':'')+'" data-key="'+esc(key)+'" title="'+esc(name)+'">'+
    '<span class="artist-avatar">'+avatar+'</span>'+
    '<span class="artist-item-main"><span class="artist-item-name">'+esc(name)+'</span>'+
    '<span class="artist-item-meta">'+(it.songs||0)+' 首歌 · '+(it.albums||0)+' 张专辑</span></span></div>';
}
function renderArtistSideList(){
  var box=document.getElementById('artistSideList'); if(!box) return;
  var qEl=document.getElementById('artistSideQ');
  var q=qEl?String(qEl.value||'').trim().toLowerCase():'';
  var cnt=document.getElementById('artistSideCount');
  if(cnt) cnt.textContent=artistSideData.length?(' · '+artistSideData.length):'';
  var token=++artistRenderToken; /* 新的渲染会使尚未追加的旧批次失效 */
  /* 先按搜索词过滤出数据项（只做名称比较，开销小）；HTML 分批构建，避免歌手很多时阻塞首屏 */
  var items=[];
  for(var j=0;j<artistSideData.length;j++){
    var it=artistSideData[j];
    if(q && String(it.name||'').toLowerCase().indexOf(q)<0) continue;
    items.push(it);
  }
  if(q && items.length===0){
    box.innerHTML='<div class="artist-empty">没有匹配的歌手</div>';
    return;
  }
  if(!q && artistSideData.length===0 && artistSideLoaded){
    box.innerHTML='<div class="artist-empty">暂无歌手数据</div>';
    return;
  }
  /* 分批渲染：首屏立即可见，其余逐批追加，避免歌手很多时一次性渲染卡住页面 */
  var CHUNK=150;
  var first=[];
  var totalSongs=0;
  for(var s=0;s<artistSideData.length;s++) totalSongs+=Number(artistSideData[s].songs||0);
  if(!q){
    var allSel=selectedArtistKey==='';
    first.push('<div class="artist-item'+(allSel?' selected':'')+'" data-key="" title="显示全部歌曲">'+
      '<span class="artist-avatar"><i class="iconfont ri-music-2-fill"></i></span>'+
      '<span class="artist-item-main"><span class="artist-item-name">全部歌曲</span>'+
      '<span class="artist-item-meta">'+totalSongs+' 首歌曲</span></span></div>');
  }
  var i=0;
  while(i<items.length && first.length<CHUNK){ first.push(artistRowHtml(items[i])); i++; }
  box.innerHTML=first.join('');
  wireArtistCoverImgs(box);
  updateArtistSelectionUI();
  if(i>=items.length) return;
  var pump=function(){
    if(token!==artistRenderToken) return; /* 已有更新的渲染，丢弃旧批次 */
    var end=Math.min(i+CHUNK, items.length);
    var batch=[];
    for(;i<end;i++) batch.push(artistRowHtml(items[i]));
    box.insertAdjacentHTML('beforeend', batch.join(''));
    wireArtistCoverImgs(box);
    updateArtistSelectionUI(); /* 追加期间用户可能已切换选中歌手，同步高亮 */
    if(i<items.length) setTimeout(pump, 40);
  };
  setTimeout(pump, 40);
}
function updateArtistSelectionUI(){
  var list=document.getElementById('artistSideList'); if(!list) return;
  var items=list.querySelectorAll('.artist-item');
  for(var i=0;i<items.length;i++){
    var k=items[i].getAttribute('data-key')||'';
    items[i].classList.toggle('selected', k===selectedArtistKey);
  }
}
function selectArtistKey(key){
  key=String(key||'');
  var changed=selectedArtistKey!==key;
  selectedArtistKey=key;
  updateArtistSelectionUI();
  if(changed) reloadSongs();
  if(isMobileLayout()) closeArtistSidebar(); /* 手机端全屏展示，选择歌手后回到歌曲列表；PC端侧栏保持打开 */
}
function artistFilterValue(){ return selectedArtistKey; }
function customSelectValue(controlId, fallback){
  var ctrl=document.getElementById(controlId);
  if(!ctrl) return fallback||'';
  var sel=ctrl.querySelector('.custom-select-option.selected');
  if(!sel) return fallback||'';
  return sel.getAttribute('data-value')||'';
}
function sortState(){
  var ctrl=document.getElementById('sortControl');
  var st={field:'title', dir:'asc'};
  if(!ctrl) return st;
  var opts=ctrl.querySelectorAll('.custom-select-option.selected');
  for(var i=0;i<opts.length;i++){
    var g=opts[i].getAttribute('data-group')||'';
    var v=opts[i].getAttribute('data-value')||'';
    if(g==='field') st.field=v;
    else if(g==='dir') st.dir=v;
  }
  return st;
}
function closeAllCustomSelects(){
  var menus=document.querySelectorAll('.custom-select-menu');
  for(var i=0;i<menus.length;i++){
    var m=menus[i]; m.classList.add('hidden'); m.style.left=''; m.style.top=''; m.style.width='';
  }
  var ctrls=document.querySelectorAll('.custom-select.open');
  for(var j=0;j<ctrls.length;j++){
    ctrls[j].classList.remove('open');
    var tr=ctrls[j].querySelector('.custom-select-trigger');
    if(tr) tr.setAttribute('aria-expanded','false');
  }
}
function positionCustomMenu(trigger, menu){
  if(!trigger || !menu) return;
  menu.style.visibility='hidden';
  menu.style.left='0px'; menu.style.top='0px'; menu.style.width='';
  var rect=trigger.getBoundingClientRect();
  var vw=window.innerWidth||document.documentElement.clientWidth||0;
  var vh=window.innerHeight||document.documentElement.clientHeight||0;
  var menuW=Math.max(rect.width,170);
  var maxW=vw-16;
  if(menuW>maxW) menuW=maxW;
  menu.style.width=Math.round(menuW)+'px';
  var mh=menu.offsetHeight;
  var left=rect.left;
  if(left+menuW>vw-8) left=vw-8-menuW;
  if(left<8) left=8;
  var top=rect.bottom+6;
  if(top+mh>vh-8){
    var above=rect.top-mh-6;
    if(above>=8) top=above;
    else top=Math.max(8, vh-8-mh);
  }
  menu.style.left=Math.round(left)+'px';
  menu.style.top=Math.round(top)+'px';
  menu.style.visibility='';
}
function initCustomSelect(controlId, onChange){
  var ctrl=document.getElementById(controlId);
  if(!ctrl) return;
  var trigger=ctrl.querySelector('.custom-select-trigger');
  var menu=ctrl.querySelector('.custom-select-menu');
  if(!trigger || !menu) return;
  trigger.onclick=function(ev){
    if(ev){ ev.preventDefault(); ev.stopPropagation(); }
    var wasOpen=!menu.classList.contains('hidden');
    closeAllCustomSelects();
    if(!wasOpen){
      menu.classList.remove('hidden');
      ctrl.classList.add('open');
      trigger.setAttribute('aria-expanded','true');
      positionCustomMenu(trigger,menu);
    }
  };
  trigger.onkeydown=function(ev){
    if(ev && ev.key==='Escape'){ closeAllCustomSelects(); }
  };
  var opts=menu.querySelectorAll('.custom-select-option');
  for(var i=0;i<opts.length;i++){
    (function(opt){
      opt.onclick=function(ev){
        if(ev){ ev.preventDefault(); ev.stopPropagation(); }
        var val=opt.getAttribute('data-value')||'';
        var all=menu.querySelectorAll('.custom-select-option');
        for(var k=0;k<all.length;k++){
          var isSel=(all[k]===opt);
          all[k].classList.toggle('selected', isSel);
          all[k].setAttribute('aria-selected', isSel?'true':'false');
        }
        var lbl=ctrl.querySelector('.custom-select-label');
        if(lbl) lbl.textContent=String(opt.textContent||'').trim();
        closeAllCustomSelects();
        if(onChange) onChange(val);
      };
    })(opts[i]);
  }
}
function initSortSelect(){
  var ctrl=document.getElementById('sortControl');
  if(!ctrl) return;
  var trigger=ctrl.querySelector('.custom-select-trigger');
  var menu=ctrl.querySelector('.custom-select-menu');
  if(!trigger || !menu) return;
  var label=ctrl.querySelector('.custom-select-label');
  function updateSortLabel(){
    var f=menu.querySelector('.custom-select-option.selected[data-group="field"]');
    var d=menu.querySelector('.custom-select-option.selected[data-group="dir"]');
    var ft=f?f.textContent.trim():'歌名';
    var dt=d?d.textContent.trim():'升序';
    if(label) label.textContent=ft+' · '+dt;
  }
  trigger.onclick=function(ev){
    if(ev){ ev.preventDefault(); ev.stopPropagation(); }
    var wasOpen=!menu.classList.contains('hidden');
    closeAllCustomSelects();
    if(!wasOpen){
      menu.classList.remove('hidden');
      ctrl.classList.add('open');
      trigger.setAttribute('aria-expanded','true');
      positionCustomMenu(trigger,menu);
    }
  };
  trigger.onkeydown=function(ev){
    if(ev && ev.key==='Escape'){ closeAllCustomSelects(); }
  };
  var opts=menu.querySelectorAll('.custom-select-option');
  for(var i=0;i<opts.length;i++){
    (function(opt){
      opt.onclick=function(ev){
        if(ev){ ev.preventDefault(); ev.stopPropagation(); }
        var grp=opt.getAttribute('data-group')||'';
        var groupOpts=menu.querySelectorAll('.custom-select-option[data-group="'+grp+'"]');
        for(var k=0;k<groupOpts.length;k++){
          var isSel=(groupOpts[k]===opt);
          groupOpts[k].classList.toggle('selected', isSel);
          groupOpts[k].setAttribute('aria-selected', isSel?'true':'false');
        }
        updateSortLabel();
        closeAllCustomSelects();
        reloadSongs();
      };
    })(opts[i]);
  }
  updateSortLabel();
}
function buildCard(s){
  var card=document.createElement('div');
  card.className='card';
  card.title=s.path||'';
  card.setAttribute('data-path',s.path||'');
  var cover=document.createElement('div');
  cover.className='card-cover';
  if(s.hasCover){
    var cload=document.createElement('span'); cload.className='cover-loading'; cload.innerHTML='<span class="ma-spinner"></span>'; cover.appendChild(cload);
    var img=document.createElement('img');
    img.loading='lazy';
    img.decoding='async';
    img.src=base+'/api/cover?path='+encodeURIComponent(s.path||'')+'&t='+encodeURIComponent(String(s.updated||'0'));
    img.alt=s.title||'cover';
    img.setAttribute('data-fmt',(s.format||'audio').toUpperCase());
    img.onload=function(){ var ld=this.parentNode?this.parentNode.querySelector('.cover-loading'):null; if(ld&&ld.parentNode) ld.parentNode.removeChild(ld); };
    img.onerror=function(){
      var p=this.parentNode;
      if(p){ p.innerHTML='<span class="cover-placeholder"><i class="iconfont ri-music-2-fill"></i></span>'; var fp=document.createElement('span'); fp.className='fmt-pill'; fp.textContent=this.getAttribute('data-fmt')||'AUDIO'; p.appendChild(fp); }
    };
    cover.appendChild(img);
  }else{
    cover.innerHTML='<span class="cover-placeholder"><i class="iconfont ri-music-2-fill"></i></span>';
  }
  var fp=document.createElement('span'); fp.className='fmt-pill'; fp.textContent=(s.format||'audio').toUpperCase(); cover.appendChild(fp);
  if(s.hasLyrics){ var lp=document.createElement('span'); lp.className='lyrics-pill'; lp.innerHTML='<i class="iconfont ri-file-text-line"></i> 歌词'; cover.appendChild(lp); }
  else { var nlp=document.createElement('span'); nlp.className='lyrics-pill no-lyrics'; nlp.textContent='无歌词'; cover.appendChild(nlp); }
  var coverPlay=document.createElement('button'); coverPlay.className='cover-play-btn'; coverPlay.title='播放'; coverPlay.innerHTML='<i class="iconfont ri-play-fill"></i>'; coverPlay.setAttribute('data-path',s.path||''); coverPlay.setAttribute('data-act','play'); cover.appendChild(coverPlay);
  card.appendChild(cover);
  var info=document.createElement('div'); info.className='card-info';
  var titleMissing=!String(s.title||'').trim();
  var ti=document.createElement('div'); ti.className='ti'+(titleMissing?' missing':''); ti.textContent=titleMissing?'(无标题)':s.title; info.appendChild(ti);
  var artistMissing=s.unknownArtist || !String(s.artist||'').trim() || String(s.artist||'').trim()==='未知歌手';
  var ar=document.createElement('div'); ar.className='ar'+(artistMissing?' missing':''); ar.textContent=artistMissing?'未知歌手':s.artist; info.appendChild(ar);
  var albumMissing=!String(s.album||'').trim();
  var al=document.createElement('div'); al.className='al'+(albumMissing?' missing':''); al.textContent=albumMissing?'未知专辑':s.album; info.appendChild(al);
  var yearMissing=!String(s.year||'').trim();
  var yr=document.createElement('div'); yr.className='yr'+(yearMissing?' missing':''); yr.textContent=yearMissing?'未知年份':s.year; info.appendChild(yr);
  var foot=document.createElement('div'); foot.className='card-foot';
  var favNow=fnIsFavorite(s.path||'');
  var bFnFav=document.createElement('button'); bFnFav.className='card-icon-btn card-fav-btn fn-fav-btn'+(favNow?' active':''); bFnFav.innerHTML='<i class="iconfont '+(favNow?'ri-heart-fill':'ri-heart-line')+'"></i>'; bFnFav.title=favNow?'取消飞牛收藏':'收藏到飞牛音乐'; bFnFav.setAttribute('data-path',s.path||''); bFnFav.setAttribute('data-act','fnfav'); foot.appendChild(bFnFav);
  var bFnPl=document.createElement('button'); bFnPl.className='card-icon-btn fn-addpl-btn'; bFnPl.innerHTML='<i class="iconfont ri-play-list-add-line"></i>'; bFnPl.title='添加到飞牛歌单'; bFnPl.setAttribute('data-path',s.path||''); bFnPl.setAttribute('data-act','fnaddpl'); foot.appendChild(bFnPl);
  var bDl=document.createElement('a'); bDl.className='download-btn'; bDl.href=base+'/api/download?path='+encodeURIComponent(s.path||''); bDl.setAttribute('download',(s.title||'song')); bDl.innerHTML='<i class="iconfont ri-download-2-line"></i>'; bDl.title='下载原始音频文件'; foot.appendChild(bDl);
  var bEd=document.createElement('button'); bEd.className='edit-btn'; bEd.innerHTML='<i class="iconfont ri-edit-line"></i>'; bEd.title='编辑'; bEd.setAttribute('data-path',s.path||''); bEd.setAttribute('data-act','edit'); foot.appendChild(bEd);
  var bDel=document.createElement('button'); bDel.className='edit-btn del-btn'; bDel.innerHTML='<i class="iconfont ri-delete-bin-line"></i>'; bDel.title='移入回收站'; bDel.setAttribute('data-path',s.path||''); bDel.setAttribute('data-act','del'); foot.appendChild(bDel);
  info.appendChild(foot);
  card.appendChild(info);
  return card;
}
function updatePagerStatus(){
  var pager=document.getElementById('pager'); var info=document.getElementById('pagerInfo');
  if(!pager) return;
  if(totalCount<=0){ pager.classList.add('hidden'); return; }
  pager.classList.remove('hidden');
  if(info){
    if(loadedCount>=totalCount){ info.textContent='已显示全部 '+loadedCount+' 首'; }
    else { info.textContent='已显示 '+loadedCount+' / 共 '+totalCount+' 首（向下滚动自动加载）'; }
  }
}
function maybeAutoLoadMore(){
  if(listLoading || totalCount<=0 || loadedCount>=totalCount) return;
  var doc=document.documentElement;
  var scrollBottom=window.innerHeight + (window.scrollY || doc.scrollTop || 0);
  var docHeight=Math.max(document.body.scrollHeight, doc.scrollHeight);
  if(scrollBottom >= docHeight - 400){
    loadSongsPage(true);
  }
}
function loadSongsPage(append){
  if(append && listLoading) return Promise.resolve(null);
  if(!append){
    listSeq++;
    loadedCount=0; songCache={}; visiblePaths=[]; totalCount=0; cardElByPath={}; selectedCardEl=null;
    var box=document.getElementById('cards');
    if(box) box.innerHTML=loadingHtml('加载歌曲列表...');
    var pager=document.getElementById('pager'); if(pager) pager.classList.add('hidden');
  }else{
    var cbox=document.getElementById('cards');
    if(cbox && !document.getElementById('listLoadingIndicator')){
      var ld=document.createElement('div'); ld.id='listLoadingIndicator'; ld.className='ma-loading'; ld.style.gridColumn='1/-1';
      ld.innerHTML='<span class="ma-spinner"></span><span>加载更多歌曲...</span>';
      cbox.appendChild(ld);
    }
  }
  var seq=listSeq;
  listLoading=true;
  var q=(document.getElementById('q').value||'').trim();
  var artist=artistFilterValue();
  var st=sortState();
  var filter=customSelectValue('filterControl','');
  var args=[];
  if(q) args.push('q='+encodeURIComponent(q));
  if(artist) args.push('artist='+encodeURIComponent(artist));
  args.push('sort='+encodeURIComponent(st.field));
  args.push('dir='+encodeURIComponent(st.dir));
  if(filter) args.push('filter='+encodeURIComponent(filter));
  if(typeof currentFolderFilter!=='undefined' && currentFolderFilter) args.push('folder='+encodeURIComponent(currentFolderFilter));
  args.push('limit='+pageSize);
  args.push('offset='+loadedCount);
  return api('/api/songs?'+args.join('&')).then(function(r){
    var tc=parseInt(r.headers.get('X-Total-Count')||'0',10);
    return r.json().then(function(rows){ return {rows:rows,tc:tc}; });
  }).then(function(res){
    if(seq!==listSeq) return null;
    listLoading=false;
    var rows=res.rows;
    if(!Array.isArray(rows)) rows=[];
    if(!isNaN(res.tc)) totalCount=res.tc;
    var box=document.getElementById('cards');
    if(box){
      if(!append) box.innerHTML='';
      var oldLoad=document.getElementById('listLoadingIndicator');
      if(oldLoad && oldLoad.parentNode) oldLoad.parentNode.removeChild(oldLoad);
    }
    for(var i=0;i<rows.length;i++){
      var s=rows[i];
      songCache[s.path]=s;
      if(s.path) visiblePaths.push(s.path);
      if(box){
        var cardEl=buildCard(s);
        if(s.path) cardElByPath[s.path]=cardEl;
        box.appendChild(cardEl);
      }
    }
    loadedCount += rows.length;
    if(loadedCount>totalCount) totalCount=loadedCount;
    updatePagerStatus();
    if(loadedCount>=totalCount){ setStatus('共 '+totalCount+' 首'); }
    else { setStatus('已显示 '+loadedCount+' / 共 '+totalCount+' 首'); }
    if(selectedSongPath){ selectCard(selectedSongPath, false); }
    setTimeout(maybeAutoLoadMore, 50);
    return {seq:seq, rows:rows};
  }).catch(function(e){
    if(seq!==listSeq) return null;
    listLoading=false;
    var oldLoad=document.getElementById('listLoadingIndicator');
    if(oldLoad && oldLoad.parentNode) oldLoad.parentNode.removeChild(oldLoad);
    var box=document.getElementById('cards');
    if(box && !append && !box.querySelector('.card')) box.innerHTML='<div class="warn" style="grid-column:1/-1;padding:20px">加载歌曲列表失败: '+esc(e.message||e)+'</div>';
    setStatus('加载歌曲列表失败: '+(e.message||e));
    updatePagerStatus();
    return null;
  });
}
var selectedSongPath = null;
var cardElByPath = {};
var selectedCardEl = null;
function findCardByPath(p){
  if(!p) return null;
  var el=cardElByPath[p];
  if(el && el.parentNode) return el;
  return null;
}
function selectCard(p, scrollIntoView){
  selectedSongPath=p||null;
  if(selectedCardEl){ selectedCardEl.classList.remove('selected'); selectedCardEl=null; }
  var card=p?findCardByPath(p):null;
  if(card){ card.classList.add('selected'); selectedCardEl=card; }
  if(scrollIntoView && card){
    try{ card.scrollIntoView({behavior:'smooth',block:'center'}); }catch(e){ card.scrollIntoView(); }
  }
}
function reloadSongs(focusPath){
  if(typeof focusPath!=='string') focusPath='';
  var keepLoaded=loadedCount;
  if(!focusPath){ try{ window.scrollTo(0,0); }catch(e){} }
  loadSongsPage(false).then(function(){
    if(!focusPath) return;
    var q=(document.getElementById('q').value||'').trim();
    var artist=artistFilterValue();
    var st=sortState();
    var filter=customSelectValue('filterControl','').trim();
    var args=['path='+encodeURIComponent(focusPath),'sort='+encodeURIComponent(st.field),'dir='+encodeURIComponent(st.dir)];
    if(q) args.push('q='+encodeURIComponent(q));
    if(artist) args.push('artist='+encodeURIComponent(artist));
    if(filter) args.push('filter='+encodeURIComponent(filter));
    if(typeof currentFolderFilter!=='undefined' && currentFolderFilter) args.push('folder='+encodeURIComponent(currentFolderFilter));
    api('/api/songOffset?'+args.join('&')).then(function(r){return r.json();}).then(function(j){
      if(j.offset===undefined || j.offset<0){ selectedSongPath=null; return; }
      var targetOffset=j.offset;
      if(j.total) totalCount=j.total;
      function ensureLoaded(){
        if(findCardByPath(focusPath)){ selectCard(focusPath, true); return; }
        if(listLoading){ setTimeout(ensureLoaded, 50); return; }
        if((loadedCount<=targetOffset || loadedCount<keepLoaded) && loadedCount<totalCount){
          loadSongsPage(true).then(function(){ ensureLoaded(); });
        }
      }
      ensureLoaded();
    }).catch(function(){});
  });
}
function attachActions(){}
function initCardDelegation(){
  var box=document.getElementById('cards');
  if(!box || box._delegated) return;
  box._delegated=true;
  box.addEventListener('click', function(ev){
    var btn=ev.target && ev.target.closest ? ev.target.closest('button[data-act]') : null;
    if(!btn){
      if(ev.target && ev.target.closest && ev.target.closest('button,a,input,select,textarea,label')) return;
      var card=ev.target && ev.target.closest ? ev.target.closest('.card') : null;
      if(card){ var cp=card.getAttribute('data-path')||''; if(cp) selectCard(cp, false); }
      return;
    }
    var p=btn.getAttribute('data-path')||'';
    var act=btn.getAttribute('data-act')||'';
    if(!p && act!=='play') return;
    if(act!=='play' && p) selectCard(p, false);
    if(act==='play'){ if(ev) ev.stopPropagation(); openPlayer(p); }
    else if(act==='edit'){ openEdit(p); }
    else if(act==='del'){ deleteCurrentSong(p); }
    else if(act==='cand'){ openCandidate(p); }
    else if(act==='fnfav'){ toggleFnFavorite(p); }
    else if(act==='fnaddpl'){ openFnPlaylistPicker(p); }
  });
}
function makeCand(p){ return function(){ openCandidate(p); }; }
function makeEdit(p){ return function(){ openEdit(p); }; }
function makePlay(p){ return function(ev){ if(ev&&ev.stopPropagation) ev.stopPropagation(); openPlayer(p); }; }

function openCandidate(p){
  openModal('补标签候选 - '+p, loadingHtml('正在检索 QQ音乐 / 酷狗音乐...'));
  api('/api/metadata/candidates?path='+encodeURIComponent(p)).then(function(r){return r.json();}).then(function(j){
    if(j.error){ document.getElementById('modalBody').innerHTML='<div class="warn">'+esc(j.error)+'</div>'; return; }
    candCache = j;
    var cur=j.current||{};
    var cands=j.candidates||[];
    var html='<div class="formrow"><div class="muted">查询词</div><div>'+esc(j.query||'')+'</div></div>';
    html+='<div class="formrow"><div class="muted">当前</div><div>歌: '+esc(cur.title||'-')+' · 歌手: '+esc(cur.artist||'未知')+' · 专辑: '+esc(cur.album||'-')+' · 年份: '+esc(cur.year||'-')+'</div></div>';
    if(!cands.length){ html+='<div class="warn">没有找到匹配候选</div>'; openModal('补标签候选', html); return; }
    html+='<div class="muted" style="margin-top:10px">选择一个候选：</div>';
    for(var i=0;i<cands.length;i++){
      var c=cands[i];
      html+='<label class="cand" id="cand'+i+'" onclick="selectCand('+i+')">'
        +'<input type="radio" name="cand" value="'+i+'" '+(i===0?'checked':'')+' onclick="event.stopPropagation();selectCand('+i+')"> '
        +'<span class="ct">'+esc(c.title||'-')+'</span>'
        +'<span class="badge '+esc(c.confidence)+'">'+esc(c.provider_label||c.provider)+' · '+esc(c.confidence)+' '+esc(c.score)+'</span>'
        +'<div class="cm">歌手: '+esc(c.artist||'-')+' · 专辑: '+esc(c.album||'-')+' · 年份: '+esc(c.year||'-')+(c.duration?(' · 时长 '+Math.round(c.duration)+'s'):'')+'</div></label>';
    }
    var fields=[['title','标题',cur.title],['artist','歌手',cur.artist],['album','专辑',cur.album],['year','年份',cur.year],['lyrics','歌词','('+(cur.lyrics?String(cur.lyrics).length+'字':'无')+')'],['cover','封面','('+(cur.cover?cur.cover+'B':'无')+')']];
    html+='<div class="fields">';
    for(var k=0;k<fields.length;k++){
      var f=fields[k];
      var missing = f[0]==='cover' ? !cur.cover : (f[0]==='lyrics' ? !cur.lyrics : !String(f[2]||'').trim());
      if(f[0]==='artist' && String(f[2]||'').trim()==='未知歌手') missing=true;
      html+='<label><input type="checkbox" id="field_'+f[0]+'" '+(missing?'checked':'')+'> '+esc(f[1])+' <span class="muted">('+esc(f[2]==null?'':f[2])+')</span></label>';
    }
    html+='</div>';
    html+='<label style="font-size:12px"><input type="checkbox" id="chkOverwrite"> 强制覆盖已有字段（默认只补缺失字段）</label>';
    html+='<div style="margin-top:12px"><button class="primary" id="applyCandBtn">写入所选字段</button></div>';
    openModal('补标签候选', html);
    document.getElementById('applyCandBtn').onclick = function(){ applyCandidate(p); };
    selectCand(0);
  }).catch(function(e){ document.getElementById('modalBody').innerHTML='<div class="warn">查询失败: '+esc(e)+'</div>'; });
}
function selectCand(i){
  candCache._sel=i;
  var nodes=document.querySelectorAll('.cand');
  for(var k=0;k<nodes.length;k++) nodes[k].classList.toggle('sel', k===i);
}
function applyCandidate(p){
  if(!candCache || !candCache.candidates || !candCache.candidates.length) return;
  var sel = (typeof candCache._sel==='number')?candCache._sel:0;
  var c=candCache.candidates[sel];
  var fields=[];
  var names=['title','artist','album','year','lyrics','cover'];
  for(var i=0;i<names.length;i++){ var el=document.getElementById('field_'+names[i]); if(el && el.checked) fields.push(names[i]); }
  if(!fields.length){ appAlert('请至少选择一个字段'); return; }
  var overwrite=document.getElementById('chkOverwrite').checked;
  var body={path:p, provider:c.provider, id:c.id, title:c.title, artist:c.artist, album:c.album, year:c.year, track:c.track||'', disc:c.disc||'', duration:c.duration, cover_url:c.cover_url||'', fields:fields, overwrite:overwrite};
  setStatus('写入标签中...');
  api('/api/metadata/apply',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
    setStatus('写入完成: '+p+' → '+((j.updated_fields||[]).join(', ')));
    closeModal(); reloadSongs();
  }).catch(function(e){ setStatus('写入失败: '+e.message||e); appAlert('写入失败: '+(e.message||e)); });
}

var editScrape = null;
var editChosen = -1;
var editCoverFromCandidate = null;
var editDraft = null;
var currentEditData = null;
var visiblePaths = [];
var isPlayerMode = false;
var playerOpen = false;
var playerData = null;
var playerSeq = 0;
var playerLyrics = [];
var playerLyricActive = -1;
var playerLyricManualScrollTs = 0; // 用户手动滚动歌词的时间戳，非 0 表示处于手动阅读模式
var playerLyricAutoScrolling = false; // 程序触发的自动滚动进行中
var playerLyricAutoScrollTimer = null;
var PLAYER_LYRIC_MANUAL_SCROLL_MS = 15000; // 手动阅读后暂停自动跟随的时长
var playerSeeking = false;
var playerLoading = false;
var audioRecoveryAttempts = 0;
var lastAudioTime = 0;
var playerTab = 'lyrics';
var sharedAudio = document.getElementById('sharedAudio');

function openEdit(p){
  var cached=songCache[p];
  if(!cached){ setStatus('未找到歌曲'); return; }
  editScrape = null; editChosen = -1; editCoverFromCandidate = null; editDraft = null;
  selectCard(p, false);
  currentEditData = {path:p, song:cached, tag:{}, sources:cached.sources||{}};
  renderEditModal(p, cached, {}, true);
  api('/api/song?path='+encodeURIComponent(p)).then(function(r){return r.json();}).then(function(j){
    if(j.error) throw new Error(j.error);
    if(document.getElementById('modal').classList.contains('hidden')) return;
    var s=j.song||cached;
    currentEditData = {path:p, song:s, tag:j.tag||{}, sources:j.sources||{}};
    renderEditModal(p, s, j.tag||{}, false);
  }).catch(function(e){
    setStatus('加载标签与歌词失败: '+(e.message||e));
    var ta=document.getElementById('ed_lyrics');
    if(ta){ ta.placeholder='歌词加载失败: '+(e.message||e); }
  });
}
function parseLyricsForView(text){
  var raw=String(text||'').replace(/\r/g,'').split('\n');
  var timed=[]; var plain=[];
  for(var i=0;i<raw.length;i++){
    var line=raw[i].trim();
    if(!line) continue;
    if(/^\[(ti|ar|al|by|offset|re|ve|au|length|kana):/i.test(line)) continue;
    var times=[]; var m; var tre=/\[(\d{1,3}):(\d{2})(?:[.:](\d{1,3}))?\]/g;
    while((m=tre.exec(line))!==null){
      var frac=0;
      if(m[3]){ frac=parseInt(m[3],10)/Math.pow(10,m[3].length); }
      times.push(parseInt(m[1],10)*60+parseInt(m[2],10)+frac);
    }
    var content=line.replace(tre,'').trim();
    if(times.length){
      for(var k=0;k<times.length;k++){ timed.push({time:times[k],text:content}); }
    }else{
      plain.push({text:line});
    }
  }
  if(timed.length){
    timed.sort(function(a,b){return a.time-b.time;});
    return timed;
  }
  for(var j=0;j<plain.length;j++){ plain[j].time=null; }
  return plain;
}
function shiftLyricsTimestamps(text, offsetSec){
  var off=Number(offsetSec)||0;
  var src=String(text||'');
  if(!off || src.trim()==='') return src;
  var raw=src.replace(/\r/g,'').split('\n');
  var tre=/\[(\d{1,3}):(\d{2})(?:[.:](\d{1,3}))?\]/g;
  var out=[];
  for(var i=0;i<raw.length;i++){
    var line=raw[i];
    if(/^\[offset:/i.test(line.trim())) continue;
    out.push(line.replace(tre, function(m,mm,ss,frac){
      var t=parseInt(mm,10)*60+parseInt(ss,10)+(frac?parseInt(frac,10)/Math.pow(10,frac.length):0);
      var cs=Math.round((t+off)*100);
      if(cs<0) cs=0;
      var minute=Math.floor(cs/6000);
      var sec=Math.floor((cs%6000)/100);
      var frac2=cs%100;
      return '['+(minute<10?'0':'')+minute+':'+(sec<10?'0':'')+sec+'.'+(frac2<10?'0':'')+frac2+']';
    }));
  }
  return out.join('\n');
}
function fmtAudioTime(sec){
  if(!isFinite(sec) || sec<0) sec=0;
  var m=Math.floor(sec/60), s=Math.floor(sec%60);
  return (m<10?'0':'')+m+':'+(s<10?'0':'')+s;
}
function fmtBytes(n){
  n=Number(n)||0;
  if(n>=1024*1024*1024) return (n/1024/1024/1024).toFixed(2)+' GB';
  if(n>=1024*1024) return (n/1024/1024).toFixed(2)+' MB';
  if(n>=1024) return (n/1024).toFixed(1)+' KB';
  return n+' B';
}
function saveEditDraft(p){
  var d={path:p};
  var names=['title','artist','album','year','track','disc','lyrics','coverUrl'];
  for(var i=0;i<names.length;i++){
    var el=document.getElementById('ed_'+names[i]);
    d[names[i]] = el ? el.value : '';
  }
  editDraft = d;
}
function fmtEditDate(ts){
  var d=new Date(ts*1000);
  var p=function(n){ return (n<10?'0':'')+n; };
  return d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())+' '+p(d.getHours())+':'+p(d.getMinutes());
}
function editInfoHtml(s){
  var rows='';
  function krow(k,v){ return '<div class="edit-info-row"><span class="edit-info-k">'+k+'</span><span class="edit-info-v">'+v+'</span></div>'; }
  var br=(s.duration>0&&s.size>0)?Math.round(s.size*8/1000/s.duration)+' kbps':'未知';
  var sr=(s.sampleRate>0)?(s.sampleRate/1000).toFixed(1)+' kHz':'未知';
  rows+=krow('码率：',br);
  rows+=krow('采样率：',sr);
  rows+=krow('文件大小：',fmtBytes(s.size));
  rows+=krow('格式：',s.format?esc(String(s.format).toUpperCase()):'未知');
  rows+=krow('添加日期：',(s.mtime>0)?fmtEditDate(s.mtime):'未知');
  rows+='<div class="edit-info-row"><span class="edit-info-k">文件位置：</span><span class="edit-info-v">'+esc(s.path||'')+'</span><button type="button" class="edit-info-copy" id="editPathCopyBtn" title="复制文件路径" aria-label="复制文件路径"><i class="iconfont ri-file-copy-2-line"></i></button></div>';
  return '<div class="edit-info">'+rows+'</div>';
}
function renderEditModal(p, s, tag, loading){
  var html='';
  var draft=(editDraft && editDraft.path===p)?editDraft:null;
  var coverSrc=base+'/api/cover?path='+encodeURIComponent(p)+'&t='+Date.now();
  html+='<div class="edit-layout"><div class="edit-left">';
  html+='<div class="edit-cover-wrap"><label class="edit-cover" id="ed_coverBox" for="ed_coverFile" title="点击选择封面图片">'+(s.hasCover?('<img id="ed_coverImg" src="'+coverSrc+'" alt="cover">'):('<span class="edit-cover-empty" id="ed_coverEmpty"><span>暂无封面</span><span class="edit-cover-upload">上传</span></span>'))+'</label><button type="button" class="edit-reset-btn cover-reset-btn" data-reset-field="coverUrl" title="回滚为当前封面" aria-label="回滚封面为当前元数据"><i class="iconfont ri-rotate-ccw-line"></i></button></div>';
  html+='<div class="edit-cover-hint muted">支持 JPG / PNG / GIF / WEBP / BMP · 最大 12MB；写入后可在操作历史中撤销</div>';
  html+='<input type="file" id="ed_coverFile" class="edit-cover-input" accept="image/jpeg,image/png,image/gif,image/webp,image/bmp" tabindex="-1">';
  html+=editInfoHtml(s);
  html+='</div><div class="edit-right">';
  var editFav=fnIsFavorite(p);
  html+='<div class="modal-actions fn-edit-actions"><button id="scrapeSuggestBtn"><i class="iconfont ri-magic-line"></i> 刮削补充</button><button id="playPreviewBtn"><i class="iconfont ri-play-fill"></i> 播放</button><button id="fnEditFavBtn" class="fn-fav-btn'+(editFav?' active':'')+'" data-path="'+esc(p)+'"><span class="fn-heart">'+(editFav?'♥':'♡')+'</span> '+(editFav?'已收藏到飞牛':'收藏到飞牛')+'</button><button id="fnEditPlaylistBtn" class="fn-addpl-btn">+ 加入飞牛歌单</button><span id="scrapeHint" class="scrape-hint">点击刮削补充，在弹出的刮削结果中选择候选</span></div>';
  function resetBtn(field,label){
    return '<button type="button" class="edit-reset-btn" data-reset-field="'+esc(field)+'" title="重置为当前元数据" aria-label="重置'+esc(label)+'为当前元数据"><i class="iconfont ri-rotate-ccw-line"></i></button>';
  }
  function row(label,id,val,ph){
    return '<div class="edit-field"><span class="edit-k">'+label+'</span><input type="text" id="ed_'+id+'" value="'+esc(val||'')+'" placeholder="'+esc(ph||'')+'">'+resetBtn(id,label)+'</div>';
  }
  function fieldVal(key,fallback){
    if(draft) return draft[key];
    if(loading) return fallback;
    return tag[key]!==undefined && tag[key]!=='' ? tag[key] : fallback;
  }
  html+=row('名称','title',fieldVal('title',tag.title||s.title))+row('专辑','album',fieldVal('album',tag.album||s.album))+row('歌手','artist',fieldVal('artist',tag.artist||(s.unknownArtist?'':s.artist)))+row('年份','year',fieldVal('year',tag.year||s.year))+row('歌曲序号','track',fieldVal('track',tag.track||s.track))+row('光盘序号','disc',fieldVal('disc',tag.disc||s.disc));
  var lyrics = draft ? draft.lyrics : (loading ? '' : String(tag.lyrics||''));
  var lyricsLabel = draft ? ('歌词（'+lyrics.length+' 字）') : (loading?'歌词（加载中...）':('歌词'+(lyrics?('（'+lyrics.length+' 字）'):'（无）')));
  html+='<div class="edit-field edit-field-area"><span class="edit-k" id="ed_lyricsLabel">'+lyricsLabel+'</span><textarea id="ed_lyrics" placeholder="'+(loading?'正在加载完整歌词...':'暂无歌词')+'">'+esc(lyrics)+'</textarea>'+resetBtn('lyrics','歌词')+'</div>';
  var coverUrl = draft ? draft.coverUrl : '';
  html+=row('封面 URL','coverUrl',coverUrl,'留空不改封面');
  html+='</div></div>';
  html+='<div class="modal-actions edit-bottom"><button class="danger" id="deleteSongBtn" title="删除音频文件"><i class="iconfont ri-delete-bin-line"></i> 删除文件</button><span id="saveEditHint" class="scrape-hint"></span><span style="margin-left:auto"></span><button id="closeEditBtn">取消</button><button class="primary" id="saveEditBtn">保存</button></div>';
  openModal('歌曲信息', html);
  var fileInput=document.getElementById('ed_coverFile');
  if(fileInput){
    fileInput.onchange=function(){
      var f=fileInput.files && fileInput.files[0];
      if(!f){ return; }
      editCoverFromCandidate=null;
      fileInput.disabled=true;
      uploadCover(p, f, null).then(function(){ fileInput.disabled=false; }, function(){ fileInput.disabled=false; });
    };
  }
  document.getElementById('scrapeSuggestBtn').onclick=function(){ scrapeIntoEdit(p); };
  document.getElementById('playPreviewBtn').onclick=function(){ saveEditDraft(p); openPlayer(p, {fromEdit:true}); };
  var fnEditFavBtn=document.getElementById('fnEditFavBtn');
  if(fnEditFavBtn) fnEditFavBtn.onclick=function(){ toggleFnFavorite(p); };
  var fnEditPlaylistBtn=document.getElementById('fnEditPlaylistBtn');
  if(fnEditPlaylistBtn) fnEditPlaylistBtn.onclick=function(){ openFnPlaylistPicker(p); };
  var resetBtns=document.querySelectorAll('#modalBody .edit-reset-btn');
  for(var ri=0;ri<resetBtns.length;ri++){
    (function(btn){
      btn.onclick=function(ev){
        if(ev){ ev.preventDefault(); ev.stopPropagation(); }
        resetEditField(p, btn.getAttribute('data-reset-field')||'');
      };
    })(resetBtns[ri]);
  }
  var saveBtn=document.getElementById('saveEditBtn');
  if(saveBtn){
    saveBtn.onclick=function(){ saveEditedSong(p); };
  }
  document.getElementById('closeEditBtn').onclick=function(){ closeModal(); };
  document.getElementById('deleteSongBtn').onclick=function(){ deleteCurrentSong(p); };
  var pathCopyBtn=document.getElementById('editPathCopyBtn');
  if(pathCopyBtn){ pathCopyBtn.onclick=function(){ var t=s.path||''; if(navigator.clipboard&&navigator.clipboard.writeText){ navigator.clipboard.writeText(t).then(function(){ setStatus('路径已复制'); }).catch(function(){ setStatus('复制失败'); }); } else { setStatus('当前环境不支持剪贴板'); } }; }
  refreshFnFavoriteUI();
}
function editFieldBaseline(field){
  var d=currentEditData||{};
  var s=d.song||{};
  var tag=d.tag||{};
  function tv(k){ return tag[k]!==undefined && tag[k]!=='' ? String(tag[k]) : ''; }
  if(field==='title') return tv('title')||String(s.title||'');
  if(field==='artist') return tv('artist')||(s.unknownArtist?'':String(s.artist||''));
  if(field==='album') return tv('album')||String(s.album||'');
  if(field==='year') return tv('year')||String(s.year||'');
  if(field==='track') return tv('track')||String(s.track||'');
  if(field==='disc') return tv('disc')||String(s.disc||'');
  if(field==='lyrics') return tv('lyrics');
  if(field==='coverUrl') return '';
  return '';
}
function resetEditField(p, field){
  if(!field) return;
  var el=document.getElementById('ed_'+field);
  var val=editFieldBaseline(field);
  if(el) el.value=val;
  if(field==='lyrics'){
    var lbl=document.getElementById('ed_lyricsLabel');
    if(lbl) lbl.textContent=val?('歌词（'+val.length+' 字）'):'歌词（无）';
    var ta=document.getElementById('ed_lyrics');
    if(ta && !val) ta.placeholder='暂无歌词';
  }
  if(field==='coverUrl'){
    editCoverFromCandidate=null;
    var box=document.getElementById('ed_coverBox');
    if(box){
      var s=(currentEditData&&currentEditData.path===p)?currentEditData.song:null;
      if(s && s.hasCover) box.innerHTML='<img id="ed_coverImg" src="'+base+'/api/cover?path='+encodeURIComponent(p)+'&t='+Date.now()+'" alt="cover">';
      else box.innerHTML='<span class="muted" id="ed_coverEmpty">暂无封面</span>';
    }
    var fileInput=document.getElementById('ed_coverFile');
    if(fileInput) fileInput.value='';
  }
  if(editDraft && editDraft.path===p){ editDraft[field]=val; }
  showToast('已重置为当前元数据');
}
function isSongCard(el){
  return !!(el && el.classList && el.classList.contains('card'));
}
function pickSelectionBeforeDelete(paths){
  var del={};
  for(var i=0;i<(paths||[]).length;i++){ if(paths[i]) del[paths[i]]=true; }
  if(visiblePaths && visiblePaths.length){
    var idx=-1;
    for(var k=0;k<visiblePaths.length;k++){ if(del[visiblePaths[k]]){ idx=k; break; } }
    if(idx>=0){
      for(var a=idx-1;a>=0;a--){ if(!del[visiblePaths[a]]) return visiblePaths[a]; }
      for(var b=idx+1;b<visiblePaths.length;b++){ if(!del[visiblePaths[b]]) return visiblePaths[b]; }
    }
  }
  return selectedSongPath||'';
}
function deleteCurrentSong(p){
  var song=songCache[p];
  var name=song?(song.title||p):p;
  appConfirm('确认将“'+name+'”移入回收站？\n可在操作历史中撤销恢复。',{title:'移入回收站',okText:'移入回收站'}).then(function(ok){
    if(!ok) return;
    var focusPath=pickSelectionBeforeDelete([p]);
    setStatus('正在移入回收站...');
    api('/api/delete?path='+encodeURIComponent(p), {method:'POST'}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
      closeModal();
      applyDeletedPaths([p]);
      setStatus('已移入回收站: '+p);
      if(focusPath){ selectCard(focusPath, true); } else { selectCard('', false); }
    }).catch(function(e){ setStatus('删除失败: '+(e.message||e)); appAlert('删除失败: '+(e.message||e)); });
  });
}
function updateCardFromSong(s){
  if(!s || !s.path) return;
  songCache[s.path]=s;
  var old=findCardByPath(s.path);
  if(old && old.parentNode){
    var fresh=buildCard(s);
    cardElByPath[s.path]=fresh;
    if(selectedSongPath===s.path){ fresh.classList.add('selected'); selectedCardEl=fresh; }
    else if(selectedCardEl===old){ selectedCardEl=null; }
    old.parentNode.replaceChild(fresh, old);
  }
}
function saveEditedSong(p){
  var form=new URLSearchParams();
  form.append('path',p);
  var names=['title','artist','album','year','track','disc','lyrics','coverUrl'];
  for(var i=0;i<names.length;i++){ var el=document.getElementById('ed_'+names[i]); if(el && el.value!=='') form.append(names[i],el.value); }
  form.append('overwrite','all');
  if(editCoverFromCandidate){
    form.append('coverProvider',editCoverFromCandidate.provider||'');
    form.append('coverId',editCoverFromCandidate.id||'');
    form.append('coverUrl',editCoverFromCandidate.cover_url||'');
  }
  var btn=document.getElementById('saveEditBtn'); if(btn){ btn.disabled=true; btn.innerHTML='<span class="ma-spinner"></span> 保存中...'; }
  var hint=document.getElementById('saveEditHint'); if(hint) hint.textContent='';
  setStatus('保存中...');
  api('/api/edit',{method:'POST',headers:{'Content-Type':'application/x-www-form-urlencoded;charset=UTF-8'},body:form.toString()}).then(function(r){return r.json();}).then(function(j){
    if(j.error){ throw new Error(j.error); }
    setStatus(j.noop?'没有变化':'保存完成');
    if(hint) hint.textContent=j.noop?'没有变化':'保存成功';
    editDraft=null; editCoverFromCandidate=null;
    if(j.song){
      updateCardFromSong(j.song);
      currentEditData=currentEditData||{path:p};
      currentEditData.path=p;
      currentEditData.song=j.song;
      var t=Object.assign({}, currentEditData.tag||{});
      for(var k=0;k<names.length-1;k++){
        var el=document.getElementById('ed_'+names[k]);
        if(el) t[names[k]]=el.value;
      }
      currentEditData.tag=t;
      var box=document.getElementById('ed_coverBox');
      if(box){
        if(j.song.hasCover) box.innerHTML='<img id="ed_coverImg" src="'+base+'/api/cover?path='+encodeURIComponent(p)+'&t='+Date.now()+'" alt="cover">';
        else box.innerHTML='<span class="muted" id="ed_coverEmpty">暂无封面</span>';
      }
      var cu=document.getElementById('ed_coverUrl'); if(cu) cu.value='';
    }
    if(btn){ btn.disabled=false; btn.innerHTML='<i class="iconfont ri-save-line"></i> 保存'; }
    closeModal();
    showToast(j.noop?'没有变化':'保存成功');
  }).catch(function(e){ if(btn){ btn.disabled=false; btn.innerHTML='<i class="iconfont ri-save-line"></i> 保存'; } if(hint) hint.textContent='保存失败'; setStatus('保存失败: '+(e.message||e)); appAlert('保存失败: '+(e.message||e)); });
}
function selectEditCandidate(idx, skipClose){
  if(!editScrape || !editScrape[idx]) return;
  editChosen=idx;
  var c=editScrape[idx];
  function setVal(id,val){ var el=document.getElementById(id); if(el && val!==undefined && val!==null && String(val).trim()!=='') el.value=val; }
  setVal('ed_title',c.title); setVal('ed_artist',c.artist); setVal('ed_album',c.album); setVal('ed_year',c.year); setVal('ed_track',c.track); setVal('ed_disc',c.disc);
  if(c.lyrics){
    var ta=document.getElementById('ed_lyrics');
    if(ta){ ta.value=c.lyrics; var lbl=ta.closest('.formrow')?ta.closest('.formrow').querySelector('.muted'):null; if(lbl) lbl.textContent='歌词（'+c.lyrics.length+' 字）'; }
  }
  if(c.cover_url){
    editCoverFromCandidate={provider:c.provider, id:c.id, cover_url:c.cover_url};
    var cu=document.getElementById('ed_coverUrl'); if(cu) cu.value=c.cover_url;
    var preview=base+'/api/coverPreview?provider='+encodeURIComponent(c.provider)+'&id='+encodeURIComponent(c.id||'')+'&cover_url='+encodeURIComponent(c.cover_url);
    var box=document.getElementById('ed_coverBox');
    if(box){ box.innerHTML='<img id="ed_coverImg" src="'+esc(preview)+'" alt="cover candidate">'; }
  }else{
    editCoverFromCandidate=null;
  }
  var hint=document.getElementById('scrapeHint');
  if(hint){ hint.textContent='已选择候选：'+(c.title||'-')+' - '+(c.artist||'-')+'（整套信息已填入，点击保存写入）'; }
  if(!skipClose) closeScrapeModal();
}
function scrapeIntoEdit(p){
  saveEditDraft(p);
  var vals={};
  var fields=['title','artist','album','year','track','disc'];
  for(var i=0;i<fields.length;i++){ var el=document.getElementById('ed_'+fields[i]); vals[fields[i]]=el?el.value:''; }
  openScrapeResults(p, 'edit', vals);
}
var scrapeModalContext=null;
var scrapeModalPath='';
var scrapeModalCandidates=[];
var scrapeModalAllCandidates=[];
var scrapeModalQuery='';
var scrapeModalLyricsOnly=false;
var scrapeModalCoverOnly=false;
var scrapeModalValues={};
var scrapeModalReqSeq=0;
var scrapeModalJobId='';
var scrapeModalJobRunning=false;
function openScrapeModal(title){
  var m=document.getElementById('scrapeModal');
  var t=document.getElementById('scrapeModalTitle');
  if(t) t.textContent=title||'刮削结果';
  if(m){
    if(m.classList.contains('hidden')) resetModalDrag(m.querySelector('.scrape-box'));
    m.classList.remove('hidden');
    raiseModalOverlay(m);
  }
}
function closeScrapeModal(){
  var wasRunning = scrapeModalJobRunning || !!scrapeModalJobId;
  scrapeModalReqSeq++;
  if(scrapeModalJobId){
    try{ api('/api/metadata/candidatesJob/cancel?id='+encodeURIComponent(scrapeModalJobId)).catch(function(){}); }catch(e){}
    scrapeModalJobId='';
  }
  scrapeModalJobRunning=false;
  var m=document.getElementById('scrapeModal');
  if(m){
    resetModalDrag(m.querySelector('.scrape-box'));
    m.classList.add('hidden');
  }
  closeCandEditorModal();
  // 保留表单与刮削结果，供同一首歌再次打开时复用；关闭时若在刮削则复位按钮，避免再次打开显示过期状态
  if(wasRunning){
    var runBtn=document.getElementById('scrapeRunBtn');
    var stopBtn=document.getElementById('scrapeStopBtn');
    if(runBtn){ runBtn.disabled=false; runBtn.textContent='重新刮削'; }
    if(stopBtn){ stopBtn.classList.add('hidden'); }
  }
}
var candEditorCandidate=null;
function closeCandEditorModal(){
  var m=document.getElementById('candEditorModal');
  if(!m) return;
  resetModalDrag(m.querySelector('.modal-box'));
  m.classList.add('hidden');
  var b=document.getElementById('candEditorBody');
  if(b) b.innerHTML='';
  candEditorCandidate=null;
}
function openScrapeCandidateEditor(idx){
  var c=scrapeModalCandidates[idx];
  if(!c) return;
  candEditorCandidate=c;
  renderCandEditor(c);
  var m=document.getElementById('candEditorModal');
  if(m){
    if(m.classList.contains('hidden')) resetModalDrag(m.querySelector('.modal-box'));
    m.classList.remove('hidden');
    raiseModalOverlay(m);
  }
}
function renderCandEditor(c){
  var body=document.getElementById('candEditorBody');
  if(!body || !c) return;
  var titleEl=document.getElementById('candEditorTitle');
  if(titleEl) titleEl.textContent='编辑候选元数据';
  var info=[];
  if(c.provider_label||c.provider) info.push('来源：'+(c.provider_label||c.provider));
  if(c.confidence) info.push('匹配度：'+c.confidence);
  if(c.score!==undefined && c.score!==null) info.push('分数：'+c.score);
  if(c.duration) info.push('时长：'+fmtAudioTime(Number(c.duration)||0));
  var h='<div class="cand-edit-head-info">'+esc(info.join(' · ')||'候选元数据')+'</div>';
  h+='<div class="cand-edit-toolbar"><label style="display:inline-flex;align-items:center;gap:5px;cursor:pointer"><input type="checkbox" id="candPickAll" checked> 全选可用字段</label><span class="muted" style="font-size:11px">勾选需要覆盖到表单的字段，未勾选的字段保持表单原值</span></div>';
  h+='<div class="cand-edit-list">';
  var textFields=[['title','标题'],['artist','歌手'],['album','专辑'],['year','年份'],['track','曲目号'],['disc','碟号']];
  for(var i=0;i<textFields.length;i++){
    var key=textFields[i][0], label=textFields[i][1];
    var val=(c[key]===undefined||c[key]===null)?'':String(c[key]);
    var has=String(val).trim()!=='';
    h+='<label class="cand-edit-field'+(has?'':' disabled')+'"><input type="checkbox" class="cand-pick-cb" data-field="'+key+'"'+(has?' checked':' disabled')+'><span class="cand-edit-k">'+esc(label)+'</span><span class="cand-edit-v">'+esc(has?val:'（无）')+'</span></label>';
  }
  var lyr=(c.lyrics===undefined||c.lyrics===null)?'':String(c.lyrics);
  var hasLyrics=lyr.trim()!=='';
  h+='<label class="cand-edit-field'+(hasLyrics?'':' disabled')+'"><input type="checkbox" class="cand-pick-cb" data-field="lyrics"'+(hasLyrics?' checked':' disabled')+'><span class="cand-edit-k">歌词</span><span class="cand-edit-v">'+(hasLyrics?('<pre class="cand-edit-lyrics">'+esc(lyr)+'</pre>'):'（无）')+'</span></label>';
  var coverUrl=(c.cover_url===undefined||c.cover_url===null)?'':String(c.cover_url);
  var hasCover=coverUrl.trim()!=='';
  var coverHtml='（无）';
  if(hasCover){
    var preview=base+'/api/coverPreview?provider='+encodeURIComponent(c.provider||'')+'&id='+encodeURIComponent(c.id||'')+'&cover_url='+encodeURIComponent(coverUrl);
    coverHtml='<div class="cand-edit-cover"><img src="'+esc(preview)+'" alt="cover"><div class="cand-edit-cover-url">'+esc(coverUrl)+'</div></div>';
  }
  h+='<label class="cand-edit-field'+(hasCover?'':' disabled')+'"><input type="checkbox" class="cand-pick-cb" data-field="cover"'+(hasCover?' checked':' disabled')+'><span class="cand-edit-k">封面</span><span class="cand-edit-v">'+coverHtml+'</span></label>';
  h+='</div>';
  h+='<div class="modal-actions"><button class="primary" id="candEditorApplyBtn">'+(scrapeModalContext==='edit'?'确认覆盖表单':'确认应用到播放')+'</button><button id="candEditorCancelBtn">取消</button><span id="candEditorHint" class="scrape-hint"></span></div>';
  body.innerHTML=h;
  var all=document.getElementById('candPickAll');
  if(all) all.onchange=function(){
    var cbs=body.querySelectorAll('.cand-pick-cb:not(:disabled)');
    for(var j=0;j<cbs.length;j++) cbs[j].checked=!!all.checked;
  };
  var cbs=body.querySelectorAll('.cand-pick-cb');
  for(var k=0;k<cbs.length;k++){
    cbs[k].onchange=function(){
      var avail=body.querySelectorAll('.cand-pick-cb:not(:disabled)');
      var allChecked=avail.length>0;
      for(var m=0;m<avail.length;m++){ if(!avail[m].checked){ allChecked=false; break; } }
      var a=document.getElementById('candPickAll'); if(a) a.checked=allChecked;
    };
  }
  var applyBtn=document.getElementById('candEditorApplyBtn');
  if(applyBtn) applyBtn.onclick=confirmCandEditorSelection;
  var cancelBtn=document.getElementById('candEditorCancelBtn');
  if(cancelBtn) cancelBtn.onclick=closeCandEditorModal;
}
function confirmCandEditorSelection(){
  var c=candEditorCandidate;
  if(!c) return;
  var cbs=document.querySelectorAll('#candEditorBody .cand-pick-cb:checked:not(:disabled)');
  var fields={}; var picked=0;
  for(var i=0;i<cbs.length;i++){
    var f=cbs[i].getAttribute('data-field')||'';
    if(f){ fields[f]=true; picked++; }
  }
  if(!picked){ showToast('请至少勾选一个字段'); return; }
  var ctx=scrapeModalContext;
  closeCandEditorModal();
  if(ctx==='edit'){
    applyCandidateFieldsToEdit(c, fields);
    closeScrapeModal();
  }else if(ctx==='player'){
    applyCandidateFieldsToPlayer(c, fields);
    closeScrapeModal();
  }
}
function applyCandidateFieldsToEdit(c, fields){
  var p=scrapeModalPath || (currentEditData&&currentEditData.path) || '';
  if(!p || !c) return;
  var applied=[];
  var textFields=[['title','标题'],['artist','歌手'],['album','专辑'],['year','年份'],['track','曲目号'],['disc','碟号']];
  for(var i=0;i<textFields.length;i++){
    var key=textFields[i][0], label=textFields[i][1];
    if(!fields[key]) continue;
    var val=(c[key]===undefined||c[key]===null)?'':String(c[key]);
    if(String(val).trim()==='') continue;
    var el=document.getElementById('ed_'+key);
    if(el){
      el.value=val;
      if(editDraft && editDraft.path===p) editDraft[key]=val;
      applied.push(label);
    }
  }
  if(fields.lyrics && c.lyrics!==undefined && c.lyrics!==null && String(c.lyrics).trim()!==''){
    var ta=document.getElementById('ed_lyrics');
    if(ta){
      ta.value=String(c.lyrics);
      var lbl=document.getElementById('ed_lyricsLabel');
      if(lbl) lbl.textContent='歌词（'+String(c.lyrics).length+' 字）';
      if(editDraft && editDraft.path===p) editDraft.lyrics=String(c.lyrics);
      applied.push('歌词');
    }
  }
  if(fields.cover && String(c.cover_url||'').trim()!==''){
    editCoverFromCandidate={provider:c.provider||'', id:c.id||'', cover_url:c.cover_url};
    var cu=document.getElementById('ed_coverUrl');
    if(cu){ cu.value=c.cover_url; if(editDraft && editDraft.path===p) editDraft.coverUrl=c.cover_url; }
    var preview=base+'/api/coverPreview?provider='+encodeURIComponent(c.provider||'')+'&id='+encodeURIComponent(c.id||'')+'&cover_url='+encodeURIComponent(c.cover_url);
    var box=document.getElementById('ed_coverBox');
    if(box) box.innerHTML='<img id="ed_coverImg" src="'+esc(preview)+'" alt="cover candidate">';
    applied.push('封面');
  }
  var hint=document.getElementById('scrapeHint');
  if(hint) hint.textContent='已按勾选字段填入表单：'+(applied.length?applied.join('、'):'无变化');
  showToast('已填入所选字段');
}
function applyCandidateFieldsToPlayer(c, fields){
  if(!playerData || !c) return;
  var d=playerData;
  var keyList=Object.keys(fields||{});
  var onlyLyrics=keyList.length===1 && fields.lyrics;
  var onlyCover=keyList.length===1 && fields.cover;
  d.lyricsOnlyScrape=!!onlyLyrics;
  d.coverOnlyScrape=!!onlyCover;
  d.tag=Object.assign({}, d.tag||{});
  var map={title:c.title,artist:c.artist,album:c.album,year:c.year,track:c.track,disc:c.disc,lyrics:c.lyrics};
  var applied=[];
  for(var k in map){
    if(!Object.prototype.hasOwnProperty.call(map,k) || !fields[k]) continue;
    if(String(map[k]||'').trim()!==''){ d.tag[k]=map[k]; applied.push(k==='lyrics'?'歌词':k); }
  }
  d.song=Object.assign({}, d.song||{});
  d.song.title=d.tag.title||d.song.title;
  d.song.artist=d.tag.artist||d.song.artist;
  d.song.album=d.tag.album||d.song.album;
  d.song.year=d.tag.year||d.song.year;
  d.song.track=d.tag.track||d.song.track;
  d.song.disc=d.tag.disc||d.song.disc;
  d.song.hasLyrics=!!String(d.tag.lyrics||'').trim();
  var sc=Object.assign({}, c);
  if(!fields.cover) sc.cover_url='';
  d.scrapeCandidate=sc;
  if(fields.cover && String(c.cover_url||'').trim()!==''){
    d.coverSrc=base+'/api/coverPreview?provider='+encodeURIComponent(c.provider||'')+'&id='+encodeURIComponent(c.id||'')+'&cover_url='+encodeURIComponent(c.cover_url);
    d.hasCoverOverride=true;
    d.saveCover={provider:c.provider||'', id:c.id||'', cover_url:c.cover_url};
    applied.push('封面');
  }
  renderPlayerView();
  setStatus('已按勾选字段载入候选，点击保存写入');
}
function scrapeFieldsHtml(vals){
  var defs=[['title','歌名'],['artist','歌手'],['album','专辑'],['year','年份'],['track','曲目号'],['disc','碟号']];
  var h='<div class="scrape-field-grid">';
  for(var i=0;i<defs.length;i++){
    var f=defs[i][0], label=defs[i][1], id='scField_'+f;
    var val=vals[f]||'';
    h+='<label class="scrape-field">'+esc(label)+'<span class="input-clear-wrap"><input type="text" id="'+id+'" value="'+esc(val)+'"><button type="button" class="input-clear-btn'+(val?' visible':'')+'" data-clear-for="'+id+'" title="清空'+esc(label)+'" aria-label="清空'+esc(label)+'"><i class="iconfont ri-close-line"></i></button></span></label>';
  }
  h+='</div>';
  return h;
}
function bindInputClearButtons(root){
  if(!root) return;
  var btns=root.querySelectorAll('.input-clear-btn');
  for(var i=0;i<btns.length;i++){
    (function(btn){
      var target=document.getElementById(btn.getAttribute('data-clear-for')||'');
      if(!target) return;
      function sync(){ btn.classList.toggle('visible', String(target.value||'').length>0); }
      target.addEventListener('input', sync);
      btn.onmousedown=function(ev){ if(ev) ev.preventDefault(); };
      btn.onclick=function(ev){
        if(ev){ ev.preventDefault(); ev.stopPropagation(); }
        target.value='';
        sync();
        try{ target.focus(); }catch(e){}
      };
      sync();
    })(btns[i]);
  }
}
function readScrapeModalFields(){
  var vals={};
  var fields=['title','artist','album','year','track','disc'];
  for(var i=0;i<fields.length;i++){ var el=document.getElementById('scField_'+fields[i]); vals[fields[i]]=el?el.value:''; }
  return vals;
}
function renderScrapeModalScaffold(context, vals, placeholderText, buttonLabel){
  var body=document.getElementById('scrapeModalBody');
  if(!body) return;
  var h='<div class="edit-path" title="'+esc(scrapeModalPath||'')+'"><b>完整路径</b>'+esc(scrapeModalPath||'')+'</div>';
  h+='<div class="muted" style="font-size:12px;margin-bottom:8px">修改用于刮削搜索的字段，然后点击下方按钮开始搜索。</div>';
  h+=scrapeFieldsHtml(vals);
  if(context==='player'){
    h+='<div class="fields" style="margin-top:4px"><label><input type="checkbox" id="scrapeLyricsOnly"'+(scrapeModalLyricsOnly?' checked':'')+'> 仅刮削歌词（只显示包含歌词的候选）</label><label><input type="checkbox" id="scrapeCoverOnly"'+(scrapeModalCoverOnly?' checked':'')+'> 仅刮削封面（只显示包含封面的候选）</label></div>';
  }
  h+='<div class="modal-actions" style="margin-top:8px;margin-bottom:10px"><button class="primary" id="scrapeRunBtn">'+esc(buttonLabel||'确认并开始刮削')+'</button><button type="button" class="danger hidden" id="scrapeStopBtn"><i class="iconfont ri-close-line"></i> 停止</button><span id="scrapeFieldHint" class="muted" style="font-size:12px"></span></div>';
  h+='<div id="scrapeModalList" class="scrape-results'+(context==='player'?' hidden':'')+'"><div class="muted" id="scrapeListPlaceholder">'+esc(placeholderText||'请确认字段后开始刮削')+'</div></div>';
  body.innerHTML=h;
  bindInputClearButtons(body);
  var runBtn=document.getElementById('scrapeRunBtn');
  if(runBtn) runBtn.onclick=function(){ fetchScrapeCandidates(); };
  var stopBtn=document.getElementById('scrapeStopBtn');
  if(stopBtn) stopBtn.onclick=function(){ stopScrapeCandidates(); };
  var lo=document.getElementById('scrapeLyricsOnly');
  if(lo) lo.onchange=function(){
    scrapeModalLyricsOnly=!!this.checked;
    if(scrapeModalLyricsOnly){
      scrapeModalCoverOnly=false;
      var co=document.getElementById('scrapeCoverOnly'); if(co) co.checked=false;
    }
    if(scrapeModalAllCandidates.length){ renderScrapeModalCandidates(); }
  };
  var co=document.getElementById('scrapeCoverOnly');
  if(co) co.onchange=function(){
    scrapeModalCoverOnly=!!this.checked;
    if(scrapeModalCoverOnly){
      scrapeModalLyricsOnly=false;
      var lo2=document.getElementById('scrapeLyricsOnly'); if(lo2) lo2.checked=false;
    }
    if(scrapeModalAllCandidates.length){ renderScrapeModalCandidates(); }
  };
}
function openScrapeResults(path, context, formValues, opts){
  if(!path) return;
  var lyricsOnly=!!(context==='player' && opts && opts.lyricsOnly);
  var coverOnly=!!(context==='player' && opts && opts.coverOnly);
  var modalTitle='刮削 - 修改字段后搜索';
  if(context==='player'){
    if(lyricsOnly) modalTitle='刮削歌词 - 修改字段后搜索';
    else if(coverOnly) modalTitle='刮削封面 - 修改字段后搜索';
  }else{
    modalTitle='刮削结果 - 选择后将填入编辑页';
  }
  // 同一首歌且上下文/刮削模式未变：保留表单与刮削结果，不清空、不自动重新刮削
  var sameSession = scrapeModalPath!=='' && scrapeModalPath===path && scrapeModalContext===context && scrapeModalLyricsOnly===lyricsOnly && scrapeModalCoverOnly===coverOnly;
  if(sameSession){
    openScrapeModal(modalTitle);
    return;
  }
  // 换了歌曲/上下文/刮削模式：重新赋值表单并清空刮削结果
  scrapeModalContext=context; scrapeModalPath=path; scrapeModalCandidates=[]; scrapeModalAllCandidates=[]; scrapeModalQuery=''; scrapeModalValues=Object.assign({}, formValues||{});
  scrapeModalLyricsOnly=lyricsOnly;
  scrapeModalCoverOnly=coverOnly;
  scrapeModalReqSeq++;
  openScrapeModal(modalTitle);
  if(context==='edit'){
    renderScrapeModalScaffold(context, scrapeModalValues, '', '重新刮削');
    fetchScrapeCandidates(true);
  }else{
    renderScrapeModalScaffold(context, scrapeModalValues, '请确认或修改刮削字段，然后点击“确认并开始刮削”', '确认并开始刮削');
  }
}
function renderScrapeModalCandidates(){
  var list=document.getElementById('scrapeModalList'); if(!list) return;
  var all=scrapeModalAllCandidates||[];
  var cands=[];
  for(var i=0;i<all.length;i++){
    if(scrapeModalContext==='player' && scrapeModalLyricsOnly && !String(all[i].lyrics||'').trim()) continue;
    if(scrapeModalContext==='player' && scrapeModalCoverOnly && !String(all[i].cover_url||'').trim()) continue;
    cands.push(all[i]);
  }
  scrapeModalCandidates=cands;
  list.classList.remove('hidden');
  if(!cands.length){
    if(scrapeModalJobRunning){ list.innerHTML=loadingHtml('正在等待高分候选结果...'); return; }
    var msg='未找到匹配候选（可修改上方字段后点击“重新刮削”重试）';
    if(scrapeModalContext==='player'&&scrapeModalLyricsOnly) msg='未找到包含歌词的候选（可修改上方字段后点击“重新刮削”重试）';
    else if(scrapeModalContext==='player'&&scrapeModalCoverOnly) msg='未找到包含封面的候选（可修改上方字段后点击“重新刮削”重试）';
    list.innerHTML='<div class="hist-empty"><i class="iconfont ri-music-2-fill"></i>'+esc(msg)+'</div>';
    return;
  }
  list.innerHTML='';
  var info=document.createElement('div'); info.className='muted'; info.style.fontSize='12px'; info.style.marginBottom='6px'; info.style.gridColumn='1/-1';
  var useTip='点击卡片整套使用，或点击卡片右上角编辑按钮勾选字段';
  var filterTip='';
  if(scrapeModalContext==='player'&&scrapeModalLyricsOnly){ useTip='点击卡片使用歌词，或点击右上角编辑按钮勾选字段'; filterTip='（仅显示有歌词）'; }
  else if(scrapeModalContext==='player'&&scrapeModalCoverOnly){ useTip='点击卡片使用封面，或点击右上角编辑按钮勾选字段'; filterTip='（仅显示有封面）'; }
  info.textContent='查询词：'+(scrapeModalQuery||'')+'；找到 '+cands.length+' 个候选'+filterTip+'，'+useTip+(scrapeModalJobRunning?'（仍在继续刮削其他数据源...）':'');
  list.appendChild(info);
  for(var idx=0;idx<cands.length;idx++){
    (function(ci){
      var c=cands[ci];
      var card=document.createElement('div'); card.className='cand-card'; card.setAttribute('data-index',String(ci));
      card.onclick=function(){ selectScrapeCandidate(ci); };
      var thumb=document.createElement('div'); thumb.className='thumb';
      if(c.cover_url){
        var img=document.createElement('img'); img.loading='lazy';
        img.src=base+'/api/coverPreview?provider='+encodeURIComponent(c.provider)+'&id='+encodeURIComponent(c.id||'')+'&cover_url='+encodeURIComponent(c.cover_url);
        img.alt='cover';
        img.onerror=function(){ thumb.innerHTML='<i class="iconfont ri-music-2-fill"></i>'; };
        thumb.appendChild(img);
      }else{ thumb.innerHTML='<i class="iconfont ri-music-2-fill"></i>'; }
      card.appendChild(thumb);
      var ct=document.createElement('div'); ct.className='ct'; ct.textContent=c.title||'(无标题)'; card.appendChild(ct);
      var ca=document.createElement('div'); ca.className='ca'; ca.textContent=(c.artist||'未知歌手')+(c.album?(' · '+c.album):''); card.appendChild(ca);
      var cl=document.createElement('div'); cl.className='cl '+(c.lyrics?'yes':'no'); cl.textContent=(c.lyrics?'有歌词':'无歌词')+' · '+(c.provider_label||c.provider||''); card.appendChild(cl);
      var editBtn=document.createElement('button');
      editBtn.type='button'; editBtn.className='cand-edit-btn'; editBtn.title='编辑候选元数据'; editBtn.setAttribute('aria-label','编辑候选元数据');
      editBtn.innerHTML='<i class="iconfont ri-edit-line"></i>';
      editBtn.onclick=function(ev){ if(ev){ ev.preventDefault(); ev.stopPropagation(); } openScrapeCandidateEditor(ci); };
      card.appendChild(editBtn);
      list.appendChild(card);
    })(idx);
  }
}
function stopScrapeCandidates(){
  var jobId=scrapeModalJobId;
  var stopBtn=document.getElementById('scrapeStopBtn');
  var runBtn=document.getElementById('scrapeRunBtn');
  var hint=document.getElementById('scrapeFieldHint');
  scrapeModalReqSeq++;
  scrapeModalJobRunning=false;
  scrapeModalJobId='';
  if(jobId){
    try{ api('/api/metadata/candidatesJob/cancel?id='+encodeURIComponent(jobId)).catch(function(){}); }catch(e){}
  }
  if(stopBtn){
    stopBtn.classList.add('hidden');
    stopBtn.disabled=false;
    stopBtn.innerHTML='<i class="iconfont ri-close-line"></i> 停止';
  }
  if(runBtn){ runBtn.disabled=false; runBtn.textContent='重新刮削'; }
  if(hint) hint.textContent='已停止刮削'+(scrapeModalAllCandidates.length?('，已找到 '+scrapeModalAllCandidates.length+' 个候选'):'');
  setStatus('刮削已停止');
  renderScrapeModalCandidates();
  showToast('已停止刮削');
}
function fetchScrapeCandidates(autoLabel){
  var path=scrapeModalPath;
  if(!path) return;
  var vals=readScrapeModalFields();
  scrapeModalValues=vals;
  if(scrapeModalJobId){
    try{ api('/api/metadata/candidatesJob/cancel?id='+encodeURIComponent(scrapeModalJobId)).catch(function(){}); }catch(e){}
    scrapeModalJobId='';
  }
  var seq=++scrapeModalReqSeq;
  scrapeModalCandidates=[]; scrapeModalAllCandidates=[]; scrapeModalQuery='';
  scrapeModalJobRunning=true;
  var list=document.getElementById('scrapeModalList');
  var runBtn=document.getElementById('scrapeRunBtn');
  var stopBtn=document.getElementById('scrapeStopBtn');
  var hint=document.getElementById('scrapeFieldHint');
  if(runBtn){ runBtn.disabled=true; runBtn.innerHTML='<span class="ma-spinner"></span> 刮削中...'; }
  if(stopBtn){ stopBtn.classList.remove('hidden'); stopBtn.disabled=false; stopBtn.innerHTML='<i class="iconfont ri-close-line"></i> 停止'; }
  if(hint) hint.textContent='正在并行搜索各数据源...';
  if(list){ list.classList.remove('hidden'); list.innerHTML=loadingHtml('刮削中...'); }
  var params=['path='+encodeURIComponent(path),'limit=10','lyrics=1','use_form=1'];
  var fields=['title','artist','album','year','track','disc'];
  for(var i=0;i<fields.length;i++){ params.push(fields[i]+'='+encodeURIComponent(vals[fields[i]]||'')); }
  function pollJob(after, failures){
    if(seq!==scrapeModalReqSeq) return;
    var modal=document.getElementById('scrapeModal');
    if(!modal || modal.classList.contains('hidden') || !scrapeModalJobId) return;
    api('/api/metadata/candidatesJob/status?id='+encodeURIComponent(scrapeModalJobId)+'&after='+after).then(function(r){
      return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });
    }).then(function(j){
      if(seq!==scrapeModalReqSeq) return;
      failures=0;
      var newItems=j.candidates||[];
      if(newItems.length){
        for(var n=0;n<newItems.length;n++){
          var c=newItems[n];
          var dup=false;
          for(var x=0;x<scrapeModalAllCandidates.length;x++){
            var o=scrapeModalAllCandidates[x];
            if(o.provider===c.provider && o.id===c.id && o.title===c.title && o.artist===c.artist){ dup=true; break; }
          }
          if(!dup) scrapeModalAllCandidates.push(c);
        }
        scrapeModalAllCandidates.sort(function(a,b){
          if((b.score||0)!==(a.score||0)) return (b.score||0)-(a.score||0);
          var ac=a.cover_url?1:0, bc=b.cover_url?1:0;
          if(bc!==ac) return bc-ac;
          return 0;
        });
        renderScrapeModalCandidates();
      }
      if(j.seq!==undefined) after=j.seq;
      if(j.running || !j.done){
        scrapeModalJobRunning=true;
        if(hint) hint.textContent='已找到 '+scrapeModalAllCandidates.length+' 个高分/候选结果，仍在继续刮削...';
        setTimeout(function(){ pollJob(after, 0); }, 350);
        return;
      }
      scrapeModalJobRunning=false;
      scrapeModalJobId='';
      if(stopBtn){ stopBtn.classList.add('hidden'); stopBtn.disabled=false; }
      if(j.canceled){
        if(hint) hint.textContent='刮削已停止'+(scrapeModalAllCandidates.length?('，已找到 '+scrapeModalAllCandidates.length+' 个候选'):'');
        setStatus('刮削已停止');
      }else{
        if(hint) hint.textContent='';
      }
      if(j.error && !scrapeModalAllCandidates.length){
        if(runBtn){ runBtn.disabled=false; runBtn.textContent='重新刮削'; }
        if(list) list.innerHTML='<div class="warn">刮削失败: '+esc(j.error)+'</div>';
        setStatus('刮削失败: '+j.error);
        return;
      }
      if(runBtn){ runBtn.disabled=false; runBtn.textContent='重新刮削'; }
      renderScrapeModalCandidates();
    }).catch(function(e){
      if(seq!==scrapeModalReqSeq) return;
      failures++;
      if(failures>5){
        scrapeModalJobRunning=false; scrapeModalJobId='';
        if(stopBtn){ stopBtn.classList.add('hidden'); stopBtn.disabled=false; }
        if(runBtn){ runBtn.disabled=false; runBtn.textContent='重新刮削'; }
        if(hint) hint.textContent='';
        if(list) list.innerHTML='<div class="warn">刮削失败: '+esc(e.message||e)+'</div>';
        setStatus('刮削失败: '+(e.message||e));
        return;
      }
      setTimeout(function(){ pollJob(after, failures); }, 800);
    });
  }
  api('/api/metadata/candidatesJob/start?'+params.join('&')).then(function(r){
    return r.json().then(function(j){ if(!r.ok || j.error) throw new Error(j.error||('HTTP '+r.status)); return j; });
  }).then(function(j){
    if(seq!==scrapeModalReqSeq) return;
    if(!j.id){ throw new Error(j.error||'刮削任务启动失败'); }
    scrapeModalJobId=j.id;
    scrapeModalQuery=j.query||'';
    pollJob(0, 0);
  }).catch(function(e){
    if(seq!==scrapeModalReqSeq) return;
    scrapeModalJobRunning=false;
    if(stopBtn){ stopBtn.classList.add('hidden'); stopBtn.disabled=false; }
    if(runBtn){ runBtn.disabled=false; runBtn.textContent='重新刮削'; }
    if(hint) hint.textContent='';
    if(list) list.innerHTML='<div class="warn">刮削失败: '+esc(e.message||e)+'</div>';
    setStatus('刮削失败: '+(e.message||e));
  });
}
function selectScrapeCandidate(idx){
  var c=scrapeModalCandidates[idx];
  if(!c) return;
  var ctx=scrapeModalContext;
  if(ctx==='edit'){
    editScrape=scrapeModalCandidates.slice(); editChosen=idx;
    closeScrapeModal();
    selectEditCandidate(idx, true);
  }else if(ctx==='player'){
    var onlyLyrics=scrapeModalLyricsOnly;
    var onlyCover=scrapeModalCoverOnly;
    closeScrapeModal();
    if(onlyLyrics){ applyPlayerLyricsCandidate(c); }
    else if(onlyCover){ applyPlayerCoverCandidate(c); }
    else { applyPlayerScrapeCandidate(c); }
  }
}
// ---------------- Player view ----------------
function getNeighborPath(p, delta){
  if(!visiblePaths || !visiblePaths.length) return null;
  var idx=visiblePaths.indexOf(p);
  if(idx<0) return null;
  var n=idx+delta;
  if(n<0 || n>=visiblePaths.length) return null;
  return visiblePaths[n];
}
var playerFromEdit = false;
var playerScrapeSavedPath = '';
function readEditFormTag(){
  var t={};
  var names=['title','artist','album','year','track','disc','lyrics'];
  for(var i=0;i<names.length;i++){
    var el=document.getElementById('ed_'+names[i]);
    if(el) t[names[i]]=el.value;
  }
  return t;
}
function renderPlayerStateView(contentHtml){
  var body=document.getElementById('playerBody'); if(!body) return;
  body.innerHTML='<div class="player-view"><div class="player-overlay"></div><button id="playerMinimizeBtn" class="player-min-btn" title="最小化到底部状态条" aria-label="最小化"><i class="iconfont ri-arrow-down-line"></i></button><div class="player-topbar"><button id="playerCloseBtn" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div><div class="player-state-box">'+contentHtml+'</div></div>';
  var cb=document.getElementById('playerCloseBtn'); if(cb) cb.onclick=function(){ closePlayer(); };
  var mbtn=document.getElementById('playerMinimizeBtn'); if(mbtn) mbtn.onclick=function(){ minimizePlayer(); };
}
function openPlayer(path, opts){
  if(!path) return;
  var seq=++playerSeq;
  playerFromEdit=!!(opts&&opts.fromEdit);
  playerOpen=true;
  isPlayerMode=true;
  playerSeeking=false;
  var pm=document.getElementById('playerModal');
  var wasHidden=!pm || pm.classList.contains('hidden');
  var wasMinimized=playerMinimized;
  /* 最小化状态下由底部状态条/播放列表切歌时保持最小化，不弹出全屏播放窗 */
  var stayMinimized=!!(opts&&opts.keepMinimized)&&wasMinimized;
  playerMinimized=stayMinimized;
  renderPlayerStateView('<div id="playerHint">'+loadingHtml('正在加载歌曲信息...')+'</div>');
  if(pm && !stayMinimized){
    if(wasHidden) resetModalDrag(document.getElementById('playerBody'));
    pm.classList.remove('hidden');
    raiseModalOverlay(pm);
  }
  updatePlaybar(); /* 大窗口展示时立即隐藏底部状态栏，两者互斥 */
  api('/api/song?path='+encodeURIComponent(path)).then(function(r){return r.json();}).then(function(j){
    if(seq!==playerSeq) return;
    if(j.error) throw new Error(j.error);
    var psong=Object.assign({}, j.song||{});
    var ptag=Object.assign({}, j.tag||{});
    var psources=j.sources||{};
    var coverSrcOverride=null;
    var hasCoverOverride=undefined;
    var saveCover=null;
    if(opts && opts.fromEdit && currentEditData && currentEditData.path===path){
      var ft=readEditFormTag();
      for(var k in ft){ if(Object.prototype.hasOwnProperty.call(ft,k)) ptag[k]=ft[k]; }
      psong.title=ptag.title||psong.title;
      psong.artist=ptag.artist||psong.artist;
      psong.album=ptag.album||psong.album;
      psong.year=ptag.year||psong.year;
      psong.track=ptag.track||psong.track;
      psong.disc=ptag.disc||psong.disc;
      psong.hasLyrics=!!String(ptag.lyrics||'').trim();
      if(editCoverFromCandidate && editCoverFromCandidate.cover_url){
        coverSrcOverride=base+'/api/coverPreview?provider='+encodeURIComponent(editCoverFromCandidate.provider)+'&id='+encodeURIComponent(editCoverFromCandidate.id||'')+'&cover_url='+encodeURIComponent(editCoverFromCandidate.cover_url);
        hasCoverOverride=true;
        saveCover={provider:editCoverFromCandidate.provider||'', id:editCoverFromCandidate.id||'', cover_url:editCoverFromCandidate.cover_url};
      }
    }
    playerData={path:path, song:psong, tag:ptag, sources:psources, coverSrc:coverSrcOverride, hasCoverOverride:hasCoverOverride, fromEdit:!!(opts&&opts.fromEdit), saveCover:saveCover, lyricOffset:getStoredLyricOffset(path), previewBitrate:(j&&j.preview_bitrate)||96, previewTranscoded:!!(j&&j.preview_transcoded)};
    capturePlayerBase(playerData);
    if(j.song) songCache[path]=j.song;
    sharedAudio.pause();
    audioRecoveryAttempts=0;
    lastAudioTime=0;
    currentAudioPath=path;
    sharedAudio.src=base+'/api/audio?path='+encodeURIComponent(path)+'&preview=1';
    sharedAudio.load();
    playerLoading=true;
    playerTab='lyrics';
    renderPlayerView();
    playQueueAdd(playerData);
    renderPlaylist();
    updatePlaybar();
    var pr=null;
    try{ pr=sharedAudio.play(); }catch(e){}
    if(pr && pr.catch){ pr.catch(function(e){ playerLoading=false; updatePlayerPlayBtn(); showPlayerError(e); }); }
  }).catch(function(e){
    if(seq!==playerSeq) return;
    var msg='加载歌曲失败: '+(e&&e.message?e.message:e);
    renderPlayerStateView('<div class="player-error-text">'+esc(msg)+'</div>');
    setStatus('播放失败: '+(e&&e.message?e.message:e));
  });
}
function deleteCurrentPlayerSong(p, btn){
  if(!p) p=(playerData&&playerData.path)||currentAudioPath;
  if(!p) return;
  var song=(playerData&&playerData.song)||songCache[p]||{};
  var name=song.title||p;
  appConfirm('确认将“'+name+'”移入回收站？\n可在操作历史中撤销恢复。',{title:'移入回收站',okText:'移入回收站'}).then(function(ok){
    if(!ok) return;
    var focusPath=pickSelectionBeforeDelete([p]);
    if(btn) btn.disabled=true;
    try{ sharedAudio.pause(); }catch(e){}
    setStatus('正在移入回收站...');
    api('/api/delete?path='+encodeURIComponent(p), {method:'POST'}).then(function(r){
      return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });
    }).then(function(j){
      var editOpen=!document.getElementById('modal').classList.contains('hidden');
      if(editOpen && currentEditData && currentEditData.path===p){ playerScrapeSavedPath=''; closeModal(); }
      playerScrapeSavedPath='';
      closePlayer();
      applyDeletedPaths([p]);
      if(focusPath){ selectCard(focusPath, true); } else { selectCard('', false); }
      setStatus('已移入回收站: '+p);
      showToast('已移入回收站');
    }).catch(function(e){
      if(btn) btn.disabled=false;
      setStatus('删除失败: '+(e.message||e));
      appAlert('删除失败: '+(e.message||e));
    });
  });
}
function closePlayer(){
  playerSeq++;
  try{ sharedAudio.pause(); sharedAudio.removeAttribute('src'); sharedAudio.load(); }catch(e){}
  var pm=document.getElementById('playerModal');
  if(pm){
    resetModalDrag(document.getElementById('playerBody'));
    pm.classList.add('hidden');
  }
  var body=document.getElementById('playerBody'); if(body) body.innerHTML='';
  playerOpen=false;
  playerLoading=false;
  playerSeeking=false;
  audioRecoveryAttempts=0;
  lastAudioTime=0;
  isPlayerMode=false;
  playerMinimized=false;
  var bar=document.getElementById('playbar'); if(bar) bar.classList.add('hidden');
  var restore=document.getElementById('pbRestoreBtn'); if(restore) restore.classList.add('hidden');
  togglePlaylistPanel(false);
  currentAudioPath='';
  var savedPath=playerScrapeSavedPath;
  playerScrapeSavedPath='';
  var editOpen=!document.getElementById('modal').classList.contains('hidden');
  if(savedPath && editOpen && currentEditData && currentEditData.path===savedPath){
    refreshEditAfterPlayerScrape(savedPath);
  }
}
function refreshEditAfterPlayerScrape(path){
  editDraft=null; editScrape=null; editChosen=-1; editCoverFromCandidate=null;
  api('/api/song?path='+encodeURIComponent(path)).then(function(r){return r.json();}).then(function(j){
    if(j.error) throw new Error(j.error);
    var s=j.song||{};
    songCache[path]=s;
    currentEditData={path:path, song:s, tag:j.tag||{}, sources:j.sources||{}};
    if(!document.getElementById('modal').classList.contains('hidden') && currentEditData.path===path){
      renderEditModal(path, s, j.tag||{}, false);
    }
  }).catch(function(e){ setStatus('刷新编辑表单失败: '+(e&&e.message?e.message:e)); });
}
// ---- 底部播放状态条 / 右侧播放列表 ----
var playerMinimized=false;
var playQueue=[];
var playlistOpen=false;
function playQueueAdd(data){
  var s=data.song||{}, tag=data.tag||{};
  for(var i=0;i<playQueue.length;i++){ if(playQueue[i].path===data.path) return; }
  playQueue.push({path:data.path, title:tag.title||s.title||'(无标题)', artist:tag.artist||s.artist||'未知歌手', album:tag.album||s.album||'', duration:s.duration||0, hasCover:!!s.hasCover, coverSrc:data.coverSrc||null});
}
function renderPlaylist(){
  var countEl=document.getElementById('playlistCount');
  if(countEl) countEl.textContent=String(playQueue.length);
  var list=document.getElementById('playlistList');
  if(!list) return;
  if(!playQueue.length){ list.innerHTML='<div class="playlist-empty">暂无歌曲，播放后歌曲会自动加入列表</div>'; return; }
  var html='';
  for(var i=0;i<playQueue.length;i++){
    var it=playQueue[i];
    var active=(playerData && playerData.path===it.path);
    var cover=it.coverSrc||(base+'/api/cover?path='+encodeURIComponent(it.path));
    html+='<div class="playlist-row'+(active?' active':'')+'" data-path="'+esc(it.path)+'">';
    html+='<div class="pl-cover">'+(it.hasCover?('<img src="'+esc(cover)+'" alt="cover" loading="lazy">'):'<i class="iconfont ri-music-2-fill"></i>')+'</div>';
    html+='<div class="pl-main"><div class="pl-title">'+esc(it.title)+'</div><div class="pl-sub">'+esc(it.artist)+(it.album?(' · '+esc(it.album)):'')+'</div></div>';
    if(active) html+='<span class="pl-playing"><i class="iconfont ri-play-fill"></i></span>';
    html+='<span class="pl-dur">'+fmtAudioTime(it.duration)+'</span>';
    html+='</div>';
  }
  list.innerHTML=html;
}
function togglePlaylistPanel(force){
  var panel=document.getElementById('playlistPanel');
  if(!panel) return;
  var open=(force===undefined)?!playlistOpen:!!force;
  playlistOpen=open;
  if(open){ renderPlaylist(); panel.classList.remove('hidden'); }
  else{ panel.classList.add('hidden'); }
  var btn=document.getElementById('pbPlaylistBtn');
  if(btn) btn.setAttribute('aria-pressed',open?'true':'false');
}
function updatePlaybar(){
  var bar=document.getElementById('playbar');
  if(!bar) return;
  /* 互斥：全屏播放窗展示时隐藏底部状态栏，只在最小化（或无播放窗）时显示状态栏 */
  if(playerOpen && !playerMinimized){ bar.classList.add('hidden'); return; }
  if(!currentAudioPath && !playerOpen && !playerLoading){ bar.classList.add('hidden'); return; }
  bar.classList.remove('hidden');
  var data=playerData||{};
  var s=data.song||{}, tag=data.tag||{};
  var title=tag.title||s.title||'(无标题)';
  var artist=tag.artist||(s.unknownArtist?'未知歌手':(s.artist||'未知歌手'));
  var album=tag.album||s.album||'';
  var hasCover=(data.hasCoverOverride!==undefined)?!!data.hasCoverOverride:!!s.hasCover;
  var coverSrc=data.coverSrc||(base+'/api/cover?path='+encodeURIComponent(data.path||currentAudioPath)+'&t='+(s.updated||Date.now()));
  var coverEl=document.getElementById('pbCover');
  if(coverEl) coverEl.innerHTML=(hasCover&&data.path)?('<img src="'+esc(coverSrc)+'" alt="cover" loading="lazy">'):'<i class="iconfont ri-music-2-fill"></i>';
  var t=document.getElementById('pbTitle'); if(t) t.textContent=title;
  var sub=document.getElementById('pbSub'); if(sub) sub.textContent=artist+(album?(' · '+album):'');
  var playBtn=document.getElementById('pbPlayBtn');
  if(playBtn){
    playBtn.classList.toggle('loading', !!playerLoading);
    playBtn.disabled=!!playerLoading;
    playBtn.innerHTML=playerLoading?'':(sharedAudio.paused?'<i class="iconfont ri-play-fill"></i>':'<i class="iconfont ri-pause-fill"></i>');
  }
  var cur=data.path||currentAudioPath;
  var pbPrev=document.getElementById('pbPrev'), pbNext=document.getElementById('pbNext');
  if(pbPrev) pbPrev.disabled=!getNeighborPath(cur,-1);
  if(pbNext) pbNext.disabled=!getNeighborPath(cur,1);
  var restore=document.getElementById('pbRestoreBtn');
  if(restore) restore.classList.toggle('hidden', !playerMinimized);
}
function minimizePlayer(){
  playerMinimized=true;
  var pm=document.getElementById('playerModal');
  if(pm) pm.classList.add('hidden');
  updatePlaybar();
  setStatus('播放窗口已最小化，可在底部状态条恢复');
}
function restorePlayer(){
  playerMinimized=false;
  var pm=document.getElementById('playerModal');
  if(pm){ pm.classList.remove('hidden'); raiseModalOverlay(pm); }
  updatePlaybar();
}
function initPlaybar(){
  var pbPlay=document.getElementById('pbPlayBtn');
  if(pbPlay) pbPlay.onclick=function(){ togglePlayerPlay(); };
  var pbPrev=document.getElementById('pbPrev');
  if(pbPrev) pbPrev.onclick=function(){ var np=getNeighborPath((playerData&&playerData.path)||currentAudioPath,-1); if(np) switchPlayerSong(np, true); };
  var pbNext=document.getElementById('pbNext');
  if(pbNext) pbNext.onclick=function(){ var np=getNeighborPath((playerData&&playerData.path)||currentAudioPath,1); if(np) switchPlayerSong(np, true); };
  var pbRestore=document.getElementById('pbRestoreBtn');
  if(pbRestore) pbRestore.onclick=function(){ restorePlayer(); };
  var pbClose=document.getElementById('pbCloseBtn');
  if(pbClose) pbClose.onclick=function(){ closePlayer(); };
  var pbList=document.getElementById('pbPlaylistBtn');
  if(pbList) pbList.onclick=function(){ togglePlaylistPanel(); };
  var plRefresh=document.getElementById('playlistRefreshBtn');
  if(plRefresh) plRefresh.onclick=function(){ renderPlaylist(); };
  var plClear=document.getElementById('playlistClearBtn');
  if(plClear) plClear.onclick=function(){ playQueue=[]; renderPlaylist(); };
  var plClose=document.getElementById('playlistCloseBtn');
  if(plClose) plClose.onclick=function(){ togglePlaylistPanel(false); };
  var plList=document.getElementById('playlistList');
  if(plList) plList.onclick=function(ev){
    var row=ev.target;
    while(row && row!==plList && !(row.classList && row.classList.contains('playlist-row'))) row=row.parentNode;
    if(!row || row===plList) return;
    var p=row.getAttribute('data-path');
    if(p) switchPlayerSong(p, true);
  };
  updatePlaybar();
}
initPlaybar();
function renderPlayerView(){
  if(!playerData) return;
  var data=playerData, s=data.song||{}, tag=data.tag||{}, sources=data.sources||{};
  var title=tag.title||s.title||'(无标题)';
  var artist=tag.artist||(s.unknownArtist?'未知歌手':(s.artist||'未知歌手'));
  var album=tag.album||s.album||'未知专辑';
  var hasCover=(data.hasCoverOverride!==undefined)?!!data.hasCoverOverride:!!s.hasCover;
  var coverSrc=data.coverSrc||(base+'/api/cover?path='+encodeURIComponent(data.path)+'&t='+(s.updated||Date.now()));
  var bgStyle = hasCover ? "background-image:url('" + esc(coverSrc) + "')" : '';
  var bgClass=hasCover?'player-bg':'player-bg fallback';
  var fmt=(s.format||'').toUpperCase();
  var lyricsText=String(tag.lyrics||'');
  playerLyrics=parseLyricsForView(lyricsText);
  playerLyricActive=-1;
  playerLyricManualScrollTs=0;
  playerLyricAutoScrolling=false;
  clearTimeout(playerLyricAutoScrollTimer); playerLyricAutoScrollTimer=null;
  var html='<div class="player-view">';
  html+='<div class="'+bgClass+'" style="'+bgStyle+'"></div><div class="player-overlay"></div>';
  var lyricOff=Number(data.lyricOffset)||0;
  var hasTimedLyrics=playerLyrics.length>0 && playerLyrics[0].time!==null;
  var canSavePlayer=!!(data.scrapeCandidate || data.fromEdit || (lyricOff!==0 && hasTimedLyrics));
  html+='<button id="playerMinimizeBtn" class="player-min-btn" title="最小化到底部状态条" aria-label="最小化"><i class="iconfont ri-arrow-down-line"></i></button><div class="player-topbar"><button id="playerScrapeBtn"><i class="iconfont ri-magic-line"></i> 刮削</button><button id="playerFnFavBtn" class="fn-player-fav'+(fnIsFavorite(data.path)?' active':'')+'" title="收藏 / 取消收藏到飞牛音乐">'+(fnIsFavorite(data.path)?'♥ 已收藏':'♡ 收藏')+'</button>'+'<button id="playerDeleteBtn" class="player-delete-btn" title="删除当前音频文件"><i class="iconfont ri-delete-bin-line"></i> 删除</button>'+(canSavePlayer?'<button id="playerSaveBtn" class="save-scrape"><i class="iconfont ri-save-line"></i> 保存</button><button id="playerCancelBtn" class="player-cancel-btn" title="取消已加载的数据并恢复之前的内容"><i class="iconfont ri-rotate-ccw-line"></i> 取消</button>':'')+'<button id="playerCloseBtn" title="关闭" aria-label="关闭"><i class="iconfont ri-close-line"></i></button></div>';
  html+='<div class="player-content"><div class="player-left">';
  html+='<div class="player-cover">'+(hasCover?('<img id="playerCoverImg" src="'+esc(coverSrc)+'" alt="cover">'):'<span><i class="iconfont ri-music-2-fill"></i></span>')+'</div>';
  html+='<div class="player-title">'+esc(title)+'</div><div class="player-sub">'+esc(artist)+' · '+esc(album)+'</div>';
  html+='<div class="player-badges"><span class="player-badge">'+esc(fmt||'AUDIO')+'</span>'+'<span class="player-badge">'+(data.previewTranscoded===false?'原声音频':((data.previewBitrate||96)+'kbps 播放'))+'</span><span class="player-badge">'+(hasCover?'有封面':'无封面')+'</span><span class="player-badge">'+(s.hasLyrics?'有歌词':'无歌词')+'</span><span class="player-badge fn-player-fav-badge" id="fnPlayerFavBadge">'+(fnIsFavorite(data.path)?'飞牛已收藏':'飞牛未收藏')+'</span></div>';
  html+='<div class="player-progress"><input type="range" id="playerSeek" min="0" max="1000" step="1" value="0"><div class="player-times"><span id="playerCur">00:00</span><span id="playerDur">00:00</span></div></div>';
  var prevPath=getNeighborPath(data.path,-1), nextPath=getNeighborPath(data.path,1);
  html+='<div class="player-controls">'
    +'<button id="playerPrev" title="上一首" '+(prevPath?'':'disabled')+'><i class="iconfont ri-skip-back-fill"></i></button>'
    +'<button id="playerRew" title="后退 10 秒"><i class="iconfont ri-replay-10-line"></i></button>'
    +'<button id="playerPlayBtn" class="play-btn" title="播放/暂停"><i class="iconfont ri-play-fill"></i></button>'
    +'<button id="playerFwd" title="前进 10 秒"><i class="iconfont ri-forward-10-line"></i></button>'
    +'<button id="playerNext" title="下一首" '+(nextPath?'':'disabled')+'><i class="iconfont ri-skip-forward-fill"></i></button>'
    +'<span class="player-volume"><i class="iconfont ri-volume-up-line"></i> <input type="range" id="playerVol" min="0" max="1" step="0.05" value="'+esc(String(sharedAudio.volume))+'"></span>'
    +'</div>';
  var playerHintText=previewBitrateLabel();
  if(data.scrapeCandidate){
    if(data.lyricsOnlyScrape){ playerHintText='已载入歌词候选：'+esc(tag.title||'')+' - '+esc(tag.artist||'')+'，点击右上角“保存”写入歌词'; }
    else if(data.coverOnlyScrape){ playerHintText='已载入封面候选：'+esc(tag.title||'')+' - '+esc(tag.artist||'')+'，点击右上角“保存”写入封面'; }
    else { playerHintText='已载入刮削候选：'+esc(tag.title||'')+' - '+esc(tag.artist||'')+'，点击右上角“保存”写入文件'; }
  }
  else if(data.fromEdit){ playerHintText='当前显示编辑页中尚未保存的内容，点击右上角“保存”写入文件'; }
  else if(lyricOff!==0 && hasTimedLyrics){ playerHintText='歌词时间已调整 '+(lyricOff>0?'+':'')+lyricOff.toFixed(1)+' 秒，点击右上角“保存”写入歌词文件'; }
  html+='<div class="player-hint" id="playerHint">'+playerHintText+'</div>';
  html+='</div>'; // player-left
  html+='<div class="player-right">';
  html+='<div class="player-tabs"><button id="tabLyricsBtn" class="active"><i class="iconfont ri-file-text-line"></i> 歌词</button><button id="tabTagsBtn"><i class="iconfont ri-price-tag-3-line"></i> 标签</button></div>';
  html+='<div class="player-lyric-area">';
  html+='<div id="playerLyrics" class="player-lyrics"></div>';
  if(hasTimedLyrics){ html+='<div class="player-lyric-tools"><button id="playerLyricEarlierBtn" title="歌词延后 0.5 秒" aria-label="歌词延后 0.5 秒"><i class="iconfont ri-arrow-up-line"></i></button><button id="playerLyricLaterBtn" title="歌词提前 0.5 秒" aria-label="歌词提前 0.5 秒"><i class="iconfont ri-arrow-down-line"></i></button><span class="player-lyric-offset-label" id="playerLyricOffsetLabel"></span></div>'; }
  html+='</div>';
  html+='<div id="playerTags" class="player-tags hidden"></div>';
  html+='</div></div></div>';
  document.getElementById('playerBody').innerHTML=html;
  // lyrics lines
  var lv=document.getElementById('playerLyrics');
  if(hasTimedLyrics) lv.classList.add('has-timed');
  if(!playerLyrics.length){
    lv.innerHTML='<div class="muted">暂无歌词（可在编辑页手动填写或刮削获取）</div>';
  }else{
    for(var i=0;i<playerLyrics.length;i++){
      var ln=document.createElement('div');
      ln.className='player-line'+(playerLyrics[i].time!==null?' timed':'');
      ln.textContent=playerLyrics[i].text||'♪';
      if(playerLyrics[i].time!==null){ ln.setAttribute('data-time',String(playerLyrics[i].time)); }
      lv.appendChild(ln);
    }
    // 记录用户手动滚动：暂停“拉回当前行”，用户滑回当前行附近时恢复自动跟随
    if(playerLyrics.length && playerLyrics[0].time!==null){
      lv.addEventListener('scroll', function(){
        if(playerLyricAutoScrolling) return;
        var target=playerLyricCenterScrollTarget();
        if(target>=0 && Math.abs(lv.scrollTop-target)<=Math.max(60, lv.clientHeight*0.25)){
          playerLyricManualScrollTs=0; // 用户已滑回当前播放行附近，恢复自动跟随
          return;
        }
        playerLyricManualScrollTs=Date.now();
      }, {passive:true});
    }
  }
  // tags panel
  var tv=document.getElementById('playerTags');
  var rows=[];
  function tr(k,v,full){ rows.push('<div class="player-tag'+(full?' full':'')+'"><div class="k">'+esc(k)+'</div><div class="v">'+esc(v==null||v===''?'-':String(v))+'</div></div>'); }
  tr('标题',tag.title||s.title); tr('歌手',tag.artist||(s.unknownArtist?'未知歌手':s.artist)); tr('专辑',tag.album||s.album); tr('年份',tag.year||s.year); tr('曲目号',tag.track||s.track); tr('碟号',tag.disc||s.disc);
  tr('格式',fmt); tr('时长',fmtAudioTime(isFinite(sharedAudio.duration)&&sharedAudio.duration>0?sharedAudio.duration:(s.duration||0)), false);
  tr('文件大小',fmtBytes(s.size)); tr('文件路径',s.path||data.path); tr('更新时间',s.updated?new Date(s.updated*1000).toLocaleString():'-');
  tr('封面',hasCover?('有'+(tag.coverMime?(' · '+tag.coverMime):'')+(tag.cover?(' · '+fmtBytes(tag.cover)):'')):'无');
  if(lyricsText){ tr('歌词全文',lyricsText,true); }
  tv.innerHTML=rows.join('');
  // events
  document.getElementById('playerCloseBtn').onclick=function(){ closePlayer(); };
  var pMinBtn=document.getElementById('playerMinimizeBtn');
  if(pMinBtn) pMinBtn.onclick=function(){ minimizePlayer(); };
  var pScrape=document.getElementById('playerScrapeBtn');
  if(pScrape) pScrape.onclick=function(){ scrapeIntoPlayer('all'); };
  var pScrapeLyrics=document.getElementById('playerScrapeLyricsBtn');
  if(pScrapeLyrics) pScrapeLyrics.onclick=function(){ scrapeIntoPlayer('lyrics'); };
  var pScrapeCover=document.getElementById('playerScrapeCoverBtn');
  if(pScrapeCover) pScrapeCover.onclick=function(){ scrapeIntoPlayer('cover'); };
  var pSaveBtn=document.getElementById('playerSaveBtn');
  if(pSaveBtn) pSaveBtn.onclick=function(){ savePlayerData(); };
  var pCancelBtn=document.getElementById('playerCancelBtn');
  if(pCancelBtn) pCancelBtn.onclick=function(){ cancelPlayerPendingData(); };
  var pFnFavBtn=document.getElementById('playerFnFavBtn');
  if(pFnFavBtn) pFnFavBtn.onclick=function(){ toggleFnFavorite(data.path); };
  var pDelBtn=document.getElementById('playerDeleteBtn');
  if(pDelBtn) pDelBtn.onclick=function(){ deleteCurrentPlayerSong(data.path, pDelBtn); };
  var pEarlier=document.getElementById('playerLyricEarlierBtn');
  if(pEarlier) pEarlier.onclick=function(){ adjustPlayerLyricOffset(0.5); };
  var pLater=document.getElementById('playerLyricLaterBtn');
  if(pLater) pLater.onclick=function(){ adjustPlayerLyricOffset(-0.5); };
  updatePlayerLyricOffsetUI();
  refreshFnFavoriteUI();
  document.getElementById('tabLyricsBtn').onclick=function(){ setPlayerTab('lyrics'); };
  document.getElementById('tabTagsBtn').onclick=function(){ setPlayerTab('tags'); };
  document.getElementById('playerPrev').onclick=function(){ if(prevPath) switchPlayerSong(prevPath); };
  document.getElementById('playerNext').onclick=function(){ if(nextPath) switchPlayerSong(nextPath); };
  document.getElementById('playerPlayBtn').onclick=function(){ togglePlayerPlay(); };
  document.getElementById('playerRew').onclick=function(){ seekPlayerBy(-10); };
  document.getElementById('playerFwd').onclick=function(){ seekPlayerBy(10); };
  var vol=document.getElementById('playerVol'); if(vol){ vol.oninput=function(){ sharedAudio.volume=parseFloat(this.value); }; }
  var seek=document.getElementById('playerSeek');
  if(seek){
    var commitSeek=function(){
      if(!playerSeeking) return;
      var dur=playerDuration();
      if(dur>0){ try{ sharedAudio.currentTime=(parseFloat(seek.value)/1000)*dur; }catch(e){} }
      playerSeeking=false;
      updatePlayerProgress();
      updatePlayerLyricHighlight(true);
    };
    seek.oninput=function(){ playerSeeking=true; this.style.setProperty('--seek-pct',(parseFloat(this.value)/10).toFixed(2)+'%'); var dur=playerDuration(); if(dur>0){ var t=(parseFloat(this.value)/1000)*dur; var cur=document.getElementById('playerCur'); if(cur) cur.textContent=fmtAudioTime(t); } };
    seek.onchange=commitSeek;
    seek.addEventListener('pointerup', function(){ setTimeout(commitSeek,0); });
    seek.addEventListener('touchend', function(){ setTimeout(commitSeek,0); }, {passive:true});
    seek.addEventListener('pointercancel', function(){ setTimeout(commitSeek,0); });
  }
  lv.onclick=function(ev){
    var el=ev.target;
    while(el && el!==lv && !(el.classList && el.classList.contains('player-line'))){ el=el.parentNode; }
    if(!el || el===lv) return;
    var t=el.getAttribute('data-time');
    if(t===null) return;
    var lyrOff=(playerData&&Number(playerData.lyricOffset))||0;
    try{ sharedAudio.currentTime=Math.max(0,parseFloat(t)+lyrOff); }catch(e){}
    updatePlayerProgress(); updatePlayerLyricHighlight(true);
    if(sharedAudio.paused){
      playerLoading=true;
      updatePlayerPlayBtn();
      var pr=null;
      try{ pr=sharedAudio.play(); }catch(e){ playerLoading=false; updatePlayerPlayBtn(); showPlayerError(e); return; }
      if(pr && pr.catch){ pr.catch(function(e){ playerLoading=false; updatePlayerPlayBtn(); showPlayerError(e); }); }
    }
  };
  setPlayerTab(playerTab);
  updatePlayerProgress();
  updatePlayerPlayBtn();
  updatePlayerLyricHighlight(true);
}
function previewBitrateLabel(){ if(playerData&&playerData.previewTranscoded===false){ return '正在直接播放原始音频（该格式未勾选转码，无压缩处理）'; } var b=(playerData&&playerData.previewBitrate)||96; return '播放使用 '+b+'kbps 压缩流（自动缓存加速，不修改原始音频）'; }
function getStoredLyricOffsets(){
  try{
    var raw=window.localStorage?window.localStorage.getItem('ma_player_lyric_offsets_v1'):'';
    if(!raw) return {};
    var obj=JSON.parse(raw);
    return (obj && typeof obj==='object')?obj:{};
  }catch(e){ return {}; }
}
function getStoredLyricOffset(path){
  if(!path) return 0;
  var map=getStoredLyricOffsets();
  var v=Number(map[path]||0);
  return isFinite(v)?v:0;
}
function saveStoredLyricOffset(path,val){
  if(!path) return;
  try{
    if(!window.localStorage) return;
    var map=getStoredLyricOffsets();
    if(!val) delete map[path]; else map[path]=val;
    window.localStorage.setItem('ma_player_lyric_offsets_v1',JSON.stringify(map));
  }catch(e){}
}
function updatePlayerLyricOffsetUI(){
  var off=(playerData&&Number(playerData.lyricOffset))||0;
  var label=document.getElementById('playerLyricOffsetLabel');
  if(label) label.textContent=(off===0)?'':((off>0?'+':'')+off.toFixed(1)+'s');
  var earlier=document.getElementById('playerLyricEarlierBtn');
  var later=document.getElementById('playerLyricLaterBtn');
  if(earlier) earlier.title='歌词延后 0.5 秒'+(off!==0?('（当前偏移 '+(off>0?'+':'')+off.toFixed(1)+' 秒）'):'');
  if(later) later.title='歌词提前 0.5 秒'+(off!==0?('（当前偏移 '+(off>0?'+':'')+off.toFixed(1)+' 秒）'):'');
}
function refreshPlayerSaveButtons(){
  var d=playerData; if(!d) return;
  var timed=playerLyrics.length>0 && playerLyrics[0].time!==null;
  var show=!!(d.scrapeCandidate || d.fromEdit || ((Number(d.lyricOffset)||0)!==0 && timed));
  var save=document.getElementById('playerSaveBtn');
  var cancel=document.getElementById('playerCancelBtn');
  var close=document.getElementById('playerCloseBtn');
  if(show && !save){
    if(!close || !close.parentNode) return;
    var s=document.createElement('button'); s.id='playerSaveBtn'; s.className='save-scrape';
    s.innerHTML='<i class="iconfont ri-save-line"></i> 保存';
    var c=document.createElement('button'); c.id='playerCancelBtn'; c.className='player-cancel-btn';
    c.title='取消歌词时间调整并恢复原歌词'; c.innerHTML='<i class="iconfont ri-rotate-ccw-line"></i> 取消';
    close.parentNode.insertBefore(s, close);
    close.parentNode.insertBefore(c, close);
    s.onclick=function(){ savePlayerData(); };
    c.onclick=function(){ cancelPlayerPendingData(); };
  } else if(!show){
    if(save && save.parentNode) save.parentNode.removeChild(save);
    if(cancel && cancel.parentNode) cancel.parentNode.removeChild(cancel);
  }
}
function adjustPlayerLyricOffset(delta){
  if(!playerData) return;
  var cur=Number(playerData.lyricOffset)||0;
  var next=Math.round((cur+delta)*10)/10;
  if(next>30) next=30;
  if(next<-30) next=-30;
  playerData.lyricOffset=next;
  saveStoredLyricOffset(playerData.path,next);
  updatePlayerLyricOffsetUI();
  updatePlayerLyricHighlight(true);
  refreshPlayerSaveButtons();
  var h=document.getElementById('playerHint');
  if(h && !playerData.scrapeCandidate && !playerData.fromEdit && playerLyrics.length && playerLyrics[0].time!==null){
    h.textContent=(next===0)?previewBitrateLabel():('歌词时间已调整 '+(next>0?'+':'')+next.toFixed(1)+' 秒，点击右上角“保存”写入歌词文件');
  }
  showToast('歌词已'+(delta<0?'提前':'延后')+' 0.5 秒（当前偏移 '+(next>0?'+':'')+next.toFixed(1)+' 秒）');
}
function playerDuration(){
  var d=Number(sharedAudio.duration);
  if(isFinite(d) && d>0) return d;
  if(playerData && playerData.song){
    var sd=Number(playerData.song.duration);
    if(isFinite(sd) && sd>0) return sd;
  }
  if(playerData && playerData.tag){
    var td=Number(playerData.tag.duration);
    if(isFinite(td) && td>0) return td;
  }
  return 0;
}
function setPlayerTab(tab){
  playerTab=tab;
  var lb=document.getElementById('tabLyricsBtn'), tb=document.getElementById('tabTagsBtn');
  var lv=document.getElementById('playerLyrics'), tv=document.getElementById('playerTags');
  var lt=document.querySelector('.player-lyric-tools');
  var la=document.querySelector('.player-lyric-area');
  if(lb) lb.classList.toggle('active', tab==='lyrics');
  if(tb) tb.classList.toggle('active', tab==='tags');
  if(lv) lv.classList.toggle('hidden', tab!=='lyrics');
  if(tv) tv.classList.toggle('hidden', tab!=='tags');
  if(lt) lt.classList.toggle('hidden', tab!=='lyrics');
  if(la) la.classList.toggle('hidden', tab!=='lyrics');
  if(tab==='lyrics') updatePlayerLyricHighlight(true);
}
function updatePlayerProgress(){
  var cur=sharedAudio.currentTime||0;
  var dur=playerDuration();
  var curEl=document.getElementById('playerCur'), durEl=document.getElementById('playerDur');
  if(curEl) curEl.textContent=fmtAudioTime(cur);
  if(durEl) durEl.textContent=fmtAudioTime(dur);
  if(!playerSeeking){ var seek=document.getElementById('playerSeek'); if(seek){ var pct=dur>0?Math.max(0,Math.min(100,cur/dur*100)):0; seek.value=String(Math.round(pct*10)); seek.style.setProperty('--seek-pct',pct.toFixed(2)+'%'); } }
}
function updatePlayerPlayBtn(){
  updatePlaybar();
  var btn=document.getElementById('playerPlayBtn');
  if(!btn) return;
  btn.classList.toggle('loading', !!playerLoading);
  btn.disabled=!!playerLoading;
  if(playerLoading){ btn.innerHTML=''; return; }
  btn.innerHTML=sharedAudio.paused?'<i class="iconfont ri-play-fill"></i>':'<i class="iconfont ri-pause-fill"></i>';
}
var currentAudioPath = '';
function recoverPlayerAudio(){
  if(!currentAudioPath) return;
  if(audioRecoveryAttempts>=2){ return; }
  audioRecoveryAttempts++;
  var t=(isFinite(sharedAudio.currentTime)&&sharedAudio.currentTime>0)?sharedAudio.currentTime:lastAudioTime;
  if(t<0) t=0;
  playerLoading=true;
  updatePlayerPlayBtn();
  var h=document.getElementById('playerHint'); if(h) h.textContent='音频连接中断，正在恢复播放...';
  var url=base+'/api/audio?path='+encodeURIComponent(currentAudioPath)+'&preview=1&_r='+Date.now();
  var resumed=false;
  function resumePlayback(){
    if(resumed) return; resumed=true;
    try{ if(t>0) sharedAudio.currentTime=t; }catch(e){}
    var pr=null;
    try{ pr=sharedAudio.play(); }catch(e){ playerLoading=false; updatePlayerPlayBtn(); showPlayerError(e); return; }
    if(pr && pr.catch){ pr.catch(function(e){ playerLoading=false; updatePlayerPlayBtn(); showPlayerError(e); }); }
  }
  function onReady(){
    sharedAudio.removeEventListener('loadedmetadata', onReady);
    sharedAudio.removeEventListener('canplay', onReady);
    resumePlayback();
  }
  sharedAudio.addEventListener('loadedmetadata', onReady);
  sharedAudio.addEventListener('canplay', onReady);
  sharedAudio.src=url;
  sharedAudio.load();
  setTimeout(resumePlayback, 1500);
}
function showPlayerError(e){
  var h=document.getElementById('playerHint');
  var fallback='播放失败: '+(e&&e.message?e.message:e);
  if(h) h.textContent=fallback;
  if(!currentAudioPath) return;
  api('/api/audioError?path='+encodeURIComponent(currentAudioPath)).then(function(r){return r.json();}).then(function(j){
    if(j && j.error){ var h2=document.getElementById('playerHint'); if(h2) h2.textContent='播放失败: '+j.error; }
  }).catch(function(){});
}
function togglePlayerPlay(){
  if(sharedAudio.paused){
    playerLoading=true;
    updatePlayerPlayBtn();
    var pr=null;
    try{ pr=sharedAudio.play(); }catch(e){ playerLoading=false; updatePlayerPlayBtn(); showPlayerError(e); return; }
    if(pr && pr.catch){ pr.catch(function(e){ playerLoading=false; updatePlayerPlayBtn(); showPlayerError(e); }); }
  }else{
    sharedAudio.pause();
    playerLoading=false;
    updatePlayerPlayBtn();
  }
}
function seekPlayerBy(delta){
  var dur=playerDuration();
  var t=(sharedAudio.currentTime||0)+delta;
  if(t<0) t=0;
  if(dur>0 && t>dur) t=dur;
  try{ sharedAudio.currentTime=t; }catch(e){}
  updatePlayerProgress(); updatePlayerLyricHighlight(true);
}
function playerLyricCenterScrollTarget(){
  var lv=document.getElementById('playerLyrics');
  if(!lv || playerLyricActive<0) return -1;
  var nodes=lv.querySelectorAll('.player-line');
  if(playerLyricActive>=nodes.length) return -1;
  var node=nodes[playerLyricActive];
  var target=node.offsetTop - lv.clientHeight/2 + node.clientHeight/2;
  return target<0?0:target;
}
function updatePlayerLyricHighlight(force){
  if(!playerOpen) return;
  var lv=document.getElementById('playerLyrics');
  if(!lv || !playerLyrics.length) return;
  // 歌词不含时间戳：不高亮、不滚动，保持静态显示（可手动滚动阅读）
  if(playerLyrics[0].time===null) return;
  var t=sharedAudio.currentTime||0;
  var offset=(playerData&&Number(playerData.lyricOffset))||0;
  var idx=-1;
  for(var i=0;i<playerLyrics.length;i++){ if(playerLyrics[i].time+offset<=t+0.12) idx=i; else break; }
  if(idx===playerLyricActive && !force) return;
  playerLyricActive=idx;
  var nodes=lv.querySelectorAll('.player-line');
  for(var k=0;k<nodes.length;k++){ nodes[k].classList.toggle('active', k===idx); }
  // 手动阅读模式：用户滑动歌词后一段时间内不强制拉回当前播放行
  if(force){ playerLyricManualScrollTs=0; } // 用户主动跳转（进度条/快进快退/调整偏移）时恢复跟随
  if(playerLyricManualScrollTs && (Date.now()-playerLyricManualScrollTs)<PLAYER_LYRIC_MANUAL_SCROLL_MS){ return; }
  if(playerLyricManualScrollTs) playerLyricManualScrollTs=0;
  if(idx>=0 && idx<nodes.length){
    var target=playerLyricCenterScrollTarget();
    if(target<0) return;
    playerLyricAutoScrolling=true;
    try{ lv.scrollTo({top:target, behavior:'smooth'}); }catch(e){ lv.scrollTop=target; }
    clearTimeout(playerLyricAutoScrollTimer);
    playerLyricAutoScrollTimer=setTimeout(function(){ playerLyricAutoScrolling=false; playerLyricAutoScrollTimer=null; }, 700);
  }
}
function scrapeIntoPlayer(mode){
  if(!playerData) return;
  var t=playerData.tag||{};
  var opts={lyricsOnly:mode==='lyrics', coverOnly:mode==='cover'};
  openScrapeResults(playerData.path, 'player', {
    title:t.title||'', artist:t.artist||'', album:t.album||'',
    year:t.year||'', track:t.track||'', disc:t.disc||''
  }, opts);
}
function copyPlayerObj(obj){
  return Object.assign({}, obj||{});
}
function capturePlayerBase(d){
  if(!d) return;
  d.baseTag=copyPlayerObj(d.tag);
  d.baseSong=copyPlayerObj(d.song);
  d.baseCoverSrc=d.coverSrc;
  d.baseHasCoverOverride=d.hasCoverOverride;
  d.baseSaveCover=d.saveCover?copyPlayerObj(d.saveCover):null;
  d.baseFromEdit=!!d.fromEdit;
}
function cancelPlayerPendingData(){
  if(!playerData) return;
  var d=playerData;
  if(d.baseTag===undefined && d.baseSong===undefined) return;
  d.tag=copyPlayerObj(d.baseTag);
  d.song=copyPlayerObj(d.baseSong);
  d.coverSrc=d.baseCoverSrc;
  d.hasCoverOverride=d.baseHasCoverOverride;
  d.saveCover=d.baseSaveCover?copyPlayerObj(d.baseSaveCover):null;
  d.fromEdit=!!d.baseFromEdit;
  d.scrapeCandidate=null;
  d.lyricsOnlyScrape=false;
  d.coverOnlyScrape=false;
  d.lyricOffset=0;
  saveStoredLyricOffset(d.path,0);
  renderPlayerView();
  setStatus('已恢复之前的歌曲数据');
  showToast('已取消已加载的数据');
}
function applyPlayerLyricsCandidate(c){
  if(!playerData || !c) return;
  var lyr=String(c.lyrics||'').trim();
  if(!lyr) return;
  var d=playerData;
  d.scrapeCandidate=c;
  d.lyricsOnlyScrape=true;
  d.coverOnlyScrape=false;
  d.tag=Object.assign({}, d.tag||{});
  d.tag.lyrics=c.lyrics;
  d.song=Object.assign({}, d.song||{});
  d.song.hasLyrics=true;
  renderPlayerView();
  setStatus('已载入歌词候选，点击保存写入歌词');
}
function applyPlayerCoverCandidate(c){
  if(!playerData || !c || !String(c.cover_url||'').trim()) return;
  var d=playerData;
  d.scrapeCandidate=c;
  d.coverOnlyScrape=true;
  d.lyricsOnlyScrape=false;
  d.coverSrc=base+'/api/coverPreview?provider='+encodeURIComponent(c.provider)+'&id='+encodeURIComponent(c.id||'')+'&cover_url='+encodeURIComponent(c.cover_url);
  d.hasCoverOverride=true;
  d.saveCover={provider:c.provider||'', id:c.id||'', cover_url:c.cover_url};
  renderPlayerView();
  setStatus('已载入封面候选，点击保存写入封面');
}
function applyPlayerScrapeCandidate(c){
  if(!playerData || !c) return;
  var d=playerData;
  d.scrapeCandidate=c;
  d.lyricsOnlyScrape=false;
  d.coverOnlyScrape=false;
  d.tag=Object.assign({}, d.tag||{});
  var map={title:c.title,artist:c.artist,album:c.album,year:c.year,track:c.track,disc:c.disc,lyrics:c.lyrics};
  for(var k in map){
    if(Object.prototype.hasOwnProperty.call(map,k) && String(map[k]||'').trim()!=='') d.tag[k]=map[k];
  }
  d.song=Object.assign({}, d.song||{});
  d.song.title=d.tag.title||d.song.title;
  d.song.artist=d.tag.artist||d.song.artist;
  d.song.album=d.tag.album||d.song.album;
  d.song.year=d.tag.year||d.song.year;
  d.song.track=d.tag.track||d.song.track;
  d.song.disc=d.tag.disc||d.song.disc;
  d.song.hasLyrics=!!String(d.tag.lyrics||'').trim();
  if(c.cover_url){
    d.coverSrc=base+'/api/coverPreview?provider='+encodeURIComponent(c.provider)+'&id='+encodeURIComponent(c.id||'')+'&cover_url='+encodeURIComponent(c.cover_url);
    d.hasCoverOverride=true;
    d.saveCover={provider:c.provider||'', id:c.id||'', cover_url:c.cover_url};
  }else{
    d.saveCover=null;
  }
  renderPlayerView();
  setStatus('已载入刮削候选，点击保存写入文件');
}
function savePlayerData(){
  if(!playerData) return;
  var d=playerData;
  var lyricOff=Number(d.lyricOffset)||0;
  var timed=playerLyrics.length>0 && playerLyrics[0].time!==null;
  var shiftLyrics=(lyricOff!==0 && timed && String((d.tag||{}).lyrics||'').trim()!=='');
  if(!d.scrapeCandidate && !d.fromEdit && !shiftLyrics) return;
  var btn=document.getElementById('playerSaveBtn');
  if(btn){ btn.disabled=true; btn.innerHTML='<span class="ma-spinner"></span> 保存中'; }
  var form=new URLSearchParams();
  form.append('path',d.path);
  var names=['title','artist','album','year','track','disc','lyrics'];
  var t=d.tag||{};
  var lyricsOut=String(t.lyrics||'');
  if(shiftLyrics) lyricsOut=shiftLyricsTimestamps(lyricsOut, lyricOff);
  var wasLyricsOnly=!!d.lyricsOnlyScrape;
  var wasCoverOnly=!!d.coverOnlyScrape;
  if(wasLyricsOnly){
    if(lyricsOut.trim()!=='') form.append('lyrics',lyricsOut);
  }else if(!wasCoverOnly){
    for(var i=0;i<names.length;i++){
      var v=(names[i]==='lyrics')?lyricsOut:t[names[i]];
      if(v!==undefined && v!==null && String(v)!=='') form.append(names[i],String(v));
    }
  }
  form.append('overwrite','all');
  var coverInfo=null;
  if(!wasLyricsOnly){
    if(d.scrapeCandidate && d.scrapeCandidate.cover_url){
      coverInfo={provider:d.scrapeCandidate.provider||'', id:d.scrapeCandidate.id||'', cover_url:d.scrapeCandidate.cover_url};
    }else if(d.saveCover && d.saveCover.cover_url){
      coverInfo=d.saveCover;
    }
  }
  if(coverInfo){
    form.append('coverProvider',coverInfo.provider||'');
    form.append('coverId',coverInfo.id||'');
    form.append('coverUrl',coverInfo.cover_url||'');
  }
  api('/api/edit',{method:'POST',headers:{'Content-Type':'application/x-www-form-urlencoded;charset=UTF-8'},body:form.toString()}).then(function(r){return r.json();}).then(function(j){
    if(j.error) throw new Error(j.error);
    if(j.song){
      updateCardFromSong(j.song);
      d.song=Object.assign({}, d.song||{}, j.song);
      if(j.song.hasCover!==undefined){
        d.hasCoverOverride=!!j.song.hasCover;
        d.coverSrc=j.song.hasCover?(base+'/api/cover?path='+encodeURIComponent(d.path)+'&t='+(j.song.updated||Date.now())):null;
      }
    }
    d.scrapeCandidate=null;
    d.lyricsOnlyScrape=false;
    d.coverOnlyScrape=false;
    if(shiftLyrics){
      d.tag=Object.assign({}, d.tag||{});
      d.tag.lyrics=lyricsOut;
      d.lyricOffset=0;
      saveStoredLyricOffset(d.path,0);
    }
    if(!wasLyricsOnly) d.saveCover=null;
    d.fromEdit=false;
    d.baseFromEdit=false;
    capturePlayerBase(d);
    playerFromEdit=false;
    var editOpenNow=!document.getElementById('modal').classList.contains('hidden');
    if(editOpenNow && currentEditData && currentEditData.path===d.path){
      playerScrapeSavedPath=d.path;
    }
    renderPlayerView();
    var savedMsg='保存成功，数据已写入文件';
    if(wasLyricsOnly) savedMsg='保存成功，歌词已写入文件';
    else if(wasCoverOnly) savedMsg='保存成功，封面已写入文件';
    if(shiftLyrics) savedMsg+='，歌词时间偏移已应用';
    var h=document.getElementById('playerHint'); if(h) h.textContent=savedMsg;
    setStatus('保存成功');
  }).catch(function(e){
    if(btn){ btn.disabled=false; btn.innerHTML='<i class="iconfont ri-save-line"></i> 保存'; }
    var h=document.getElementById('playerHint'); if(h) h.textContent='保存失败: '+(e&&e.message?e.message:e);
    setStatus('保存失败: '+(e&&e.message?e.message:e));
    appAlert('保存失败: '+(e&&e.message?e.message:e));
  });
}
function switchPlayerSong(path, keepMinimized){
  openPlayer(path, keepMinimized?{keepMinimized:true}:undefined);
}
function backToEdit(){
  var p=(playerData&&playerData.path)||currentAudioPath||'';
  var editVisible=!document.getElementById('modal').classList.contains('hidden');
  closePlayer();
  if(!p) return;
  if(editVisible && currentEditData && currentEditData.path===p){ return; }
  if(editVisible) closeModal();
  var cached=songCache[p];
  if(cached){ openEdit(p); return; }
  api('/api/song?path='+encodeURIComponent(p)).then(function(r){return r.json();}).then(function(j){
    if(j.error) throw new Error(j.error);
    songCache[p]=j.song; openEdit(p);
  }).catch(function(e){ setStatus('打开编辑失败: '+(e&&e.message?e.message:e)); });
}
// sharedAudio global events
sharedAudio.addEventListener('loadedmetadata', function(){ updatePlayerProgress(); updatePlayerLyricHighlight(true); });
sharedAudio.addEventListener('durationchange', function(){ updatePlayerProgress(); });
sharedAudio.addEventListener('timeupdate', function(){ if(isFinite(sharedAudio.currentTime)&&sharedAudio.currentTime>0) lastAudioTime=sharedAudio.currentTime; updatePlayerProgress(); updatePlayerLyricHighlight(false); });
sharedAudio.addEventListener('seeked', function(){ if(isFinite(sharedAudio.currentTime)&&sharedAudio.currentTime>0) lastAudioTime=sharedAudio.currentTime; updatePlayerProgress(); updatePlayerLyricHighlight(true); });
sharedAudio.addEventListener('play', function(){ updatePlayerPlayBtn(); });
sharedAudio.addEventListener('playing', function(){ playerLoading=false; audioRecoveryAttempts=0; updatePlayerPlayBtn(); });
sharedAudio.addEventListener('waiting', function(){ if(playerOpen){ playerLoading=true; updatePlayerPlayBtn(); } });
sharedAudio.addEventListener('canplay', function(){ if(playerOpen && !sharedAudio.paused){ playerLoading=false; updatePlayerPlayBtn(); } });
sharedAudio.addEventListener('pause', function(){ if(isFinite(sharedAudio.currentTime)&&sharedAudio.currentTime>0) lastAudioTime=sharedAudio.currentTime; updatePlayerPlayBtn(); });
sharedAudio.addEventListener('ended', function(){ playerLoading=false; updatePlayerPlayBtn(); });
sharedAudio.addEventListener('error', function(){
  playerLoading=false; updatePlayerPlayBtn();
  if(!isPlayerMode) return;
  var code=(sharedAudio.error&&sharedAudio.error.code)?sharedAudio.error.code:0;
  if(playerOpen && currentAudioPath && (code===2 || code===3) && audioRecoveryAttempts<2){
    recoverPlayerAudio();
    return;
  }
  var mediaMsg=(sharedAudio.error && sharedAudio.error.message) ? sharedAudio.error.message : '';
  var h=document.getElementById('playerHint');
  if(h) h.textContent='音频加载失败: '+(mediaMsg||'请确认文件可读且格式受支持');
  if(!currentAudioPath) return;
  api('/api/audioError?path='+encodeURIComponent(currentAudioPath)).then(function(r){return r.json();}).then(function(j){
    if(j && j.error){ var h2=document.getElementById('playerHint'); if(h2) h2.textContent='播放失败: '+j.error; }
  }).catch(function(){});
});
function uploadCover(p, file, btn){
  var fd=new FormData();
  fd.append('file', file, file.name||'cover.jpg');
  setStatus('上传封面中...');
  return api('/api/cover/upload?path='+encodeURIComponent(p), {method:'POST', body:fd}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
    if(songCache[p]) songCache[p].hasCover=true;
    var box=document.getElementById('ed_coverBox');
    if(box){ box.innerHTML='<img id="ed_coverImg" src="'+base+'/api/cover?path='+encodeURIComponent(p)+'&t='+Date.now()+'" alt="cover">'; }
    var input=document.getElementById('ed_coverFile'); if(input){ input.value=''; }
    if(btn) btn.disabled=true;
    setStatus('封面已更新');
    reloadSongs();
  }).catch(function(e){
    if(btn) btn.disabled=false;
    setStatus('上传封面失败: '+(e.message||e));
    appAlert('上传封面失败: '+(e.message||e));
  });
}
function doScan(){
  var btn=document.getElementById('scanBtn'); if(btn) btn.disabled=true;
  var cancelBtn=document.getElementById('cancelScanBtn'); if(cancelBtn) cancelBtn.classList.remove('hidden');
  var prog=document.getElementById('scanProgress'); if(prog){ prog.classList.remove('hidden'); resetScanProgress(); }
  setStatus('');
  api('/api/scan').then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(){
    var timer=setInterval(function(){
      api('/api/scanStatus').then(function(r){return r.json();}).then(function(j){
        if(j.running){
          updateScanProgress(j);
          return;
        }
        clearInterval(timer);
        var pg=document.getElementById('scanProgress'); if(pg) pg.classList.add('hidden');
        if(btn) btn.disabled=false;
        var cb=document.getElementById('cancelScanBtn'); if(cb) cb.classList.add('hidden');
        if(j.error){ setStatus('扫描结束: '+j.error); return; }
        var st=j.stats||{};
        var msg='扫描完成: 共 '+(j.songs||0)+' 条（扫描文件 '+(st.total||0)+'，新增 '+(st.added||0)+'，更新 '+(st.updated||0)+'，未变 '+(st.unchanged||0)+'，移除 '+(st.removed||0)+'）';
        if((j.songs||0)===0 && (st.total||0)===0){ msg+='\n未找到音频文件，请检查音乐库路径是否正确、应用是否已获得该目录读写权限。'; }
        setStatus(msg);
        reloadSongs();
        loadArtistStats();
      }).catch(function(e){ clearInterval(timer); var pg=document.getElementById('scanProgress'); if(pg) pg.classList.add('hidden'); if(btn) btn.disabled=false; var cb=document.getElementById('cancelScanBtn'); if(cb) cb.classList.add('hidden'); setStatus('扫描状态获取失败: '+(e.message||e)); });
    }, 800);
  }).catch(function(e){ if(btn) btn.disabled=false; var cb=document.getElementById('cancelScanBtn'); if(cb) cb.classList.add('hidden'); var pg=document.getElementById('scanProgress'); if(pg) pg.classList.add('hidden'); setStatus('扫描失败: '+(e.message||e)); });
}
var scanProgressPhase='';
function resetScanProgress(){
  scanProgressPhase='';
  var fill=document.getElementById('scanProgressFill'); if(fill){ fill.classList.remove('indeterminate'); fill.style.width='0%'; }
  var phase=document.getElementById('scanProgressPhase'); if(phase) phase.textContent='';
  var pctEl=document.getElementById('scanProgressPct'); if(pctEl) pctEl.textContent='';
}
function updateScanProgress(j){
  var phase=String(j.phase||'');
  /* 阶段切换：新阶段的进度从 0 重新展示 */
  if(phase!==scanProgressPhase){
    scanProgressPhase=phase;
    var fill0=document.getElementById('scanProgressFill'); if(fill0){ fill0.classList.remove('indeterminate'); fill0.style.width='0%'; }
  }
  var phaseEl=document.getElementById('scanProgressPhase'); if(phaseEl) phaseEl.textContent=phase||'准备扫描';
  var fill=document.getElementById('scanProgressFill');
  var pctEl=document.getElementById('scanProgressPct');
  var total=Number(j.total||0), done=Number(j.files||0);
  if(total>0){
    var pct=Math.max(0, Math.min(100, Math.round(done/total*100)));
    if(pctEl) pctEl.textContent=pct+'%';
    if(fill){ fill.classList.remove('indeterminate'); fill.style.width=pct+'%'; }
  } else {
    /* 总数未知的阶段（准备扫描/切换曲库索引）：不确定进度动画 */
    if(pctEl) pctEl.textContent='';
    if(fill){ fill.style.width='40%'; fill.classList.add('indeterminate'); }
  }
}
function cancelScan(){
  setStatus('正在取消扫描...');
  api('/api/scanCancel').then(function(r){return r.json();}).then(function(j){
    if(!j.cancelling){ setStatus('当前没有正在运行的扫描'); }
  }).catch(function(e){ setStatus('取消扫描失败: '+(e.message||e)); });
}
var lastStatsData=null;
var statMetaDefs=[
  ['title','歌名元数据完整度','missingTitle'],
  ['artist','歌手元数据完整度','missingArtist'],
  ['album','专辑元数据完整度','missingAlbum'],
  ['year','年份元数据完整度','missingYear'],
  ['track','曲目号元数据完整度','missingTrack'],
  ['disc','碟号元数据完整度','missingDisc']
];
function statPct(n,total){
  if(!total) return 0;
  return Math.max(0,Math.min(100,Math.round(n/total*1000)/10));
}
function statBarColor(pct){ return pct>=80?'#3aa675':(pct>=40?'#d99a2b':'#d9534f'); }
function statDonutHtml(label,haveLabel,missLabel,have,missing,total,color,filterKey){
  var pct=statPct(have,total);
  var deg=Math.round(pct*3.6);
  return '<div class="stat-chart-panel" data-stat-filter="'+esc(filterKey)+'">'
    +'<div class="stat-donut" data-pct="'+esc(pct)+'" data-color="'+esc(color)+'" style="background:conic-gradient('+color+' 0deg,var(--panel-deep) 0deg 360deg)"><span class="pct">0%</span></div>'
    +'<div class="stat-chart-info"><div class="stat-chart-title">'+esc(label)+'</div>'
    +'<div class="stat-chart-line"><span class="stat-chart-dot" style="background:'+color+'"></span>'+esc(haveLabel)+' '+esc(have)+' / '+esc(total)+' 首</div>'
    +'<div class="stat-chart-line"><span class="stat-chart-dot" style="background:var(--muted)"></span>'+esc(missLabel)+' '+esc(missing)+' 首</div></div></div>';
}
function openStats(){
  openModal('曲库统计', loadingHtml('统计中...'));
  api('/api/stats').then(function(r){return r.json();}).then(function(j){
    if(j.error) throw new Error(j.error);
    lastStatsData=j;
    renderStatsModal(j);
  }).catch(function(e){ openModal('曲库统计', '<div class="warn">统计失败: '+esc(e.message||e)+'</div>'); });
}
function cntForStat(j,key){
  if(!j) return 0;
  if(key==='missingArtist') return j.missingArtist||0;
  if(key==='missingAlbum') return j.missingAlbum||0;
  if(key==='missingYear') return j.missingYear||0;
  if(key==='missingTrack') return j.missingTrack||0;
  if(key==='missingDisc') return j.missingDisc||0;
  if(key==='missingTitle') return j.missingTitle||0;
  return 0;
}
function renderStatsModal(j){
  lastStatsData=j;
  var total=j.total||0;
  function card(num,label,filter,color){
    return '<div class="stat-card clickable" data-stat-filter="'+esc(filter||'')+'" title="点击查看对应歌曲列表"><div class="num"'+(color?(' style="color:'+color+'"'):'')+'>'+esc(num)+'</div><div class="lbl">'+esc(label)+'</div></div>';
  }
  var html='<div class="stats-grid stats-top-grid">';
  html+=card(total,'歌曲总数','all');
  html+=card(fmtBytes(j.totalSize||0),'文件总大小','all');
  html+=card(j.largeFiles||0,'超过 50MB 的大文件','large','#f0a04b');
  html+=card(j.shortDuration||0,'时长小于 1 分钟','short','#e06c75');
  html+='</div>';
  html+='<div class="stat-charts">';
  html+=statDonutHtml('歌词完整度','有歌词','缺歌词',j.withLyrics||0,j.missingLyrics||0,total,'#6b8cff','missing:lyrics');
  html+=statDonutHtml('封面完整度','有封面','缺封面',j.withCover||0,j.missingCover||0,total,'#a46cf5','missing:cover');
  html+='</div>';
  html+='<div class="stat-section-title">元数据完整度（点击查看缺失该元数据的歌曲）</div><div class="stat-missing-list">';
  for(var mi=0;mi<statMetaDefs.length;mi++){
    var f=statMetaDefs[mi][0], label=statMetaDefs[mi][1], missKey=statMetaDefs[mi][2];
    var miss=cntForStat(j,missKey);
    var have=Math.max(0,total-miss);
    var pct=statPct(have,total);
    var col=statBarColor(pct);
    html+='<div class="stat-missing-row" data-stat-filter="missing:'+f+'"><div class="stat-missing-head"><span>'+esc(label)+'</span><span>'+esc(have)+' / '+esc(total)+' 首 · '+esc(pct)+'%</span></div><div class="stat-bar"><span data-width="'+pct+'" style="width:0%;background:'+col+'"></span></div></div>';
  }
  html+='</div>';
  var fmts=j.formats||[];
  if(fmts.length){
    html+='<div class="stat-section-title">格式分布（点击查看歌曲）</div><div class="stat-missing-list">';
    for(var i=0;i<fmts.length;i++){
      var fc=fmts[i].count||0; var fp=statPct(fc,total);
      html+='<div class="stat-missing-row" data-stat-filter="format:'+esc(fmts[i].format||'')+'"><div class="stat-missing-head"><span>'+esc(String(fmts[i].format||'').toUpperCase())+'</span><span>'+esc(fc)+' 首 · '+esc(fp)+'%</span></div><div class="stat-bar"><span data-width="'+fp+'" style="width:0%;background:#4d86d8"></span></div></div>';
    }
    html+='</div>';
  }
  openModal('曲库统计', html);
  bindStatFilters();
  animateStatsCharts();
}
function animateStatsCharts(){
  var root=document.getElementById('modalBody'); if(!root) return;
  var donuts=root.querySelectorAll('.stat-donut[data-pct]');
  var bars=root.querySelectorAll('.stat-bar > span[data-width]');
  requestAnimationFrame(function(){
    requestAnimationFrame(function(){
      for(var b=0;b<bars.length;b++){
        bars[b].style.width=(parseFloat(bars[b].getAttribute('data-width'))||0)+'%';
      }
    });
  });
  var start=null, dur=800;
  function step(ts){
    if(!document.body.contains(root)) return;
    if(start===null) start=ts;
    var p=Math.min(1,(ts-start)/dur);
    var ease=1-Math.pow(1-p,3);
    for(var i=0;i<donuts.length;i++){
      var d=donuts[i];
      var target=parseFloat(d.getAttribute('data-pct'))||0;
      var col=d.getAttribute('data-color')||'#6b8cff';
      var cur=target*ease;
      var deg=Math.round(cur*3.6);
      d.style.background='conic-gradient('+col+' '+deg+'deg,var(--panel-deep) '+deg+'deg 360deg)';
      var pctEl=d.querySelector('.pct');
      if(pctEl) pctEl.textContent=Math.round(cur)+'%';
    }
    if(p<1){ requestAnimationFrame(step); }
    else {
      for(var j=0;j<donuts.length;j++){
        var dj=donuts[j];
        var tj=parseFloat(dj.getAttribute('data-pct'))||0;
        var cj=dj.getAttribute('data-color')||'#6b8cff';
        var degj=Math.round(tj*3.6);
        dj.style.background='conic-gradient('+cj+' '+degj+'deg,var(--panel-deep) '+degj+'deg 360deg)';
        var pj=dj.querySelector('.pct');
        if(pj) pj.textContent=(Math.round(tj*10)/10)+'%';
      }
    }
  }
  requestAnimationFrame(step);
}
function bindStatFilters(){
  var nodes=document.querySelectorAll('[data-stat-filter]');
  for(var i=0;i<nodes.length;i++){
    (function(el){
      var flt=el.getAttribute('data-stat-filter')||'';
      if(!flt) return;
      el.onclick=function(ev){ if(ev){ev.preventDefault();ev.stopPropagation();} showStatsSongs(flt); };
    })(nodes[i]);
  }
}
function statFilterLabel(filter){
  if(filter==='all') return '全部歌曲';
  if(filter==='large') return '超过 50MB 的大文件';
  if(filter==='short') return '时长小于 1 分钟的歌曲';
  if(filter==='missing:any') return '存在标签缺失的歌曲';
  if(filter==='missing:lyrics') return '缺少歌词的歌曲';
  if(filter==='missing:cover') return '缺少封面的歌曲';
  if(filter==='missing:artist') return '缺少/未知歌手的歌曲';
  if(filter==='missing:album') return '缺少专辑的歌曲';
  if(filter==='missing:year') return '缺少年份的歌曲';
  if(filter==='missing:track') return '缺少曲目号的歌曲';
  if(filter==='missing:disc') return '缺少碟号的歌曲';
  if(filter==='missing:title') return '缺少歌名的歌曲';
  if(filter==='have:lyrics'||filter==='with:lyrics') return '已有歌词的歌曲';
  if(filter==='have:cover'||filter==='with:cover') return '已有封面的歌曲';
  if(filter==='have:artist') return '已有歌手信息的歌曲';
  if(filter==='have:album') return '已有专辑信息的歌曲';
  if(filter==='have:year') return '已有年份信息的歌曲';
  if(filter==='have:track') return '已有曲目号信息的歌曲';
  if(filter==='have:disc') return '已有碟号信息的歌曲';
  if(filter==='have:title') return '已有歌名的歌曲';
  if(filter.indexOf('format:')===0) return '格式为 '+filter.slice(7).toUpperCase()+' 的歌曲';
  if(filter==='missing:any') return '存在标签缺失的歌曲';
  return filter;
}
var statListFilter='';
var statListPage=1;
var statListPageSize=100;
var statListTotal=0;
function statListArgs(){
  var filter=statListFilter;
  var args=[];
  if(filter==='all') args.push('missing=all');
  else if(filter==='large') args.push('large=1');
  else if(filter==='short') args.push('short=1');
  else if(filter==='missing:any') args.push('missing=any');
  else if(filter.indexOf('missing:')===0) args.push('missing='+encodeURIComponent(filter.slice(8)));
  else if(filter.indexOf('have:')===0||filter.indexOf('with:')===0) args.push('have='+encodeURIComponent(filter.slice(filter.indexOf(':')+1)));
  else if(filter.indexOf('format:')===0) { args.push('missing=format'); args.push('value='+encodeURIComponent(filter.slice(7))); }
  args.push('limit='+statListPageSize);
  args.push('offset='+((statListPage-1)*statListPageSize));
  return args.join('&');
}
function showStatsSongs(filter){
  statListFilter=filter;
  statListPage=1;
  var label=statFilterLabel(filter);
  var baseHtml='<div class="stat-list-head"><button id="statBackBtn"><i class="iconfont ri-arrow-left-line"></i> 返回统计</button><div class="stat-list-title">'+esc(label)+'</div><span class="muted" id="statListInfo"></span><button id="statRefreshBtn" title="重新加载当前页"><i class="iconfont ri-refresh-line"></i> 刷新</button></div><div class="hist-toolbar stat-pager"><button type="button" id="statPrevBtn" disabled><i class="iconfont ri-arrow-left-line"></i> 上一页</button><span class="muted" id="statPageInfo" style="font-size:12px"></span><button type="button" id="statNextBtn" disabled>下一页 <i class="iconfont ri-arrow-left-line fn-icon-flip"></i></button></div><div id="statListBox" class="items">'+loadingHtml('加载中...')+'</div>';
  openModal('曲库统计 - '+label, baseHtml);
  var back=document.getElementById('statBackBtn');
  if(back) back.onclick=function(){ if(lastStatsData) renderStatsModal(lastStatsData); else openStats(); };
  var refresh=document.getElementById('statRefreshBtn');
  if(refresh) refresh.onclick=function(){ statLoadSongs(); };
  var prev=document.getElementById('statPrevBtn');
  var next=document.getElementById('statNextBtn');
  if(prev) prev.onclick=function(){ if(statListPage>1){ statListPage--; statLoadSongs(); } };
  if(next) next.onclick=function(){ statListPage++; statLoadSongs(); };
  statLoadSongs();
}
function statLoadSongs(){
  var info=document.getElementById('statListInfo');
  if(info) info.textContent='加载中...';
  api('/api/statsSongs?'+statListArgs()).then(function(r){return r.json();}).then(function(j){
    if(j.error) throw new Error(j.error);
    var songs=j.songs||[];
    statListTotal=Number(j.total||0);
    var totalPages=Math.ceil(statListTotal/statListPageSize)||1;
    if(info) info.textContent='共 '+statListTotal+' 首';
    var pi=document.getElementById('statPageInfo');
    if(pi) pi.textContent='第 '+statListPage+' / '+totalPages+' 页 · 本页 '+songs.length+' 首';
    var prev=document.getElementById('statPrevBtn'); var next=document.getElementById('statNextBtn');
    if(prev) prev.disabled=statListPage<=1;
    if(next) next.disabled=statListPage>=totalPages;
    var box=document.getElementById('statListBox');
    if(!box) return;
    if(!songs.length){ box.innerHTML='<div class="muted">没有符合条件的歌曲</div>'; return; }
    var h='';
    for(var i=0;i<songs.length;i++){
      var s=songs[i];
      var meta=[];
      if(s.artist||s.unknownArtist) meta.push(s.artist||'未知歌手');
      if(s.album) meta.push(s.album);
      if(s.year) meta.push(s.year);
      if(s.format) meta.push(String(s.format).toUpperCase());
      if(s.duration) meta.push(fmtAudioTime(Number(s.duration)||0));
      if(!String(s.title||'').trim()) meta.push('缺歌名');
      if(!String(s.album||'').trim()) meta.push('缺专辑');
      if(!String(s.year||'').trim()) meta.push('缺年份');
      if(!String(s.track||'').trim()) meta.push('缺曲目号');
      if(!String(s.disc||'').trim()) meta.push('缺碟号');
      if(!s.hasLyrics) meta.push('缺歌词');
      if(!s.hasCover) meta.push('缺封面');
      h+='<div class="stat-song-row"><div class="stat-song-main"><div class="stat-song-title">'+esc(s.title||'(无标题)')+'</div><div class="stat-song-meta">'+esc(meta.join(' · '))+'<br>'+esc(s.path||'')+'</div></div><div class="stat-song-actions"><button data-stat-play="'+esc(s.path||'')+'"><i class="iconfont ri-play-fill"></i> 播放</button><button data-stat-edit="'+esc(s.path||'')+'"><i class="iconfont ri-edit-line"></i> 编辑</button></div></div>';
    }
    box.innerHTML=h;
    var pbtns=box.querySelectorAll('[data-stat-play]');
    for(var p=0;p<pbtns.length;p++){ (function(el){ var pth=el.getAttribute('data-stat-play')||''; el.onclick=function(){ openPlayer(pth); }; })(pbtns[p]); }
    var ebtns=box.querySelectorAll('[data-stat-edit]');
    for(var e=0;e<ebtns.length;e++){ (function(el){ var pth=el.getAttribute('data-stat-edit')||''; el.onclick=function(){ songCache[pth]=songCache[pth]||songs.find(function(x){return x.path===pth;}); openEdit(pth); }; })(ebtns[e]); }
  }).catch(function(e){
    var box=document.getElementById('statListBox'); if(box) box.innerHTML='<div class="warn">加载失败: '+esc(e.message||e)+'</div>';
    var info=document.getElementById('statListInfo'); if(info) info.textContent='';
  });
}
var currentLogType='scan';
function openLogs(){
  var m=document.getElementById('logModal');
  var wasHidden=!m || m.classList.contains('hidden');
  var html='<div class="modal-actions" style="margin-top:0"><button id="logTabApp">应用日志</button><button id="logTabScan">扫描日志</button><button id="logRefreshBtn">刷新</button><button id="logDownloadBtn">下载完整日志</button></div>';
  html+='<div id="logInfo" class="muted" style="font-size:12px;margin:8px 0;word-break:break-all"></div>';
  html+='<div id="logView" class="logview">'+loadingHtml('加载中...')+'</div>';
  var body=document.getElementById('logModalBody'); if(body) body.innerHTML=html;
  if(m){
    if(wasHidden) resetModalDrag(m.querySelector('.modal-box'));
    m.classList.remove('hidden');
    raiseModalOverlay(m);
  }
  document.getElementById('logTabApp').onclick=function(){ loadLogs('app'); };
  document.getElementById('logTabScan').onclick=function(){ loadLogs('scan'); };
  document.getElementById('logRefreshBtn').onclick=function(){ loadLogs(currentLogType); };
  document.getElementById('logDownloadBtn').onclick=function(){ window.location.href=base+'/api/logs/download?type='+encodeURIComponent(currentLogType); };
  loadLogs('scan');
}
function closeLogs(){
  var m=document.getElementById('logModal');
  if(m){ resetModalDrag(m.querySelector('.modal-box')); m.classList.add('hidden'); }
}
function loadLogs(type){
  currentLogType=type;
  var view=document.getElementById('logView'); if(view) view.innerHTML=loadingHtml('加载中...');
  api('/api/logs?type='+encodeURIComponent(type)+'&tail=500').then(function(r){return r.json();}).then(function(j){
    var info=document.getElementById('logInfo');
    if(info){ info.textContent='日志目录: '+(j.dir||'-')+'\n文件: '+(j.path||'-'); }
    var v=document.getElementById('logView');
    if(v){ v.textContent=(j.lines&&j.lines.length)?j.lines.join('\n'):'暂无日志'; v.scrollTop=v.scrollHeight; }
  }).catch(function(e){ var v=document.getElementById('logView'); if(v) v.textContent='日志加载失败: '+(e.message||e); });
}
var btFieldDefs=[['title','歌名'],['artist','歌手'],['album','专辑'],['year','年份'],['track','曲目号'],['disc','碟号'],['lyrics','歌词'],['cover','封面']];
function openBatchTagModal(){
  var h='<div class="muted" style="font-size:12px;margin-bottom:8px">选择需要补充的标签，仅补充所选标签中缺失的字段，不会覆盖已有内容。</div>';
  h+='<div class="fields" id="btFields">';
  for(var i=0;i<btFieldDefs.length;i++){
    var f=btFieldDefs[i];
    h+='<label><input type="checkbox" class="bt-field" value="'+f[0]+'" checked> '+esc(f[1])+'</label>';
  }
  h+='</div>';
  h+='<div class="formrow"><div class="muted">处理范围</div><select id="btScope"><option value="filtered" selected>当前列表筛选结果</option><option value="all">全部曲库</option><option value="unknown">仅未知歌手</option></select></div>';
  h+='<div class="muted" id="btFilterInfo" style="font-size:11px;line-height:1.5;margin:-2px 0 8px 0"></div>';
  h+='<div class="formrow"><div class="muted">处理数量</div><select id="btLimit"><option value="0" selected>全部</option><option value="20">20 首</option><option value="50">50 首</option><option value="100">100 首</option></select></div>';
  h+='<div class="fields" style="margin-top:6px"><label><input type="checkbox" id="btOverwrite" checked> 覆盖已有标签</label><label><input type="checkbox" id="btSkipComplete" checked> 跳过标签完整的歌曲</label></div>';
  h+='<div class="muted" style="font-size:11px;line-height:1.6;margin-top:4px">勾选“覆盖已有标签”时，刮削到的所选标签会覆盖已有值；取消则只补缺失字段。“跳过标签完整的歌曲”只处理所选标签中有缺失的歌曲。</div>';
  h+='<div class="muted" id="btCheckInfo" style="font-size:12px;margin-top:8px">正在检查缺失的歌曲...</div>';
  h+='<div class="modal-actions"><button class="primary" id="btStartBtn">开始增量补充</button><button class="danger hidden" id="btStopBtn">停止</button></div>';
  h+='<div id="btProgressWrap" class="bt-progress-wrap hidden"><div style="display:flex;align-items:center;gap:8px"><div class="bt-progressbar" style="flex:1"><span id="btProgressFill" class="bt-progressfill"></span></div><span id="btProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">0%</span></div><div id="btProgress" class="muted" style="font-size:12px;margin-top:6px"></div></div>';
  h+='<div id="btResult" class="items" style="margin-top:10px;min-height:0" hidden></div>';
  openModal('刮削元数据', h);
  var boxes=document.querySelectorAll('.bt-field');
  for(var b=0;b<boxes.length;b++){ boxes[b].onchange=updateBatchTagCheck; }
  var scope=document.getElementById('btScope'); if(scope) scope.onchange=updateBatchTagCheck;
  var ow=document.getElementById('btOverwrite'); if(ow) ow.onchange=updateBatchTagCheck;
  var sc=document.getElementById('btSkipComplete'); if(sc) sc.onchange=updateBatchTagCheck;
  var btn=document.getElementById('btStartBtn'); if(btn) btn.onclick=startIncrementalTagging;
  var stopBtn=document.getElementById('btStopBtn'); if(stopBtn) stopBtn.onclick=stopIncrementalTagging;
  updateBatchTagCheck();
  checkExistingScrapeJob();
}
function btSelectedFields(){
  var arr=[]; var boxes=document.querySelectorAll('.bt-field:checked');
  for(var i=0;i<boxes.length;i++){ arr.push(boxes[i].value); }
  return arr;
}
function btFieldLabel(f){
  for(var i=0;i<btFieldDefs.length;i++){ if(btFieldDefs[i][0]===f) return btFieldDefs[i][1]; }
  return f;
}
function currentListFilterState(){
  var qEl=document.getElementById('q');
  var q=qEl?String(qEl.value||'').trim():'';
  var artist=(typeof artistFilterValue==='function')?artistFilterValue():'';
  var filter=(typeof customSelectValue==='function')?customSelectValue('filterControl',''):'';
  var folder=(typeof currentFolderFilter!=='undefined')?String(currentFolderFilter||''):'';
  return {q:q,artist:artist,filter:filter,folder:folder};
}
function currentListFilterSummary(){
  var f=currentListFilterState();
  var parts=[];
  if(f.q) parts.push('搜索“'+f.q+'”');
  if(f.artist){
    var an=f.artist;
    if(f.artist==='__unknown__') an='未知歌手';
    else {
      var chip=document.getElementById('artistChipName');
      if(chip && String(chip.textContent||'').trim()) an=String(chip.textContent||'').trim();
    }
    parts.push('歌手：'+an);
  }
  if(f.filter){
    var fl=document.getElementById('filterLabel');
    var lbl=(fl && String(fl.textContent||'').trim())?String(fl.textContent||'').trim():f.filter;
    parts.push('筛选：'+lbl);
  }
  if(f.folder) parts.push('文件夹：'+f.folder);
  return parts;
}
function appendCurrentListFilterParams(params){
  var f=currentListFilterState();
  if(f.q) params.push('q='+encodeURIComponent(f.q));
  if(f.artist) params.push('artist='+encodeURIComponent(f.artist));
  if(f.filter) params.push('filter='+encodeURIComponent(f.filter));
  if(f.folder) params.push('folder='+encodeURIComponent(f.folder));
}
function renderBatchTagFilterInfo(){
  var el=document.getElementById('btFilterInfo'); if(!el) return;
  var scopeEl=document.getElementById('btScope'); var scope=scopeEl?scopeEl.value:'filtered';
  var parts=currentListFilterSummary();
  if(scope==='filtered'){
    if(parts.length){ el.className='muted'; el.textContent='将仅处理当前列表筛选结果：'+parts.join('；'); }
    else { el.className='muted'; el.textContent='当前列表没有筛选条件，将处理全部曲库歌曲。'; }
  }else if(parts.length){
    el.className='muted'; el.textContent='当前列表筛选条件：'+parts.join('；')+'（如需只处理这些歌曲，请在“处理范围”选择“当前列表筛选结果”）';
  }else{
    el.textContent='';
  }
}
function updateBatchTagCheck(){
  var info=document.getElementById('btCheckInfo'); if(!info) return;
  renderBatchTagFilterInfo();
  var fields=btSelectedFields();
  if(!fields.length){ info.textContent='请至少选择一个要补充的标签'; info.className='warn'; return; }
  var scopeEl=document.getElementById('btScope'); var scope=scopeEl?scopeEl.value:'filtered';
  var owEl=document.getElementById('btOverwrite'); var ow=owEl?owEl.checked:true;
  var scEl=document.getElementById('btSkipComplete'); var sc=scEl?scEl.checked:true;
  info.className='muted';
  info.innerHTML=loadingInline('正在检查可处理的歌曲...');
  var params=['fields='+encodeURIComponent(fields.join(',')),'scope='+encodeURIComponent(scope),'overwrite='+(ow?'1':'0'),'skip_complete='+(sc?'1':'0')];
  if(scope==='filtered') appendCurrentListFilterParams(params);
  api('/api/missingTags?'+params.join('&')).then(function(r){return r.json();}).then(function(j){
    if(scrapeJobActive) return;
    var el=document.getElementById('btCheckInfo'); if(!el) return;
    var n=(j.eligible_count!==undefined)?j.eligible_count:(j.missing_count||0);
    var txt='已选择 '+fields.map(btFieldLabel).join('、')+'；';
    if(!ow && !sc){ txt+='找到 '+(j.missing_count||0)+' 首缺少所选标签的歌曲（范围内共 '+(j.total_songs||0)+' 首）'; }
    else if(!sc){ txt+='范围内共 '+(j.total_songs||0)+' 首，将全部处理（覆盖已有标签）'; }
    else { txt+='找到 '+n+' 首缺少所选标签的歌曲'+(j.total_songs!==undefined?('（范围内共 '+j.total_songs+' 首）'):''); }
    el.textContent=txt;
  }).catch(function(e){ if(scrapeJobActive) return; var el=document.getElementById('btCheckInfo'); if(el){ el.className='warn'; el.textContent='检查失败: '+(e.message||e); } });
}
function stopIncrementalTagging(){
  var sb=document.getElementById('btStopBtn');
  if(sb){ sb.disabled=true; sb.textContent='正在停止...'; }
  var prog=document.getElementById('btProgress');
  if(prog) prog.textContent='正在停止任务...';
  api('/api/scrapeJob/cancel').then(function(r){return r.json();}).then(function(j){
    if(!j.cancelling){
      if(sb){ sb.classList.add('hidden'); sb.disabled=false; sb.textContent='停止'; }
    }
  }).catch(function(e){
    if(sb){ sb.disabled=false; sb.textContent='停止'; }
    if(prog) prog.textContent='停止失败: '+(e&&e.message?e.message:e);
  });
}
var scrapeJobActive=false;
var scrapePollTimer=null;
var scrapePollToken=0;
var scrapePollRetries=0;
function btSetProgress(cur,total,text){
  var pct=total>0?Math.max(0,Math.min(100,Math.round(cur/total*100))):0;
  var wrap=document.getElementById('btProgressWrap');
  var fill=document.getElementById('btProgressFill');
  var prog=document.getElementById('btProgress');
  var pctEl=document.getElementById('btProgressPct');
  if(wrap) wrap.classList.remove('hidden');
  if(fill) fill.style.width=pct+'%';
  if(pctEl) pctEl.textContent=pct+'%';
  if(prog){ prog.className='muted'; prog.textContent=text||('已处理 '+cur+' / '+total+'（'+pct+'%）'); }
}
function btSetRunningUI(running){
  var btn=document.getElementById('btStartBtn');
  var stopBtn=document.getElementById('btStopBtn');
  if(btn) btn.disabled=!!running;
  if(stopBtn){
    if(running){ stopBtn.classList.remove('hidden'); stopBtn.disabled=false; stopBtn.textContent='停止'; }
    else { stopBtn.classList.add('hidden'); stopBtn.disabled=false; stopBtn.textContent='停止'; }
  }
  scrapeJobActive=!!running;
}
function btFailed(msg){
  btSetRunningUI(false);
  var fill=document.getElementById('btProgressFill'); if(fill) fill.style.width='0%';
  var prog=document.getElementById('btProgress'); if(prog){ prog.className='warn'; prog.textContent='失败: '+msg; }
  var info=document.getElementById('btCheckInfo'); if(info){ info.className='warn'; info.textContent='刮削元数据失败: '+msg; }
  setStatus('刮削元数据失败: '+msg);
}
function btApplyJobDone(st, reloadAfter){
  var target=st.target||0, processed=st.processed||0;
  btSetRunningUI(false);
  if(st.canceled){
    btSetProgress(processed,target,'已停止：共处理 '+processed+' 首，成功 '+((st.ok||0)-(st.noop||0))+' 首');
    var infoC=document.getElementById('btCheckInfo'); if(infoC) infoC.textContent='刮削元数据已停止';
    setStatus('刮削元数据已停止');
  }else if(st.error && !processed){
    btFailed(st.error);
    return;
  }else{
    var doneMsg='刮削元数据完成：共处理 '+processed+' 首，成功 '+((st.ok||0)-(st.noop||0))+' 首，无变化 '+(st.noop||0)+' 首，失败/跳过 '+(st.errors||0)+' 首';
    btSetProgress(processed,target,doneMsg);
    var infoD=document.getElementById('btCheckInfo'); if(infoD) infoD.textContent=doneMsg;
    setStatus(doneMsg);
  }
  if(reloadAfter){
    if(typeof updateBatchTagCheck==='function') updateBatchTagCheck();
    reloadSongs();
  }
}
function pollScrapeJob(){
  clearTimeout(scrapePollTimer);
  var token=scrapePollToken;
  if(!document.getElementById('btResult')) return; // modal closed: keep job running in background
  api('/api/scrapeJob/status').then(function(r){
    if(!r.ok) throw new Error('HTTP '+r.status);
    return r.json();
  }).then(function(st){
    if(token!==scrapePollToken) return;
    if(!document.getElementById('btResult')) return;
    scrapePollRetries=0;
    if(st.running || !st.done){
      btSetRunningUI(true);
      var info=document.getElementById('btCheckInfo');
      if(info){ info.className='muted'; info.textContent='后台刮削元数据任务正在运行...'; }
      btSetProgress(st.processed||0,st.target||0,'正在刮削：'+(st.processed||0)+' / '+(st.target||0));
      scrapePollTimer=setTimeout(pollScrapeJob,500);
      return;
    }
    btApplyJobDone(st, true);
  }).catch(function(e){
    if(token!==scrapePollToken) return;
    if(!document.getElementById('btResult')) return;
    scrapePollRetries++;
    if(scrapePollRetries>10){ btFailed(e&&e.message?e.message:e); return; }
    scrapePollTimer=setTimeout(pollScrapeJob,1200);
  });
}
function checkExistingScrapeJob(){
  clearTimeout(scrapePollTimer);
  var token=++scrapePollToken;
  api('/api/scrapeJob/status').then(function(r){return r.json();}).then(function(st){
    if(token!==scrapePollToken) return;
    if(!document.getElementById('btResult')) return;
    if(st && st.running){
      btSetRunningUI(true);
      var info=document.getElementById('btCheckInfo');
      if(info){ info.className='muted'; info.textContent='检测到未完成的刮削元数据任务，已恢复进度显示'; }
      btSetProgress(st.processed||0,st.target||0,'正在刮削：'+(st.processed||0)+' / '+(st.target||0));
      pollScrapeJob();
      return;
    }
    if(st && st.done && st.started_at && ((st.processed||0)>0 || st.canceled)){
      btSetRunningUI(false);
      btSetProgress(st.processed||0,st.target||0,'');
      var msg;
      if(st.canceled) msg='上次刮削元数据已停止：共处理 '+(st.processed||0)+' 首，成功 '+((st.ok||0)-(st.noop||0))+' 首';
      else msg='上次刮削元数据完成：共处理 '+(st.processed||0)+' 首，成功 '+((st.ok||0)-(st.noop||0))+' 首，无变化 '+(st.noop||0)+' 首，失败/跳过 '+(st.errors||0)+' 首';
      btSetProgress(st.processed||0,st.target||0,msg);
      var infoD=document.getElementById('btCheckInfo'); if(infoD) infoD.textContent=msg;
    }else{
      btSetRunningUI(false);
    }
  }).catch(function(){});
}
function startIncrementalTagging(){
  var fields=btSelectedFields();
  if(!fields.length){ appAlert('请至少选择一个要补充的标签'); return; }
  var scopeEl=document.getElementById('btScope'); var scope=scopeEl?scopeEl.value:'filtered';
  var limitEl=document.getElementById('btLimit'); var limit=limitEl?parseInt(limitEl.value,10):0; if(isNaN(limit)) limit=0;
  var owEl=document.getElementById('btOverwrite'); var ow=owEl?owEl.checked:true;
  var scEl=document.getElementById('btSkipComplete'); var sc=scEl?scEl.checked:true;
  var btn=document.getElementById('btStartBtn'); if(btn) btn.disabled=true;
  var stopBtn=document.getElementById('btStopBtn');
  if(stopBtn){ stopBtn.classList.add('hidden'); stopBtn.disabled=false; stopBtn.textContent='停止'; }
  var resultBox=document.getElementById('btResult');
  var info=document.getElementById('btCheckInfo');
  var wrap=document.getElementById('btProgressWrap');
  if(resultBox){ resultBox.innerHTML=''; resultBox.hidden=true; }
  if(wrap) wrap.classList.add('hidden');
  if(info){ info.className='muted'; info.innerHTML=loadingInline('正在启动刮削元数据任务...'); }
  setStatus('刮削元数据：启动中...');
  var params=['fields='+encodeURIComponent(fields.join(',')),'scope='+encodeURIComponent(scope),'limit='+encodeURIComponent(String(limit)),'overwrite='+(ow?'1':'0'),'skip_complete='+(sc?'1':'0')];
  if(scope==='filtered') appendCurrentListFilterParams(params);
  api('/api/scrapeJob/start?'+params.join('&')).then(function(r){
    return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });
  }).then(function(j){
    if(!j.started || j.done){
      if(info) info.textContent='所选标签没有缺失的歌曲';
      if(resultBox){ resultBox.hidden=false; resultBox.innerHTML='<div class="ok">所选标签没有缺失的歌曲</div>'; }
      btSetRunningUI(false);
      setStatus('无需补充：所选标签没有缺失');
      return;
    }
    if(info){
      if(!ow && !sc) info.textContent='共找到 '+(j.total_missing||0)+' 首缺少所选标签的歌曲，本次处理 '+(j.target||0)+' 首'+((limit===0)?'（全部）':'');
      else if(!sc) info.textContent='范围内共 '+(j.total_songs||j.eligible_count||0)+' 首歌曲，本次处理 '+(j.target||0)+' 首'+((limit===0)?'（全部）':'');
      else info.textContent='共找到 '+(j.total_missing||0)+' 首缺少所选标签的歌曲，本次处理 '+(j.target||0)+' 首'+((limit===0)?'（全部）':'');
    }
    btSetRunningUI(true);
    btSetProgress(0,j.target||0,'准备开始...');
    clearTimeout(scrapePollTimer);
    scrapePollToken++;
    pollScrapeJob();
  }).catch(function(e){
    btFailed(e&&e.message?e.message:e);
  });
}
var orgPresets=[
  {label:'歌手 / 专辑 / 歌手 - 歌名', tpl:'{artist}/{album}/{artist} - {title}.{ext}'},
  {label:'歌手 / 专辑 / 曲目号 - 歌名', tpl:'{artist}/{album}/{track} - {title}.{ext}'},
  {label:'歌手 - 专辑 / 曲目号 - 歌名', tpl:'{artist} - {album}/{track} - {title}.{ext}'},
  {label:'歌手 / 年份 - 专辑 / 歌手 - 歌名', tpl:'{artist}/{year} - {album}/{artist} - {title}.{ext}'},
  {label:'专辑 / 曲目号 - 歌名', tpl:'{album}/{track} - {title}.{ext}'},
  {label:'歌手 / 歌名', tpl:'{artist}/{title}.{ext}'},
  {label:'歌手 / 专辑 / 保留原文件名', tpl:'{artist}/{album}/{filename}.{ext}'},
  {label:'自定义模板', tpl:'custom'}
];
var orgSample={artist:'周杰伦',album:'范特西',title:'简单爱',year:'2001',track:'03',disc:'01',ext:'flac',format:'flac',filename:'简单爱 (1)'};
function orgExample(tpl){
  var out=String(tpl||'');
  if(!out.trim()) out='{artist}/{album}/{artist} - {title}.{ext}';
  for(var k in orgSample){
    if(Object.prototype.hasOwnProperty.call(orgSample,k)){
      out=out.split('{'+k+'}').join(orgSample[k]);
    }
  }
  out=out.replace(/[\\:*?"<>|]/g,'_').replace(/^\/+/, '');
  return out;
}
function updateOrgExample(){
  var tplEl=document.getElementById('org_tpl'); if(!tplEl) return;
  var presEl=document.getElementById('orgPreset'); if(presEl) presEl.value='7';
  var tpl=tplEl.value;
  for(var i=0;i<orgPresets.length-1;i++){
    if(orgPresets[i].tpl===tpl){ if(presEl) presEl.value=String(i); break; }
  }
  var ex=orgExample(tpl);
  var el=document.getElementById('orgExample');
  if(el) el.innerHTML='示例歌曲：<b>周杰伦</b>《简单爱》（专辑《范特西》，2001年，第3首，flac）<br>整理后路径：<span class="ok">'+esc(ex)+'</span>';
}
function openOrganize(){
  var opts='';
  for(var i=0;i<orgPresets.length;i++){ opts+='<option value="'+i+'">'+esc(orgPresets[i].label)+'</option>'; }
  var presets=orgPresets;
  var html='<div class="formrow"><div class="muted">常用组合</div><select id="orgPreset">'+opts+'</select></div>'
    +'<div class="formrow"><div class="muted">路径模板</div><input type="text" id="org_tpl" value="{artist}/{album}/{artist} - {title}.{ext}"></div>'
    +'<div id="orgExample" class="edit-path" style="line-height:1.8"></div>'
    +'<div class="muted" style="font-size:12px;line-height:1.8;margin:8px 0">'
    +'<b>模板变量说明：</b><br>'
    +'{artist}=歌手 · {album}=专辑 · {title}=歌名 · {year}=年份 · {track}=曲目号（自动补零，如 03） · {disc}=碟号 · {ext}=扩展名（如 flac） · {format}=格式 · {filename}=原文件名<br>'
    +'斜杠 <b>/</b> 表示创建文件夹层级。留空路径段会自动跳过；未知歌手/专辑会使用“未知歌手/未知专辑”。<br>'
    +'执行前建议先点“预览整理”，目标文件已存在时会自动跳过；移动后可在“操作历史”中撤销。</div>'
    +'<div style="margin:10px 0"><button id="orgPreviewBtn">预览整理</button> <button class="primary" id="orgApplyBtn">执行整理</button></div>'
    +'<div id="orgResult" class="items"><div class="muted">尚未预览</div></div>';
  openModal('整理归档', html);
  var presetEl=document.getElementById('orgPreset');
  var tplEl=document.getElementById('org_tpl');
  presetEl.onchange=function(){
    var idx=parseInt(presetEl.value,10);
    if(!isNaN(idx) && presets[idx] && presets[idx].tpl!=='custom'){
      tplEl.value=presets[idx].tpl;
    }
    updateOrgExample();
    var box=document.getElementById('orgResult'); if(box) box.innerHTML='<div class="muted">模板已更新，请重新预览</div>';
  };
  tplEl.oninput=function(){
    updateOrgExample();
    var box=document.getElementById('orgResult'); if(box) box.innerHTML='<div class="muted">模板已修改，请重新预览</div>';
  };
  updateOrgExample();
  document.getElementById('orgPreviewBtn').onclick = function(){
    var tpl=document.getElementById('org_tpl').value;
    document.getElementById('orgResult').innerHTML=loadingHtml('计算中...');
    api('/api/organize/preview',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({template:tpl})}).then(function(r){return r.json();}).then(function(j){
      if(j.error) throw new Error(j.error);
      var ch=j.changes||[];
      var h='<div class="muted">总计 '+j.total+' 首，不变 '+j.unchanged+'，待移动 '+(ch.filter(function(x){return !x.conflict;}).length)+'，冲突 '+j.conflicts+(j.suffixed?('，同名自动命名 '+j.suffixed):'')+(j.truncated?'（仅显示前 '+ch.length+' 条）':'')+'</div>';
      var limit=Math.min(ch.length,300);
      for(var i=0;i<limit;i++){ var c=ch[i]; h+='<div class="item">'+(c.conflict?'<span class="warn">[冲突] '+esc(c.reason||'')+'</span><br>':(c.autosuffix?'<span class="muted">[同名自动命名]</span><br>':''))+esc(c.from)+'<br><span class="ok">→ '+esc(c.to)+'</span></div>'; }
      if(ch.length>limit) h+='<div class="muted">...还有 '+(ch.length-limit)+' 条</div>';
      document.getElementById('orgResult').innerHTML=h || '<div class="muted">无需移动</div>';
    }).catch(function(e){ document.getElementById('orgResult').innerHTML='<div class="warn">预览失败: '+esc(e)+'</div>'; });
  };
  document.getElementById('orgApplyBtn').onclick = function(){
    var tpl=document.getElementById('org_tpl').value;
    appConfirm('确认按模板移动/重命名文件？移动后可通过操作历史撤销。',{title:'整理归档',okText:'执行整理'}).then(function(ok){
      if(!ok) return;
      setStatus('整理执行中...');
      document.getElementById('orgResult').innerHTML='<div class="bt-progress-wrap"><div style="display:flex;align-items:center;gap:8px"><div class="bt-progressbar" style="flex:1"><span id="orgProgressFill" class="bt-progressfill"></span></div><span id="orgProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">0%</span></div><div id="orgProgressInfo" class="muted" style="font-size:12px;margin-top:6px">准备中...</div></div>';
      var orgStopped=false; var orgTimer=null; var orgSeen=false;
      function orgStopPoll(){ orgStopped=true; if(orgTimer){ clearTimeout(orgTimer); orgTimer=null; } }
      function orgUpdateBar(st){
        var fill=document.getElementById('orgProgressFill'); var pctEl=document.getElementById('orgProgressPct'); var info=document.getElementById('orgProgressInfo');
        if(!fill||!pctEl||!info) return;
        var pct=st.total>0?Math.max(0,Math.min(100,Math.round(st.processed*100/st.total))):0;
        fill.style.width=pct+'%'; pctEl.textContent=pct+'%';
        if(st.finalizing&&!st.done) info.textContent='文件已全部移动，正在更新索引与数据库…';
        else info.textContent='已处理 '+st.processed+' / '+st.total+' 首，已移动 '+st.moved+' 个';
      }
      function orgPoll(){
        if(orgStopped) return;
        api('/api/organize/progress').then(function(r){return r.json();}).then(function(st){
          if(orgStopped) return;
          if(st.running){ orgSeen=true; orgUpdateBar(st); }
          else if(st.done&&orgSeen){ orgUpdateBar(st); orgStopPoll(); return; }
          orgTimer=setTimeout(orgPoll,250);
        }).catch(function(){ if(!orgStopped) orgTimer=setTimeout(orgPoll,600); });
      }
      orgPoll();
      api('/api/organize/apply',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({template:tpl})}).then(function(r){return r.json();}).then(function(j){
        if(j.error) throw new Error(j.error);
        orgStopPoll();
        var fill=document.getElementById('orgProgressFill'); if(fill) fill.style.width='100%';
        var msg='整理完成: 移动 '+j.moved+' 个'+(j.suffixed?('，同名自动命名 '+j.suffixed+' 个'):'')+(j.conflicts_skipped?('，跳过冲突 '+j.conflicts_skipped+' 个'):'')+(j.errors&&j.errors.length?('，错误 '+j.errors.length+' 个'):'');
        setStatus(msg);
        var h='<div class="ok">'+esc(msg)+'</div>';
        var es=j.errors||[]; for(var i=0;i<es.length;i++) h+='<div class="item warn">'+esc(es[i].path)+' → '+esc(es[i].error)+'</div>';
        document.getElementById('orgResult').innerHTML=h;
        reloadSongs();
      }).catch(function(e){ orgStopPoll(); setStatus('整理失败: '+(e.message||e)); document.getElementById('orgResult').innerHTML='<div class="warn">整理失败: '+esc(e.message||e)+'</div>'; });
    });
  };
}
var folderSidebarOpen=false;
var folderCurrentPath='';
var currentFolderFilter='';
var folderNavStack=[];
var folderReqSeq=0;
var folderLoadPath='';
var folderEntries=[];
var folderTotal=0;
var folderTotalDirs=0;
var folderTotalFiles=0;
var folderHasMore=false;
var folderLoadingMore=false;
var folderScrollPending=false;
var FOLDER_PAGE_SIZE=200;
function updateFolderBackBtn(){
  var b=document.getElementById('folderBackBtn');
  if(b) b.disabled=folderNavStack.length===0;
}
function updateFolderBtnState(){
  var b=document.getElementById('folderBtn'); if(!b) return;
  var open=folderSidebarOpen;
  b.classList.toggle('active', open);
  b.setAttribute('aria-pressed', open?'true':'false');
}
function toggleFolderSidebar(){
  if(folderSidebarOpen){ closeFolderSidebar(); return; }
  /* 文件浏览与歌手列表互斥：打开其中一个时自动关闭另一个 */
  if(artistSideOpen) closeArtistSidebar();
  folderSidebarOpen=true;
  folderNavStack=[];
  updateFolderBackBtn();
  updateFolderBtnState();
  var sb=document.getElementById('folderSidebar'); if(sb) sb.classList.remove('hidden');
  updateSideBackdrop();
  loadFolder(folderCurrentPath||'', false);
}
function closeFolderSidebar(){
  folderSidebarOpen=false;
  folderNavStack=[];
  folderReqSeq++;
  folderEntries=[];
  folderHasMore=false;
  folderLoadingMore=false;
  updateFolderBackBtn();
  updateFolderBtnState();
  var sb=document.getElementById('folderSidebar'); if(sb) sb.classList.add('hidden');
  updateSideBackdrop();
  var hadFilter=!!currentFolderFilter;
  currentFolderFilter='';
  folderCurrentPath='';
  if(hadFilter) reloadSongs();
}
function goBackFolder(){
  if(!folderNavStack.length) return;
  var prev=folderNavStack.pop();
  loadFolder(prev.path, true, {restoreScrollTop: prev.scrollTop || 0, skipPush: true});
}
function folderUrl(p, offset){
  var q='offset='+offset+'&limit='+FOLDER_PAGE_SIZE;
  if(p) q='path='+encodeURIComponent(p)+'&'+q;
  return '/api/folders?'+q;
}
function loadFolder(p, applyFilter, opts){
  opts=opts||{};
  var list=document.getElementById('folderList'); if(!list) return;
  var clean=filepathClean(p);
  if(!opts.skipPush && clean && folderCurrentPath && clean!==filepathClean(folderCurrentPath)){
    folderNavStack.push({path:folderCurrentPath, scrollTop:list.scrollTop||0});
  }
  updateFolderBackBtn();
  var seq=++folderReqSeq;
  folderLoadPath=clean;
  folderEntries=[];
  folderHasMore=false;
  folderLoadingMore=false;
  list.innerHTML=loadingHtml('加载文件夹...');
  api(folderUrl(clean, 0)).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
    if(seq!==folderReqSeq || !folderSidebarOpen) return;
    folderCurrentPath=j.path||'';
    folderLoadPath=folderCurrentPath;
    folderTotal=j.total||0;
    folderTotalDirs=j.total_dirs||0;
    folderTotalFiles=j.total_files||0;
    folderHasMore=!!j.has_more;
    folderEntries=j.entries||[];
    renderFolderBreadcrumb(j.breadcrumbs||[]);
    renderFolderList();
    if(opts.restoreScrollTop!==undefined){ try{ list.scrollTop=opts.restoreScrollTop; }catch(e){} }
    updateFolderBackBtn();
    if(applyFilter){
      currentFolderFilter=folderCurrentPath;
      reloadSongs();
    }
  }).catch(function(e){
    if(seq!==folderReqSeq) return;
    var l=document.getElementById('folderList'); if(l) l.innerHTML='<div class="warn" style="padding:10px;font-size:12px">加载失败: '+esc(e.message||e)+'</div>';
    setStatus('文件夹加载失败: '+(e.message||e));
    updateFolderBackBtn();
  });
}
function filepathClean(p){
  p=String(p||'');
  while(p.length>1 && p.charAt(p.length-1)==='/') p=p.slice(0,-1);
  return p;
}
function renderFolderBreadcrumb(crumbs){
  var box=document.getElementById('folderBreadcrumb'); if(!box) return;
  if(!crumbs.length){ box.innerHTML=''; return; }
  var h='';
  for(var i=0;i<crumbs.length;i++){
    var c=crumbs[i]; var cur=(i===crumbs.length-1);
    if(i>0) h+='<span class="folder-crumb-sep">/</span>';
    h+='<button class="folder-crumb'+(cur?' current':'')+'" data-folder-path="'+esc(c.path||'')+'"'+(cur?' disabled':'')+'>'+esc(c.name||'')+'</button>';
  }
  box.innerHTML=h;
  var btns=box.querySelectorAll('[data-folder-path]');
  for(var b=0;b<btns.length;b++){
    (function(el){ if(el.disabled) return; var pth=el.getAttribute('data-folder-path')||''; el.onclick=function(){ loadFolder(pth, true); }; })(btns[b]);
  }
}
function folderRowHtml(e){
  var kind=e.kind||'dir';
  if(kind==='dir'){
    return '<div class="folder-row" data-folder-path="'+esc(e.path||'')+'"><span class="f-icon"><i class="iconfont ri-folder-settings-line"></i></span><div class="f-main"><div class="f-name">'+esc(e.name||'')+'</div></div></div>';
  }
  var meta=[];
  if(e.artist) meta.push(esc(e.artist));
  if(e.album) meta.push(esc(e.album));
  if(e.format) meta.push(esc(String(e.format).toUpperCase()));
  if(e.size>0) meta.push(esc(fmtBytes(e.size)));
  return '<div class="folder-row" data-song-path="'+esc(e.path||'')+'"><span class="f-icon"><i class="iconfont ri-music-2-fill"></i></span><div class="f-main"><div class="f-name">'+esc(e.title||e.name||'')+'</div>'+(meta.length?'<div class="f-meta">'+meta.join(' · ')+'</div>':'')+'</div></div>';
}
function folderRowsHtml(from, to){
  var h='';
  for(var i=from;i<to;i++){
    if(i===folderTotalDirs && folderTotalDirs<folderTotal){
      h+='<div class="folder-section-title">文件 ('+folderTotalFiles+')</div>';
    }
    h+=folderRowHtml(folderEntries[i]);
  }
  return h;
}
function renderFolderList(){
  var box=document.getElementById('folderList'); if(!box) return;
  var h='';
  if(!folderTotal && folderTotalDirs<=0){
    h='<div class="folder-empty">当前文件夹下没有内容</div>';
  }else{
    if(folderTotalDirs>0) h+='<div class="folder-section-title">文件夹 ('+folderTotalDirs+')</div>';
    h+=folderRowsHtml(0, folderEntries.length);
  }
  h+='<div class="folder-load-hint" id="folderLoadHint"></div>';
  box.innerHTML=h;
  updateFolderLoadHint();
}
function updateFolderLoadHint(){
  var el=document.getElementById('folderLoadHint'); if(!el) return;
  if(folderHasMore) el.textContent='继续滚动加载更多…（已加载 '+folderEntries.length+' / '+folderTotal+'）';
  else if(folderTotal>0) el.textContent='共 '+folderTotal+' 项';
  else el.textContent='';
}
function folderMaybeLoadMore(){
  var list=document.getElementById('folderList');
  if(!list || !folderSidebarOpen || !folderHasMore || folderLoadingMore) return;
  if(list.scrollTop + list.clientHeight >= list.scrollHeight - 600) folderLoadMorePage();
}
function folderLoadMorePage(){
  if(folderLoadingMore || !folderHasMore || !folderSidebarOpen) return;
  folderLoadingMore=true;
  var seq=folderReqSeq;
  var from=folderEntries.length;
  api(folderUrl(folderLoadPath, from)).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
    folderLoadingMore=false;
    if(seq!==folderReqSeq || !folderSidebarOpen) return;
    var fresh=j.entries||[];
    if(!fresh.length){ folderHasMore=false; updateFolderLoadHint(); return; }
    folderTotal=j.total||folderTotal;
    folderTotalDirs=j.total_dirs||folderTotalDirs;
    folderTotalFiles=j.total_files||folderTotalFiles;
    folderHasMore=!!j.has_more;
    folderEntries=folderEntries.concat(fresh);
    var box=document.getElementById('folderList'); if(!box) return;
    var h=folderRowsHtml(from, folderEntries.length);
    var hint=document.getElementById('folderLoadHint');
    if(hint && hint.parentNode===box){ hint.insertAdjacentHTML('beforebegin', h); } else { box.insertAdjacentHTML('beforeend', h); }
    updateFolderLoadHint();
  }).catch(function(e){
    folderLoadingMore=false;
    setStatus('加载更多失败: '+(e.message||e));
  });
}
function openEditFromFolder(path){
  if(!path) return;
  if(songCache[path]){ openEdit(path); return; }
  api('/api/song?path='+encodeURIComponent(path)).then(function(r){return r.json();}).then(function(j){
    if(j.error) throw new Error(j.error);
    songCache[path]=j.song||{path:path};
    openEdit(path);
  }).catch(function(e){ setStatus('打开歌曲失败: '+(e&&e.message?e.message:e)); });
}
/* 重复检测：检测结果全量缓存在后端内存中；默认展示统计概览（全部口径），
   「查看详情」按分页从后端读取明细列表；「移入回收站」由后端执行全部推荐删除项 */
var dupViewMode='summary';
var dupSummary=null;      // /api/duplicates 返回：{priority, summary, track_total, album_total}
var dupDetail=null;       // /api/duplicates/detail 返回：{page, page_size, total, track_total, album_total, groups, priority}
var dupDetailPage=1;
var dupDetailPageSize=50;
var dupDetailLoadedPages=1;   // 详情页已加载的页数（滚动到底部自动追加下一页）
var dupAutoLoading=false;
var dupTrackLegendRendered=false;
var dupAlbumLegendRendered=false;
var dupScrollHandler=null;
var dupDetecting=false;
var dupGen=0;
function openTools(){
  dupGen++;
  if(typeof dupDeleteProgressStop==='function') dupDeleteProgressStop();
  dupDetecting=false; // 旧检测流程已由世代号作废，允许立即开始新检测
  dupViewMode='summary';
  dupSummary=null;
  dupDetail=null;
  dupDetailPage=1;
  openModal('重复检测', '<div id="toolsResult" class="items">'+loadingHtml('正在检测重复歌曲...')+'</div>', 'modal-wide');
  dupStartDetect();
}
function dupProgressHtml(){
  return '<div class="bt-progress-wrap"><div style="display:flex;align-items:center;gap:8px"><div class="bt-progressbar" style="flex:1"><span id="dupProgressFill" class="bt-progressfill"></span></div><span id="dupProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">0%</span></div><div id="dupProgressInfo" class="muted" style="font-size:12px;margin-top:6px">正在扫描曲库并比对…</div></div>';
}
function dupStartDetect(){
  var box=document.getElementById('toolsResult'); if(!box) return;
  if(dupDetecting){ showToast('正在检测中，请稍候...'); return; }
  var myGen=dupGen;
  dupDetecting=true;
  box.innerHTML=dupProgressHtml();
  var stopped=false; var timer=null;
  function dupStopPoll(){ stopped=true; if(timer){ clearTimeout(timer); timer=null; } }
  function dupPoll(){
    if(stopped||myGen!==dupGen) return;
    if(!document.getElementById('toolsResult')){ dupStopPoll(); dupDetecting=false; return; }
    api('/api/duplicates/progress').then(function(r){return r.json();}).then(function(st){
      if(stopped||myGen!==dupGen) return;
      var fill=document.getElementById('dupProgressFill'), pctEl=document.getElementById('dupProgressPct'), info=document.getElementById('dupProgressInfo');
      if(fill&&pctEl&&info){
        var pct=st.total>0?Math.max(0,Math.min(100,Math.round(st.processed*100/st.total))):0;
        fill.style.width=pct+'%'; pctEl.textContent=pct+'%';
        info.textContent=st.total>0?('已比对 '+st.processed+' / '+st.total+' 首'):'正在扫描曲库...';
      }
      timer=setTimeout(dupPoll,250);
    }).catch(function(){ if(!stopped&&myGen===dupGen) timer=setTimeout(dupPoll,600); });
  }
  dupPoll();
  api('/api/duplicates').then(function(r){return r.json();}).then(function(j){
    dupStopPoll(); dupDetecting=false;
    if(myGen!==dupGen||!document.getElementById('toolsResult')) return;
    if(j.error) throw new Error(j.error);
    dupSummary=j;
    dupDetail=null;
    dupViewMode='summary';
    dupDetailPage=1;
    renderDupView();
  }).catch(function(e){
    dupStopPoll(); dupDetecting=false;
    if(myGen!==dupGen) return;
    var b=document.getElementById('toolsResult');
    if(b) b.innerHTML='<div class="warn">检测失败: '+esc(e.message||e)+'</div>';
  });
}
function dupRefresh(){
  if(dupDetecting){ showToast('正在检测中，请稍候...'); return; }
  dupStartDetect();
}
function updateDupDeleteBtn(){
  var nodes=document.querySelectorAll('.dup-check:checked');
  var prot=dupProtectedPathsFromGroups((dupDetail&&dupDetail.groups)||[]);
  var cnt=0;
  for(var i=0;i<nodes.length;i++){ if(!prot[nodes[i].value||'']) cnt++; }
  var btn=document.getElementById('deleteDupBtn');
  if(btn){ btn.disabled=cnt===0; btn.innerHTML='<i class="iconfont ri-delete-bin-line"></i> 移入回收站 ('+cnt+')'; }
}
function dupHasDiff(vals){
  if(!vals || !vals.length) return false;
  var first=String(vals[0]==null?'':vals[0]).trim();
  for(var i=1;i<vals.length;i++){
    if(String(vals[i]==null?'':vals[i]).trim()!==first) return true;
  }
  return false;
}
function dupFieldHtml(label,val,diff){
  var txt=(val==null||val==='')?'-':String(val);
  return '<span class="dup-field'+(diff?' diff':'')+'"><span class="k">'+esc(label)+'</span><span class="v">'+esc(txt)+'</span></span>';
}
function renderDupView(){
  var box=document.getElementById('toolsResult'); if(!box) return;
  if(dupViewMode==='detail' && dupDetail){ renderDupDetail(dupDetail); return; }
  if(!dupSummary){ box.innerHTML='<div class="fn-empty" style="margin-top:10px">尚未检测</div>'; return; }
  renderDupSummary(dupSummary);
}
function dupStatHtml(num,label){
  return '<div class="dup-stat"><div class="dup-stat-num">'+esc(String(num))+'</div><div class="dup-stat-cap">'+esc(label)+'</div></div>';
}
function dupProtectedPathsFromGroups(groups){
  var prot={}; var albumDel={}; var i,g,d;
  for(i=0;i<groups.length;i++){
    g=groups[i]||{};
    if(g.kind==='album'){
      var dl=g.delete||[];
      for(d=0;d<dl.length;d++){ if(dl[d]) albumDel[dl[d]]=true; }
    }
  }
  for(i=0;i<groups.length;i++){
    g=groups[i]||{};
    if(g.kind==='track' && g.keep && !albumDel[g.keep]){ prot[g.keep]=true; }
  }
  return prot;
}
function renderDupSummary(j){
  var box=document.getElementById('toolsResult'); if(!box) return;
  var s=(j&&j.summary)||{};
  var prioLabels={'quality':'音质优先','size':'大小优先','metadata':'元数据优先'};
  var prio=prioLabels[(j&&j.priority)||'']||'音质优先';
  var rec=(s&&s.recommended_delete)||0;
  var h='<div class="dup-toolbar"><button class="primary" id="dupDetailBtn" title="查看重复歌曲与重复专辑明细"><i class="iconfont ri-eye-line"></i> 查看详情</button>'+(rec?'<button class="danger" id="dupDeleteAllBtn" title="将全部建议删除的重复文件批量移入回收站"><i class="iconfont ri-delete-bin-line"></i> 移入回收站 ('+rec+')</button>':'')+'<button id="dupRefreshBtn" title="重新检测"><i class="iconfont ri-refresh-line"></i> 刷新</button><span class="muted">已按「'+esc(prio)+'」策略智能预选建议保留项</span></div>';
  if(!(s.track_groups||0)&&!(s.album_groups||0)){
    h+='<div class="fn-empty" style="margin-top:10px">没有检测到重复歌曲</div>';
  }else{
    h+='<div class="dup-stats-grid">'
      +dupStatHtml(s.track_groups||0,'重复歌曲组')
      +dupStatHtml(s.track_songs||0,'涉及歌曲')
      +dupStatHtml(s.track_delete||0,'歌曲建议删除')
      +dupStatHtml(fmtBytes(s.track_delete_size||0),'歌曲可释放')
      +dupStatHtml(s.album_groups||0,'重复专辑组')
      +dupStatHtml(s.album_songs||0,'专辑涉及歌曲')
      +dupStatHtml(s.album_delete||0,'专辑建议删除')
      +dupStatHtml(fmtBytes(s.album_delete_size||0),'专辑可释放')
      +'</div>';
    h+='<div class="muted" style="margin-top:2px">点击「查看详情」对比每首文件的元数据 / 格式 / 码率 / 大小 / 时长，可逐首试听或删除（明细分页展示）；「移入回收站」会一次性处理全部建议删除项；删除后移入回收站，可在操作历史中撤销。</div>';
  }
  box.innerHTML=h;
  var det=document.getElementById('dupDetailBtn');
  if(det) det.onclick=function(){ dupViewMode='detail'; dupDetailPage=1; dupLoadDetailPage(); };
  var delAll=document.getElementById('dupDeleteAllBtn');
  if(delAll) delAll.onclick=function(){ dupDeleteAllFromSummary(); };
  var ref=document.getElementById('dupRefreshBtn');
  if(ref) ref.onclick=dupRefresh;
}
function dupLoadDetailPage(){
  var box=document.getElementById('toolsResult'); if(!box) return;
  box.innerHTML=loadingHtml('正在加载明细...');
  api('/api/duplicates/detail?page='+dupDetailPage+'&page_size='+dupDetailPageSize).then(function(r){return r.json();}).then(function(j){
    if(!document.getElementById('toolsResult')) return;
    if(j.error){ appAlert(j.error); dupViewMode='summary'; renderDupView(); return; }
    dupDetail=j;
    renderDupDetail(j);
  }).catch(function(e){
    if(!document.getElementById('toolsResult')) return;
    appAlert('加载明细失败: '+(e.message||e));
    dupViewMode='summary';
    renderDupView();
  });
}
var dupDeletePollTimer=null;
var dupDeletePollSeq=0;
function dupSetBtnBusy(btn,busy,origHtml){
  if(!btn) return;
  if(busy){ btn.disabled=true; btn.innerHTML='<span class="ma-spinner"></span> 正在移入...'; }
  else { btn.disabled=false; if(origHtml!=null) btn.innerHTML=origHtml; }
}
function dupDeleteBarUpdate(st){
  var fill=document.getElementById('dupDeleteProgressFill');
  var pctEl=document.getElementById('dupDeleteProgressPct');
  var info=document.getElementById('dupDeleteProgressInfo');
  if(!fill||!pctEl||!info) return;
  var pct=st.total>0?Math.max(0,Math.min(100,Math.round(st.processed*100/st.total))):0;
  fill.style.width=pct+'%'; pctEl.textContent=pct+'%';
  if(st.finalizing&&!st.done) info.textContent='文件已移入回收站，正在更新索引与数据库…';
  else info.textContent='正在移入回收站 '+st.processed+' / '+st.total+(st.errors?('，失败 '+st.errors):'');
}
function dupDeleteProgressStart(){
  dupDeleteProgressStop();
  var box=document.getElementById('toolsResult'); if(!box) return;
  var el=document.getElementById('dupDeleteProgress');
  if(!el){
    el=document.createElement('div');
    el.id='dupDeleteProgress';
    el.className='bt-progress-wrap';
    el.style.margin='0 0 10px';
    el.innerHTML='<div style="display:flex;align-items:center;gap:8px"><div class="bt-progressbar" style="flex:1"><span id="dupDeleteProgressFill" class="bt-progressfill"></span></div><span id="dupDeleteProgressPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">0%</span></div><div id="dupDeleteProgressInfo" class="muted" style="font-size:12px;margin-top:6px">正在移入回收站...</div>';
    box.insertBefore(el, box.firstChild);
  }
  var seq=++dupDeletePollSeq;
  function tick(){
    if(seq!==dupDeletePollSeq) return;
    if(!document.getElementById('toolsResult')){ dupDeleteProgressStop(); return; }
    api('/api/deleteBatch/progress').then(function(r){return r.json();}).then(function(st){
      if(seq!==dupDeletePollSeq) return;
      if(st&&st.running) dupDeleteBarUpdate(st);
      dupDeletePollTimer=setTimeout(tick,250);
    }).catch(function(){ if(seq===dupDeletePollSeq) dupDeletePollTimer=setTimeout(tick,600); });
  }
  tick();
}
function dupDeleteProgressStop(){
  dupDeletePollSeq++;
  if(dupDeletePollTimer){ clearTimeout(dupDeletePollTimer); dupDeletePollTimer=null; }
  var el=document.getElementById('dupDeleteProgress');
  if(el&&el.parentNode) el.parentNode.removeChild(el);
}
function dupDeleteAllFromSummary(){
  var rec=(dupSummary&&dupSummary.summary&&dupSummary.summary.recommended_delete)||0;
  if(!rec){ appAlert('没有可批量移入回收站的重复文件'); return; }
  var prioLabels={'quality':'音质优先','size':'大小优先','metadata':'元数据优先'};
  var prio=prioLabels[(dupSummary&&dupSummary.priority)||'']||'音质优先';
  appConfirm('确认将全部 '+rec+' 个按「'+prio+'」策略建议删除的重复文件移入回收站？\n可在操作历史中撤销恢复。',{title:'移入回收站',okText:'移入回收站',danger:true}).then(function(ok){
    if(!ok) return;
    var btn=document.getElementById('dupDeleteAllBtn');
    var origHtml=btn?btn.innerHTML:'';
    dupSetBtnBusy(btn,true);
    dupDeleteProgressStart();
    setStatus('正在移入回收站...');
    api('/api/duplicates/deleteAll',{method:'POST'}).then(function(r){return r.json().then(function(j2){ if(!r.ok) throw new Error(j2.error||('HTTP '+r.status)); return j2; });}).then(function(j2){
      dupDeleteProgressStop();
      var deleted=j2.deleted||[]; var errors=j2.errors||[];
      var msg='已移入回收站 '+deleted.length+' 个重复文件'+(errors.length?('，失败 '+errors.length+' 个'):'');
      if(!deleted.length){
        setStatus(errors.length?('删除失败: '+msg):'没有文件被删除');
        if(errors.length) appAlert(msg+'\n'+errors.map(function(e){return (e.path||'')+' → '+(e.error||'');}).join('\n'));
        renderDupView();
        return;
      }
      applyDeletedPaths(deleted);
      dupDetail=null;
      dupViewMode='summary';
      dupDetailPage=1;
      if(j2.summary){ dupSummary=j2; }
      renderDupView();
      setStatus(msg);
      showToast(msg);
      if(errors.length) appAlert(msg+'\n'+errors.map(function(e){return (e.path||'')+' → '+(e.error||'');}).join('\n'));
    }).catch(function(e){ dupDeleteProgressStop(); dupSetBtnBusy(btn,false,origHtml); setStatus('删除失败: '+(e.message||e)); appAlert('删除失败: '+(e.message||e)); });
  });
}
function dupReloadDetailPage(){
  if(!document.getElementById('toolsResult')) return;
  if(dupViewMode==='detail'){ dupDetailPage=1; dupLoadDetailPage(); return; }
  renderDupView();
}
var dupTrackLegendHtml='<div class="modal-actions" style="margin:10px 0 6px"><button class="danger" id="deleteDupBtn" disabled><i class="iconfont ri-delete-bin-line"></i> 移入回收站 (0)</button><span class="muted">对比元数据 / 格式 / 码率 / 采样率 / 位深 / 大小 / 时长，高亮项为不同项；「建议保留」为按当前策略推荐的保留文件，其余已预选，可手动调整；也可点每行的「删除」逐首移除</span></div>';
var dupAlbumLegendHtml='<div class="modal-actions" style="margin:10px 0 6px"><span class="muted">重复专辑组：推荐保留歌曲最多的目录，其余目录文件已预选，可手动调整后移入回收站</span></div>';

function dupDetailPages(j){
  var total=j.total||0; var pageSize=j.page_size||dupDetailPageSize;
  return Math.max(1, Math.ceil(total/pageSize));
}
function dupTrackCardHtml(g){
  var songs=g.songs||[]; var first=songs[0]||{};
  var titles=[],artists=[],albums=[],years=[],tracks=[],discs=[],formats=[],sizes=[],durations=[],bitrates=[],srs=[],bds=[];
  for(var x=0;x<songs.length;x++){
    var sx=songs[x]||{};
    titles.push(sx.title); artists.push(sx.artist); albums.push(sx.album); years.push(sx.year); tracks.push(sx.track); discs.push(sx.disc);
    formats.push(String(sx.format||'').toUpperCase());
    sizes.push(fmtBytes(sx.size));
    durations.push(fmtAudioTime(Number(sx.duration)||0));
    bitrates.push(sx.bitrate_kbps?sx.bitrate_kbps+'kbps':'-');
    srs.push(sx.sample_rate?((sx.sample_rate/1000)+'kHz'):'-');
    bds.push(sx.bit_depth?sx.bit_depth+'bit':'-');
  }
  var md={title:dupHasDiff(titles),artist:dupHasDiff(artists),album:dupHasDiff(albums),year:dupHasDiff(years),track:dupHasDiff(tracks),disc:dupHasDiff(discs)};
  var dFormat=dupHasDiff(formats), dSize=dupHasDiff(sizes), dDur=dupHasDiff(durations);
  var dBr=dupHasDiff(bitrates), dSr=dupHasDiff(srs), dBd=dupHasDiff(bds);
  var metaNames=[];
  if(md.title) metaNames.push('标题');
  if(md.artist) metaNames.push('歌手');
  if(md.album) metaNames.push('专辑');
  if(md.year) metaNames.push('年份');
  if(md.track) metaNames.push('曲目号');
  if(md.disc) metaNames.push('碟号');
  var badges='';
  if(metaNames.length) badges+='<span class="dup-diff-badge">元数据不同: '+esc(metaNames.join('、'))+'</span>';
  if(dFormat) badges+='<span class="dup-diff-badge">格式不同</span>';
  if(dSize) badges+='<span class="dup-diff-badge">大小不同</span>';
  if(dDur) badges+='<span class="dup-diff-badge">时长不同</span>';
  if(dBr||dSr||dBd) badges+='<span class="dup-diff-badge">质量信息不同</span>';
  if(!badges) badges='<span class="dup-diff-badge same">属性一致</span>';
  var keepPath=g.keep||'';
  var recDelete={};
  var dl=(g.delete||[]);
  for(var d2=0;d2<dl.length;d2++){ if(dl[d2]) recDelete[dl[d2]]=true; }
  var h='<div class="item dup-group" data-count="'+songs.length+'"><div class="dup-group-head"><b class="dup-group-title">重复歌曲: '+esc(first.title||'')+' - '+esc(first.artist||'')+' ('+songs.length+')</b><div class="dup-diff-badges">'+badges+'</div></div>';
  for(var k=0;k<songs.length;k++){
    var s=songs[k]||{};
    h+='<div class="dup-row" data-path="'+esc(s.path||'')+'">'
      +'<label class="dup-check-wrap"><input type="checkbox" class="dup-check" value="'+esc(s.path||'')+'"'+(recDelete[s.path]?' checked':'')+'></label>'
      +'<div class="dup-main"><div class="dup-path">'+esc(s.path||'')+(s.path&&s.path===keepPath?'<span class="dup-keep-badge">建议保留</span>':'')+'</div><div class="dup-fields">'
      + dupFieldHtml('标题',s.title,md.title)
      + dupFieldHtml('歌手',s.artist,md.artist)
      + dupFieldHtml('专辑',s.album,md.album)
      + dupFieldHtml('年份',s.year,md.year)
      + dupFieldHtml('曲目号',s.track,md.track)
      + dupFieldHtml('碟号',s.disc,md.disc)
      + dupFieldHtml('格式',String(s.format||'').toUpperCase(),dFormat)
      + dupFieldHtml('码率',s.bitrate_kbps?s.bitrate_kbps+'kbps':'-',dBr)
      + dupFieldHtml('采样率',s.sample_rate?(s.sample_rate/1000+'kHz'):'-',dSr)
      + dupFieldHtml('位深',s.bit_depth?s.bit_depth+'bit':'-',dBd)
      + dupFieldHtml('大小',fmtBytes(s.size),dSize)
      + dupFieldHtml('时长',fmtAudioTime(Number(s.duration)||0),dDur)
      +'</div></div>'
      +'<button class="dup-play-btn" data-play-path="'+esc(s.path||'')+'" title="试听"><i class="iconfont ri-play-fill"></i> 试听</button>'
      +'<button class="dup-del-btn" data-del-path="'+esc(s.path||'')+'" title="移入回收站"><i class="iconfont ri-delete-bin-line"></i> 删除</button>'
      +'</div>';
  }
  h+='</div>';
  return h;
}
function dupAlbumCardHtml(g){
  var ga=g; var asongs=g.songs||[]; var keepDir=g.keep_dir||'';
  var arec={}; var adel=(ga.delete||[]);
  for(var d3=0;d3<adel.length;d3++){ if(adel[d3]) arec[adel[d3]]=true; }
  var h='<div class="item dup-album-group"><div class="dup-group-head"><b class="dup-group-title">重复专辑: '+esc(ga.key)+' ('+asongs.length+')</b>'+(keepDir?'<span class="dup-keep-badge">建议保留目录: '+esc(keepDir)+'</span>':'')+'</div>';
  for(var q=0;q<asongs.length;q++){ var sa=asongs[q]||{};
    h+='<div class="dup-album-row" data-path="'+esc(sa.path||'')+'">'
      +'<label class="dup-check-wrap"><input type="checkbox" class="dup-check" value="'+esc(sa.path||'')+'"'+(arec[sa.path]?' checked':'')+'></label>'
      +'<span class="dup-album-text">'+esc(sa.title||'')+' · '+esc(sa.path||'')+(sa.path&&keepDir&&sa.path.indexOf(keepDir+'/')===0?'<span class="dup-keep-badge">建议保留</span>':'')+'</span>'
      +'</div>';
  }
  h+='</div>';
  return h;
}
function dupBindDetailControls(scope){
  var checks=scope.querySelectorAll('.dup-check');
  for(var c=0;c<checks.length;c++){ checks[c].onchange=updateDupDeleteBtn; }
  var pbtns=scope.querySelectorAll('.dup-play-btn');
  for(var pb=0;pb<pbtns.length;pb++){
    (function(el){ var pth=el.getAttribute('data-play-path')||''; el.onclick=function(ev){ if(ev&&ev.stopPropagation) ev.stopPropagation(); openPlayer(pth); }; })(pbtns[pb]);
  }
  var delbtns=scope.querySelectorAll('.dup-del-btn');
  for(var db=0;db<delbtns.length;db++){
    (function(el){ var pth=el.getAttribute('data-del-path')||''; el.onclick=function(ev){ if(ev&&ev.stopPropagation) ev.stopPropagation(); dupDeleteOne(pth, el); }; })(delbtns[db]);
  }
}
function dupBindAutoScroll(){
  var mb=document.getElementById('modalBody'); if(!mb) return;
  if(dupScrollHandler){ mb.removeEventListener('scroll',dupScrollHandler); }
  dupScrollHandler=function(){
    var box=document.getElementById('toolsResult'); if(!box) return;
    if(dupViewMode!=='detail'||!dupDetail||dupAutoLoading) return;
    if(dupDetailLoadedPages>=dupDetailPages(dupDetail)) return;
    if(mb.scrollTop+mb.clientHeight>=mb.scrollHeight-160) dupLoadMoreDetail();
  };
  mb.addEventListener('scroll',dupScrollHandler);
}
function dupLoadMoreDetail(){
  var box=document.getElementById('toolsResult'); if(!box) return;
  if(!dupDetail||dupAutoLoading) return;
  if(dupDetailLoadedPages>=dupDetailPages(dupDetail)) return;
  dupAutoLoading=true;
  var tip=document.createElement('div');
  tip.className='muted'; tip.style.margin='8px 0'; tip.style.textAlign='center';
  tip.textContent='正在加载更多…';
  box.appendChild(tip);
  dupDetailPage++;
  api('/api/duplicates/detail?page='+dupDetailPage+'&page_size='+dupDetailPageSize).then(function(r){return r.json();}).then(function(j){
    if(!document.getElementById('toolsResult')){ dupAutoLoading=false; dupDetailPage--; return; }
    if(j.error){ appAlert(j.error); dupDetailPage--; dupAutoLoading=false; if(tip.parentNode) tip.parentNode.removeChild(tip); return; }
    var h=''; var groups=j.groups||[];
    for(var i=0;i<groups.length;i++){
      var g=groups[i]||{};
      if(g.kind==='track'){
        if(!dupTrackLegendRendered){ dupTrackLegendRendered=true; h+=dupTrackLegendHtml; }
        h+=dupTrackCardHtml(g);
      }else{
        if(!dupAlbumLegendRendered){ dupAlbumLegendRendered=true; h+=dupAlbumLegendHtml; }
        h+=dupAlbumCardHtml(g);
      }
    }
    var tmp=document.createElement('div');
    tmp.innerHTML=h;
    while(tmp.firstChild) box.appendChild(tmp.firstChild);
    if(tip.parentNode) tip.parentNode.removeChild(tip);
    dupDetail=j;
    dupDetailLoadedPages=j.page||dupDetailLoadedPages+1;
    var info=document.getElementById('dupPageInfo');
    if(info) info.textContent='已加载 '+dupDetailLoadedPages+' / '+dupDetailPages(j)+' 页 · 共 '+(j.total||0)+' 组（滚动到底部自动加载下一页）';
    dupBindDetailControls(box);
    dupAutoLoading=false;
  }).catch(function(){
    dupAutoLoading=false; dupDetailPage--;
    if(tip.parentNode) tip.parentNode.removeChild(tip);
    if(document.getElementById('toolsResult')) appAlert('加载下一页失败');
  });
}
function renderDupDetail(j){
  var box=document.getElementById('toolsResult'); if(!box) return;
  var groups=j.groups||[];
  var prioLabels={'quality':'音质优先','size':'大小优先','metadata':'元数据优先'};
  var prio=prioLabels[j.priority]||'音质优先';
  var total=j.total||0; var pages=dupDetailPages(j); var page=j.page||1;
  dupDetailLoadedPages=page;
  dupTrackLegendRendered=false; dupAlbumLegendRendered=false;
  var h='<div class="dup-toolbar"><button id="dupBackBtn" title="回到统计概览"><i class="iconfont ri-arrow-left-line"></i> 返回统计</button><button id="dupRefreshBtn" title="重新检测"><i class="iconfont ri-refresh-line"></i> 刷新</button><span class="muted" id="dupPageInfo">已加载 '+page+' / '+pages+' 页 · 共 '+total+' 组（滚动到底部自动加载下一页）</span></div>';
  h+='<div class="dup-toolbar"><span class="muted">重复歌曲组: '+(j.track_total||0)+'，重复专辑组: '+(j.album_total||0)+'（按「'+esc(prio)+'」策略预选；勾选后移入回收站，可在操作历史中撤销）</span></div>';
  if(!total){
    h+='<div class="fn-empty" style="margin-top:10px">没有检测到重复歌曲</div>';
  }
  for(var i=0;i<groups.length;i++){
    var g=groups[i]||{};
    if(g.kind==='track'){
      if(!dupTrackLegendRendered){ dupTrackLegendRendered=true; h+=dupTrackLegendHtml; }
      h+=dupTrackCardHtml(g);
    }else{
      if(!dupAlbumLegendRendered){ dupAlbumLegendRendered=true; h+=dupAlbumLegendHtml; }
      h+=dupAlbumCardHtml(g);
    }
  }
  box.innerHTML=h;
  dupBindDetailControls(box);
  var back=document.getElementById('dupBackBtn');
  if(back) back.onclick=function(){ dupViewMode='summary'; renderDupView(); };
  var ref=document.getElementById('dupRefreshBtn');
  if(ref) ref.onclick=dupRefresh;
  var btn=document.getElementById('deleteDupBtn');
  if(btn){ btn.onclick=deleteSelectedDuplicates; updateDupDeleteBtn(); }
  dupBindAutoScroll();
}
function dupDeleteOne(path, btn){
  if(!path) return;
  appConfirm('确认将 '+path+' 移入回收站？\n可在操作历史中撤销恢复。',{title:'删除重复文件',okText:'移入回收站',danger:true}).then(function(ok){
    if(!ok) return;
    var origHtml=btn?btn.innerHTML:'';
    dupSetBtnBusy(btn,true);
    dupDeleteProgressStart();
    setStatus('正在移入回收站...');
    api('/api/deleteBatch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({paths:[path]})}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
      dupDeleteProgressStop();
      var deleted=j.deleted||[]; var errors=j.errors||[];
      if(!deleted.length){
        dupSetBtnBusy(btn,false,origHtml);
        var emsg=(errors[0]&&(errors[0].error||errors[0].path))||'未知错误';
        setStatus('删除失败: '+emsg);
        appAlert('删除失败: '+emsg);
        return;
      }
      applyDeletedPaths(deleted);
      dupAnimateDeletedRows(deleted, dupReloadDetailPage);
      var msg='已移入回收站 '+deleted.length+' 个重复文件'+(errors.length?('，失败 '+errors.length+' 个'):'');
      setStatus(msg);
      if(errors.length) appAlert(msg+'\n'+errors.map(function(e){return (e.path||'')+' → '+(e.error||'');}).join('\n'));
    }).catch(function(e){ dupDeleteProgressStop(); dupSetBtnBusy(btn,false,origHtml); setStatus('删除失败: '+(e.message||e)); appAlert('删除失败: '+(e.message||e)); });
  });
}
function dupAnimateRowOut(el, done){
  if(!el || !el.parentNode){ done(); return; }
  var h=el.offsetHeight;
  el.style.overflow='hidden';
  el.style.maxHeight=h+'px';
  el.style.transition='opacity .28s ease,transform .28s ease,max-height .28s ease,margin .28s ease,padding .28s ease';
  void el.offsetHeight;
  el.style.opacity='0';
  el.style.transform='translateX(16px) scale(.98)';
  el.style.maxHeight='0px';
  el.style.marginTop='0px';
  el.style.marginBottom='0px';
  el.style.paddingTop='0px';
  el.style.paddingBottom='0px';
  el.style.borderWidth='0';
  setTimeout(function(){ if(el.parentNode) el.parentNode.removeChild(el); done(); },320);
}
function dupFindGroup(el){
  var p=el&&el.parentNode;
  while(p && p!==document.body){
    if(p.classList && (p.classList.contains('dup-group') || p.classList.contains('dup-album-group'))) return p;
    p=p.parentNode;
  }
  return null;
}
function dupAnimateDeletedRows(deleted, done){
  var box=document.getElementById('toolsResult');
  if(!box){ if(done) done(); return; }
  var rows=box.querySelectorAll('.dup-row, .dup-album-row');
  var targets=[];
  var di,r;
  for(di=0;di<deleted.length;di++){
    var path=deleted[di]; var el=null;
    for(r=0;r<rows.length;r++){
      if(rows[r].getAttribute('data-path')===path){
        el=rows[r];
        var already=false;
        for(var t=0;t<targets.length;t++){ if(targets[t]===el){ already=true; break; } }
        if(!already) targets.push(el);
        break;
      }
    }
  }
  if(!targets.length){ if(done) done(); return; }
  var pending=targets.length;
  for(var k=0;k<targets.length;k++){
    (function(rowEl){
      dupAnimateRowOut(rowEl, function(){
        var group=dupFindGroup(rowEl);
        if(group && !group.querySelector('.dup-row, .dup-album-row') && group.parentNode) group.parentNode.removeChild(group);
        pending--;
        if(pending<=0){
          updateDupDeleteBtn();
          if(done) done();
        }
      });
    })(targets[k]);
  }
  updateDupDeleteBtn();
}
function applyDeletedPaths(paths){
  var del={};
  for(var i=0;i<paths.length;i++){ if(paths[i]) del[paths[i]]=true; }
  var removed=0;
  for(var p in del){
    if(!Object.prototype.hasOwnProperty.call(del,p)) continue;
    delete songCache[p];
    if(selectedSongPath===p) selectedSongPath=null;
    var card=findCardByPath(p);
    if(card && card.parentNode){ card.parentNode.removeChild(card); removed++; }
    if(selectedCardEl===card) selectedCardEl=null;
    delete cardElByPath[p];
  }
  if(visiblePaths && visiblePaths.length){
    var kept=[];
    for(var v=0;v<visiblePaths.length;v++){ if(!del[visiblePaths[v]]) kept.push(visiblePaths[v]); }
    visiblePaths=kept;
  }
  loadedCount=Math.max(0, loadedCount-removed);
  totalCount=Math.max(loadedCount, totalCount-removed);
  updatePagerStatus();
  if(totalCount<=0){ setStatus('共 0 首'); }
  else if(loadedCount>=totalCount){ setStatus('共 '+totalCount+' 首'); }
  else { setStatus('已显示 '+loadedCount+' / 共 '+totalCount+' 首'); }
}
function deleteSelectedDuplicates(){
  var nodes=document.querySelectorAll('.dup-check:checked');
  var prot=dupProtectedPathsFromGroups((dupDetail&&dupDetail.groups)||[]);
  var seenPath={}; var paths=[];
  for(var i=0;i<nodes.length;i++){ var v=nodes[i].value||''; if(v&&!prot[v]&&!seenPath[v]){ seenPath[v]=true; paths.push(v); } }
  if(!paths.length){ appAlert('请先勾选要移入回收站的重复曲目（「建议保留」项不会被批量删除）'); return; }
  appConfirm('确认将选中的 '+paths.length+' 个重复文件移入回收站？\n可在操作历史中撤销恢复。',{title:'移入回收站',okText:'移入回收站'}).then(function(ok){
    if(!ok) return;
    var btn=document.getElementById('deleteDupBtn');
    var origHtml=btn?btn.innerHTML:'';
    dupSetBtnBusy(btn,true);
    dupDeleteProgressStart();
    setStatus('正在移入回收站...');
    api('/api/deleteBatch',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({paths:paths})}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
      dupDeleteProgressStop();
      var okCount=(j.deleted||[]).length;
      var errCount=(j.errors||[]).length;
      var msg='已移入回收站 '+okCount+' 个重复文件'+(errCount?('，失败 '+errCount+' 个'):'');
      setStatus(msg);
      if(errCount){ appAlert(msg+'\n'+j.errors.map(function(e){return (e.path||'')+' → '+(e.error||'');}).join('\n')); }
      var deleted=j.deleted||[];
      if(deleted.length){
        var focusPath=pickSelectionBeforeDelete(deleted);
        applyDeletedPaths(deleted);
        dupAnimateDeletedRows(deleted, dupReloadDetailPage);
        if(focusPath){ selectCard(focusPath, true); }
        setStatus(msg);
      }else{
        dupSetBtnBusy(btn,false,origHtml);
        updateDupDeleteBtn();
      }
    }).catch(function(e){ dupDeleteProgressStop(); dupSetBtnBusy(btn,false,origHtml); setStatus('删除失败: '+(e.message||e)); appAlert('删除失败: '+(e.message||e)); });
  });
}
var trimSDKPromise = null;
function getTrimSDK(){
  if(!trimSDKPromise){
    trimSDKPromise = import(base+'/trim-web-app.js').then(function(m){
      var sdk = new m.TrimApp();
      return sdk;
    }).catch(function(e){
      trimSDKPromise = null;
      throw new Error('加载飞牛前端授权 SDK 失败: '+(e&&e.message?e.message:e));
    });
  }
  return trimSDKPromise;
}
function applyLibraryRoots(paths, doneMsg, cb){
  fnApiJson('/api/library-root',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({paths:paths})}).then(function(j){
    var roots=(j.library_roots&&j.library_roots.length)?j.library_roots:paths;
    var msg=doneMsg||('音乐库目录已更新: '+roots.join('；'));
    showToast(msg);
    if(j.scan_warning){ setStatus('音乐库目录已更新，但扫描启动失败: '+j.scan_warning); }
    if(j.scan_started){
      setStatus('正在后台扫描新音乐库...');
      watchLibraryScan();
    }else if(j.scan_busy){
      setStatus('已有扫描正在进行，新音乐库目录将在下次扫描生效');
    }
    if(cb) cb(true,'');
  }).catch(function(e){
    var msg=e.message||String(e);
    showToast('设置音乐库失败: '+msg);
    if(cb) cb(false,msg);
  });
}
function watchLibraryScan(){
  var timer=setInterval(function(){
    api('/api/scanStatus').then(function(r){return r.json();}).then(function(j){
      if(j.running) return;
      clearInterval(timer);
      var st=j.stats||{};
      var msg;
      if(j.error){ msg='音乐库扫描失败: '+j.error; }
      else{ msg='音乐库扫描完成: 共 '+(j.songs||0)+' 首（新增 '+(st.added||0)+'，更新 '+(st.updated||0)+'，移除 '+(st.removed||0)+'）'; }
      setStatus(msg);
      showToast(msg);
      reloadSongs();
      loadArtistStats();
    }).catch(function(e){ clearInterval(timer); });
  }, 800);
}

var historyOps=[];
var historyFilter='all';
var historyQuery='';
var historyTotal=0;
var historyHasMore=false;
function histTypeInfo(type){
  if(type==='metadata') return {label:'元数据补全', icon:'ri-magic-line', cls:'scrape'};
  if(type==='scrape') return {label:'刮削补充', icon:'ri-magic-line', cls:'scrape'};
  if(type==='edit') return {label:'手动编辑', icon:'ri-edit-line', cls:'edit'};
  if(type==='organize') return {label:'整理归档', icon:'ri-folder-settings-line', cls:'organize'};
  if(type==='delete') return {label:'移入回收站', icon:'ri-delete-bin-line', cls:'delete'};
  return {label:type||'操作', icon:'ri-history-line', cls:'other'};
}
/* 判断删除记录是否可撤销：新版记录带回收站路径（trash_path / moves）；
   旧版永久删除记录无这些信息，不可恢复。 */
function deleteOpUndoable(o){
  var d=(o&&o.details)||{};
  return !!(d.trash_path || (Array.isArray(d.moves) && d.moves.length>0));
}
function openHistory(){
  var m=document.getElementById('historyModal');
  var wasHidden=!m || m.classList.contains('hidden');
  var html='<div class="hist-toolbar"><input id="histSearch" class="hist-search" placeholder="搜索路径、操作类型、来源..." value="'+esc(historyQuery)+'"><button id="histRefreshBtn"><i class="iconfont ri-refresh-line"></i> 刷新</button><button id="histMoreBtn" class="hidden"><i class="iconfont ri-arrow-down-line"></i> 加载更多</button><button id="histClearBtn" title="清空全部操作记录（回收站文件不受影响）"><i class="iconfont ri-delete-bin-line"></i> 清空历史</button></div><div id="histFilters" class="hist-tabs"></div><div id="histSummary" class="hist-summary"></div><div id="histUndoProgress" class="bt-progress-wrap hidden"><div style="display:flex;align-items:center;gap:8px"><div class="bt-progressbar" style="flex:1"><span id="histProgFill" class="bt-progressfill"></span></div><span id="histProgPct" style="font-size:12px;font-weight:700;min-width:42px;text-align:right">0%</span></div><div id="histProgInfo" class="muted" style="font-size:12px;margin-top:6px">准备中...</div></div><div id="histBox" class="hist-list">'+loadingHtml('加载中...')+'</div>';
  var body=document.getElementById('historyModalBody'); if(body) body.innerHTML=html;
  if(m){
    if(wasHidden) resetModalDrag(m.querySelector('.modal-box'));
    m.classList.remove('hidden');
    raiseModalOverlay(m);
  }
  var si=document.getElementById('histSearch');
  if(si) si.oninput=function(){ historyQuery=this.value||''; renderHistory(); };
  var rb=document.getElementById('histRefreshBtn');
  if(rb) rb.onclick=function(){ rb.disabled=true; loadHistory(true); };
  var mb=document.getElementById('histMoreBtn');
  if(mb) mb.onclick=function(){ mb.disabled=true; loadHistory(false); };
  var cb=document.getElementById('histClearBtn');
  if(cb) cb.onclick=function(){
    appConfirm('确认清空全部操作记录？\n（仅删除记录；回收站中的文件不受影响，仍按保留期自动清理或手动清空）',{title:'清空操作历史',danger:true,okText:'清空'}).then(function(ok){
      if(!ok) return;
      cb.disabled=true;
      api('/api/history/clear',{method:'POST'}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
        cb.disabled=false;
        showToast('操作历史已清空（'+(j.deleted_operations||0)+' 条）');
        setStatus('操作历史已清空');
        loadHistory();
      }).catch(function(e){ cb.disabled=false; appAlert('清空操作历史失败: '+(e.message||e)); });
    });
  };
  loadHistory();
}
function closeHistory(){
  var m=document.getElementById('historyModal');
  if(m){ resetModalDrag(m.querySelector('.modal-box')); m.classList.add('hidden'); }
}
function loadHistory(reset){
  if(reset!==false) reset=true;
  var off=reset?0:historyOps.length;
  var rb=document.getElementById('histRefreshBtn'); var mb=document.getElementById('histMoreBtn');
  api('/api/history?limit=50&offset='+off).then(function(r){return r.json();}).then(function(j){
    var ops=j.operations||[];
    historyTotal=Number(j.total||0)||historyTotal;
    if(reset) historyOps=ops; else historyOps=historyOps.concat(ops);
    historyHasMore=!!j.has_more&&historyOps.length<historyTotal;
    renderHistory();
    if(rb) rb.disabled=false;
    if(mb){ mb.disabled=false; mb.classList.toggle('hidden',!historyHasMore); }
  }).catch(function(e){
    var box=document.getElementById('histBox');
    if(box) box.innerHTML='<div class="hist-empty"><i class="iconfont ri-history-line"></i>加载失败: '+esc(e.message||e)+'</div>';
    if(rb) rb.disabled=false;
    if(mb) mb.disabled=false;
  });
}
function historyMatches(o){
  if(historyFilter==='undoable' && (o.undone || (o.type==='delete' && !deleteOpUndoable(o)))) return false;
  if(historyFilter==='undone' && !o.undone) return false;
  if(historyFilter==='delete' && o.type!=='delete') return false;
  var q=(historyQuery||'').trim().toLowerCase();
  if(!q) return true;
  var info=histTypeInfo(o.type);
  var hay=[String(o.id||''),o.type||'',info.label,o.path||'',o.new_path||'',o.source||'',new Date((o.time||0)*1000).toLocaleString()].join(' ').toLowerCase();
  return hay.indexOf(q)>=0;
}
function renderHistory(){
  var box=document.getElementById('histBox'); if(!box) return;
  var ops=historyOps||[];
  var undoable=0, undone=0, deletes=0;
  for(var i=0;i<ops.length;i++){
    if(ops[i].undone) undone++;
    else if(ops[i].type==='delete') deletes++;
    else undoable++;
  }
  var filters=document.getElementById('histFilters');
  if(filters){
    var tabs=[['all','全部',ops.length],['undoable','可撤销',undoable],['undone','已撤销',undone],['delete','删除记录',deletes]];
    var fh='';
    for(var t=0;t<tabs.length;t++){
      fh+='<button class="hist-tab'+(historyFilter===tabs[t][0]?' active':'')+'" data-hist-filter="'+tabs[t][0]+'">'+esc(tabs[t][1])+' '+esc(tabs[t][2])+'</button>';
    }
    filters.innerHTML=fh;
    var btns=filters.querySelectorAll('[data-hist-filter]');
    for(var b=0;b<btns.length;b++){
      (function(el){ el.onclick=function(){ historyFilter=el.getAttribute('data-hist-filter')||'all'; renderHistory(); }; })(btns[b]);
    }
  }
  var sum=document.getElementById('histSummary');
  if(sum){
    sum.innerHTML='<div class="hist-summary-card"><div class="n">'+esc(ops.length)+'</div><div class="l">最近操作</div></div>'
      +'<div class="hist-summary-card"><div class="n" style="color:var(--ok)">'+esc(undoable)+'</div><div class="l">可撤销</div></div>'
      +'<div class="hist-summary-card"><div class="n">'+esc(undone)+'</div><div class="l">已撤销</div></div>'
      +'<div class="hist-summary-card"><div class="n" style="color:var(--warn)">'+esc(deletes)+'</div><div class="l">已移入回收站</div></div>'
      +(historyTotal>ops.length?'<div class="muted" style="font-size:12px">共 '+esc(historyTotal)+' 条，已加载 '+esc(ops.length)+' 条</div>':'');
  }
  var shown=[];
  for(var k=0;k<ops.length;k++){ if(historyMatches(ops[k])) shown.push(ops[k]); }
  if(!shown.length){
    box.innerHTML='<div class="hist-empty"><i class="iconfont ri-history-line"></i>'+(ops.length?'没有匹配的操作记录':'暂无操作记录')+'</div>';
    return;
  }
  var h='';
  for(var i=0;i<shown.length;i++){
    var o=shown[i];
    var info=histTypeInfo(o.type);
    var when=new Date((o.time||0)*1000).toLocaleString();
    var details=o.details||{};
    var changed=details.changed_fields||[];
    if(!Array.isArray(changed)) changed=[];
    var chips='';
    for(var c=0;c<changed.length;c++){
      var f=changed[c];
      var flabel=(typeof btFieldLabel==='function')?btFieldLabel(f):f;
      chips+='<span class="hist-chip">'+esc(flabel)+'</span>';
    }
    var pathHtml='<div class="hist-path">'+esc(o.path||'-');
    if(o.new_path) pathHtml+='<span class="arrow">→</span>'+esc(o.new_path);
    pathHtml+='</div>';
    var extra='';
    if(o.type==='organize' && Array.isArray(details.moves) && details.moves.length){
      extra+='<details class="hist-details"><summary>查看移动明细（'+details.moves.length+' 个文件）</summary>';
      for(var m=0;m<Math.min(details.moves.length,50);m++){
        var mv=details.moves[m]||{};
        extra+='<div class="hist-move-line">'+esc(mv.from||'')+' → '+esc(mv.to||'')+'</div>';
      }
      if(details.moves.length>50) extra+='<div class="hist-move-line">...还有 '+(details.moves.length-50)+' 个</div>';
      extra+='</details>';
    }
    if(o.type==='delete' && Array.isArray(details.paths) && details.paths.length>1){
      extra+='<details class="hist-details"><summary>查看移入回收站明细（'+details.paths.length+' 个文件）</summary>';
      for(var dp=0;dp<Math.min(details.paths.length,50);dp++){ extra+='<div class="hist-move-line">'+esc(details.paths[dp])+'</div>'; }
      if(details.paths.length>50) extra+='<div class="hist-move-line">...还有 '+(details.paths.length-50)+' 个</div>';
      extra+='</details>';
    }
    var stateHtml='';
    var actionHtml='';
    if(o.undone){ stateHtml='<span class="hist-state undone">已撤销</span>'; }
    else if(o.type==='delete' && !deleteOpUndoable(o)){ stateHtml='<span class="hist-state permanent">永久删除（旧记录，不可恢复）</span>'; }
    else { actionHtml='<button class="hist-undo-btn" data-op="'+esc(o.id)+'"><i class="iconfont ri-refresh-line"></i> 撤销</button>'; }
    h+='<div class="hist-card kind-'+esc(info.cls)+(o.undone?' undone':'')+'">'
      +'<div class="hist-card-top"><span class="hist-type"><i class="iconfont '+esc(info.icon)+'"></i>'+esc(info.label)+'</span><span class="hist-id">#'+esc(o.id)+'</span><span class="hist-time">'+esc(when)+'</span>'+stateHtml+'<span class="hist-source">来源: '+esc(o.source||'-')+'</span>'+actionHtml+'</div>'
      +pathHtml
      +(chips?('<div class="hist-chips">'+chips+'</div>'):'')
      +extra
      +'</div>';
  }
  box.innerHTML=h;
  var btns=box.querySelectorAll('button[data-op]');
  for(var b=0;b<btns.length;b++){ btns[b].onclick=function(){ undoOp(this.getAttribute('data-op')); }; }
}
function undoOp(id){
  appConfirm('确认撤销这条操作？',{title:'撤销操作',okText:'撤销',checkbox:{label:'遇见错误时继续撤销其余项目'}}).then(function(ok){
    if(!ok) return;
    var prog=document.getElementById('histUndoProgress');
    if(prog) prog.classList.remove('hidden');
    var f0=document.getElementById('histProgFill'); if(f0) f0.style.width='0%';
    var p0=document.getElementById('histProgPct'); if(p0) p0.textContent='0%';
    var i0=document.getElementById('histProgInfo'); if(i0) i0.textContent='准备中...';
    var undoStopped=false; var undoTimer=null; var undoSeen=false;
    function undoStopPoll(){ undoStopped=true; if(undoTimer){ clearTimeout(undoTimer); undoTimer=null; } }
    function undoHideBar(){ var p=document.getElementById('histUndoProgress'); if(p) p.classList.add('hidden'); }
    function undoUpdateBar(st){
      var f=document.getElementById('histProgFill'); var pe=document.getElementById('histProgPct'); var inf=document.getElementById('histProgInfo');
      if(!f||!pe||!inf) return;
      var pct=st.total>0?Math.max(0,Math.min(100,Math.round(st.processed*100/st.total))):0;
      f.style.width=pct+'%'; pe.textContent=pct+'%';
      if(st.finalizing&&!st.done) inf.textContent='文件已移回原位，正在更新索引与数据库…';
      else inf.textContent='已处理 '+st.processed+' / '+st.total+(st.errors?('，失败 '+st.errors):'');
    }
    function undoPoll(){
      if(undoStopped) return;
      api('/api/undo/progress').then(function(r){return r.json();}).then(function(st){
        if(undoStopped) return;
        if(st.running){ undoSeen=true; undoUpdateBar(st); }
        else if(st.done&&undoSeen){ undoUpdateBar(st); undoStopPoll(); undoHideBar(); return; }
        undoTimer=setTimeout(undoPoll,250);
      }).catch(function(){ if(!undoStopped) undoTimer=setTimeout(undoPoll,600); });
    }
    undoPoll();
    var url='/api/undo?id='+encodeURIComponent(id)+(appDialogChecked?'&continue_error=1':'');
    api(url).then(function(r){return r.json();}).then(function(j){
      if(j.error) throw new Error(j.error);
      undoStopPoll();
      var f=document.getElementById('histProgFill'); if(f) f.style.width='100%';
      undoHideBar();
      var errs=j.undo_errors||[];
      var msg='已撤销操作 #'+id;
      if(errs.length) msg+='，'+errs.length+' 项失败（已继续其余）';
      setStatus(msg);
      if(errs.length){
        var txt=errs.slice(0,5).join('；');
        if(errs.length>5) txt+='；...还有 '+(errs.length-5)+' 项';
        appAlert('部分项目撤销失败：'+txt,{title:'撤销结果'});
      }
      loadHistory(); reloadSongs();
    }).catch(function(e){ undoStopPoll(); undoHideBar(); appAlert('撤销失败: '+(e.message||e)); });
  });
}
/* 应用级回收站：删除的文件存放在各音乐库根目录下的 .musicassistant-trash，
   可查看 / 恢复 / 手动清空；自动清理跟随「操作历史自动清理」保留期。 */
var trashQuery='';
var trashLastData=null;
var trashPage=1;
var trashSize=50;
var trashTimer=null;
var trashAudioExts=['mp3','flac','m4a','ogg','wav','dsf','dff','ape','wma','aiff'];
function openTrashModal(){
  trashQuery='';
  trashLastData=null;
  trashPage=1;
  openModal('回收站', loadingHtml('正在加载回收站...'), 'modal-trash');
  renderTrashShell();
  trashFetch();
}
function trashFetch(){
  var u='/api/trash?page='+trashPage+'&size='+trashSize;
  var q=String(trashQuery||'').trim();
  if(q) u+='&q='+encodeURIComponent(q);
  api(u).then(function(r){return r.json();}).then(function(j){
    var md=document.getElementById('modal');
    if(!md || md.classList.contains('hidden')) return;
    trashLastData=j||{};
    renderTrashList();
  }).catch(function(e){
    var md=document.getElementById('modal');
    if(!md || md.classList.contains('hidden')) return;
    var box=document.getElementById('trashListBox');
    if(box) box.innerHTML='<div class="fn-error" style="margin:10px 0">加载回收站失败: '+esc(e.message||e)+'</div>';
    else document.getElementById('modalBody').innerHTML='<div style="padding:14px 16px"><div class="fn-error">加载回收站失败: '+esc(e.message||e)+'</div></div>';
  });
}
function renderTrashShell(){
  var h='<div class="trash-sticky">'
    +'<div class="hist-toolbar"><input id="trashSearch" class="hist-search" placeholder="搜索文件名 / 原路径..." value="'+esc(trashQuery)+'"><button id="trashRestoreAllBtn"><i class="iconfont ri-rotate-ccw-line"></i> 全部恢复</button><button id="trashEmptyBtn" class="danger"><i class="iconfont ri-delete-bin-line"></i> 清空回收站</button><button id="trashRefreshBtn"><i class="iconfont ri-refresh-line"></i> 刷新</button></div>'
    +'<div class="hist-toolbar trash-pager"><button type="button" id="trashPrevBtn" disabled><i class="iconfont ri-arrow-left-line"></i> 上一页</button><span class="muted" id="trashPageInfo" style="font-size:12px"></span><button type="button" id="trashNextBtn" disabled>下一页 <i class="iconfont ri-arrow-left-line fn-icon-flip"></i></button><span class="muted" id="trashSummary" style="font-size:12px"></span></div>'
    +'</div><div id="trashListBox" class="hist-list">'+loadingHtml('正在加载回收站...')+'</div>';
  var body=document.getElementById('modalBody'); if(body) body.innerHTML=h;
  var ts=document.getElementById('trashSearch');
  if(ts){
    ts.oninput=function(){
      if(trashTimer) clearTimeout(trashTimer);
      trashTimer=setTimeout(function(){ trashTimer=null; trashQuery=ts.value; trashPage=1; trashFetch(); },300);
    };
    ts.onkeydown=function(ev){ if(ev&&ev.key==='Escape'){ if(trashTimer){ clearTimeout(trashTimer); trashTimer=null; } trashQuery=''; ts.value=''; trashPage=1; trashFetch(); } };
  }
  var pv=document.getElementById('trashPrevBtn');
  var nx=document.getElementById('trashNextBtn');
  if(pv) pv.onclick=function(){ var cur=Number((trashLastData||{}).page||1); if(cur>1){ trashPage=cur-1; trashFetch(); } };
  if(nx) nx.onclick=function(){ var d=trashLastData||{}; var cur=Number(d.page||1); var tp=Number(d.total_pages||0); if(tp&&cur<tp){ trashPage=cur+1; trashFetch(); } };
  var rab=document.getElementById('trashRestoreAllBtn');
  if(rab) rab.onclick=function(){
    var j=trashLastData||{};
    var n=Number(j.total_files||0);
    if(!n){ appAlert('回收站是空的'); return; }
    appConfirm('确认将回收站内全部 '+n+' 个文件恢复到各自的原位置？\n原路径已被占用的文件会跳过，并在结果中提示。',{title:'全部恢复',okText:'全部恢复'}).then(function(ok){
      if(!ok) return;
      rab.disabled=true;
      setStatus('正在恢复全部文件...');
      api('/api/trash/restoreAll',{method:'POST'}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
        rab.disabled=false;
        var restored=j.restored||[];
        var errs=j.errors||[];
        if(errs.length){ appAlert('已恢复 '+restored.length+' 个，'+errs.length+' 个失败。首个错误：'+((errs[0]&&errs[0].error)||'未知错误'),{title:'全部恢复结果'}); }
        if(restored.length){ showToast('已恢复 '+restored.length+' 个文件'); setStatus('已恢复 '+restored.length+' 个文件'); reloadSongs(); }
        trashQuery=''; trashPage=1;
        var t=document.getElementById('trashSearch'); if(t) t.value='';
        trashFetch();
      }).catch(function(e){ rab.disabled=false; setStatus('全部恢复失败: '+(e.message||e)); appAlert('全部恢复失败: '+(e.message||e)); });
    });
  };
  var eb=document.getElementById('trashEmptyBtn');
  if(eb) eb.onclick=function(){
    appConfirm('确认永久删除回收站内所有文件？\n删除后无法恢复。',{title:'清空回收站',danger:true,okText:'清空'}).then(function(ok){
      if(!ok) return;
      eb.disabled=true;
      api('/api/trash/empty',{method:'POST'}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
        eb.disabled=false;
        showToast('回收站已清空（'+(j.removed||0)+' 个文件）');
        setStatus('回收站已清空');
        trashQuery=''; trashPage=1;
        var t=document.getElementById('trashSearch'); if(t) t.value='';
        trashFetch();
      }).catch(function(e){ eb.disabled=false; appAlert('清空回收站失败: '+(e.message||e)); });
    });
  };
  var rb=document.getElementById('trashRefreshBtn');
  if(rb) rb.onclick=function(){ trashFetch(); };
}
function renderTrashList(){
  var j=trashLastData||{};
  var items=j.entries||[];
  var matched=Number(j.matched_total||items.length);
  var q=String(trashQuery||'').trim();
  var sum=document.getElementById('trashSummary');
  if(sum){
    sum.textContent=q?('匹配 '+matched+' 个文件 · 共 '+String(j.total_files||0)+' 个 · '+fmtBytes(j.total_bytes||0)):('共 '+String(j.total_files||0)+' 个文件 · '+fmtBytes(j.total_bytes||0));
  }
  var info=document.getElementById('trashPageInfo');
  var page=Number(j.page||1), tp=Number(j.total_pages||0);
  if(info) info.textContent=tp?('第 '+page+' / '+tp+' 页 · 本页 '+items.length+' 个'):('共 '+items.length+' 个');
  var pv=document.getElementById('trashPrevBtn');
  var nx=document.getElementById('trashNextBtn');
  if(pv) pv.disabled=page<=1;
  if(nx) nx.disabled=tp<=0||page>=tp;
  var box=document.getElementById('trashListBox');
  if(!box) return;
  if(!items.length){
    box.innerHTML='<div class="fn-empty">'+(q?'没有匹配“'+esc(q)+'”的文件':'回收站是空的')+'</div>';
  }else{
    var h='';
    for(var k=0;k<items.length;k++){
      var m=items[k]||{};
      var when=new Date((m.mtime||0)*1000).toLocaleString();
      var ext=String(m.path||'').split('.').pop().toLowerCase();
      var canPlay=trashAudioExts.indexOf(ext)>=0;
      h+='<div class="hist-card">'
        +'<div class="hist-card-top"><span class="hist-type"><i class="iconfont ri-delete-bin-line"></i>已移入回收站</span><span class="hist-time">'+esc(when)+'</span><span class="muted" style="font-size:12px">'+esc(fmtBytes(m.size||0))+'</span>'
        +(canPlay?'<button class="hist-undo-btn" data-preview="'+esc(m.path||'')+'" title="试听该文件"><i class="iconfont ri-play-fill"></i> 试听</button>':'')
        +'<button class="hist-undo-btn" data-restore="'+esc(m.path||'')+'"><i class="iconfont ri-refresh-line"></i> 恢复</button></div>'
        +'<div class="hist-path">原位置: '+esc(m.orig_path||'')+'</div>'
        +'<div class="hist-path" style="color:var(--muted)">回收站: '+esc(m.path||'')+'</div>'
        +'</div>';
    }
    box.innerHTML=h;
  }
  var pbtns=box.querySelectorAll('[data-preview]');
  for(var pb=0;pb<pbtns.length;pb++){
    (function(el){
      var pp=el.getAttribute('data-preview')||'';
      el.onclick=function(){ if(pp) openPlayer(pp); };
    })(pbtns[pb]);
  }
  var rbtns=box.querySelectorAll('[data-restore]');
  for(var b=0;b<rbtns.length;b++){
    (function(el){
      var p=el.getAttribute('data-restore')||'';
      el.onclick=function(){
        appConfirm('确认恢复这个文件到原位置？',{title:'恢复文件',okText:'恢复'}).then(function(ok){
          if(!ok) return;
          el.disabled=true;
          api('/api/trash/restore',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({paths:[p]})}).then(function(r){return r.json().then(function(j){ if(!r.ok) throw new Error(j.error||('HTTP '+r.status)); return j; });}).then(function(j){
            var errs=j.errors||[];
            if(errs.length){ appAlert('恢复失败: '+((errs[0]&&errs[0].error)||'未知错误'),{title:'恢复结果'}); el.disabled=false; return; }
            showToast('已恢复: '+((j.restored&&j.restored.length)?j.restored[0]:p));
            reloadSongs();
            trashFetch();
          }).catch(function(e){ el.disabled=false; appAlert('恢复失败: '+(e.message||e)); });
        });
      };
    })(rbtns[b]);
  }
}

document.getElementById('folderBtn').onclick=toggleFolderSidebar;
document.getElementById('folderCloseBtn').onclick=closeFolderSidebar;
document.getElementById('folderBackBtn').onclick=goBackFolder;
document.getElementById('folderBackdrop').onclick=function(){ closeFolderSidebar(); closeArtistSidebar(); };
var artistBtnEl=document.getElementById('artistBtn'); if(artistBtnEl) artistBtnEl.onclick=toggleArtistSidebar;
var artistSideCloseBtn=document.getElementById('artistSideCloseBtn'); if(artistSideCloseBtn) artistSideCloseBtn.onclick=closeArtistSidebar;
var artistSideRefreshBtn=document.getElementById('artistSideRefreshBtn'); if(artistSideRefreshBtn) artistSideRefreshBtn.onclick=refreshArtistStats;
var artistSideQEl=document.getElementById('artistSideQ');
if(artistSideQEl){
  artistSideQEl.oninput=function(){ renderArtistSideList(); };
  artistSideQEl.onkeydown=function(ev){ if(ev&&ev.key==='Escape'){ this.value=''; renderArtistSideList(); } };
}
(function(){
  var list=document.getElementById('artistSideList'); if(!list) return;
  list.addEventListener('click', function(ev){
    var item=ev.target && ev.target.closest ? ev.target.closest('.artist-item') : null;
    if(!item) return;
    selectArtistKey(item.getAttribute('data-key')||'');
  });
})();
// 文件浏览：滚动到底部附近时自动加载下一页；点击通过事件委托处理（行是动态追加的）。
(function(){
  var list=document.getElementById('folderList'); if(!list) return;
  list.addEventListener('scroll', function(){
    if(folderScrollPending) return;
    folderScrollPending=true;
    requestAnimationFrame(function(){ folderScrollPending=false; folderMaybeLoadMore(); });
  }, {passive:true});
  list.addEventListener('click', function(ev){
    var row=ev.target.closest('.folder-row');
    if(!row) return;
    var dirPath=row.getAttribute('data-folder-path');
    if(dirPath){ loadFolder(dirPath, true); return; }
    var songPath=row.getAttribute('data-song-path');
    if(songPath) openEditFromFolder(songPath);
  });
})();
document.getElementById('scanBtn').onclick=doScan;
document.getElementById('batchBtn').onclick=openBatchTagModal;
document.getElementById('organizeBtn').onclick=openOrganize;
document.getElementById('toolsBtn').onclick=openTools;
document.getElementById('statsBtn').onclick=openStats;
document.getElementById('cancelScanBtn').onclick=cancelScan;
function updateScrollTopBtn(){
  var btn=document.getElementById('scrollTopBtn'); if(!btn) return;
  if(window.scrollY>300){ btn.classList.remove('hidden'); } else { btn.classList.add('hidden'); }
}
var listScrollTick=false;
function onListScroll(){
  if(listScrollTick) return;
  listScrollTick=true;
  window.requestAnimationFrame(function(){
    listScrollTick=false;
    maybeAutoLoadMore();
    updateScrollTopBtn();
    closeAllCustomSelects();
  });
}
window.addEventListener('scroll', onListScroll, {passive:true});
document.getElementById('scrollTopBtn').onclick=function(){ try{ window.scrollTo({top:0,behavior:'smooth'}); }catch(e){ window.scrollTo(0,0); } };
updateScrollTopBtn();
window.addEventListener('resize', maybeAutoLoadMore);
document.getElementById('q').onchange=function(){ reloadSongs(); };
document.getElementById('q').onkeydown=function(ev){ if(ev && ev.key==='Enter'){ ev.preventDefault(); reloadSongs(); } };
initSortSelect();
initCustomSelect('filterControl', function(){ reloadSongs(); });
window.addEventListener('resize', function(){ closeAllCustomSelects(); });
initCardDelegation();
/* 工具条（标签行）与搜索栏一起置顶：sticky top 跟随 hdr 实际高度与吸顶位置 */
function syncToolbarStickyTop(){
  var hdr=document.querySelector('.hdr');
  var tb=document.querySelector('.toolbar');
  if(!hdr || !tb) return;
  var hdrTop=parseFloat(getComputedStyle(hdr).top)||0;
  tb.style.top=(hdrTop+hdr.offsetHeight)+'px';
}
syncToolbarStickyTop();
window.addEventListener('resize', syncToolbarStickyTop);
document.addEventListener('click', function(ev){
  var t=ev&&ev.target;
  if(!t || !t.closest || !t.closest('.custom-select')) closeAllCustomSelects();
});
var hostThemeBound=false;
function applyTheme(theme){
  var t=(theme==='light')?'light':'dark';
  document.documentElement.dataset.theme=t;
  document.documentElement.style.colorScheme=t;
}
function initHostTheme(){
  var mq=null;
  try{ mq=window.matchMedia?window.matchMedia('(prefers-color-scheme: light)'):null; }catch(e){}
  function applyFallback(){ if(hostThemeBound) return; applyTheme((mq&&mq.matches)?'light':'dark'); }
  function watchFallback(){
    if(hostThemeBound) return;
    if(mq){
      applyFallback();
      try{ if(mq.addEventListener) mq.addEventListener('change',applyFallback); else if(mq.addListener) mq.addListener(applyFallback); }catch(e){}
    }
  }
  getTrimSDK().then(function(sdk){
    var embedded=!!(sdk.isWeb===true && sdk.isStandaloneWeb===false);
    if(embedded) document.documentElement.classList.add('trim-host');
    var cfgP=sdk.getPlatformConfig?sdk.getPlatformConfig():Promise.resolve(null);
    return Promise.resolve(cfgP).then(function(cfg){
      if(cfg && (cfg.theme==='light' || cfg.theme==='dark')){
        hostThemeBound=true;
        applyTheme(cfg.theme);
      }
      if(embedded && typeof sdk.$on==='function'){
        try{
          sdk.$on('os/theme', function(theme){
            var t=(theme&&typeof theme==='object')?theme.theme:theme;
            if(t==='light' || t==='dark'){ hostThemeBound=true; applyTheme(t); }
          });
        }catch(e){}
      }
      if(!hostThemeBound) watchFallback();
    });
  }).catch(function(){ watchFallback(); });
}
initHostTheme();
load();
`
}

func escapeHtml(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}

func scrapeHandler(a *App, w http.ResponseWriter, req *http.Request) {
	p := queryValue(req, "path")
	apply := queryValue(req, "apply")
	provider := queryValue(req, "provider")
	overwrite := queryValue(req, "overwrite")
	if provider == "" {
		provider = ""
	}
	if overwrite == "" {
		overwrite = a.Overwrite
	}
	if apply == "1" || apply == "true" {
		apply = "1"
	} else {
		apply = ""
	}
	s := getSong(a, p)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	r := scrapeSong(a, s, provider, apply == "1", overwrite, nil, false, false)
	sendJson(w, 200, map[string]any{"result": r, "song": songToMap(a, s)})
}

var scrapeFieldOrder = []string{"title", "artist", "album", "year", "track", "disc", "lyrics", "cover"}

func parseScrapeFields(raw string) map[string]bool {
	set := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		for _, f := range scrapeFieldOrder {
			set[f] = true
		}
		return set
	}
	for _, part := range strings.Split(raw, ",") {
		f := strings.ToLower(strings.TrimSpace(part))
		switch f {
		case "title", "song", "name":
			set["title"] = true
		case "artist", "singer":
			set["artist"] = true
		case "album":
			set["album"] = true
		case "year", "date":
			set["year"] = true
		case "track", "tracknumber":
			set["track"] = true
		case "disc", "discnumber":
			set["disc"] = true
		case "lyrics", "lyric":
			set["lyrics"] = true
		case "cover", "picture":
			set["cover"] = true
		}
	}
	if len(set) == 0 {
		for _, f := range scrapeFieldOrder {
			set[f] = true
		}
	}
	return set
}

func selectedFieldNames(fields map[string]bool) []string {
	out := []string{}
	for _, f := range scrapeFieldOrder {
		if fields[f] {
			out = append(out, f)
		}
	}
	return out
}

func songAsTag(s Song) Tag {
	return Tag{
		Title:        s.Title,
		Artist:       s.Artist,
		Album:        s.Album,
		Year:         s.Year,
		Track:        s.Track,
		Disc:         s.Disc,
		Lyrics:       s.Lyrics,
		CoverPresent: s.HasCover,
	}
}

func missingFieldsForTag(t Tag, fields map[string]bool) []string {
	missing := []string{}
	if fields["title"] && strings.TrimSpace(t.Title) == "" {
		missing = append(missing, "title")
	}
	if fields["artist"] && isUnknown(t.Artist) {
		missing = append(missing, "artist")
	}
	if fields["album"] && strings.TrimSpace(t.Album) == "" {
		missing = append(missing, "album")
	}
	if fields["year"] && strings.TrimSpace(t.Year) == "" {
		missing = append(missing, "year")
	}
	if fields["track"] && strings.TrimSpace(t.Track) == "" {
		missing = append(missing, "track")
	}
	if fields["disc"] && strings.TrimSpace(t.Disc) == "" {
		missing = append(missing, "disc")
	}
	if fields["lyrics"] && strings.TrimSpace(t.Lyrics) == "" {
		missing = append(missing, "lyrics")
	}
	if fields["cover"] && !t.CoverPresent && len(t.Cover) == 0 {
		missing = append(missing, "cover")
	}
	return missing
}

func missingFieldsForSong(s Song, fields map[string]bool) []string {
	t := songAsTag(s)
	if s.HasLyrics && strings.TrimSpace(t.Lyrics) == "" {
		t.Lyrics = " "
	}
	return missingFieldsForTag(t, fields)
}

func missingTagsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	fields := parseScrapeFields(queryValue(req, "fields"))
	scope := queryValue(req, "scope")
	onlyUnknown := queryValue(req, "unknown") != "" || scope == "unknown"
	useListFilter := scrapeScopeUsesListFilter(scope)
	skipComplete := queryValue(req, "skip_complete") != "0"
	overwrite := queryValue(req, "overwrite") != "0"
	songs := a.snapshotSongs()
	sort.Slice(songs, func(i, j int) bool { return songs[i].Path < songs[j].Path })
	total := 0
	missingCount := 0
	samples := []map[string]any{}
	for _, s := range songs {
		if onlyUnknown && !isUnknown(s.Artist) {
			continue
		}
		if useListFilter && !songMatchesScrapeListFilter(s, req) {
			continue
		}
		total++
		missing := missingFieldsForSong(s, fields)
		if len(missing) == 0 {
			continue
		}
		missingCount++
		if len(samples) < 80 {
			samples = append(samples, map[string]any{
				"path":           s.Path,
				"title":          s.Title,
				"artist":         s.Artist,
				"album":          s.Album,
				"missing_fields": missing,
			})
		}
	}
	eligible := missingCount
	if !skipComplete && overwrite {
		eligible = total
	}
	sendJson(w, 200, map[string]any{
		"fields":         selectedFieldNames(fields),
		"total_songs":    total,
		"missing_count":  missingCount,
		"eligible_count": eligible,
		"skip_complete":  skipComplete,
		"overwrite":      overwrite,
		"scope":          scope,
		"list_filtered":  useListFilter,
		"samples":        samples,
	})
}

func scrapeBatchHandler(a *App, w http.ResponseWriter, req *http.Request) {
	limit := parseIntSafe(queryValue(req, "limit"), 20)
	apply := queryValue(req, "apply")
	provider := queryValue(req, "provider")
	overwrite := queryValue(req, "overwrite")
	scope := queryValue(req, "scope")
	onlyUnknown := queryValue(req, "unknown") != "" || scope == "unknown"
	useListFilter := scrapeScopeUsesListFilter(scope)
	onlyMissing := queryValue(req, "only_missing") != "0"
	excludeSet := map[string]bool{}
	if ex := queryValue(req, "exclude"); ex != "" {
		var arr []string
		if json.Unmarshal([]byte(ex), &arr) == nil {
			for _, ep := range arr {
				excludeSet[ep] = true
			}
		}
	}
	fieldsRaw := queryValue(req, "fields")
	incremental := strings.TrimSpace(fieldsRaw) != ""
	fields := parseScrapeFields(fieldsRaw)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	if overwrite == "" {
		overwrite = a.Overwrite
	}
	if incremental {
		overwrite = "missing"
	}
	if apply == "1" || apply == "true" {
		apply = "1"
	} else {
		apply = ""
	}
	songs := a.snapshotSongs()
	sort.Slice(songs, func(i, j int) bool { return songs[i].Path < songs[j].Path })
	list := []Song{}
	missingTotal := 0
	for _, s := range songs {
		if onlyUnknown && !isUnknown(s.Artist) {
			continue
		}
		if useListFilter && !songMatchesScrapeListFilter(s, req) {
			continue
		}
		if excludeSet[s.Path] {
			continue
		}
		hasMissing := len(missingFieldsForSong(s, fields)) > 0
		if onlyMissing && incremental && !hasMissing {
			continue
		}
		if hasMissing {
			missingTotal++
		}
		if len(list) < limit {
			list = append(list, s)
		}
	}
	results := []any{}
	okCount := 0
	noopCount := 0
	errCount := 0
	fieldCounts := map[string]int{}
	for _, s := range list {
		r := scrapeSong(a, s, provider, apply == "1", overwrite, fields, onlyMissing && incremental, false)
		if r["ok"] == true {
			okCount++
			if r["noop"] == true {
				noopCount++
			}
			if uf, ok := r["updated_fields"].([]string); ok {
				for _, f := range uf {
					fieldCounts[f]++
				}
			}
		} else {
			errCount++
		}
		results = append(results, map[string]any{"path": s.Path, "result": r})
	}
	sendJson(w, 200, map[string]any{
		"results":        results,
		"fields":         selectedFieldNames(fields),
		"processed":      len(list),
		"missing_total":  missingTotal,
		"remaining":      missingTotal - len(list),
		"truncated":      missingTotal > len(list),
		"ok":             okCount,
		"noop":           noopCount,
		"error_count":    errCount,
		"field_counts":   fieldCounts,
		"changed_fields": len(fieldCounts),
	})
}

func buildMissingTag(current Tag, r ProviderResult, fields map[string]bool) Tag {
	t := Tag{}
	if fields["title"] && strings.TrimSpace(current.Title) == "" && strings.TrimSpace(r.Title) != "" {
		t.Title = strings.TrimSpace(r.Title)
	}
	if fields["artist"] && isUnknown(current.Artist) && !isUnknown(r.Artist) {
		t.Artist = normalizeArtist(r.Artist)
	}
	if fields["album"] && strings.TrimSpace(current.Album) == "" && strings.TrimSpace(r.Album) != "" {
		t.Album = strings.TrimSpace(r.Album)
	}
	if fields["year"] && strings.TrimSpace(current.Year) == "" && strings.TrimSpace(r.Year) != "" {
		t.Year = parseYear(r.Year)
		if t.Year == "" {
			t.Year = strings.TrimSpace(r.Year)
		}
	}
	if fields["track"] && strings.TrimSpace(current.Track) == "" && strings.TrimSpace(r.Track) != "" {
		t.Track = strings.TrimSpace(r.Track)
	}
	if fields["disc"] && strings.TrimSpace(current.Disc) == "" && strings.TrimSpace(r.Disc) != "" {
		t.Disc = strings.TrimSpace(r.Disc)
	}
	if fields["lyrics"] && strings.TrimSpace(current.Lyrics) == "" && strings.TrimSpace(r.Lyrics) != "" {
		t.Lyrics = r.Lyrics
	}
	if fields["cover"] && !current.CoverPresent && len(current.Cover) == 0 && len(r.CoverBytes) > 0 {
		t.Cover = r.CoverBytes
		mime := guessImageMime(r.CoverBytes)
		if mime == "" {
			mime = "image/jpeg"
		}
		t.CoverMime = firstNonEmpty(r.CoverMime, mime)
		t.CoverPresent = true
	}
	return t
}

func buildSelectedTag(current Tag, r ProviderResult, fields map[string]bool, overwrite bool) Tag {
	if !overwrite {
		return buildMissingTag(current, r, fields)
	}
	t := Tag{}
	if fields["title"] && strings.TrimSpace(r.Title) != "" {
		t.Title = strings.TrimSpace(r.Title)
	}
	if fields["artist"] && !isUnknown(r.Artist) {
		t.Artist = normalizeArtist(r.Artist)
	}
	if fields["album"] && strings.TrimSpace(r.Album) != "" {
		t.Album = strings.TrimSpace(r.Album)
	}
	if fields["year"] && strings.TrimSpace(r.Year) != "" {
		t.Year = parseYear(r.Year)
		if t.Year == "" {
			t.Year = strings.TrimSpace(r.Year)
		}
	}
	if fields["track"] && strings.TrimSpace(r.Track) != "" {
		t.Track = strings.TrimSpace(r.Track)
	}
	if fields["disc"] && strings.TrimSpace(r.Disc) != "" {
		t.Disc = strings.TrimSpace(r.Disc)
	}
	if fields["lyrics"] && strings.TrimSpace(r.Lyrics) != "" {
		t.Lyrics = r.Lyrics
	}
	if fields["cover"] && len(r.CoverBytes) > 0 {
		t.Cover = r.CoverBytes
		mime := guessImageMime(r.CoverBytes)
		if mime == "" {
			mime = "image/jpeg"
		}
		t.CoverMime = firstNonEmpty(r.CoverMime, mime)
		t.CoverPresent = true
	}
	return t
}

const (
	// scrapeYearPreferTol is how close two candidates must score for the one
	// carrying a year to win over the other.
	scrapeYearPreferTol = 0.04
	// scrapeYearGrace is how long scraping keeps collecting after an exact
	// match without a year, waiting for a result that carries one.
	scrapeYearGrace = 4 * time.Second
)

// scrapeBetterMatch decides whether a provider candidate should take over the
// current best result. When the year is wanted, candidates carrying a year are
// preferred among close scores, and a year-less candidate only replaces a
// year-carrying best when it is clearly better.
func scrapeBetterMatch(best ProviderResult, bestScore float64, cand ProviderResult, candScore float64, bestIdx int, candIdx int, wantYear bool) bool {
	adopt := candScore > bestScore || (candScore == bestScore && candIdx < bestIdx)
	if best.ID == "" {
		return adopt
	}
	if !adopt && wantYear && strings.TrimSpace(best.Year) == "" && strings.TrimSpace(cand.Year) != "" && candScore >= bestScore-scrapeYearPreferTol {
		adopt = true
	}
	if adopt && wantYear && strings.TrimSpace(best.Year) != "" && strings.TrimSpace(cand.Year) == "" && candScore <= bestScore+scrapeYearPreferTol {
		adopt = false
	}
	return adopt
}

func scrapeSong(a *App, s Song, provider string, apply bool, overwrite string, fields map[string]bool, onlyMissing bool, overwriteSelected bool) map[string]any {
	if s.Title == "" {
		guess := Tag{}
		guessNameFromFile(s.Path, Tag{}, &guess)
		s.Title = guess.Title
	}
	query := normDisplay(s.Title)
	if !isUnknown(s.Artist) {
		query = normDisplay(s.Artist) + " " + query
	} else if s.Album != "" {
		query += " " + normDisplay(s.Album)
	}
	best := ProviderResult{}
	bestScore := 0.52
	wantYear := fields == nil || fields["year"]
	providerNames := []string{}
	if provider != "" && provider != "all" && provider != "*" {
		if p := providerByName(provider); p.Name != "" {
			providerNames = append(providerNames, p.Name)
		}
	} else {
		providerNames = append(providerNames, a.currentProviders()...)
	}
	type providerBest struct {
		idx   int
		r     ProviderResult
		score float64
	}
	started := 0
	resCh := make(chan providerBest, len(providerNames)+1)
	for idx, name := range providerNames {
		p := providerByName(name)
		if p.Name == "" {
			continue
		}
		started++
		go func(i int, pp Provider) {
			pb := providerBest{idx: i}
			defer func() {
				if rec := recover(); rec != nil {
					logApp("数据源搜索异常: provider=%s err=%v", pp.Name, rec)
				}
				// Always report back so the collector never hangs on empty/failed providers.
				resCh <- pb
			}()
			arr, err := providerSearchCached(pp, query, 8, a.Proxy)
			if err != nil {
				return
			}
			localBest := ProviderResult{}
			localScore := 0.0
			for _, r := range arr {
				score := matchScore(s, r)
				if scrapeBetterMatch(localBest, localScore, r, score, 0, 0, wantYear) {
					localScore = score
					localBest = r
				}
			}
			pb.r = localBest
			pb.score = localScore
		}(idx, p)
	}
	bestIdx := 1 << 30
	deadline := time.After(15 * time.Second)
	var yearWait <-chan time.Time
collect:
	for i := 0; i < started; i++ {
		select {
		case pb := <-resCh:
			if pb.r.ID != "" && scrapeBetterMatch(best, bestScore, pb.r, pb.score, bestIdx, pb.idx, wantYear) {
				bestScore = pb.score
				best = pb.r
				bestIdx = pb.idx
			}
			if best.ID != "" && exactTitleArtistMatch(s, best) {
				// Stop early only when the match already carries the year (or
				// the year is not wanted); otherwise keep collecting within a
				// short grace window so another provider can supply it.
				if !wantYear || strings.TrimSpace(best.Year) != "" {
					break collect
				}
				if yearWait == nil {
					yearWait = time.After(scrapeYearGrace)
				}
			}
		case <-deadline:
			break collect
		case <-yearWait:
			break collect
		}
	}
	if best.ID == "" {
		return map[string]any{"ok": false, "provider": "", "error": "no match"}
	}
	wantLyrics := true
	wantCover := true
	if fields != nil {
		wantLyrics = fields["lyrics"]
		wantCover = fields["cover"]
	}
	// Look up a missing year in parallel while lyrics/cover are enriched, so
	// the scrape returns with the year filled in when the search missed it.
	cand := best
	yearDone := make(chan string, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				yearDone <- ""
			}
		}()
		if !wantYear || strings.TrimSpace(cand.Year) != "" {
			yearDone <- ""
			return
		}
		yearDone <- lookupProviderYear(cand, a.Proxy)
	}()
	best = enrichProviderEx(a, best, wantLyrics, wantCover)
	if y := <-yearDone; y != "" && strings.TrimSpace(best.Year) == "" {
		best.Year = strings.TrimSpace(y)
	}
	if onlyMissing && fields != nil {
		if apply {
			oldTag, _, err := readSongFile(s.Path)
			if err != nil {
				return map[string]any{"ok": false, "provider": providerLabel(best.Provider), "error": fmt.Sprintf("read tags: %v", err)}
			}
			newTags := buildSelectedTag(oldTag, best, fields, overwriteSelected)
			return applyScrapedTag(a, s, providerLabel(best.Provider), bestScore, oldTag, newTags)
		}
		current := songAsTag(s)
		newTags := buildSelectedTag(current, best, fields, overwriteSelected)
		return map[string]any{"ok": true, "dry": true, "provider": providerLabel(best.Provider), "score": bestScore, "song": songToMap(a, s), "tags": tagToMap(newTags)}
	}
	newTags := buildTag(s, best, overwrite)
	if !apply {
		return map[string]any{"ok": true, "dry": true, "provider": providerLabel(best.Provider), "score": bestScore, "song": songToMap(a, s), "tags": tagToMap(newTags)}
	}
	oldTag, _, err := readSongFile(s.Path)
	if err != nil {
		return map[string]any{"ok": false, "provider": providerLabel(best.Provider), "error": fmt.Sprintf("read tags: %v", err)}
	}
	return applyScrapedTag(a, s, providerLabel(best.Provider), bestScore, oldTag, newTags)
}

func applyScrapedTag(a *App, s Song, provider string, score float64, oldTag Tag, newTags Tag) map[string]any {
	beforeSources := dbGetFieldSources(a.DB, s.Path)
	merged, changed := mergeTagUpdate(oldTag, newTags)
	if len(changed) == 0 {
		return map[string]any{"ok": true, "provider": provider, "score": score, "song": songToMap(a, s), "noop": true}
	}
	merged.Exact = false
	if err := applyTagsFile(s.Path, merged); err != nil {
		return map[string]any{"ok": false, "provider": provider, "error": fmt.Sprintf("%v", err)}
	}
	opID := recordMetadataOperation(a, "scrape", provider, s.Path, oldTag, merged, changed, beforeSources)
	srcMap := map[string]string{}
	for _, f := range changed {
		srcMap[f] = provider
	}
	_ = dbSetFieldSources(a.DB, s.Path, srcMap)
	s = makeSongEntry(s.Path, s)
	s.ScrapeStatus = "scraped"
	a.persistSong(s)
	a.refreshCatalog()
	return map[string]any{"ok": true, "provider": provider, "score": score, "operation_id": opID, "updated_fields": changed, "song": songToMap(a, s)}
}

func mergeTagUpdate(old Tag, upd Tag) (Tag, []string) {
	out := old
	changed := []string{}
	if strings.TrimSpace(upd.Title) != "" && upd.Title != old.Title {
		out.Title = strings.TrimSpace(upd.Title)
		changed = append(changed, "title")
	}
	if strings.TrimSpace(upd.Artist) != "" && upd.Artist != old.Artist {
		out.Artist = strings.TrimSpace(upd.Artist)
		changed = append(changed, "artist")
	}
	if strings.TrimSpace(upd.Album) != "" && upd.Album != old.Album {
		out.Album = strings.TrimSpace(upd.Album)
		changed = append(changed, "album")
	}
	if strings.TrimSpace(upd.Year) != "" && upd.Year != old.Year {
		out.Year = strings.TrimSpace(upd.Year)
		changed = append(changed, "year")
	}
	if strings.TrimSpace(upd.Track) != "" && upd.Track != old.Track {
		out.Track = strings.TrimSpace(upd.Track)
		changed = append(changed, "track")
	}
	if strings.TrimSpace(upd.Disc) != "" && upd.Disc != old.Disc {
		out.Disc = strings.TrimSpace(upd.Disc)
		changed = append(changed, "disc")
	}
	if strings.TrimSpace(upd.Lyrics) != "" && upd.Lyrics != old.Lyrics {
		out.Lyrics = upd.Lyrics
		changed = append(changed, "lyrics")
	}
	if len(upd.Cover) > 0 {
		out.Cover = upd.Cover
		if upd.CoverMime != "" {
			out.CoverMime = upd.CoverMime
		}
		changed = append(changed, "cover")
	}
	return out, changed
}

func editHandler(a *App, w http.ResponseWriter, req *http.Request) {
	var jsonFields map[string]any
	var formFields url.Values
	if req.Method == http.MethodPost {
		ct := strings.ToLower(req.Header.Get("Content-Type"))
		if strings.Contains(ct, "application/json") {
			var m map[string]any
			if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<20)).Decode(&m); err == nil {
				jsonFields = m
			}
		} else {
			_ = req.ParseForm()
			formFields = req.PostForm
		}
	}
	param := func(key string) string {
		if jsonFields != nil {
			if v, ok := jsonFields[key]; ok {
				switch t := v.(type) {
				case string:
					return strings.TrimSpace(t)
				case nil:
					return ""
				default:
					return strings.TrimSpace(fmt.Sprintf("%v", t))
				}
			}
		}
		if formFields != nil {
			if v := formFields.Get(key); v != "" {
				return strings.TrimSpace(v)
			}
		}
		return queryValue(req, key)
	}
	p := param("path")
	title := param("title")
	artist := param("artist")
	album := param("album")
	year := param("year")
	track := param("track")
	disc := param("disc")
	lyrics := param("lyrics")
	overwrite := param("overwrite")
	coverUrl := param("coverUrl")
	coverProvider := param("coverProvider")
	coverId := param("coverId")
	if overwrite == "" {
		overwrite = a.Overwrite
	}
	s := getSong(a, p)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	old, _, err := readSongFile(s.Path)
	if err != nil {
		sendError(w, 500, "读取标签失败: "+friendlyReadError(s.Path, err))
		return
	}
	beforeSources := dbGetFieldSources(a.DB, s.Path)
	replaceAll := overwrite == "all" || overwrite == "replace"
	upd := Tag{}
	choose := func(oldVal, newVal string) string {
		newVal = strings.TrimSpace(newVal)
		if newVal == "" {
			return ""
		}
		if replaceAll {
			return newVal
		}
		if strings.TrimSpace(oldVal) != "" && !isUnknown(oldVal) {
			return ""
		}
		return newVal
	}
	upd.Title = choose(old.Title, title)
	upd.Artist = choose(old.Artist, normalizeArtist(artist))
	upd.Album = choose(old.Album, album)
	upd.Year = choose(old.Year, parseYear(year))
	upd.Track = choose(old.Track, track)
	upd.Disc = choose(old.Disc, disc)
	upd.Lyrics = choose(old.Lyrics, lyrics)
	if (coverProvider != "" || coverUrl != "") && (replaceAll || len(old.Cover) == 0) {
		var img []byte
		if coverProvider != "" {
			p := providerByName(coverProvider)
			if p.Name != "" {
				cand := ProviderResult{Provider: coverProvider, ID: coverId, CoverURL: coverUrl}
				b, mime, err := p.Cover(cand, a.Proxy)
				if err != nil {
					sendError(w, 502, "cover fetch: "+fmt.Sprintf("%v", err))
					return
				}
				img = b
				if mime != "" {
					upd.CoverMime = mime
				}
			}
		} else {
			b, err := httpGetBytes(coverUrl, map[string]string{})
			if err != nil {
				sendError(w, 502, "cover fetch: "+fmt.Sprintf("%v", err))
				return
			}
			img = b
		}
		if len(img) > 0 {
			upd.Cover = img
			mime := guessImageMime(img)
			if mime == "" {
				mime = "image/jpeg"
			}
			upd.CoverMime = mime
		}
	}
	merged, changed := mergeTagUpdate(old, upd)
	if len(changed) == 0 {
		if strings.EqualFold(path.Ext(s.Path), ".flac") && flacNeedsRepair(s.Path) {
			if err := repairFLACInPlace(s.Path); err != nil {
				sendError(w, 500, "修复 FLAC 元数据顺序失败: "+fmt.Sprintf("%v", err))
				return
			}
		}
		sendJson(w, 200, map[string]any{"ok": true, "noop": true, "path": s.Path})
		return
	}
	merged.Exact = false
	if err := applyTagsFile(s.Path, merged); err != nil {
		sendError(w, 500, fmt.Sprintf("%v", err))
		return
	}
	opID := recordMetadataOperation(a, "edit", "user", s.Path, old, merged, changed, beforeSources)
	srcMap := map[string]string{}
	for _, f := range changed {
		srcMap[f] = "user"
	}
	_ = dbSetFieldSources(a.DB, s.Path, srcMap)
	s = makeSongEntry(s.Path, s)
	a.persistSong(s)
	a.refreshCatalog()
	sendJson(w, 200, map[string]any{"ok": true, "path": s.Path, "operation_id": opID, "updated_fields": changed, "song": songToMap(a, s)})
}

func mergeValue(old string, nv string, replaceAll bool) string {
	nv = strings.TrimSpace(nv)
	if nv == "" {
		return ""
	}
	if replaceAll {
		return nv
	}
	if strings.TrimSpace(old) != "" {
		return ""
	}
	return nv
}

func providerByName(name string) Provider {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "qq" {
		return providerQQ()
	}
	if name == "kugou" {
		return providerKugou()
	}
	if name == "netease" || name == "163" {
		return providerNetease()
	}
	if name == "kuwo" {
		return providerKuwo()
	}
	return Provider{}
}

func enrichProvider(a *App, r ProviderResult, wantCover bool) ProviderResult {
	return enrichProviderEx(a, r, true, wantCover)
}

func enrichProviderEx(a *App, r ProviderResult, wantLyrics bool, wantCover bool) ProviderResult {
	var wg sync.WaitGroup
	var ly string
	var img []byte
	var mime string
	if wantLyrics && r.Lyrics == "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ly = fetchLyricsWithFallback(r.Provider, r, a.Proxy)
		}()
	}
	if wantCover {
		wg.Add(1)
		go func() {
			defer wg.Done()
			img, mime = downloadCoverWithFallback(r, a.Proxy)
		}()
	}
	wg.Wait()
	if wantLyrics && r.Lyrics == "" && ly != "" {
		r.Lyrics = ly
	}
	if len(img) > 0 {
		r.CoverBytes = img
		r.CoverMime = mime
		r.Raw = map[string]string{"coverSize": fmt.Sprintf("%d", len(img)), "coverMime": mime}
	}
	return r
}

func buildTag(s Song, r ProviderResult, overwrite string) Tag {
	replaceAll := overwrite == "all" || overwrite == "replace"
	t := Tag{}
	if (replaceAll && r.Title != "") || (!replaceAll && s.Title == "") {
		t.Title = r.Title
	}
	if (replaceAll && !isUnknown(r.Artist)) || (!replaceAll && isUnknown(s.Artist)) {
		t.Artist = normalizeArtist(r.Artist)
	}
	if (replaceAll && r.Album != "") || (!replaceAll && s.Album == "") {
		t.Album = r.Album
	}
	if (replaceAll && r.Year != "") || (!replaceAll && s.Year == "") {
		t.Year = r.Year
	}
	if (replaceAll || strings.TrimSpace(s.Track) == "") && strings.TrimSpace(r.Track) != "" {
		t.Track = strings.TrimSpace(r.Track)
	}
	if (replaceAll || strings.TrimSpace(s.Disc) == "") && strings.TrimSpace(r.Disc) != "" {
		t.Disc = strings.TrimSpace(r.Disc)
	}
	if strings.TrimSpace(s.Lyrics) == "" && r.Lyrics != "" {
		t.Lyrics = r.Lyrics
	}
	if (replaceAll || !s.HasCover) && len(r.CoverBytes) > 0 {
		t.Cover = r.CoverBytes
		mime := guessImageMime(r.CoverBytes)
		if mime == "" {
			mime = "image/jpeg"
		}
		t.CoverMime = firstNonEmpty(r.CoverMime, mime)
	}
	return t
}

func tagToMap(t Tag) map[string]any {
	return map[string]any{
		"title":     t.Title,
		"artist":    t.Artist,
		"album":     t.Album,
		"year":      t.Year,
		"track":     t.Track,
		"disc":      t.Disc,
		"lyrics":    t.Lyrics,
		"cover":     len(t.Cover),
		"coverMime": t.CoverMime,
	}
}
