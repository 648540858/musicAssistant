package app

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFnMusicBackupAndImport(t *testing.T) {
	f := newFakeFnServer(t)
	svc := newTestFnService(t, f, nil)
	f.favorites["g1"] = true
	f.favorites["g2"] = true

	favBackup, err := svc.ExportFavorites()
	if err != nil {
		t.Fatal(err)
	}
	if favBackup.Format != fnFavoritesBackupFormat || len(favBackup.Favorites) != 2 {
		t.Fatalf("favorites backup=%+v", favBackup)
	}
	// clear remote favorites then import backup
	f.mu.Lock()
	f.favorites = map[string]bool{}
	f.mu.Unlock()
	res, err := svc.ImportFavorites(favBackup)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || res.SkippedAlready != 0 || len(res.Unmatched) != 0 {
		t.Fatalf("favorites import res=%+v", res)
	}
	f.mu.Lock()
	has1, has2 := f.favorites["g1"], f.favorites["g2"]
	f.mu.Unlock()
	if !has1 || !has2 {
		t.Fatalf("favorites not restored: %v", f.favorites)
	}
	res, err = svc.ImportFavorites(favBackup)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 0 || res.SkippedAlready != 2 {
		t.Fatalf("second favorites import res=%+v", res)
	}

	plBackup, err := svc.ExportPlaylists()
	if err != nil {
		t.Fatal(err)
	}
	if plBackup.Format != fnPlaylistBackupFormat || len(plBackup.Playlists) != 2 {
		t.Fatalf("playlists backup=%+v", plBackup)
	}
	if plBackup.Playlists[0].Name != "测试歌单" || len(plBackup.Playlists[0].Tracks) != 2 {
		t.Fatalf("playlist backup item=%+v", plBackup.Playlists[0])
	}
	singleBackup, err := svc.ExportPlaylist("pl1")
	if err != nil {
		t.Fatal(err)
	}
	if len(singleBackup.Playlists) != 1 || singleBackup.Playlists[0].Name != "测试歌单" || len(singleBackup.Playlists[0].Tracks) != 2 {
		t.Fatalf("single playlist backup=%+v", singleBackup)
	}
	importBody := FnPlaylistBackup{
		Format:  fnPlaylistBackupFormat,
		Version: 1,
		Playlists: []FnPlaylistBackupItem{
			{
				Name: "备份歌单",
				Tracks: []FnBackupTrack{
					{GUID: "g1", Title: "晴天"},
					{GUID: "", Title: "海阔天空", Artist: "Beyond", Path: "/vol1/music/sub/c.flac"},
					{GUID: "", Title: "不存在", Artist: "没人"},
				},
			},
		},
	}
	pres, err := svc.ImportPlaylists(importBody)
	if err != nil {
		t.Fatal(err)
	}
	if pres.PlaylistsCreated != 1 || pres.TracksAdded != 2 || len(pres.TracksUnmatched) != 1 {
		t.Fatalf("playlist import res=%+v", pres)
	}
	pls, err := svc.Playlists(true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pls {
		if p.Name == "备份歌单" {
			found = true
			_, tracks, derr := svc.PlaylistDetail(p.GUID)
			if derr != nil {
				t.Fatal(derr)
			}
			ids := []string{}
			for _, tr := range tracks {
				ids = append(ids, tr.GUID)
			}
			if strings.Join(ids, ",") != "g1,g3" {
				t.Errorf("imported tracks=%v want g1,g3", ids)
			}
			if p.CoverID != "album_a" {
				t.Errorf("imported playlist cover=%q want album_a", p.CoverID)
			}
		}
	}
	if !found {
		t.Fatal("imported playlist not found")
	}
}

func TestFnMusicBackupHandlers(t *testing.T) {
	fake := newFakeFnServer(t)
	fake.favorites["g1"] = true
	a, _ := setupTestApp(t, map[string][]byte{"a.mp3": testMP3("A", "B", "C")})
	a.FnMusic = newTestFnService(t, fake, nil)

	req := httptest.NewRequest("GET", "/api/fnmusic/favorites/export", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), fnFavoritesBackupFormat) {
		t.Fatalf("favorites export status=%d body=%s", w.Code, w.Body.String())
	}
	var favExport FnFavoritesBackup
	if err := json.Unmarshal(w.Body.Bytes(), &favExport); err != nil {
		t.Fatal(err)
	}
	// Clear and import through HTTP endpoint.
	fake.mu.Lock()
	fake.favorites = map[string]bool{}
	fake.mu.Unlock()
	b, _ := json.Marshal(favExport)
	req = httptest.NewRequest("POST", "/api/fnmusic/favorites/import", strings.NewReader(string(b)))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"started":true`) {
		t.Fatalf("favorites import status=%d body=%s", w.Code, w.Body.String())
	}
	body := waitFnImportProgressHTTP(t, a, "favorites")
	if !strings.Contains(body, `"done":true`) || !strings.Contains(body, `"added":1`) {
		t.Fatalf("favorites import result body=%s", body)
	}

	req = httptest.NewRequest("GET", "/api/fnmusic/playlists/export", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), fnPlaylistBackupFormat) {
		t.Fatalf("playlists export status=%d body=%s", w.Code, w.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/fnmusic/playlists/export?guid=pl1", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "测试歌单") || strings.Contains(w.Body.String(), "专辑封面回退") {
		t.Fatalf("single playlist export status=%d body=%s", w.Code, w.Body.String())
	}
	var plExport FnPlaylistBackup
	if err := json.Unmarshal(w.Body.Bytes(), &plExport); err != nil {
		t.Fatal(err)
	}
	plExport.Playlists = []FnPlaylistBackupItem{{
		Name:   "HTTP 导入歌单",
		Tracks: []FnBackupTrack{{GUID: "g2", Title: "七里香"}},
	}}
	b, _ = json.Marshal(plExport)
	req = httptest.NewRequest("POST", "/api/fnmusic/playlists/import", strings.NewReader(string(b)))
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"started":true`) {
		t.Fatalf("playlists import status=%d body=%s", w.Code, w.Body.String())
	}
	body = waitFnImportProgressHTTP(t, a, "playlists")
	if !strings.Contains(body, `"done":true`) || !strings.Contains(body, `"tracks_added":1`) {
		t.Fatalf("playlists import result body=%s", body)
	}
}

func waitFnImportProgressHTTP(t *testing.T, a *App, kind string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		req := httptest.NewRequest("GET", "/api/fnmusic/import/progress?kind="+kind, nil)
		w := httptest.NewRecorder()
		serveApp(a, w, req)
		if w.Code == 200 && strings.Contains(w.Body.String(), `"done":true`) {
			return w.Body.String()
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s import did not finish in time", kind)
	return ""
}

func TestFnFavoritesImportFallbackChain(t *testing.T) {
	f := newFakeFnServer(t)
	svc := newTestFnService(t, f, nil)

	// Stale GUIDs as produced by a library re-scan: the GUID no longer
	// resolves, so import must fall back to path, then artist+title matching.
	backup := FnFavoritesBackup{
		Format:  fnFavoritesBackupFormat,
		Version: 1,
		Favorites: []FnBackupTrack{
			{GUID: "stale-1", Title: "晴天", Artist: "周杰伦", Path: "/vol1/music/a.flac"},
			{GUID: "stale-2", Title: "海阔天空", Artist: "Beyond"},
			{GUID: "stale-3", Title: "不存在的歌", Artist: "没人"},
		},
	}
	res, err := svc.ImportFavorites(backup)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || len(res.Unmatched) != 1 || len(res.Errors) != 0 {
		t.Fatalf("favorites import res=%+v", res)
	}
	if res.Unmatched[0] != "不存在的歌" {
		t.Errorf("unmatched=%v want [不存在的歌]", res.Unmatched)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.favorites["g1"] {
		t.Errorf("path fallback did not restore g1 (晴天)")
	}
	if !f.favorites["g3"] {
		t.Errorf("artist+title fallback did not restore g3 (海阔天空)")
	}
	if f.favorites["stale-1"] || f.favorites["stale-2"] || f.favorites["stale-3"] {
		t.Errorf("stale GUIDs must not be favorited: %v", f.favorites)
	}
}

func TestFnImportJobManager(t *testing.T) {
	m := &fnImportJobManager{running: map[string]bool{}, status: map[string]fnImportJobStatus{}}
	if !m.begin("x", 5) {
		t.Fatal("begin should succeed")
	}
	if m.begin("x", 5) {
		t.Fatal("second begin should fail while running")
	}
	m.update("x", func(st *fnImportJobStatus) { st.Processed = 3 })
	m.finish("x")
	st := m.snapshot("x")
	if st.Running || !st.Done || st.Processed != 3 || st.Total != 5 {
		t.Errorf("status after finish=%+v", st)
	}
	if !m.begin("x", 2) {
		t.Fatal("begin should succeed after finish")
	}
	st = m.snapshot("x")
	if st.Total != 2 || st.Processed != 0 || !st.Running {
		t.Errorf("status after re-begin=%+v", st)
	}
}

func TestFnMusicImportProgress(t *testing.T) {
	f := newFakeFnServer(t)
	svc := newTestFnService(t, f, nil)

	backup := FnFavoritesBackup{
		Format:  fnFavoritesBackupFormat,
		Version: 1,
		Favorites: []FnBackupTrack{
			{GUID: "g1", Title: "晴天", Artist: "周杰伦"},
			{GUID: "g2", Title: "七里香", Artist: "周杰伦"},
			{GUID: "stale-x", Title: "不存在的歌", Artist: "没人"},
		},
	}
	res, err := svc.ImportFavorites(backup)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || len(res.Unmatched) != 1 {
		t.Fatalf("import res=%+v", res)
	}
	st := fnImportJobs.snapshot("favorites")
	if st.Running || !st.Done {
		t.Fatalf("favorites job status=%+v", st)
	}
	if st.Total != 3 || st.Processed != 3 {
		t.Errorf("progress=%d/%d want 3/3", st.Processed, st.Total)
	}
	if st.Errors != 1 {
		t.Errorf("unmatched track should count as failure, errors=%d", st.Errors)
	}
	if st.FinishedAt <= 0 || st.StartedAt <= 0 {
		t.Errorf("job timestamps missing: %+v", st)
	}

	// Playlist import progress: one playlist, two tracks, both resolvable.
	plBackup := FnPlaylistBackup{
		Format:  fnPlaylistBackupFormat,
		Version: 1,
		Playlists: []FnPlaylistBackupItem{
			{
				Name: "进度歌单",
				Tracks: []FnBackupTrack{
					{GUID: "g1", Title: "晴天"},
					{GUID: "", Title: "海阔天空", Artist: "Beyond"},
				},
			},
		},
	}
	pres, err := svc.ImportPlaylists(plBackup)
	if err != nil {
		t.Fatal(err)
	}
	if pres.PlaylistsCreated != 1 || pres.TracksAdded != 2 {
		t.Fatalf("playlist import res=%+v", pres)
	}
	pst := fnImportJobs.snapshot("playlists")
	if pst.Running || !pst.Done || pst.Total != 2 || pst.Processed != 2 || pst.Errors != 0 {
		t.Errorf("playlists job status=%+v", pst)
	}
}

func TestFnMusicImportProgressEndpoint(t *testing.T) {
	fake := newFakeFnServer(t)
	a, _ := setupTestApp(t, map[string][]byte{"a.mp3": testMP3("A", "B", "C")})
	a.FnMusic = newTestFnService(t, fake, nil)

	req := httptest.NewRequest("GET", "/api/fnmusic/import/progress?kind=favorites", nil)
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"kind":"favorites"`) {
		t.Fatalf("progress status=%d body=%s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest("GET", "/api/fnmusic/import/progress?kind=unknown", nil)
	w = httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 400 {
		t.Fatalf("unknown kind status=%d body=%s", w.Code, w.Body.String())
	}
}
