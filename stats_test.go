package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestStatsShortDuration(t *testing.T) {
	a, root := setupTestApp(t, map[string][]byte{
		"a.mp3": testMP3("A", "Artist", "Album"),
		"b.mp3": testMP3("B", "Artist", "Album"),
		"c.mp3": testMP3("C", "Artist", "Album"),
		"d.mp3": testMP3("D", "Artist", "Album"),
	})
	setDur := func(name string, d float64) {
		p := root + "/" + name
		s := a.Index.Songs[p]
		s.Duration = d
		a.Index.Songs[p] = s
	}
	setDur("a.mp3", 30)
	setDur("b.mp3", 60)
	setDur("c.mp3", 120)
	setDur("d.mp3", 0)

	req := httptest.NewRequest("GET", "/api/stats", nil)
	w := httptest.NewRecorder()
	statsHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("stats status=%d body=%s", w.Code, w.Body.String())
	}
	var stats struct {
		ShortDuration int `json:"shortDuration"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats.ShortDuration != 1 {
		t.Fatalf("shortDuration=%d want 1", stats.ShortDuration)
	}

	req = httptest.NewRequest("GET", "/api/statsSongs?short=1&limit=100", nil)
	w = httptest.NewRecorder()
	statsSongsHandler(a, w, req)
	if w.Code != 200 {
		t.Fatalf("statsSongs status=%d body=%s", w.Code, w.Body.String())
	}
	var list struct {
		Filter string `json:"filter"`
		Total  int    `json:"total"`
		Songs  []struct {
			Title    string  `json:"title"`
			Duration float64 `json:"duration"`
		} `json:"songs"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Filter != "short" || list.Total != 1 || len(list.Songs) != 1 || list.Songs[0].Title != "A" {
		t.Fatalf("short songs=%+v", list)
	}
}
