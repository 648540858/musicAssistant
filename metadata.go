package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
)

type Candidate struct {
	Provider      string  `json:"provider"`
	ProviderLabel string  `json:"provider_label"`
	ID            string  `json:"id"`
	Title         string  `json:"title"`
	Artist        string  `json:"artist"`
	Album         string  `json:"album"`
	Year          string  `json:"year"`
	Track         string  `json:"track"`
	Disc          string  `json:"disc"`
	Duration      float64 `json:"duration"`
	Score         float64 `json:"score"`
	Confidence    string  `json:"confidence"`
	CoverURL      string  `json:"cover_url"`
	Lyrics        string  `json:"lyrics,omitempty"`
	AlbumID       string  `json:"-"`
}

func confidenceLabel(score float64) string {
	switch {
	case score >= 0.80:
		return "high"
	case score >= 0.60:
		return "medium"
	default:
		return "low"
	}
}

func round3(v float64) float64 {
	return math.Round(v*1000) / 1000
}

func metadataQuery(s Song) string {
	title := strings.TrimSpace(s.Title)
	if title == "" {
		guess := Tag{}
		guessNameFromFile(s.Path, Tag{}, &guess)
		title = guess.Title
	}
	if !isUnknown(s.Artist) {
		return normDisplay(s.Artist) + " " + normDisplay(title)
	}
	if strings.TrimSpace(s.Album) != "" {
		return normDisplay(title) + " " + normDisplay(s.Album)
	}
	return normDisplay(title)
}

func candidateTitleArtistScore(local Song, title, artist string) (float64, float64) {
	tscore := similarity(local.Title, title)
	ascore := 0.0
	if isUnknown(local.Artist) && !isUnknown(artist) {
		ascore = 0.15
	} else {
		ascore = overlapArtist(local.Artist, artist)
	}
	return tscore, ascore
}

func candidateWeightedScore(local Song, c Candidate, w ScoreWeights) float64 {
	tscore, ascore := candidateTitleArtistScore(local, c.Title, c.Artist)
	coverScore := 0.0
	if strings.TrimSpace(c.CoverURL) != "" {
		coverScore = 1
	}
	lyricsScore := 0.0
	if strings.TrimSpace(c.Lyrics) != "" {
		lyricsScore = 1
	}
	if w.total() <= 0 {
		w = defaultScoreWeights()
	}
	total := tscore*w.Title + ascore*w.Artist + coverScore*w.Cover + lyricsScore*w.Lyrics
	return round3(total / w.total())
}

func candidateDisplayConfidence(score float64) string {
	switch {
	case score >= 0.80:
		return "high"
	case score >= 0.55:
		return "medium"
	default:
		return "low"
	}
}

func exactTitleArtistMatch(local Song, r ProviderResult) bool {
	if strings.TrimSpace(local.Title) == "" || strings.TrimSpace(r.Title) == "" {
		return false
	}
	if similarity(local.Title, r.Title) < 0.999 {
		return false
	}
	if isUnknown(local.Artist) || isUnknown(r.Artist) {
		return false
	}
	if overlapArtist(local.Artist, r.Artist) < 0.999 {
		return false
	}
	if local.Duration > 0 && r.Duration > 0 {
		d := local.Duration - r.Duration
		if d < 0 {
			d = -d
		}
		if d > 8 {
			return false
		}
	}
	return true
}

func metadataCandidates(a *App, s Song, limit int, withLyrics bool) []Candidate {
	if limit <= 0 || limit > 15 {
		limit = 6
	}
	query := metadataQuery(s)
	if strings.TrimSpace(query) == "" {
		return []Candidate{}
	}
	queries := []string{query}
	title := strings.TrimSpace(s.Title)
	if title == "" {
		guess := Tag{}
		guessNameFromFile(s.Path, Tag{}, &guess)
		title = strings.TrimSpace(guess.Title)
	}
	if title != "" && normDisplay(title) != normDisplay(query) {
		queries = append(queries, normDisplay(title))
	}
	type searchTask struct {
		provider Provider
		query    string
	}
	tasks := []searchTask{}
	weights := a.currentScoreWeights()
	for _, name := range a.currentProviders() {
		p := providerByName(name)
		if p.Name == "" {
			continue
		}
		for _, q := range queries {
			if strings.TrimSpace(q) != "" {
				tasks = append(tasks, searchTask{provider: p, query: q})
			}
		}
	}
	resCh := make(chan []ProviderResult, len(tasks))
	doneCh := make(chan struct{})
	defer close(doneCh)
	for _, t := range tasks {
		go func(tk searchTask) {
			results, err := providerSearchCached(tk.provider, tk.query, 8, a.Proxy)
			if err != nil || len(results) == 0 {
				select {
				case resCh <- nil:
				case <-doneCh:
				}
				return
			}
			select {
			case resCh <- results:
			case <-doneCh:
			}
		}(t)
	}
	seen := map[string]bool{}
	all := []Candidate{}
	coverPool := []ProviderResult{}
	perfectCh := make(chan Candidate, 8)
	processResult := func(r ProviderResult) {
		if r.Title == "" && r.Artist == "" {
			return
		}
		coverPool = append(coverPool, r)
		score := matchScore(s, r)
		if score < 0.35 {
			return
		}
		key := r.Provider + "|" + r.ID + "|" + normKey(r.Title) + "|" + normKey(r.Artist)
		if seen[key] {
			return
		}
		seen[key] = true
		c := Candidate{
			Provider: r.Provider, ProviderLabel: providerLabel(r.Provider), ID: r.ID,
			Title: r.Title, Artist: normalizeArtist(r.Artist), Album: r.Album, Year: r.Year,
			Track: r.Track, Disc: r.Disc, Duration: r.Duration,
			Score: round3(score), Confidence: confidenceLabel(score), CoverURL: r.CoverURL,
			AlbumID: r.AlbumID,
		}
		all = append(all, c)
		// Early exit: if title/artist match 100%, has a cover URL and we can fetch
		// lyrics, this candidate reaches the maximum weighted score.
		if withLyrics && exactTitleArtistMatch(s, r) && strings.TrimSpace(r.CoverURL) != "" {
			go func(cc Candidate) {
				ly := fetchLyricsWithFallback(cc.Provider, candidateToProviderResult(cc), a.Proxy)
				if strings.TrimSpace(ly) == "" {
					return
				}
				if len([]rune(ly)) > 20000 {
					ly = string([]rune(ly)[:20000])
				}
				cc.Lyrics = ly
				cc.Score = 1.0
				cc.Confidence = "high"
				select {
				case perfectCh <- cc:
				case <-doneCh:
				}
			}(c)
		}
	}
	for i := 0; i < len(tasks); i++ {
		select {
		case perfect := <-perfectCh:
			return []Candidate{perfect}
		case rs := <-resCh:
			for _, r := range rs {
				processResult(r)
			}
		}
	}
	// Fill missing covers for non-Kugou candidates from fallback search results.
	// Kugou covers are resolved from its own detail API below first.
	for i := range all {
		if strings.TrimSpace(all[i].CoverURL) != "" || all[i].Provider == "kugou" {
			continue
		}
		nt := normKey(all[i].Title)
		for _, r := range coverPool {
			if strings.TrimSpace(r.CoverURL) == "" {
				continue
			}
			if nt != "" && normKey(r.Title) == nt && looseArtistMatch(all[i].Artist, r.Artist) {
				all[i].CoverURL = r.CoverURL
				break
			}
		}
	}
	// Pre-sort by title+artist match and keep a bounded pool for expensive enrichment.
	sort.SliceStable(all, func(i, j int) bool {
		ti, ai := candidateTitleArtistScore(s, all[i].Title, all[i].Artist)
		tj, aj := candidateTitleArtistScore(s, all[j].Title, all[j].Artist)
		si, sj := ti*weights.Title+ai*weights.Artist, tj*weights.Title+aj*weights.Artist
		if si == sj {
			return strings.TrimSpace(all[i].CoverURL) != "" && strings.TrimSpace(all[j].CoverURL) == ""
		}
		return si > sj
	})
	poolSize := limit * 2
	if poolSize < 16 {
		poolSize = 16
	}
	if poolSize > 24 {
		poolSize = 24
	}
	if len(all) > poolSize {
		all = all[:poolSize]
	}
	// Resolve Kugou covers and lyrics concurrently before final weighted scoring.
	var enrichWG sync.WaitGroup
	for i := range all {
		if strings.TrimSpace(all[i].CoverURL) == "" && all[i].ID != "" && (all[i].Provider == "kugou" || all[i].Provider == "netease" || all[i].Provider == "kuwo") {
			enrichWG.Add(1)
			go func(idx int) {
				defer enrichWG.Done()
				var u string
				switch all[idx].Provider {
				case "kugou":
					u = kugouDetailCoverURL(all[idx].ID, all[idx].AlbumID, a.Proxy)
				case "netease":
					u = neteaseDetailCoverURL(all[idx].ID, a.Proxy)
				case "kuwo":
					u = kuwoDetailCoverURL(all[idx].ID, a.Proxy)
				}
				if u != "" {
					all[idx].CoverURL = u
				}
			}(i)
		}
		if withLyrics {
			enrichWG.Add(1)
			go func(idx int) {
				defer enrichWG.Done()
				c := all[idx]
				ly := fetchLyricsWithFallback(c.Provider, candidateToProviderResult(c), a.Proxy)
				if strings.TrimSpace(ly) != "" {
					if len([]rune(ly)) > 20000 {
						ly = string([]rune(ly)[:20000])
					}
					all[idx].Lyrics = ly
				}
			}(i)
		}
	}
	enrichWG.Wait()
	// If some covers are still missing after provider-specific resolution, borrow
	// a matching cover from the fallback search result pool.
	for i := range all {
		if strings.TrimSpace(all[i].CoverURL) != "" {
			continue
		}
		nt := normKey(all[i].Title)
		for _, r := range coverPool {
			if strings.TrimSpace(r.CoverURL) == "" {
				continue
			}
			if nt != "" && normKey(r.Title) == nt && looseArtistMatch(all[i].Artist, r.Artist) {
				all[i].CoverURL = r.CoverURL
				break
			}
		}
	}
	// Final fallback: iTunes cover search for candidates still without a cover.
	var itunesWG sync.WaitGroup
	for i := range all {
		if strings.TrimSpace(all[i].CoverURL) == "" && strings.TrimSpace(all[i].Title) != "" {
			itunesWG.Add(1)
			go func(idx int) {
				defer itunesWG.Done()
				u := itunesCoverURL(all[idx].Title, all[idx].Artist, a.Proxy)
				if u != "" {
					all[idx].CoverURL = u
				}
			}(i)
		}
	}
	itunesWG.Wait()
	// Final score uses configured title/artist/cover/lyrics weights.
	for i := range all {
		all[i].Score = candidateWeightedScore(s, all[i], weights)
		all[i].Confidence = candidateDisplayConfidence(all[i].Score)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Score == all[j].Score {
			mi := matchScore(s, candidateToProviderResult(all[i]))
			mj := matchScore(s, candidateToProviderResult(all[j]))
			if mi == mj {
				return strings.TrimSpace(all[i].CoverURL) != "" && strings.TrimSpace(all[j].CoverURL) == ""
			}
			return mi > mj
		}
		return all[i].Score > all[j].Score
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return all
}
func looseArtistMatch(a, b string) bool {
	na, nb := normKey(a), normKey(b)
	if na == "" || nb == "" {
		return true
	}
	return na == nb || strings.Contains(na, nb) || strings.Contains(nb, na)
}

func candidateToProviderResult(c Candidate) ProviderResult {
	return ProviderResult{
		Provider: c.Provider, ID: c.ID, AlbumID: c.AlbumID, Title: c.Title, Artist: c.Artist,
		Album: c.Album, Year: c.Year, Track: c.Track, Disc: c.Disc,
		Duration: c.Duration, CoverURL: c.CoverURL, Score: c.Score, Lyrics: c.Lyrics,
	}
}

func candidateHandler(a *App, w http.ResponseWriter, req *http.Request) {
	p := queryValue(req, "path")
	limit := parseIntSafe(queryValue(req, "limit"), 6)
	s := getSong(a, p)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	withLyrics := queryValue(req, "lyrics") == "1" || queryValue(req, "lyrics") == "true"
	if queryValue(req, "use_form") == "1" {
		// Use the values currently typed in the edit form for search and matching.
		s.Title = queryValue(req, "title")
		s.Artist = normalizeArtist(queryValue(req, "artist"))
		s.Album = queryValue(req, "album")
		s.Year = parseYear(queryValue(req, "year"))
		s.Track = queryValue(req, "track")
		s.Disc = queryValue(req, "disc")
		if strings.TrimSpace(s.Title) == "" {
			guess := Tag{}
			guessNameFromFile(s.Path, Tag{}, &guess)
			s.Title = guess.Title
		}
	}
	oldTag, _, err := readSongFile(s.Path)
	if err != nil {
		sendError(w, 500, fmt.Sprintf("读取标签失败: %v", err))
		return
	}
	cands := metadataCandidates(a, s, limit, withLyrics)
	sendJson(w, 200, map[string]any{
		"path":       s.Path,
		"query":      metadataQuery(s),
		"song":       songToMap(a, s),
		"current":    tagToMap(oldTag),
		"sources":    dbGetFieldSources(a.DB, s.Path),
		"candidates": cands,
	})
}

type metadataApplyRequest struct {
	Path      string   `json:"path"`
	Provider  string   `json:"provider"`
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Artist    string   `json:"artist"`
	Album     string   `json:"album"`
	Year      string   `json:"year"`
	Track     string   `json:"track"`
	Disc      string   `json:"disc"`
	Duration  float64  `json:"duration"`
	CoverURL  string   `json:"cover_url"`
	Fields    []string `json:"fields"`
	Overwrite bool     `json:"overwrite"`
}

func metadataApplyHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	var reqBody metadataApplyRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
	if err := dec.Decode(&reqBody); err != nil {
		sendError(w, 400, "invalid JSON: "+err.Error())
		return
	}
	s := getSong(a, reqBody.Path)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	if len(reqBody.Fields) == 0 {
		sendError(w, 400, "没有选择要写入的字段")
		return
	}
	oldTag, _, err := readSongFile(s.Path)
	if err != nil {
		sendError(w, 500, "读取标签失败: "+err.Error())
		return
	}
	beforeSources := dbGetFieldSources(a.DB, s.Path)
	candidate := ProviderResult{
		Provider: reqBody.Provider, ID: reqBody.ID, Title: reqBody.Title, Artist: normalizeArtist(reqBody.Artist),
		Album: reqBody.Album, Year: parseYear(reqBody.Year), Track: reqBody.Track, Disc: reqBody.Disc,
		Duration: reqBody.Duration, CoverURL: reqBody.CoverURL,
	}
	if reqBody.Provider == "" {
		sendError(w, 400, "缺少数据源")
		return
	}
	newTag := oldTag
	updated := []string{}
	addSource := map[string]string{}
	want := map[string]bool{}
	for _, f := range reqBody.Fields {
		want[strings.ToLower(strings.TrimSpace(f))] = true
	}
	allowOverwrite := reqBody.Overwrite || strings.EqualFold(a.Overwrite, "all") || strings.EqualFold(a.Overwrite, "replace")
	for _, field := range []string{"title", "artist", "album", "year", "track", "disc"} {
		if !want[field] {
			continue
		}
		val := ""
		switch field {
		case "title":
			val = strings.TrimSpace(candidate.Title)
		case "artist":
			val = normalizeArtist(candidate.Artist)
		case "album":
			val = strings.TrimSpace(candidate.Album)
		case "year":
			val = strings.TrimSpace(candidate.Year)
		case "track":
			val = strings.TrimSpace(candidate.Track)
		case "disc":
			val = strings.TrimSpace(candidate.Disc)
		}
		if val == "" {
			continue
		}
		oldVal := tagFieldValue(oldTag, field)
		if field == "artist" && isUnknown(oldVal) {
			oldVal = ""
		}
		if !allowOverwrite && strings.TrimSpace(oldVal) != "" {
			continue
		}
		if strings.TrimSpace(oldVal) == val {
			continue
		}
		setTagField(&newTag, field, val)
		updated = append(updated, field)
		addSource[field] = candidate.Provider
	}
	if want["lyrics"] && (allowOverwrite || strings.TrimSpace(oldTag.Lyrics) == "") {
		ly := fetchLyricsWithFallback(candidate.Provider, candidate, a.Proxy)
		if strings.TrimSpace(ly) != "" && ly != oldTag.Lyrics {
			newTag.Lyrics = ly
			updated = append(updated, "lyrics")
			addSource["lyrics"] = candidate.Provider
		}
	}
	if want["cover"] && (allowOverwrite || len(oldTag.Cover) == 0) {
		img, mime := downloadCoverWithFallback(candidate, a.Proxy)
		if len(img) > 0 {
			newTag.Cover = img
			newTag.CoverMime = mime
			updated = append(updated, "cover")
			addSource["cover"] = candidate.Provider
		}
	}
	if len(updated) == 0 {
		sendError(w, 400, "没有可更新的字段（已存在的字段默认不会覆盖）")
		return
	}
	newTag.Exact = false
	if err := applyTagsFile(s.Path, newTag); err != nil {
		sendError(w, 500, "写入标签失败: "+err.Error())
		return
	}
	opID := recordMetadataOperation(a, "metadata", candidate.Provider, s.Path, oldTag, newTag, updated, beforeSources)
	_ = dbSetFieldSources(a.DB, s.Path, addSource)
	ns := makeSongEntry(s.Path, s)
	ns.ScrapeStatus = "scraped"
	a.persistSong(ns)
	a.refreshCatalog()
	sendJson(w, 200, map[string]any{
		"ok": true, "operation_id": opID, "updated_fields": updated,
		"song": songToMap(a, ns), "sources": dbGetFieldSources(a.DB, s.Path),
	})
}
