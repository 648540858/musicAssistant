package main

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestMissingTagsFilteredScope(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"dirA/a.mp3": testMP3("Alpha Song", "Artist A", "Album A"),
		"dirB/b.mp3": testMP3("Beta Song", "Artist B", "Album B"),
	})

	// q filter should restrict the checked range to the matching song.
	req := httptest.NewRequest("GET", "/api/missingTags?fields=lyrics&scope=filtered&q=alpha", nil)
	w := httptest.NewRecorder()
	missingTagsHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("missingTags status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		TotalSongs   int  `json:"total_songs"`
		MissingCount int  `json:"missing_count"`
		ListFiltered bool `json:"list_filtered"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.ListFiltered || resp.TotalSongs != 1 || resp.MissingCount != 1 {
		t.Fatalf("filtered q response=%+v", resp)
	}

	// Folder filter should also restrict the range.
	req = httptest.NewRequest("GET", "/api/missingTags?fields=lyrics&scope=filtered&folder="+filepath.Join(root, "dirB"), nil)
	w = httptest.NewRecorder()
	missingTagsHandler(a, w, req)
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TotalSongs != 1 || resp.MissingCount != 1 {
		t.Fatalf("filtered folder response=%+v", resp)
	}

	// Non-filtered scopes still cover the whole library.
	req = httptest.NewRequest("GET", "/api/missingTags?fields=lyrics&scope=all&q=alpha", nil)
	w = httptest.NewRecorder()
	missingTagsHandler(a, w, req)
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.TotalSongs != 2 || resp.ListFiltered {
		t.Fatalf("scope=all response=%+v", resp)
	}
}

func TestScrapeJobStartFilteredScope(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"dirA/a.mp3": testMP3("Alpha Song", "Artist A", "Album A"),
		"dirB/b.mp3": testMP3("Beta Song", "Artist B", "Album B"),
	})
	// Mark Alpha as already having lyrics so the filtered job has nothing to do
	// and returns immediately without launching scraper workers.
	ap := filepath.Join(root, "dirA/a.mp3")
	s := a.Index.Songs[ap]
	s.HasLyrics = true
	s.Lyrics = "already has lyrics"
	a.Index.Songs[ap] = s

	req := httptest.NewRequest("GET", "/api/scrapeJob/start?fields=lyrics&scope=filtered&q=alpha&skip_complete=1&overwrite=0", nil)
	w := httptest.NewRecorder()
	scrapeJobStartHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("scrapeJob/start status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Started    bool `json:"started"`
		Done       bool `json:"done"`
		TotalSongs int  `json:"total_songs"`
		Target     int  `json:"target"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Started || !resp.Done || resp.Target != 0 {
		t.Fatalf("filtered start response=%+v", resp)
	}
	// Filtered q matched only Alpha; Beta must not be counted in total_songs.
	if resp.TotalSongs != 1 {
		t.Fatalf("total_songs=%d want 1", resp.TotalSongs)
	}
}
