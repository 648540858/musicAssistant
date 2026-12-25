package app

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"strings"
)

func fnReadJSONBody(req *http.Request, out any) error {
	if req == nil || req.Body == nil {
		return nil
	}
	defer req.Body.Close()
	b, err := io.ReadAll(io.LimitReader(req.Body, 20<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

func fnSendServiceError(w http.ResponseWriter, err error) {
	status := fnErrorStatus(err)
	sendError(w, status, err.Error())
}

func fnmusicStatusHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if a == nil || a.FnMusic == nil {
		sendJson(w, 200, FnMusicStatus{})
		return
	}
	sendJson(w, 200, a.FnMusic.Status())
}

func fnmusicConfigHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	if req.Method == http.MethodGet {
		st := a.FnMusic.Status()
		cfg := a.FnMusic.GetConfig()
		effectiveURL := strings.TrimSpace(cfg.URL)
		if effectiveURL == "" {
			effectiveURL = fnMusicBaseFromRequest(req)
		}
		sendJson(w, 200, map[string]any{
			"configured":   st.Configured,
			"logged_in":    st.LoggedIn,
			"url":          effectiveURL,
			"username":     cfg.Username,
			"has_password": cfg.Password != "",
			"server_name":  st.ServerName,
			"error":        st.Error,
		})
		return
	}
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	var body struct {
		URL      string `json:"url"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	serverURL := strings.TrimSpace(body.URL)
	if serverURL == "" {
		serverURL = fnMusicBaseFromRequest(req)
	}
	if serverURL == "" {
		sendError(w, 400, "无法识别当前服务器地址，请在启动参数中通过 --fnmusic-url 指定")
		return
	}
	// 登录成功后才保存配置；登录失败时不落盘，避免误输入账号密码被保存。
	if err := a.FnMusic.UpdateConfigAndLogin(serverURL, body.Username, body.Password); err != nil {
		sendJson(w, 200, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"status": a.FnMusic.Status(),
		})
		return
	}
	sendJson(w, 200, map[string]any{
		"ok":     true,
		"status": a.FnMusic.Status(),
	})
}

// fnEnrichLocalTrack 用本地曲库中同路径歌曲的封面元数据补充飞牛曲目信息。
func fnEnrichLocalTrack(a *App, t FnTrackInfo) FnTrackInfo {
	if a == nil {
		return t
	}
	p := strings.TrimSpace(t.LocalPath)
	if p == "" {
		return t
	}
	if s := a.songByPath(p); s.Path != "" {
		t.LocalHasCover = s.HasCover
		t.LocalUpdated = s.Updated
	}
	return t
}

func fnmusicFavoritesHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if a == nil || a.FnMusic == nil || !a.FnMusic.IsConfigured() {
		sendJson(w, 200, map[string]any{
			"configured": false,
			"logged_in":  false,
			"items":      []FnTrackInfo{},
			"byPath":     map[string]string{},
		})
		return
	}
	force := queryValue(req, "refresh") == "1" || queryValue(req, "refresh") == "true"
	items, err := a.FnMusic.Favorites(force)
	if err != nil {
		fnSendServiceError(w, err)
		return
	}
	byPath := map[string]string{}
	normalizedItems := make([]FnTrackInfo, 0, len(items))
	for _, it := range items {
		if it.LocalPath != "" {
			lp := path.Clean(it.LocalPath)
			byPath[lp] = it.GUID
			it.LocalPath = lp
		}
		it = fnEnrichLocalTrack(a, it)
		normalizedItems = append(normalizedItems, it)
	}
	st := a.FnMusic.Status()
	sendJson(w, 200, map[string]any{
		"configured": true,
		"logged_in":  st.LoggedIn,
		"items":      normalizedItems,
		"byPath":     byPath,
	})
}

func fnmusicFavoriteToggleHandler(a *App, w http.ResponseWriter, req *http.Request, on bool) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	var body struct {
		Path      string `json:"path"`
		TrackGUID string `json:"trackGuid"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	guid := strings.TrimSpace(body.TrackGUID)
	localPath := strings.TrimSpace(body.Path)
	if guid == "" {
		if localPath == "" {
			sendError(w, 400, "缺少歌曲路径")
			return
		}
		song := a.songByPath(localPath)
		title, artist, album, duration := song.Title, song.Artist, song.Album, song.Duration
		if title == "" && artist == "" {
			base := path.Base(localPath)
			if idx := strings.LastIndex(base, "."); idx > 0 {
				base = base[:idx]
			}
			title = base
		}
		info, err := a.FnMusic.ResolveTrackPath(localPath, title, artist, album, duration)
		if err != nil {
			fnSendServiceError(w, err)
			return
		}
		guid = info.GUID
	}
	if err := a.FnMusic.SetFavorite(guid, on); err != nil {
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{
		"ok":          true,
		"trackGuid":   guid,
		"path":        localPath,
		"is_favorite": on,
	})
}

func fnmusicFavoritesClearHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	cleared, failed, err := a.FnMusic.ClearFavorites()
	if err != nil {
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{
		"ok":      true,
		"cleared": cleared,
		"failed":  len(failed),
		"errors":  failed,
	})
}

func fnmusicPlaylistsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if a == nil || a.FnMusic == nil || !a.FnMusic.IsConfigured() {
		sendJson(w, 200, map[string]any{"configured": false, "playlists": []FnPlaylistInfo{}})
		return
	}
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
	force := queryValue(req, "refresh") == "1" || queryValue(req, "refresh") == "true"
	list, err := a.FnMusic.Playlists(force)
	if err != nil {
		fnSendServiceError(w, err)
		return
	}
	if list == nil {
		list = []FnPlaylistInfo{}
	}
	sendJson(w, 200, map[string]any{
		"configured": true,
		"playlists":  list,
	})
}

func fnmusicPlaylistCreateHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	if err := a.FnMusic.CreatePlaylist(body.Name); err != nil {
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{"ok": true})
}

func fnmusicPlaylistDeleteHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	var body struct {
		GUID string `json:"guid"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	if err := a.FnMusic.DeletePlaylist(body.GUID); err != nil {
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{"ok": true})
}

func fnmusicPlaylistTracksHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	guid := queryValue(req, "guid")
	info, tracks, err := a.FnMusic.PlaylistDetail(guid)
	if err != nil {
		fnSendServiceError(w, err)
		return
	}
	if tracks == nil {
		tracks = []FnTrackInfo{}
	}
	for i := range tracks {
		tracks[i] = fnEnrichLocalTrack(a, tracks[i])
	}
	sendJson(w, 200, map[string]any{
		"ok":       true,
		"playlist": info,
		"tracks":   tracks,
		"total":    len(tracks),
	})
}

func fnmusicPlaylistAddTracksHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	var body struct {
		GUID       string   `json:"guid"`
		Paths      []string `json:"paths"`
		TrackGUIDs []string `json:"trackGUIDs"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	body.GUID = strings.TrimSpace(body.GUID)
	if body.GUID == "" {
		sendError(w, 400, "缺少歌单 GUID")
		return
	}
	guids := []string{}
	seen := map[string]bool{}
	addGUID := func(g string) {
		g = strings.TrimSpace(g)
		if g != "" && !seen[g] {
			seen[g] = true
			guids = append(guids, g)
		}
	}
	for _, g := range body.TrackGUIDs {
		addGUID(g)
	}
	unmatched := []string{}
	for _, lp := range body.Paths {
		lp = strings.TrimSpace(lp)
		if lp == "" {
			continue
		}
		song := a.songByPath(lp)
		title, artist, album, duration := song.Title, song.Artist, song.Album, song.Duration
		if title == "" && artist == "" {
			base := path.Base(lp)
			if idx := strings.LastIndex(base, "."); idx > 0 {
				base = base[:idx]
			}
			title = base
		}
		info, err := a.FnMusic.ResolveTrackPath(lp, title, artist, album, duration)
		if err != nil {
			unmatched = append(unmatched, lp)
			continue
		}
		addGUID(info.GUID)
	}
	if len(guids) == 0 {
		if len(unmatched) > 0 {
			sendJson(w, 404, map[string]any{
				"error":     "未在飞牛曲库中找到对应歌曲",
				"unmatched": unmatched,
			})
			return
		}
		sendError(w, 400, "缺少要添加的飞牛曲目")
		return
	}
	if err := a.FnMusic.AddPlaylistTracks(body.GUID, guids); err != nil {
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{
		"ok":        true,
		"added":     len(guids),
		"unmatched": unmatched,
	})
}

func fnmusicPlaylistRemoveTracksHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	var body struct {
		GUID       string   `json:"guid"`
		TrackGUIDs []string `json:"trackGUIDs"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	if strings.TrimSpace(body.GUID) == "" {
		sendError(w, 400, "缺少歌单 GUID")
		return
	}
	if len(body.TrackGUIDs) == 0 {
		sendError(w, 400, "缺少要移除的曲目 GUID")
		return
	}
	if err := a.FnMusic.RemovePlaylistTracks(body.GUID, body.TrackGUIDs); err != nil {
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{"ok": true, "removed": len(body.TrackGUIDs)})
}

func fnmusicPlaylistsExportHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	guid := queryValue(req, "guid")
	var backup FnPlaylistBackup
	var err error
	if guid != "" {
		backup, err = a.FnMusic.ExportPlaylist(guid)
	} else {
		backup, err = a.FnMusic.ExportPlaylists()
	}
	if err != nil {
		fnSendServiceError(w, err)
		return
	}
	filename := "fnmusic-playlists-backup.json"
	if guid != "" {
		filename = "fnmusic-playlist-backup.json"
	}
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	sendJson(w, 200, backup)
}

func fnmusicPlaylistsImportHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	defer req.Body.Close()
	b, err := io.ReadAll(io.LimitReader(req.Body, 20<<20))
	if err != nil {
		sendError(w, 400, "读取备份文件失败")
		return
	}
	backup, err := fnParsePlaylistBackup(b)
	if err != nil {
		sendError(w, 400, err.Error())
		return
	}
	res, err := a.FnMusic.ImportPlaylists(backup)
	if err != nil {
		if errors.Is(err, errFnImportRunning) {
			sendError(w, 409, err.Error())
			return
		}
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{
		"ok":                true,
		"playlists_created": res.PlaylistsCreated,
		"tracks_added":      res.TracksAdded,
		"tracks_unmatched":  res.TracksUnmatched,
		"errors":            res.Errors,
	})
}

func fnmusicFavoritesExportHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	backup, err := a.FnMusic.ExportFavorites()
	if err != nil {
		fnSendServiceError(w, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="fnmusic-favorites-backup.json"`)
	sendJson(w, 200, backup)
}

func fnmusicFavoritesImportHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	defer req.Body.Close()
	b, err := io.ReadAll(io.LimitReader(req.Body, 20<<20))
	if err != nil {
		sendError(w, 400, "读取备份文件失败")
		return
	}
	backup, err := fnParseFavoritesBackup(b)
	if err != nil {
		sendError(w, 400, err.Error())
		return
	}
	res, err := a.FnMusic.ImportFavorites(backup)
	if err != nil {
		if errors.Is(err, errFnImportRunning) {
			sendError(w, 409, err.Error())
			return
		}
		fnSendServiceError(w, err)
		return
	}
	sendJson(w, 200, map[string]any{
		"ok":              true,
		"added":           res.Added,
		"skipped_already": res.SkippedAlready,
		"unmatched":       res.Unmatched,
		"errors":          res.Errors,
	})
}

// fnmusicImportProgressHandler reports live progress for a favorites or
// playlists backup import so the frontend can show a progress bar while the
// (synchronous) import request is in flight.
func fnmusicImportProgressHandler(a *App, w http.ResponseWriter, req *http.Request) {
	kind := strings.TrimSpace(queryValue(req, "kind"))
	if kind != "playlists" && kind != "favorites" {
		sendError(w, 400, "未知的导入类型")
		return
	}
	sendJson(w, 200, fnImportJobs.snapshot(kind))
}

func fnmusicCoverHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil || a.FnMusic == nil {
		sendError(w, 500, "飞牛音乐服务未初始化")
		return
	}
	coverID := queryValue(req, "coverId")
	size := parseIntSafe(queryValue(req, "size"), 160)
	data, mime, err := a.FnMusic.Cover(coverID, size)
	if err != nil {
		fnSendServiceError(w, err)
		return
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
