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
		// 托管新版 Vue 前端（嵌入构建产物 webdist）；子路径部署时重写 index.html 资源引用
		if !serveWebDist(w, "/", a.BaseURL) {
			sendError(w, 500, "web dist missing")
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
	case "/api/fnmusic/favorites/clear":
		fnmusicFavoritesClearHandler(a, w, req)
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
		serveWebDist(w, "/favicon.ico", a.BaseURL)
	default:
		// 其余路径：先在前端构建产物中查找对应文件（js/css/静态资源），未命中才 404
		if !serveWebDist(w, rel, a.BaseURL) {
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
