package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rescanFakeTrackPath updates a fake track's audio path, simulating 飞牛音乐
// re-scanning and finding the file at its new location.
func rescanFakeTrackPath(f *fakeFnServer, guid, newPath string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tr := range f.tracks {
		if g, _ := tr["guid"].(string); g == guid {
			if spec, ok := tr["audioSpec"].(map[string]any); ok {
				spec["path"] = newPath
			}
		}
	}
}

func fnPendingPath(svc *FnMusicService) string {
	return filepath.Join(filepath.Dir(svc.configPath), "fnmusic_pending.json")
}

func readPending(t *testing.T, svc *FnMusicService) []fnMovedTrack {
	t.Helper()
	b, err := os.ReadFile(fnPendingPath(svc))
	if err != nil {
		return nil
	}
	var out []fnMovedTrack
	if json.Unmarshal(b, &out) != nil {
		t.Fatalf("pending json invalid: %s", b)
	}
	return out
}

// TestFnMusicOrganizeSyncStableGUID covers the common case: 文件整理 moves a
// track that a 飞牛 playlist references, but 飞牛 has not re-scanned yet, so the
// move is queued as pending. Once 飞牛 catches up (stable GUID, new path),
// viewing the playlist retries and clears the queue with the reference intact.
func TestFnMusicOrganizeSyncStableGUID(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.flac": testFLAC("晴天", "周杰伦", "叶惠美", "1"),
	})
	f := newFakeFnServer(t) // pl1 references g1 (晴天/周杰伦/叶惠美) at /vol1/music/a.flac
	a.FnMusic = newTestFnService(t, f, map[string]string{root: "/vol1/music"})

	newLocal := filepath.Join(root, "周杰伦", "叶惠美", "周杰伦 - 晴天.flac")
	newFn := "/vol1/music/周杰伦/叶惠美/周杰伦 - 晴天.flac"
	moved := []fnMovedTrack{{
		OldLocal: filepath.Join(root, "a.flac"),
		NewLocal: newLocal,
		Title:    "晴天", Artist: "周杰伦", Album: "叶惠美",
	}}

	// 飞牛 hasn't re-scanned: the move cannot be resolved, so it stays pending
	// and the playlist is left untouched.
	a.FnMusic.SyncMovedTracks(moved)
	pending := readPending(t, a.FnMusic)
	if len(pending) != 1 || pending[0].OldLocal != moved[0].OldLocal {
		t.Fatalf("expected 1 pending move, got %+v", pending)
	}
	if _, tracks, err := a.FnMusic.PlaylistDetail("pl1"); err != nil || len(tracks) != 2 {
		t.Fatalf("playlist pl1 should be untouched while unresolved: err=%v len=%d", err, len(tracks))
	}

	// 飞牛 re-scans: the track is now at the new path (GUID unchanged).
	rescanFakeTrackPath(f, "g1", newFn)

	// Viewing playlists retries the queue; stable GUID means nothing to swap and
	// the queue clears.
	if _, err := a.FnMusic.Playlists(true); err != nil {
		t.Fatal(err)
	}
	if left := readPending(t, a.FnMusic); len(left) != 0 {
		t.Fatalf("expected pending cleared after rescan, got %+v", left)
	}
	// The playlist reference is still valid and now resolves to the new location.
	_, tracks, err := a.FnMusic.PlaylistDetail("pl1")
	if err != nil {
		t.Fatal(err)
	}
	var g1Local string
	for _, tr := range tracks {
		if tr.GUID == "g1" {
			g1Local = tr.LocalPath
		}
	}
	if g1Local != newLocal {
		t.Fatalf("playlist g1 should resolve to %q, got %q", newLocal, g1Local)
	}
}

// TestFnMusicOrganizeApplyTriggersSync verifies that running 文件整理 kicks off
// the 飞牛音乐 reconciliation: after apply moves a playlist-referenced track, the
// async sync queues the unresolved move as pending.
func TestFnMusicOrganizeApplyTriggersSync(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.flac": testFLAC("晴天", "周杰伦", "叶惠美", "1"),
	})
	f := newFakeFnServer(t)
	a.FnMusic = newTestFnService(t, f, map[string]string{root: "/vol1/music"})

	req := httptest.NewRequest(http.MethodPost, "/api/organize/apply", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	serveApp(a, w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"moved":1`) {
		t.Fatalf("organize apply: status=%d body=%s", w.Code, w.Body.String())
	}
	want := filepath.Join(root, "周杰伦", "叶惠美", "周杰伦 - 晴天.flac")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("organized file missing: %v", err)
	}

	// The async sync should queue the unresolved move as pending.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if p := readPending(t, a.FnMusic); len(p) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("organize apply did not trigger fn-music sync (no pending move)")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
