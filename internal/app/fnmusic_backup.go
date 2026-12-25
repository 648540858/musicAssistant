package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
)

const (
	fnPlaylistBackupFormat  = "musicassistant-fnmusic-playlists"
	fnFavoritesBackupFormat = "musicassistant-fnmusic-favorites"
	// fnImportConcurrency bounds concurrent fnOS lookups/writes during a backup
	// import so large imports finish much faster without overwhelming the NAS.
	fnImportConcurrency = 6
)

type FnBackupTrack struct {
	GUID     string  `json:"guid,omitempty"`
	Title    string  `json:"title,omitempty"`
	Artist   string  `json:"artist,omitempty"`
	Album    string  `json:"album,omitempty"`
	Path     string  `json:"path,omitempty"`
	CoverID  string  `json:"coverId,omitempty"`
	Duration float64 `json:"duration,omitempty"`
}

type FnPlaylistBackupItem struct {
	Name   string          `json:"name"`
	Tracks []FnBackupTrack `json:"tracks"`
}

type FnPlaylistBackup struct {
	Format     string                 `json:"format"`
	Version    int                    `json:"version"`
	ExportedAt int64                  `json:"exportedAt"`
	Playlists  []FnPlaylistBackupItem `json:"playlists"`
}

type FnFavoritesBackup struct {
	Format     string          `json:"format"`
	Version    int             `json:"version"`
	ExportedAt int64           `json:"exportedAt"`
	Favorites  []FnBackupTrack `json:"favorites"`
}

// fnImportJobStatus mirrors the undo/organize job status pattern so the
// frontend can poll real progress while a favorites/playlists backup import
// is in flight (resolving every track may trigger library scans and searches).
type fnImportJobStatus struct {
	Kind       string         `json:"kind"`
	Running    bool           `json:"running"`
	Done       bool           `json:"done"`
	Total      int            `json:"total"`
	Processed  int            `json:"processed"`
	Errors     int            `json:"errors"`
	Current    string         `json:"current,omitempty"`
	StartedAt  int64          `json:"started_at,omitempty"`
	FinishedAt int64          `json:"finished_at,omitempty"`
	Result     map[string]any `json:"result,omitempty"`
	Error      string         `json:"error,omitempty"`
}

type fnImportJobManager struct {
	mu      sync.Mutex
	running map[string]bool
	status  map[string]fnImportJobStatus
}

var fnImportJobs = &fnImportJobManager{
	running: map[string]bool{},
	status:  map[string]fnImportJobStatus{},
}

// errFnImportRunning is returned when an import of the same kind is already
// running; handlers map it to HTTP 409.
var errFnImportRunning = errors.New("导入正在进行中，请稍候再试")

// begin claims the single slot for the given kind; false when one is running.
func (m *fnImportJobManager) begin(kind string, total int) bool {
	m.mu.Lock()
	if m.running[kind] {
		m.mu.Unlock()
		return false
	}
	m.running[kind] = true
	m.status[kind] = fnImportJobStatus{Kind: kind, Running: true, Total: total, StartedAt: time.Now().Unix()}
	m.mu.Unlock()
	return true
}

func (m *fnImportJobManager) update(kind string, fn func(s *fnImportJobStatus)) {
	m.mu.Lock()
	st := m.status[kind]
	fn(&st)
	m.status[kind] = st
	m.mu.Unlock()
}

func (m *fnImportJobManager) finish(kind string) {
	m.finishWithResult(kind, nil, "")
}

func (m *fnImportJobManager) finishWithResult(kind string, result map[string]any, errMsg string) {
	m.mu.Lock()
	m.running[kind] = false
	st := m.status[kind]
	st.Running = false
	st.Done = true
	st.FinishedAt = time.Now().Unix()
	st.Current = ""
	st.Result = result
	st.Error = errMsg
	m.status[kind] = st
	m.mu.Unlock()
}

func (m *fnImportJobManager) snapshot(kind string) fnImportJobStatus {
	m.mu.Lock()
	st, ok := m.status[kind]
	m.mu.Unlock()
	if !ok {
		return fnImportJobStatus{Kind: kind}
	}
	return st
}

// fnBackupTrackLabel builds a human-readable label for a backup track, used
// both for unmatched-result lists and for progress reporting.
func fnBackupTrackLabel(bt FnBackupTrack) string {
	label := strings.TrimSpace(bt.Title)
	if label == "" {
		label = strings.TrimSpace(bt.GUID)
	}
	if label == "" {
		label = strings.TrimSpace(bt.Path)
	}
	if label == "" {
		label = "(未知曲目)"
	}
	return label
}

type FnPlaylistImportResult struct {
	PlaylistsCreated int      `json:"playlists_created"`
	TracksAdded      int      `json:"tracks_added"`
	TracksUnmatched  []string `json:"tracks_unmatched"`
	Errors           []string `json:"errors"`
}

type FnFavoritesImportResult struct {
	Added          int      `json:"added"`
	SkippedAlready int      `json:"skipped_already"`
	Unmatched      []string `json:"unmatched"`
	Errors         []string `json:"errors"`
}

func fnBackupTrackFromInfo(t FnTrackInfo) FnBackupTrack {
	p := strings.TrimSpace(t.LocalPath)
	if p == "" {
		p = strings.TrimSpace(t.Path)
	}
	return FnBackupTrack{
		GUID:     t.GUID,
		Title:    t.Title,
		Artist:   t.Artist,
		Album:    t.Album,
		Path:     p,
		CoverID:  t.CoverID,
		Duration: t.Duration,
	}
}

func (s *FnMusicService) ExportPlaylists() (FnPlaylistBackup, error) {
	backup := FnPlaylistBackup{
		Format:     fnPlaylistBackupFormat,
		Version:    1,
		ExportedAt: time.Now().Unix(),
		Playlists:  []FnPlaylistBackupItem{},
	}
	list, err := s.Playlists(true)
	if err != nil {
		return backup, err
	}
	for _, pl := range list {
		tracks, err := s.playlistTracks(pl.GUID, false)
		if err != nil {
			return backup, fmt.Errorf("读取歌单“%s”歌曲失败: %w", pl.Name, err)
		}
		item := FnPlaylistBackupItem{Name: pl.Name, Tracks: make([]FnBackupTrack, 0, len(tracks))}
		for _, t := range tracks {
			item.Tracks = append(item.Tracks, fnBackupTrackFromInfo(t))
		}
		backup.Playlists = append(backup.Playlists, item)
	}
	return backup, nil
}

func (s *FnMusicService) ExportPlaylist(guid string) (FnPlaylistBackup, error) {
	backup := FnPlaylistBackup{
		Format:     fnPlaylistBackupFormat,
		Version:    1,
		ExportedAt: time.Now().Unix(),
		Playlists:  []FnPlaylistBackupItem{},
	}
	guid = strings.TrimSpace(guid)
	if guid == "" {
		return s.ExportPlaylists()
	}
	info, tracks, err := s.PlaylistDetail(guid)
	if err != nil {
		return backup, err
	}
	item := FnPlaylistBackupItem{Name: info.Name, Tracks: make([]FnBackupTrack, 0, len(tracks))}
	for _, t := range tracks {
		item.Tracks = append(item.Tracks, fnBackupTrackFromInfo(t))
	}
	backup.Playlists = append(backup.Playlists, item)
	return backup, nil
}

func (s *FnMusicService) ExportFavorites() (FnFavoritesBackup, error) {
	backup := FnFavoritesBackup{
		Format:     fnFavoritesBackupFormat,
		Version:    1,
		ExportedAt: time.Now().Unix(),
		Favorites:  []FnBackupTrack{},
	}
	items, err := s.Favorites(true)
	if err != nil {
		return backup, err
	}
	for _, t := range items {
		backup.Favorites = append(backup.Favorites, fnBackupTrackFromInfo(t))
	}
	return backup, nil
}

// resolveBackupTrack resolves a backup track against the current Feiniu
// library with a fallback chain: track GUID (only trusted after verifying it
// still exists in the live library index), then the local file path, then an
// artist+title compatibility match. Backups exported before a library re-scan
// carry stale GUIDs, which previously made every entry fail with
// "资源不存在或已被删除".
func (s *FnMusicService) resolveBackupTrack(bt FnBackupTrack) (FnTrackInfo, error) {
	title := strings.TrimSpace(bt.Title)
	artist := strings.TrimSpace(bt.Artist)
	album := strings.TrimSpace(bt.Album)

	// 1) Track GUID: verify it still exists in the library.
	if guid := strings.TrimSpace(bt.GUID); guid != "" {
		if err := s.ensureLibraryLocked(false); err != nil {
			return FnTrackInfo{}, err
		}
		s.cacheMu.Lock()
		t, ok := s.libraryByGUID[guid]
		s.cacheMu.Unlock()
		if ok && strings.TrimSpace(t.GUID) != "" {
			return t, nil
		}
	}

	// 2) Local file path.
	if lp := path.Clean(strings.TrimSpace(bt.Path)); lp != "" && lp != "." {
		s.cacheMu.Lock()
		t, ok := s.libraryByPath[lp]
		s.cacheMu.Unlock()
		if ok && strings.TrimSpace(t.GUID) != "" {
			return t, nil
		}
		// One refresh attempt: the library may have been re-scanned since export.
		if err := s.ensureLibraryLocked(true); err == nil {
			s.cacheMu.Lock()
			t, ok = s.libraryByPath[lp]
			s.cacheMu.Unlock()
			if ok && strings.TrimSpace(t.GUID) != "" {
				return t, nil
			}
		}
	}

	// 3) Compatibility match by artist + song title.
	if title != "" || artist != "" {
		q := strings.TrimSpace(title + " " + artist)
		if info, err := s.searchTrackByMeta(q, title, artist, album, bt.Duration); err == nil {
			return info, nil
		}
	}
	return FnTrackInfo{}, errFnMusicTrackNotFound
}

func fnParsePlaylistBackup(b []byte) (FnPlaylistBackup, error) {
	var obj FnPlaylistBackup
	if err := json.Unmarshal(b, &obj); err == nil && obj.Playlists != nil {
		if obj.Format != "" && obj.Format != fnPlaylistBackupFormat {
			return FnPlaylistBackup{}, errors.New("不是有效的歌单备份文件")
		}
		return obj, nil
	}
	var arr []FnPlaylistBackupItem
	if err := json.Unmarshal(b, &arr); err == nil && arr != nil {
		return FnPlaylistBackup{Format: fnPlaylistBackupFormat, Version: 1, Playlists: arr}, nil
	}
	return FnPlaylistBackup{}, errors.New("歌单备份文件格式错误")
}

func fnParseFavoritesBackup(b []byte) (FnFavoritesBackup, error) {
	var obj FnFavoritesBackup
	if err := json.Unmarshal(b, &obj); err == nil && obj.Favorites != nil {
		if obj.Format != "" && obj.Format != fnFavoritesBackupFormat {
			return FnFavoritesBackup{}, errors.New("不是有效的收藏备份文件")
		}
		return obj, nil
	}
	var arr []FnBackupTrack
	if err := json.Unmarshal(b, &arr); err == nil && arr != nil {
		return FnFavoritesBackup{Format: fnFavoritesBackupFormat, Version: 1, Favorites: arr}, nil
	}
	return FnFavoritesBackup{}, errors.New("收藏备份文件格式错误")
}

func (s *FnMusicService) createPlaylistForImport(name string) (string, error) {
	before, _ := s.Playlists(false)
	beforeSet := map[string]bool{}
	for _, p := range before {
		beforeSet[p.GUID] = true
	}
	candidate := name
	var createdGUID string
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 {
			if attempt == 1 {
				candidate = name + " (导入)"
			} else {
				candidate = fmt.Sprintf("%s (导入 %d)", name, attempt)
			}
		}
		var created fnPlaylistRaw
		err := s.callJSON("POST", fnMusicAPIPrefix+"/playlist/create", nil, map[string]string{"name": candidate}, &created)
		if err != nil {
			var fe *FnMusicError
			if errors.As(err, &fe) && fe.Code == 160001 {
				continue // playlist name exists, retry with suffix
			}
			return "", err
		}
		createdGUID = strings.TrimSpace(created.GUID)
		break
	}
	s.invalidatePlaylists("")
	if createdGUID != "" {
		return createdGUID, nil
	}
	list, err := s.Playlists(true)
	if err != nil {
		return "", err
	}
	for _, p := range list {
		if !beforeSet[p.GUID] {
			return p.GUID, nil
		}
	}
	for _, p := range list {
		if p.Name == candidate {
			return p.GUID, nil
		}
	}
	return "", errors.New("歌单已创建，但无法获取新歌单 GUID")
}

func fnUniqueGUIDCount(list []string) int {
	seen := map[string]bool{}
	n := 0
	for _, g := range list {
		g = strings.TrimSpace(g)
		if g != "" && !seen[g] {
			seen[g] = true
			n++
		}
	}
	return n
}

func (s *FnMusicService) preparePlaylistImport(backup FnPlaylistBackup) (int, error) {
	if !s.IsConfigured() {
		return 0, errFnMusicNotConfigured
	}
	if len(backup.Playlists) == 0 {
		return 0, errors.New("备份文件中没有歌单")
	}
	total := 0
	for _, item := range backup.Playlists {
		if strings.TrimSpace(item.Name) != "" {
			total += len(item.Tracks)
		}
	}
	return total, nil
}

func fnPlaylistImportResultPayload(res FnPlaylistImportResult) map[string]any {
	return map[string]any{
		"ok":                true,
		"playlists_created": res.PlaylistsCreated,
		"tracks_added":      res.TracksAdded,
		"tracks_unmatched":  res.TracksUnmatched,
		"errors":            res.Errors,
	}
}

func (s *FnMusicService) runPlaylistImport(backup FnPlaylistBackup) FnPlaylistImportResult {
	result := FnPlaylistImportResult{TracksUnmatched: []string{}, Errors: []string{}}
	for _, item := range backup.Playlists {
		name := strings.TrimSpace(item.Name)
		if name == "" {
			result.Errors = append(result.Errors, "跳过名称为空的歌单")
			continue
		}
		fnImportJobs.update("playlists", func(st *fnImportJobStatus) {
			st.Current = "正在新建歌单《" + name + "》"
		})
		guid, err := s.createPlaylistForImport(name)
		if err != nil {
			fnImportJobs.update("playlists", func(st *fnImportJobStatus) { st.Errors++ })
			result.Errors = append(result.Errors, fmt.Sprintf("新建歌单“%s”失败: %v", name, err))
			continue
		}
		result.PlaylistsCreated++
		type resolvedTrack struct {
			label string
			info  FnTrackInfo
			err   error
		}
		resolved := make([]resolvedTrack, len(item.Tracks))
		if len(item.Tracks) > 0 {
			jobs := make(chan int)
			var wg sync.WaitGroup
			workers := fnImportConcurrency
			if workers > len(item.Tracks) {
				workers = len(item.Tracks)
			}
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for idx := range jobs {
						bt := item.Tracks[idx]
						label := fnBackupTrackLabel(bt)
						fnImportJobs.update("playlists", func(st *fnImportJobStatus) {
							st.Current = "歌单《" + name + "》：" + label
						})
						info, rerr := s.resolveBackupTrack(bt)
						resolved[idx] = resolvedTrack{label: label, info: info, err: rerr}
						fnImportJobs.update("playlists", func(st *fnImportJobStatus) {
							st.Processed++
							if rerr != nil {
								st.Errors++
							}
						})
					}
				}()
			}
			for idx := range item.Tracks {
				jobs <- idx
			}
			close(jobs)
			wg.Wait()
		}
		guids := []string{}
		for _, rt := range resolved {
			if rt.err != nil || strings.TrimSpace(rt.info.GUID) == "" {
				result.TracksUnmatched = append(result.TracksUnmatched, rt.label)
				continue
			}
			guids = append(guids, rt.info.GUID)
		}
		if len(guids) > 0 {
			if err := s.AddPlaylistTracks(guid, guids); err != nil {
				fnImportJobs.update("playlists", func(st *fnImportJobStatus) { st.Errors++ })
				result.Errors = append(result.Errors, fmt.Sprintf("歌单“%s”添加歌曲失败: %v", name, err))
			} else {
				result.TracksAdded += fnUniqueGUIDCount(guids)
			}
		}
	}
	return result
}

// StartImportPlaylists reserves the playlists import slot synchronously and
// performs the slow track resolution in the background so the HTTP request
// returns immediately (avoiding gateway 504s). Poll /api/fnmusic/import/progress.
func (s *FnMusicService) StartImportPlaylists(backup FnPlaylistBackup) error {
	total, err := s.preparePlaylistImport(backup)
	if err != nil {
		return err
	}
	if !fnImportJobs.begin("playlists", total) {
		return errFnImportRunning
	}
	go func() {
		res := s.runPlaylistImport(backup)
		fnImportJobs.finishWithResult("playlists", fnPlaylistImportResultPayload(res), "")
	}()
	return nil
}

func (s *FnMusicService) ImportPlaylists(backup FnPlaylistBackup) (FnPlaylistImportResult, error) {
	result := FnPlaylistImportResult{TracksUnmatched: []string{}, Errors: []string{}}
	total, err := s.preparePlaylistImport(backup)
	if err != nil {
		return result, err
	}
	if !fnImportJobs.begin("playlists", total) {
		return result, errFnImportRunning
	}
	result = s.runPlaylistImport(backup)
	fnImportJobs.finishWithResult("playlists", fnPlaylistImportResultPayload(result), "")
	return result, nil
}

func (s *FnMusicService) prepareFavoritesImport(backup FnFavoritesBackup) (int, error) {
	if !s.IsConfigured() {
		return 0, errFnMusicNotConfigured
	}
	if len(backup.Favorites) == 0 {
		return 0, errors.New("备份文件中没有收藏歌曲")
	}
	return len(backup.Favorites), nil
}

func fnFavoritesImportResultPayload(res FnFavoritesImportResult) map[string]any {
	return map[string]any{
		"ok":              true,
		"added":           res.Added,
		"skipped_already": res.SkippedAlready,
		"unmatched":       res.Unmatched,
		"errors":          res.Errors,
	}
}

func (s *FnMusicService) runFavoritesImport(backup FnFavoritesBackup) FnFavoritesImportResult {
	result := FnFavoritesImportResult{Unmatched: []string{}, Errors: []string{}}
	existing := map[string]bool{}
	if items, err := s.Favorites(true); err == nil {
		for _, it := range items {
			if it.GUID != "" {
				existing[it.GUID] = true
			}
		}
	}
	type favOutcome struct {
		label     string
		kind      string // unmatched | skipped | added | setError
		errorText string
	}
	outcomes := make([]favOutcome, len(backup.Favorites))
	if len(backup.Favorites) > 0 {
		jobs := make(chan int)
		var wg sync.WaitGroup
		var existingMu sync.Mutex
		workers := fnImportConcurrency
		if workers > len(backup.Favorites) {
			workers = len(backup.Favorites)
		}
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					bt := backup.Favorites[idx]
					label := fnBackupTrackLabel(bt)
					fnImportJobs.update("favorites", func(st *fnImportJobStatus) {
						st.Current = label
					})
					// report advances the progress bar for every backup track,
					// however it resolves (added, skipped, unmatched or failed).
					report := func(failed bool) {
						fnImportJobs.update("favorites", func(st *fnImportJobStatus) {
							st.Processed++
							if failed {
								st.Errors++
							}
						})
					}
					info, err := s.resolveBackupTrack(bt)
					if err != nil || strings.TrimSpace(info.GUID) == "" {
						outcomes[idx] = favOutcome{label: label, kind: "unmatched"}
						report(true)
						continue
					}
					existingMu.Lock()
					already := existing[info.GUID]
					if !already {
						// Reserve the GUID so concurrent duplicate backup rows
						// don't call SetFavorite twice.
						existing[info.GUID] = true
					}
					existingMu.Unlock()
					if already {
						outcomes[idx] = favOutcome{label: label, kind: "skipped"}
						report(false)
						continue
					}
					if serr := s.SetFavorite(info.GUID, true); serr != nil {
						existingMu.Lock()
						delete(existing, info.GUID)
						existingMu.Unlock()
						outcomes[idx] = favOutcome{
							label:     label,
							kind:      "setError",
							errorText: fmt.Sprintf("收藏“%s”失败: %v", firstNonEmpty(bt.Title, bt.GUID), serr),
						}
						report(true)
						continue
					}
					outcomes[idx] = favOutcome{label: label, kind: "added"}
					report(false)
				}
			}()
		}
		for idx := range backup.Favorites {
			jobs <- idx
		}
		close(jobs)
		wg.Wait()
	}
	for _, o := range outcomes {
		switch o.kind {
		case "unmatched":
			result.Unmatched = append(result.Unmatched, o.label)
		case "skipped":
			result.SkippedAlready++
		case "added":
			result.Added++
		case "setError":
			result.Errors = append(result.Errors, o.errorText)
		}
	}
	if result.Added > 0 {
		s.invalidateFavorites()
	}
	return result
}

// StartImportFavorites reserves the favorites import slot synchronously and
// runs the slow resolution in the background so the HTTP request returns
// immediately. Poll /api/fnmusic/import/progress for completion/result.
func (s *FnMusicService) StartImportFavorites(backup FnFavoritesBackup) error {
	total, err := s.prepareFavoritesImport(backup)
	if err != nil {
		return err
	}
	if !fnImportJobs.begin("favorites", total) {
		return errFnImportRunning
	}
	go func() {
		res := s.runFavoritesImport(backup)
		fnImportJobs.finishWithResult("favorites", fnFavoritesImportResultPayload(res), "")
	}()
	return nil
}

func (s *FnMusicService) ImportFavorites(backup FnFavoritesBackup) (FnFavoritesImportResult, error) {
	result := FnFavoritesImportResult{Unmatched: []string{}, Errors: []string{}}
	total, err := s.prepareFavoritesImport(backup)
	if err != nil {
		return result, err
	}
	if !fnImportJobs.begin("favorites", total) {
		return result, errFnImportRunning
	}
	result = s.runFavoritesImport(backup)
	fnImportJobs.finishWithResult("favorites", fnFavoritesImportResultPayload(result), "")
	return result, nil
}
