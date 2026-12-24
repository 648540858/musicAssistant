package main

import (
	"sort"
	"strings"

	"net/http"
)

func statsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	var total, withCover, missingCover, withLyrics, missingLyrics int
	var missingArtist, missingAlbum, missingYear, missingTrack, missingDisc, missingTitle int
	var totalSize int64
	var largeFiles int64
	var shortDuration int
	const largeFileThreshold int64 = 50 * 1024 * 1024
	const shortDurationThreshold = 60.0
	formats := map[string]int{}
	a.idxMu.RLock()
	for _, s := range a.Index.Songs {
		total++
		totalSize += s.Size
		if s.Size > largeFileThreshold {
			largeFiles++
		}
		if s.Duration > 0 && s.Duration < shortDurationThreshold {
			shortDuration++
		}
		if s.HasCover {
			withCover++
		} else {
			missingCover++
		}
		if s.HasLyrics {
			withLyrics++
		} else {
			missingLyrics++
		}
		if strings.TrimSpace(s.Title) == "" {
			missingTitle++
		}
		if isUnknown(s.Artist) {
			missingArtist++
		}
		if strings.TrimSpace(s.Album) == "" {
			missingAlbum++
		}
		if strings.TrimSpace(s.Year) == "" {
			missingYear++
		}
		if strings.TrimSpace(s.Track) == "" {
			missingTrack++
		}
		if strings.TrimSpace(s.Disc) == "" {
			missingDisc++
		}
		f := s.Format
		if f == "" {
			f = "unknown"
		}
		formats[f]++
	}
	a.idxMu.RUnlock()
	type fmtItem struct {
		Format string `json:"format"`
		Count  int    `json:"count"`
	}
	fmtList := make([]fmtItem, 0, len(formats))
	for f, c := range formats {
		fmtList = append(fmtList, fmtItem{Format: f, Count: c})
	}
	sort.Slice(fmtList, func(i, j int) bool {
		if fmtList[i].Count == fmtList[j].Count {
			return fmtList[i].Format < fmtList[j].Format
		}
		return fmtList[i].Count > fmtList[j].Count
	})
	sendJson(w, 200, map[string]any{
		"total":                  total,
		"totalSize":              totalSize,
		"largeFiles":             largeFiles,
		"largeThreshold":         largeFileThreshold,
		"shortDuration":          shortDuration,
		"shortDurationThreshold": shortDurationThreshold,
		"withCover":              withCover,
		"missingTitle":           missingTitle,
		"missingCover":           missingCover,
		"withLyrics":             withLyrics,
		"missingLyrics":          missingLyrics,
		"missingArtist":          missingArtist,
		"missingAlbum":           missingAlbum,
		"missingYear":            missingYear,
		"missingTrack":           missingTrack,
		"missingDisc":            missingDisc,
		"formats":                fmtList,
	})
}

func statFieldMissing(s Song, field string) bool {
	switch field {
	case "title":
		return strings.TrimSpace(s.Title) == ""
	case "lyrics":
		return !s.HasLyrics
	case "cover":
		return !s.HasCover
	case "artist":
		return isUnknown(s.Artist)
	case "album":
		return strings.TrimSpace(s.Album) == ""
	case "year":
		return strings.TrimSpace(s.Year) == ""
	case "track":
		return strings.TrimSpace(s.Track) == ""
	case "disc":
		return strings.TrimSpace(s.Disc) == ""
	}
	return false
}

func statsSongsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	missing := strings.ToLower(strings.TrimSpace(queryValue(req, "missing")))
	large := queryValue(req, "large") == "1" || missing == "large"
	short := queryValue(req, "short") == "1" || missing == "short"
	have := strings.ToLower(strings.TrimSpace(queryValue(req, "have")))
	field := strings.ToLower(strings.TrimSpace(queryValue(req, "field")))
	value := strings.TrimSpace(queryValue(req, "value"))
	limit := parseIntSafe(queryValue(req, "limit"), 300)
	offset := parseIntSafe(queryValue(req, "offset"), 0)
	if limit < 1 {
		limit = 1
	}
	if limit > 1000 {
		limit = 1000
	}
	if offset < 0 {
		offset = 0
	}
	songs := a.snapshotSongs()
	type statSong struct {
		Path          string  `json:"path"`
		Title         string  `json:"title"`
		Artist        string  `json:"artist"`
		Album         string  `json:"album"`
		Year          string  `json:"year"`
		Track         string  `json:"track"`
		Disc          string  `json:"disc"`
		Format        string  `json:"format"`
		Duration      float64 `json:"duration"`
		Size          int64   `json:"size"`
		HasCover      bool    `json:"hasCover"`
		HasLyrics     bool    `json:"hasLyrics"`
		UnknownArtist bool    `json:"unknownArtist"`
		Updated       int64   `json:"updated"`
	}
	matched := []Song{}
	for _, s := range songs {
		ok := false
		switch {
		case short:
			ok = s.Duration > 0 && s.Duration < 60
		case large:
			ok = s.Size > 50*1024*1024
		case missing == "all":
			ok = true
		case missing == "any":
			for _, f := range []string{"title", "artist", "album", "year", "track", "disc", "lyrics", "cover"} {
				if statFieldMissing(s, f) {
					ok = true
					break
				}
			}
		case have != "":
			ok = !statFieldMissing(s, have)
		case missing == "format" || field == "format":
			ok = strings.EqualFold(strings.TrimSpace(s.Format), value)
		case missing != "":
			ok = statFieldMissing(s, missing)
		case field != "":
			ok = statFieldMissing(s, field)
		default:
			ok = true
		}
		if ok {
			matched = append(matched, s)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		ai, aj := normKey(matched[i].Artist), normKey(matched[j].Artist)
		if ai != aj {
			return ai < aj
		}
		ti, tj := normKey(matched[i].Title), normKey(matched[j].Title)
		if ti != tj {
			return ti < tj
		}
		return matched[i].Path < matched[j].Path
	})
	total := len(matched)
	out := []statSong{}
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		for _, s := range matched[offset:end] {
			out = append(out, statSong{
				Path: s.Path, Title: s.Title, Artist: s.Artist, Album: s.Album,
				Year: s.Year, Track: s.Track, Disc: s.Disc, Format: s.Format,
				Duration: s.Duration, Size: s.Size, HasCover: s.HasCover,
				HasLyrics: s.HasLyrics, UnknownArtist: isUnknown(s.Artist), Updated: s.Updated,
			})
		}
	}
	filterName := missing
	if filterName == "" {
		filterName = field
	}
	if filterName == "" && have != "" {
		filterName = "have:" + have
	}
	if large {
		filterName = "large"
	}
	if short {
		filterName = "short"
	}
	sendJson(w, 200, map[string]any{
		"filter":    filterName,
		"value":     value,
		"total":     total,
		"returned":  len(out),
		"offset":    offset,
		"limit":     limit,
		"truncated": offset+len(out) < total,
		"songs":     out,
	})
}
