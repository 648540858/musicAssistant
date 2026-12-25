package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestFnMusicSignPayload(t *testing.T) {
	rawURL := "http://nas:5666/music/api/v1/favorite-track/list?page=1&size=500&sort=favoriteAt,desc"
	if got := fnSignPayload("GET", rawURL, nil); got != "2cd350bd749ef67bb3afe1fc44ba8c2a" {
		t.Fatalf("GET payload hash=%s", got)
	}
	if got := fnSignPayload("POST", rawURL, []byte(`{"trackGUID":"abc"}`)); got != "733b71d3ef0e3905b066179dc024b66e" {
		t.Fatalf("POST payload hash=%s", got)
	}
	if got := fnNormalizeBase("192.168.1.10:5666"); got != "http://192.168.1.10:5666/music" {
		t.Fatalf("normalize=%s", got)
	}
	if got := fnNormalizeBase("https://nas.example/music/"); got != "https://nas.example/music" {
		t.Fatalf("normalize=https %s", got)
	}
	if got := fnCleanCoverID("album_abc123"); got != "album_abc123" {
		t.Fatalf("clean cover=%s", got)
	}
	if got := fnCleanCoverID("deadbeefdeadbeefdeadbeefdeadbeef"); got != "" {
		t.Fatalf("invalid bare guid should be cleaned, got %q", got)
	}
	if got := fnSHA256Hex("secret"); got != "2bb80d537b1da3e38bd30361aa855686bde0eacd7162fef6a25fe97bf527a25b" {
		t.Fatalf("sha256=%s", got)
	}
}

type fakePlaylist struct {
	GUID       string   `json:"guid"`
	Name       string   `json:"name"`
	CoverID    string   `json:"coverId"`
	TrackCount int      `json:"trackCount"`
	CreatedAt  int64    `json:"createdAt"`
	UpdatedAt  int64    `json:"updatedAt"`
	TrackIDs   []string `json:"-"`
}

type fakeFnServer struct {
	mu         sync.Mutex
	server     *httptest.Server
	tracks     []map[string]any
	playlists  []fakePlaylist
	favorites  map[string]bool
	token      string
	loginCount int
	expireAll  bool
	coverHits  int
	nextPL     int
	lastBody   map[string]map[string]any
}

func newFakeTrack(guid, title, artist, album, path, cover, albumCover string) map[string]any {
	return map[string]any{
		"guid":       guid,
		"title":      title,
		"coverId":    cover,
		"duration":   200000,
		"isFavorite": false,
		"album": map[string]any{
			"guid":    "al-" + guid,
			"name":    album,
			"coverId": albumCover,
		},
		"artists": []map[string]any{
			{"guid": "ar-" + guid, "name": artist},
		},
		"audioSpec": map[string]any{
			"path":       path,
			"format":     "flac",
			"codec":      "flac",
			"bitrate":    900000,
			"sampleRate": 48000,
			"bitDepth":   24,
			"duration":   200000,
		},
	}
}

func newFakeFnServer(t *testing.T) *fakeFnServer {
	t.Helper()
	f := &fakeFnServer{
		favorites: map[string]bool{},
		token:     "tok1",
		nextPL:    1,
		lastBody:  map[string]map[string]any{},
	}
	f.tracks = []map[string]any{
		newFakeTrack("g1", "晴天", "周杰伦", "叶惠美", "/vol1/music/a.flac", "album_a", "album_a"),
		newFakeTrack("g2", "七里香", "周杰伦", "七里香", "/vol1/music/b.flac", "album_b", "album_b"),
		newFakeTrack("g3", "海阔天空", "Beyond", "乐与怒", "/vol1/music/sub/c.flac", "track_c", "track_c"),
		// first song without any valid cover, second has album fallback cover
		newFakeTrack("g4", "无封面1", "歌手", "专辑", "/vol1/music/nocover1.flac", "deadbeefdeadbeefdeadbeefdeadbeef", "bareguidableguidableguid"),
		newFakeTrack("g5", "有专辑封面", "歌手", "专辑", "/vol1/music/withcover.flac", "bareguidableguidableguidable", "album_fallback"),
	}
	f.playlists = []fakePlaylist{
		{GUID: "pl1", Name: "测试歌单", CoverID: "bareguidableguidableguidableguid", TrackIDs: []string{"g1", "g2"}},
		{GUID: "pl2", Name: "专辑封面回退", CoverID: "bareguidableguidableguidableguid", TrackIDs: []string{"g4", "g5"}},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeFnServer) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func (f *fakeFnServer) ok(w http.ResponseWriter, data any) {
	f.writeJSON(w, 200, map[string]any{"code": 0, "msg": "", "data": data})
}

// trackWithFavorite must be called with f.mu held.
func (f *fakeFnServer) trackWithFavorite(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	guid, _ := m["guid"].(string)
	out["isFavorite"] = f.favorites[guid]
	return out
}

func (f *fakeFnServer) page(r *http.Request, total int) (int, int, int) {
	page := parseIntSafe(r.URL.Query().Get("page"), 1)
	size := parseIntSafe(r.URL.Query().Get("size"), 500)
	if page < 1 {
		page = 1
	}
	if size <= 0 {
		size = 500
	}
	start := (page - 1) * size
	end := start + size
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}
	return start, end, total
}

func (f *fakeFnServer) listTracks(w http.ResponseWriter, r *http.Request, ids []string) {
	f.mu.Lock()
	var list []map[string]any
	if ids == nil {
		for _, t := range f.tracks {
			list = append(list, f.trackWithFavorite(t))
		}
	} else {
		byID := map[string]map[string]any{}
		for _, t := range f.tracks {
			if g, _ := t["guid"].(string); g != "" {
				byID[g] = t
			}
		}
		for _, id := range ids {
			if t, ok := byID[id]; ok {
				list = append(list, f.trackWithFavorite(t))
			}
		}
	}
	f.mu.Unlock()
	start, end, total := f.page(r, len(list))
	if list == nil {
		list = []map[string]any{}
	}
	if start > len(list) {
		start = len(list)
	}
	if end > len(list) {
		end = len(list)
	}
	f.ok(w, map[string]any{"list": list[start:end], "total": total})
}

func (f *fakeFnServer) verifyAuthx(r *http.Request, body []byte) bool {
	h := r.Header.Get("authx")
	vals, err := urlParseQuery(h)
	if err != nil {
		return false
	}
	nonce := vals.Get("nonce")
	ts := vals.Get("timestamp")
	sign := vals.Get("sign")
	if nonce == "" || ts == "" || sign == "" {
		return false
	}
	payload := fnSignPayload(r.Method, "http://fake.local"+r.URL.RequestURI(), body)
	expect := fnMD5Hex(strings.Join([]string{fnSignPrefix, r.URL.Path, nonce, ts, payload, fnSignKey}, "_"))
	return expect == sign
}

func urlParseQuery(q string) (urlValues, error) {
	out := urlValues{}
	for _, part := range strings.Split(q, "&") {
		if part == "" {
			continue
		}
		kv := strings.SplitN(part, "=", 2)
		v := ""
		if len(kv) == 2 {
			v = kv[1]
		}
		out[kv[0]] = append(out[kv[0]], v)
	}
	return out, nil
}

type urlValues map[string][]string

func (u urlValues) Get(k string) string {
	if len(u[k]) == 0 {
		return ""
	}
	return u[k][0]
}

func (f *fakeFnServer) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/music/api/v1/sys/config" {
		f.ok(w, map[string]any{"serverName": "FAKE-NAS", "serverVersion": "1.1.19"})
		return
	}
	if r.URL.Path == "/music/api/v1/user/password-login" && r.Method == http.MethodPost {
		var b map[string]any
		_ = json.Unmarshal(body, &b)
		user, _ := b["username"].(string)
		pass, _ := b["password"].(string)
		dev, _ := b["deviceId"].(string)
		if user != "demo" || pass != fnSHA256Hex("secret") || len(dev) != 32 {
			f.writeJSON(w, 200, map[string]any{"code": 10001, "msg": "用户名或密码错误", "data": nil})
			return
		}
		f.mu.Lock()
		f.loginCount++
		tok := f.token
		f.mu.Unlock()
		f.ok(w, map[string]any{"userToken": tok, "deviceId": dev})
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/music/api/v1/") {
		http.NotFound(w, r)
		return
	}
	if !f.verifyAuthx(r, body) {
		f.writeJSON(w, 400, map[string]any{"code": 100002, "msg": "invalid authx", "data": nil})
		return
	}
	if strings.TrimSpace(r.URL.Query().Get("x")) != "" {
		// unreachable helper no-op; keep compiler from optimizing imports oddly
	}
	f.mu.Lock()
	validCookie := strings.Contains(r.Header.Get("Cookie"), "music-token="+f.token)
	expire := f.expireAll || !validCookie
	f.mu.Unlock()
	if r.URL.Path != "/music/api/v1/sys/config" && expire {
		f.writeJSON(w, 401, map[string]any{"code": 99999, "msg": "INVALID TOKEN", "data": nil})
		return
	}
	var parsed map[string]any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &parsed)
	}
	f.mu.Lock()
	f.lastBody[r.URL.Path] = parsed
	f.mu.Unlock()

	switch r.URL.Path {
	case "/music/api/v1/favorite-track/list":
		f.mu.Lock()
		ids := []string{}
		for _, t := range f.tracks {
			g, _ := t["guid"].(string)
			if f.favorites[g] {
				ids = append(ids, g)
			}
		}
		f.mu.Unlock()
		f.listTracks(w, r, ids)
	case "/music/api/v1/favorite-track/create", "/music/api/v1/favorite-track/delete":
		guid, _ := parsed["trackGUID"].(string)
		f.mu.Lock()
		if r.URL.Path == "/music/api/v1/favorite-track/create" {
			f.favorites[guid] = true
		} else {
			delete(f.favorites, guid)
		}
		f.mu.Unlock()
		f.ok(w, map[string]any{})
	case "/music/api/v1/track/list":
		f.listTracks(w, r, nil)
	case "/music/api/v1/search/track":
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		tokens := strings.Fields(q)
		f.mu.Lock()
		var list []map[string]any
		for _, t := range f.tracks {
			hay := strings.ToLower(fmt.Sprintf("%v %v %v", t["title"], t["album"], t["artists"]))
			match := true
			for _, tok := range tokens {
				if !strings.Contains(hay, tok) {
					match = false
					break
				}
			}
			if q == "" || match {
				list = append(list, f.trackWithFavorite(t))
			}
		}
		f.mu.Unlock()
		start, end, total := f.page(r, len(list))
		if start > len(list) {
			start = len(list)
		}
		if end > len(list) {
			end = len(list)
		}
		f.ok(w, map[string]any{"list": list[start:end], "total": total})
	case "/music/api/v1/playlist/list":
		f.mu.Lock()
		list := make([]fakePlaylist, 0, len(f.playlists))
		for _, p := range f.playlists {
			p.TrackCount = len(p.TrackIDs)
			list = append(list, p)
		}
		f.mu.Unlock()
		start, end, total := f.page(r, len(list))
		if start > len(list) {
			start = len(list)
		}
		if end > len(list) {
			end = len(list)
		}
		f.ok(w, map[string]any{"list": list[start:end], "total": total})
	case "/music/api/v1/playlist/batch-detail":
		guids := strings.Split(r.URL.Query().Get("guids"), ",")
		f.mu.Lock()
		list := []fakePlaylist{}
		for _, p := range f.playlists {
			for _, g := range guids {
				if g == p.GUID {
					p.TrackCount = len(p.TrackIDs)
					list = append(list, p)
				}
			}
		}
		f.mu.Unlock()
		f.ok(w, map[string]any{"list": list})
	case "/music/api/v1/playlist/detail":
		guid := r.URL.Query().Get("guid")
		f.mu.Lock()
		var found *fakePlaylist
		for i := range f.playlists {
			if f.playlists[i].GUID == guid {
				p := f.playlists[i]
				p.TrackCount = len(p.TrackIDs)
				found = &p
				break
			}
		}
		f.mu.Unlock()
		if found == nil {
			f.writeJSON(w, 200, map[string]any{"code": 100005, "msg": "not found", "data": nil})
			return
		}
		f.ok(w, found)
	case "/music/api/v1/playlist/create":
		name, _ := parsed["name"].(string)
		f.mu.Lock()
		pl := fakePlaylist{GUID: fmt.Sprintf("pl-new-%d", f.nextPL), Name: name, CoverID: "", TrackIDs: []string{}}
		f.nextPL++
		f.playlists = append(f.playlists, pl)
		f.mu.Unlock()
		f.ok(w, map[string]any{})
	case "/music/api/v1/playlist/delete":
		guid, _ := parsed["guid"].(string)
		f.mu.Lock()
		out := f.playlists[:0]
		for _, p := range f.playlists {
			if p.GUID != guid {
				out = append(out, p)
			}
		}
		f.playlists = out
		f.mu.Unlock()
		f.ok(w, map[string]any{})
	case "/music/api/v1/playlist/add-track":
		guid, _ := parsed["guid"].(string)
		f.mu.Lock()
		for i := range f.playlists {
			if f.playlists[i].GUID == guid {
				raw, _ := parsed["trackGUIDs"].([]any)
				for _, x := range raw {
					id, _ := x.(string)
					exists := false
					for _, e := range f.playlists[i].TrackIDs {
						if e == id {
							exists = true
						}
					}
					if !exists && id != "" {
						f.playlists[i].TrackIDs = append(f.playlists[i].TrackIDs, id)
					}
				}
			}
		}
		f.mu.Unlock()
		f.ok(w, map[string]any{})
	case "/music/api/v1/playlist/remove-track":
		guid, _ := parsed["guid"].(string)
		remove := map[string]bool{}
		if raw, ok := parsed["trackGUIDs"].([]any); ok {
			for _, x := range raw {
				if id, ok := x.(string); ok {
					remove[id] = true
				}
			}
		}
		f.mu.Lock()
		for i := range f.playlists {
			if f.playlists[i].GUID == guid {
				out := []string{}
				for _, id := range f.playlists[i].TrackIDs {
					if !remove[id] {
						out = append(out, id)
					}
				}
				f.playlists[i].TrackIDs = out
			}
		}
		f.mu.Unlock()
		f.ok(w, map[string]any{})
	case "/music/api/v1/track/playlist-detail/list":
		guid := r.URL.Query().Get("playlistGUID")
		f.mu.Lock()
		var ids []string
		for _, p := range f.playlists {
			if p.GUID == guid {
				ids = append([]string(nil), p.TrackIDs...)
				break
			}
		}
		f.mu.Unlock()
		if ids == nil {
			ids = []string{}
		}
		f.listTracks(w, r, ids)
	case "/music/api/v1/static/cover":
		f.mu.Lock()
		f.coverHits++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfakedata"))
	default:
		http.NotFound(w, r)
	}
}

func newTestFnService(t *testing.T, f *fakeFnServer, pathMap map[string]string) *FnMusicService {
	t.Helper()
	dir := t.TempDir()
	svc := newFnMusicService(dir)
	if err := svc.UpdateConfig(f.server.URL, "demo", "secret"); err != nil {
		t.Fatal(err)
	}
	if pathMap != nil {
		svc.mu.Lock()
		svc.cfg.PathMap = pathMap
		_ = svc.saveConfigLocked()
		svc.mu.Unlock()
	}
	if err := svc.Login(); err != nil {
		t.Fatalf("login: %v", err)
	}
	return svc
}

func TestFnMusicLoginAndFavorites(t *testing.T) {
	f := newFakeFnServer(t)
	svc := newTestFnService(t, f, map[string]string{"/data/music": "/vol1/music"})
	st := svc.Status()
	if !st.Configured || !st.LoggedIn || st.Username != "demo" || st.ServerName != "FAKE-NAS" {
		t.Fatalf("status=%+v", st)
	}
	// config file should contain token but not be world readable
	fi, err := os.Stat(filepath.Join(filepath.Dir(svc.configPath), "fnmusic.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf("config perm=%o", fi.Mode().Perm())
	}
	f.favorites["g1"] = true
	f.favorites["g3"] = true
	items, err := svc.Favorites(true)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("favorites len=%d items=%+v", len(items), items)
	}
	byLocal := map[string]string{}
	for _, it := range items {
		byLocal[it.LocalPath] = it.GUID
	}
	if byLocal["/data/music/a.flac"] != "g1" {
		t.Errorf("path map prefix failed: %+v", byLocal)
	}
	if byLocal["/data/music/sub/c.flac"] != "g3" {
		t.Errorf("path map prefix failed: %+v", byLocal)
	}
	if err := svc.SetFavorite("g1", false); err != nil {
		t.Fatal(err)
	}
	if f.favorites["g1"] {
		t.Error("favorite delete did not reach fake server")
	}
	if _, err := svc.ResolveTrackPath("/data/music/a.flac", "晴天", "周杰伦", "叶惠美", 200); err != nil {
		t.Fatalf("resolve by path: %v", err)
	}
	// fallback metadata search for a path not present in library cache
	info, err := svc.ResolveTrackPath("/other/unknown.flac", "七里香", "周杰伦", "七里香", 200)
	if err != nil || info.GUID != "g2" {
		t.Fatalf("resolve fallback info=%+v err=%v", info, err)
	}
}

func TestFnMusicPlaylistsAndCover(t *testing.T) {
	f := newFakeFnServer(t)
	svc := newTestFnService(t, f, nil)
	pls, err := svc.Playlists(true)
	if err != nil {
		t.Fatal(err)
	}
	if len(pls) != 2 {
		t.Fatalf("playlists=%+v", pls)
	}
	byGUID := map[string]FnPlaylistInfo{}
	for _, p := range pls {
		byGUID[p.GUID] = p
	}
	if byGUID["pl1"].CoverID != "album_a" {
		t.Errorf("pl1 cover=%q want album_a", byGUID["pl1"].CoverID)
	}
	if byGUID["pl1"].TrackCount != 2 {
		t.Errorf("pl1 trackCount=%d", byGUID["pl1"].TrackCount)
	}
	if byGUID["pl2"].CoverID != "album_fallback" {
		t.Errorf("pl2 cover=%q want album_fallback", byGUID["pl2"].CoverID)
	}
	if err := svc.CreatePlaylist("新歌单"); err != nil {
		t.Fatal(err)
	}
	if f.lastBody["/music/api/v1/playlist/create"]["name"] != "新歌单" {
		t.Errorf("create body=%v", f.lastBody["/music/api/v1/playlist/create"])
	}
	pls, err = svc.Playlists(true)
	if err != nil || len(pls) != 3 {
		t.Fatalf("after create pls=%+v err=%v", pls, err)
	}
	newGUID := "pl-new-1"
	if err := svc.AddPlaylistTracks(newGUID, []string{"g1", "g2"}); err != nil {
		t.Fatal(err)
	}
	info, tracks, err := svc.PlaylistDetail(newGUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 2 || info.CoverID != "album_a" {
		t.Fatalf("detail info=%+v tracks=%d", info, len(tracks))
	}
	if err := svc.RemovePlaylistTracks(newGUID, []string{"g1"}); err != nil {
		t.Fatal(err)
	}
	info, tracks, err = svc.PlaylistDetail(newGUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 1 || tracks[0].GUID != "g2" || info.CoverID != "album_b" {
		t.Fatalf("after remove info=%+v tracks=%+v", info, tracks)
	}
	if err := svc.DeletePlaylist(newGUID); err != nil {
		t.Fatal(err)
	}
	pls, err = svc.Playlists(true)
	if err != nil || len(pls) != 2 {
		t.Fatalf("after delete pls=%+v err=%v", pls, err)
	}
}

func TestFnMusicCoverProxyCache(t *testing.T) {
	f := newFakeFnServer(t)
	svc := newTestFnService(t, f, nil)
	b, mime, err := svc.Cover("album_a", 160)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "\x89PNG") || mime != "image/png" {
		t.Fatalf("cover b=%q mime=%s", b, mime)
	}
	if _, _, err := svc.Cover("album_a", 160); err != nil {
		t.Fatal(err)
	}
	if f.coverHits != 1 {
		t.Errorf("cover should be cached, hits=%d", f.coverHits)
	}
	if _, _, err := svc.Cover("deadbeefdeadbeefdeadbeefdeadbeef", 160); err == nil {
		t.Error("expected invalid cover id error")
	}
}

func TestFnMusicReloginSingleflightAndRetry(t *testing.T) {
	f := newFakeFnServer(t)
	svc := newTestFnService(t, f, nil)
	f.favorites["g1"] = true
	// Rotate server token; service still holds old token.
	f.mu.Lock()
	f.token = "tok2"
	f.loginCount = 0
	f.mu.Unlock()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				_, err := svc.Favorites(true)
				errs <- err
			} else {
				_, err := svc.Playlists(true)
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent request err=%v", err)
		}
	}
	f.mu.Lock()
	logins := f.loginCount
	f.mu.Unlock()
	if logins != 1 {
		t.Fatalf("expected singleflight login once, got %d", logins)
	}
	if svc.GetConfig().Token != "tok2" {
		t.Fatalf("token not updated: %q", svc.GetConfig().Token)
	}

	// Always-expired API: should attempt relogin, retry once, then return auth expired.
	f.mu.Lock()
	f.expireAll = true
	f.loginCount = 0
	f.mu.Unlock()
	_, err := svc.Favorites(true)
	if err == nil || !strings.Contains(err.Error(), "登录已过期") {
		t.Fatalf("expected auth expired error, got %v", err)
	}
	f.mu.Lock()
	logins = f.loginCount
	f.mu.Unlock()
	if logins != 1 {
		t.Fatalf("expected one relogin attempt for expired request, got %d", logins)
	}
}

func TestFnMusicHandlersSmoke(t *testing.T) {
	fake := newFakeFnServer(t)
	a, root := setupTestApp(t, map[string][]byte{
		"a.flac": testFLAC("晴天", "周杰伦", "叶惠美", "1"),
	})
	fake.favorites["g1"] = true
	a.FnMusic = newTestFnService(t, fake, map[string]string{root: "/vol1/music"})
	// Map fake g1 path to local root/a.flac via path map
	a.FnMusic.mu.Lock()
	a.FnMusic.cfg.PathMap = map[string]string{root: "/vol1/music"}
	a.FnMusic.mu.Unlock()
	// Re-fetch favorites under the new mapping.
	fake.mu.Lock()
	fake.token = a.FnMusic.GetConfig().Token
	fake.mu.Unlock()

	req := httptest.NewRequest("GET", "/api/fnmusic/favorites?refresh=1", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "g1") || !strings.Contains(w.Body.String(), filepath.Join(root, "a.flac")) {
		t.Fatalf("favorites status=%d body=%s", w.Code, w.Body.String())
	}
	// Remove then add favorite by local path.
	body := `{"path":` + mustJSON(t, filepath.Join(root, "a.flac")) + `}`
	req = httptest.NewRequest("POST", "/api/fnmusic/favorites/remove", strings.NewReader(body))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("favorite remove status=%d body=%s", w.Code, w.Body.String())
	}
	fake.mu.Lock()
	removed := !fake.favorites["g1"]
	fake.mu.Unlock()
	if !removed {
		t.Fatal("favorite remove did not update fake server")
	}
	req = httptest.NewRequest("POST", "/api/fnmusic/favorites/add", strings.NewReader(body))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("favorite add status=%d body=%s", w.Code, w.Body.String())
	}
	fake.mu.Lock()
	added := fake.favorites["g1"]
	fake.mu.Unlock()
	if !added {
		t.Fatal("favorite add did not update fake server")
	}
	// Playlist create -> add local path -> detail/cover -> remove -> delete.
	req = httptest.NewRequest("POST", "/api/fnmusic/playlists/create", strings.NewReader(`{"name":"本地歌单"}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("playlist create status=%d body=%s", w.Code, w.Body.String())
	}
	addBody := `{"guid":"pl-new-1","paths":[` + mustJSON(t, filepath.Join(root, "a.flac")) + `]}`
	req = httptest.NewRequest("POST", "/api/fnmusic/playlists/tracks/add", strings.NewReader(addBody))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("playlist add status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/fnmusic/playlists/tracks?guid=pl-new-1", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "g1") || !strings.Contains(w.Body.String(), "album_a") {
		t.Fatalf("playlist tracks status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("POST", "/api/fnmusic/playlists/tracks/remove", strings.NewReader(`{"guid":"pl-new-1","trackGUIDs":["g1"]}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("playlist remove status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("POST", "/api/fnmusic/playlists/delete", strings.NewReader(`{"guid":"pl-new-1"}`))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 {
		t.Fatalf("playlist delete status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/fnmusic/playlists?refresh=1", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "album_a") || strings.Contains(w.Body.String(), "本地歌单") {
		t.Fatalf("playlists status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/fnmusic/cover?coverId=album_a&size=160", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("cover status=%d type=%s", w.Code, w.Header().Get("Content-Type"))
	}
	req = httptest.NewRequest("POST", "/api/fnmusic/favorites/clear", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"cleared":1`) {
		t.Fatalf("favorites clear status=%d body=%s", w.Code, w.Body.String())
	}
	fake.mu.Lock()
	stillFav := fake.favorites["g1"]
	fake.mu.Unlock()
	if stillFav {
		t.Fatal("favorites clear did not remove favorite on fake server")
	}
}

func TestFnMusicCurrentServerConfig(t *testing.T) {
	req := httptest.NewRequest("GET", "http://internal/app/musicassistant/api/fnmusic/config", nil)
	req.Header.Set("Referer", "https://www.panll.top:7226/app/musicassistant/")
	if got := fnMusicBaseFromRequest(req); got != "https://www.panll.top:7226/music" {
		t.Fatalf("referer base=%q", got)
	}
	req2 := httptest.NewRequest("GET", "http://internal/app/musicassistant/api/fnmusic/config", nil)
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.Header.Set("X-Forwarded-Host", "www.panll.top:7226")
	if got := fnMusicBaseFromRequest(req2); got != "https://www.panll.top:7226/music" {
		t.Fatalf("forwarded base=%q", got)
	}

	fake := newFakeFnServer(t)
	a, _ := setupTestApp(t, map[string][]byte{"a.mp3": testMP3("A", "B", "C")})
	a.FnMusic = newFnMusicService(t.TempDir())
	fakeHost := strings.TrimPrefix(fake.server.URL, "http://")
	body := `{"username":"demo","password":"secret"}`
	postReq := httptest.NewRequest("POST", "http://"+fakeHost+"/api/fnmusic/config", strings.NewReader(body))
	w := httptest.NewRecorder()
	serveApp(a, w, postReq)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("config post status=%d body=%s", w.Code, w.Body.String())
	}
	if got := a.FnMusic.GetConfig().URL; got != fake.server.URL+"/music" {
		t.Fatalf("saved url=%q want %q", got, fake.server.URL+"/music")
	}
	getReq := httptest.NewRequest("GET", "http://"+fakeHost+"/api/fnmusic/config", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, getReq)
	if w.Code != 200 || !strings.Contains(w.Body.String(), fake.server.URL+"/music") {
		t.Fatalf("config get status=%d body=%s", w.Code, w.Body.String())
	}
}

func mustJSON(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
