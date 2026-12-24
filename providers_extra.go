package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

func providerHeadersNetease() map[string]string {
	return map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36",
		"Referer":    "https://music.163.com/",
		"Accept":     "application/json, text/plain, */*",
		"Cookie":     "appver=2.0.2",
	}
}

func providerHeadersKuwo() map[string]string {
	return map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36",
		"Referer":    "https://www.kuwo.cn/",
		"Accept":     "application/json, text/plain, */*",
	}
}

func neteaseYear(album map[string]any) string {
	v := findAny(album, "publishTime", "publish_time")
	if v == nil {
		return ""
	}
	n := asFloat(v)
	if n > 1e11 {
		return strconv.Itoa(time.Unix(int64(n/1000), 0).Year())
	}
	if n > 1e8 {
		return strconv.Itoa(time.Unix(int64(n), 0).Year())
	}
	return parseYear(firstString(album, "publishTime", "publish_time"))
}

func neteaseArtists(item any) string {
	arr := getList(item, "artists")
	if len(arr) == 0 {
		arr = getList(item, "ar")
	}
	names := []string{}
	for _, a := range arr {
		if m, ok := a.(map[string]any); ok {
			n := firstString(m, "name")
			if n != "" {
				names = append(names, n)
			}
		} else if s := asString(a); s != "" {
			names = append(names, s)
		}
	}
	return strings.Join(names, " / ")
}

func searchNetease(query string, limit int, proxy string) ([]ProviderResult, error) {
	limit = clampInt(limit, 1, 30)
	u := "https://music.163.com/api/search/get/web?s=" + url.QueryEscape(query) + "&type=1&offset=0&total=true&limit=" + strconv.Itoa(limit)
	headers := providerHeadersNetease()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	b, err := httpGetBytes(u, headers)
	if err != nil {
		return []ProviderResult{}, err
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		return []ProviderResult{}, err
	}
	out := []ProviderResult{}
	for _, item := range getList(obj, "result", "songs") {
		m := toMap(item)
		id := firstString(m, "id")
		title := normTitle(firstString(m, "name"))
		if id == "" || (title == "" && neteaseArtists(m) == "") {
			continue
		}
		album := toMap(getPath(m, "album"))
		if len(album) == 0 {
			album = toMap(getPath(m, "al"))
		}
		picURL := firstString(album, "picUrl", "pic_url")
		if picURL != "" {
			picURL = strings.ReplaceAll(strings.ReplaceAll(picURL, "http://", "https://"), "{size}", "500")
		}
		r := ProviderResult{
			Provider: "netease",
			ID:       id,
			Title:    title,
			Artist:   normalizeArtist(neteaseArtists(m)),
			Album:    normDisplay(firstString(album, "name")),
			Duration: normalizeDuration(findAny(m, "duration", "dt")),
			CoverURL: picURL,
			Year:     neteaseYear(album),
			Score:    0.48,
		}
		out = append(out, r)
	}
	return out, nil
}

var (
	neteaseCoverMu    sync.Mutex
	neteaseCoverCache = map[string]string{}
)

func neteaseDetailCoverURL(id, proxy string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	neteaseCoverMu.Lock()
	if u, ok := neteaseCoverCache[id]; ok {
		neteaseCoverMu.Unlock()
		return u
	}
	neteaseCoverMu.Unlock()
	headers := providerHeadersNetease()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	u := "https://music.163.com/api/song/detail/?id=" + url.QueryEscape(id) + "&ids=[" + url.QueryEscape(id) + "]"
	cover := ""
	if b, err := httpGetBytes(u, headers); err == nil {
		var obj map[string]any
		if json.Unmarshal(b, &obj) == nil {
			for _, item := range getList(obj, "songs") {
				m := toMap(item)
				al := toMap(getPath(m, "album"))
				if len(al) == 0 {
					al = toMap(getPath(m, "al"))
				}
				if v := firstString(al, "picUrl", "pic_url"); v != "" {
					cover = strings.ReplaceAll(v, "http://", "https://")
					break
				}
			}
		}
	}
	if cover != "" {
		neteaseCoverMu.Lock()
		if len(neteaseCoverCache) > 500 {
			neteaseCoverCache = map[string]string{}
		}
		neteaseCoverCache[id] = cover
		neteaseCoverMu.Unlock()
	}
	return cover
}

func lyricNetease(r ProviderResult, proxy string) (string, error) {
	if strings.TrimSpace(r.ID) == "" {
		return "", nil
	}
	headers := providerHeadersNetease()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	u := "https://music.163.com/api/song/lyric?id=" + url.QueryEscape(r.ID) + "&lv=1&kv=1&tv=-1"
	b, err := httpGetBytes(u, headers)
	if err != nil {
		return "", err
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		return "", err
	}
	return firstString(obj, "lrc", "lyric"), nil
}

func coverNetease(r ProviderResult, proxy string) ([]byte, string, error) {
	if strings.TrimSpace(r.CoverURL) == "" {
		r.CoverURL = neteaseDetailCoverURL(r.ID, proxy)
	}
	if strings.TrimSpace(r.CoverURL) == "" {
		return nil, "", nil
	}
	headers := map[string]string{"User-Agent": "Mozilla/5.0", "Referer": "https://music.163.com/"}
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	b, err := httpGetBytes(r.CoverURL, headers)
	if err != nil {
		return nil, "", err
	}
	mime := guessImageMime(b)
	if mime == "" {
		mime = "image/jpeg"
	}
	return b, mime, nil
}

// jsLiteralToJSON converts simple single-quoted JS object literals (as returned by
// some Kuwo endpoints) into JSON.
func jsLiteralToJSON(in []byte) []byte {
	out := make([]byte, 0, len(in)+8)
	inStr := false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inStr {
			if c == '\\' && i+1 < len(in) {
				n := in[i+1]
				if n == '\'' {
					out = append(out, '\'')
				} else if n == '"' {
					out = append(out, '\\', '"')
				} else {
					out = append(out, c, n)
				}
				i++
				continue
			}
			if c == '\'' {
				out = append(out, '"')
				inStr = false
				continue
			}
			if c == '"' {
				out = append(out, '\\', '"')
				continue
			}
			out = append(out, c)
			continue
		}
		if c == '\'' {
			out = append(out, '"')
			inStr = true
			continue
		}
		out = append(out, c)
	}
	return out
}

func parseKuwoDuration(v any) float64 {
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if strings.Contains(s, ":") {
			parts := strings.Split(s, ":")
			total := 0.0
			for _, p := range parts {
				total = total*60 + asFloat(p)
			}
			return total
		}
	}
	return normalizeDuration(v)
}

func kuwoCoverFromSearch(item map[string]any) string {
	pic := firstString(item, "web_albumpic_short", "web_albumPic_short", "albumpic_short", "albumpic")
	if pic == "" {
		return ""
	}
	pic = strings.TrimSpace(pic)
	if strings.HasPrefix(pic, "http://") {
		return strings.Replace(pic, "http://", "https://", 1)
	}
	if strings.HasPrefix(pic, "https://") {
		return pic
	}
	pic = strings.TrimPrefix(pic, "/")
	return "https://img2.kuwo.cn/star/albumcover/" + pic
}

func searchKuwo(query string, limit int, proxy string) ([]ProviderResult, error) {
	limit = clampInt(limit, 1, 30)
	u := "https://search.kuwo.cn/r.s?all=" + url.QueryEscape(query) + "&ft=music&itemset=web_2013&client=kt&pn=0&rn=" + strconv.Itoa(limit) + "&rformat=json&encoding=utf8"
	headers := providerHeadersKuwo()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	b, err := httpGetBytes(u, headers)
	if err != nil {
		return []ProviderResult{}, err
	}
	raw := strings.TrimSpace(string(b))
	if i := strings.Index(raw, "{"); i >= 0 {
		raw = raw[i:]
	}
	if j := strings.LastIndex(raw, "}"); j >= 0 {
		raw = raw[:j+1]
	}
	var obj map[string]any
	if err := json.Unmarshal(jsLiteralToJSON([]byte(raw)), &obj); err != nil {
		return []ProviderResult{}, err
	}
	list := getList(obj, "abslist")
	if len(list) == 0 {
		list = getList(obj, "ABSlist")
	}
	if len(list) == 0 {
		list = getList(obj, "absList")
	}
	out := []ProviderResult{}
	for _, item := range list {
		m := toMap(item)
		rid := firstString(m, "MUSICRID", "musicrid", "rid")
		id := strings.TrimPrefix(rid, "MUSIC_")
		if id == "" {
			id = firstString(m, "DC_TARGETID", "id")
		}
		title := normTitle(firstString(m, "SONGNAME", "songname", "name"))
		artist := normalizeArtist(firstString(m, "ARTIST", "artist"))
		if id == "" || (title == "" && artist == "") {
			continue
		}
		r := ProviderResult{
			Provider: "kuwo",
			ID:       id,
			Title:    title,
			Artist:   artist,
			Album:    normDisplay(firstString(m, "ALBUM", "album")),
			Duration: parseKuwoDuration(findAny(m, "DURATION", "duration")),
			CoverURL: kuwoCoverFromSearch(m),
			Year:     parseYear(firstString(m, "RELEASEDATE", "release_date")),
			Score:    0.46,
		}
		out = append(out, r)
	}
	return out, nil
}

var (
	kuwoDetailMu    sync.Mutex
	kuwoDetailCache = map[string]map[string]any{}
)

func kuwoSongDetail(id, proxy string) map[string]any {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	kuwoDetailMu.Lock()
	if m, ok := kuwoDetailCache[id]; ok {
		kuwoDetailMu.Unlock()
		return m
	}
	kuwoDetailMu.Unlock()
	headers := providerHeadersKuwo()
	headers["Referer"] = "https://m.kuwo.cn/"
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	u := "https://m.kuwo.cn/newh5/singles/songinfoandlrc?musicId=" + url.QueryEscape(id)
	b, err := httpGetBytes(u, headers)
	if err != nil {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil
	}
	data := toMap(getPath(obj, "data"))
	if len(data) == 0 {
		return nil
	}
	kuwoDetailMu.Lock()
	if len(kuwoDetailCache) > 300 {
		kuwoDetailCache = map[string]map[string]any{}
	}
	kuwoDetailCache[id] = data
	kuwoDetailMu.Unlock()
	return data
}

func kuwoSongInfo(id, proxy string) map[string]any {
	data := kuwoSongDetail(id, proxy)
	if data == nil {
		return nil
	}
	return toMap(getPath(data, "songinfo"))
}

func kuwoDetailCoverURL(id, proxy string) string {
	si := kuwoSongInfo(id, proxy)
	pic := firstString(si, "pic", "albumpic", "albumPic", "cover")
	pic = strings.TrimSpace(pic)
	if pic == "" {
		return ""
	}
	if strings.HasPrefix(pic, "http://") {
		pic = strings.Replace(pic, "http://", "https://", 1)
	}
	if !strings.HasPrefix(pic, "http") && !strings.HasPrefix(pic, "//") {
		pic = strings.TrimPrefix(pic, "/")
		switch {
		case strings.Contains(pic, "/"):
			pic = "https://img2.kuwo.cn/star/albumcover/" + pic
		default:
			pic = "https://img2.kuwo.cn/star/albumcover/" + pic
		}
	}
	if strings.HasPrefix(pic, "//") {
		pic = "https:" + pic
	}
	return pic
}

func lyricKuwo(r ProviderResult, proxy string) (string, error) {
	id := strings.TrimPrefix(strings.TrimSpace(r.ID), "MUSIC_")
	if id == "" {
		return "", nil
	}
	data := kuwoSongDetail(id, proxy)
	if data == nil {
		return "", nil
	}
	lines := getList(data, "lrclist")
	if len(lines) == 0 {
		return "", nil
	}
	out := make([]string, 0, len(lines))
	for _, item := range lines {
		m := toMap(item)
		lyr := firstString(m, "lineLyric", "line_lyric", "lyric")
		tsec := asFloat(getPath(m, "time"))
		if strings.TrimSpace(lyr) == "" {
			continue
		}
		mm := int(tsec) / 60
		ss := tsec - float64(mm*60)
		out = append(out, fmt.Sprintf("[%02d:%05.2f]%s", mm, ss, lyr))
	}
	return strings.Join(out, "\n"), nil
}

func coverKuwo(r ProviderResult, proxy string) ([]byte, string, error) {
	if strings.TrimSpace(r.CoverURL) == "" {
		r.CoverURL = kuwoDetailCoverURL(strings.TrimPrefix(r.ID, "MUSIC_"), proxy)
	}
	if strings.TrimSpace(r.CoverURL) == "" {
		return nil, "", nil
	}
	headers := map[string]string{"User-Agent": "Mozilla/5.0", "Referer": "https://www.kuwo.cn/"}
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	b, err := httpGetBytes(r.CoverURL, headers)
	if err != nil {
		return nil, "", err
	}
	mime := guessImageMime(b)
	if mime == "" {
		mime = "image/jpeg"
	}
	return b, mime, nil
}

// ---- LRCLIB lyrics fallback ----

func lyricLRCLIB(r ProviderResult, proxy string) string {
	title := strings.TrimSpace(r.Title)
	if title == "" {
		return ""
	}
	artist := strings.TrimSpace(r.Artist)
	headers := map[string]string{
		"User-Agent": "MusicAssistant/1.1 (fnOS app; lyrics fallback)",
		"Accept":     "application/json",
	}
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	pick := func(obj map[string]any) string {
		if v := strings.TrimSpace(firstString(obj, "syncedLyrics", "synced_lyrics")); v != "" {
			return v
		}
		return strings.TrimSpace(firstString(obj, "plainLyrics", "plain_lyrics"))
	}
	params := url.Values{}
	params.Set("track_name", title)
	if artist != "" {
		params.Set("artist_name", artist)
	}
	if strings.TrimSpace(r.Album) != "" {
		params.Set("album_name", strings.TrimSpace(r.Album))
	}
	if r.Duration > 0 {
		params.Set("duration", strconv.Itoa(int(math.Round(r.Duration))))
	}
	getURL := "https://lrclib.net/api/get?" + params.Encode()
	// get runs immediately; its result fans out to the main flow and to the
	// search scheduler, which skips the search request when get hits quickly.
	getCh := make(chan string, 1)
	notifyCh := make(chan string, 1)
	go func() {
		ly := ""
		if b, err := httpGetBytesTimeout(getURL, headers, 6); err == nil {
			var obj map[string]any
			if json.Unmarshal(b, &obj) == nil {
				ly = pick(obj)
			}
		}
		getCh <- ly
		notifyCh <- ly
	}()
	// Search keeps the old query shape (track/artist only, no album/duration
	// filters) and starts 1.5s later, so a fast get hit issues no search at all.
	searchParams := url.Values{}
	searchParams.Set("track_name", title)
	if artist != "" {
		searchParams.Set("artist_name", artist)
	}
	searchURL := "https://lrclib.net/api/search?" + searchParams.Encode()
	searchCh := make(chan string, 1)
	go func() {
		select {
		case ly := <-notifyCh:
			if ly != "" {
				searchCh <- ""
				return
			}
		case <-time.After(1500 * time.Millisecond):
		}
		best := ""
		bestScore := -1.0
		if b, err := httpGetBytesTimeout(searchURL, headers, 6); err == nil {
			var arr []map[string]any
			if json.Unmarshal(b, &arr) == nil {
				for _, item := range arr {
					ly := pick(item)
					if ly == "" {
						continue
					}
					ts := similarity(title, firstString(item, "trackName", "track_name"))
					as := overlapArtist(artist, firstString(item, "artistName", "artist_name"))
					sc := ts*0.7 + as*0.3
					if sc > bestScore {
						bestScore = sc
						best = ly
					}
				}
			}
		}
		if best != "" && bestScore < 0.35 {
			best = ""
		}
		searchCh <- best
	}()
	// Race resolution: a search hit yields to get for up to 2s (get priority);
	// losers are simply dropped (their HTTP calls self-limit via timeout).
	select {
	case best := <-searchCh:
		if best == "" {
			return <-getCh
		}
		select {
		case ly := <-getCh:
			if ly != "" {
				return ly
			}
			return best
		case <-time.After(2 * time.Second):
			return best
		}
	case ly := <-getCh:
		if ly != "" {
			return ly
		}
		return <-searchCh
	}
}

func fetchLyricsWithFallback(providerName string, r ProviderResult, proxy string) string {
	ly := ""
	if p := providerByName(providerName); p.Name != "" && p.Lyric != nil {
		sem := providerSemaphore(p.Name)
		sem <- struct{}{}
		v, err := p.Lyric(r, proxy)
		<-sem
		if err == nil {
			ly = v
		}
	}
	if strings.TrimSpace(ly) == "" {
		ly = lyricLRCLIB(r, proxy)
	}
	return ly
}

// ---- iTunes Search API cover fallback ----

type itunesCacheEntry struct {
	url     string
	expires int64
}

var (
	itunesCacheMu sync.Mutex
	itunesCache   = map[string]itunesCacheEntry{}
)

func itunesCoverURL(title, artist, proxy string) string {
	title = strings.TrimSpace(title)
	artist = strings.TrimSpace(artist)
	if title == "" {
		return ""
	}
	key := strings.ToLower(artist) + "|" + strings.ToLower(title)
	now := time.Now().Unix()
	itunesCacheMu.Lock()
	if e, ok := itunesCache[key]; ok && e.expires > now {
		itunesCacheMu.Unlock()
		return e.url
	}
	itunesCacheMu.Unlock()
	term := title
	if artist != "" {
		term = artist + " " + title
	}
	headers := map[string]string{"User-Agent": "MusicAssistant/1.1", "Accept": "application/json"}
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	u := "https://itunes.apple.com/search?term=" + url.QueryEscape(term) + "&entity=song&limit=5&country=CN"
	b, err := httpGetBytesTimeout(u, headers, 6)
	if err != nil {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		return ""
	}
	bestScore := -1.0
	bestURL := ""
	for _, item := range getList(obj, "results") {
		m := toMap(item)
		track := firstString(m, "trackName")
		art := firstString(m, "artistName")
		artURL := strings.TrimSpace(firstString(m, "artworkUrl100", "artworkUrl60", "artworkUrl30"))
		if artURL == "" {
			continue
		}
		ts := similarity(title, track)
		as := overlapArtist(artist, art)
		sc := ts*0.7 + as*0.3
		if ts < 0.35 {
			continue
		}
		if sc > bestScore {
			bestScore = sc
			bestURL = artURL
		}
	}
	if bestURL == "" {
		return ""
	}
	bestURL = strings.ReplaceAll(bestURL, "100x100bb", "600x600bb")
	bestURL = strings.ReplaceAll(bestURL, "100x100", "600x600")
	bestURL = strings.ReplaceAll(bestURL, "60x60bb", "600x600bb")
	itunesCacheMu.Lock()
	if len(itunesCache) > 500 {
		itunesCache = map[string]itunesCacheEntry{}
	}
	itunesCache[key] = itunesCacheEntry{url: bestURL, expires: now + 24*3600}
	itunesCacheMu.Unlock()
	return bestURL
}

func downloadCoverWithFallback(r ProviderResult, proxy string) ([]byte, string) {
	if p := providerByName(r.Provider); p.Name != "" && p.Cover != nil {
		sem := providerSemaphore(p.Name)
		sem <- struct{}{}
		img, mime, err := p.Cover(r, proxy)
		<-sem
		if err == nil && len(img) > 0 {
			if mime == "" {
				mime = guessImageMime(img)
			}
			if mime == "" {
				mime = "image/jpeg"
			}
			return img, mime
		}
	}
	if strings.TrimSpace(r.CoverURL) != "" {
		headers := map[string]string{"User-Agent": "Mozilla/5.0"}
		if proxy != "" {
			headers["Proxy"] = proxy
		}
		if b, err := httpGetBytes(r.CoverURL, headers); err == nil && len(b) > 0 {
			mime := guessImageMime(b)
			if mime == "" {
				mime = "image/jpeg"
			}
			return b, mime
		}
	}
	if u := itunesCoverURL(r.Title, r.Artist, proxy); u != "" {
		headers := map[string]string{"User-Agent": "Mozilla/5.0"}
		if proxy != "" {
			headers["Proxy"] = proxy
		}
		if b, err := httpGetBytesTimeout(u, headers, 8); err == nil && len(b) > 0 {
			mime := guessImageMime(b)
			if mime == "" {
				mime = "image/jpeg"
			}
			return b, mime
		}
	}
	return nil, ""
}

// ---- Year backfill for scraped results ----
//
// Search endpoints often omit the release year (netease's search album object
// usually lacks publishTime, qq/kugou search rows often have no pub time).
// When a scrape picks a result without a year, these helpers re-query the
// provider's song-detail endpoint, which does carry the release date.

var (
	yearBackfillMu    sync.Mutex
	yearBackfillCache = map[string]string{}
)

func yearBackfillGet(key string, fetch func() string) string {
	yearBackfillMu.Lock()
	if v, ok := yearBackfillCache[key]; ok {
		yearBackfillMu.Unlock()
		return v
	}
	yearBackfillMu.Unlock()
	v := fetch()
	if strings.TrimSpace(v) == "" {
		return "" // don't cache misses; transient failures should be retried
	}
	yearBackfillMu.Lock()
	if len(yearBackfillCache) > 500 {
		yearBackfillCache = map[string]string{}
	}
	yearBackfillCache[key] = v
	yearBackfillMu.Unlock()
	return v
}

func neteaseSongDetailYear(id, proxy string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	return yearBackfillGet("netease|"+id, func() string {
		headers := providerHeadersNetease()
		if proxy != "" {
			headers["Proxy"] = proxy
		}
		u := "https://music.163.com/api/song/detail/?id=" + url.QueryEscape(id) + "&ids=[" + url.QueryEscape(id) + "]"
		b, err := httpGetBytesTimeout(u, headers, 8)
		if err != nil {
			return ""
		}
		var obj map[string]any
		if json.Unmarshal(b, &obj) != nil {
			return ""
		}
		for _, item := range getList(obj, "songs") {
			m := toMap(item)
			al := toMap(getPath(m, "album"))
			if len(al) == 0 {
				al = toMap(getPath(m, "al"))
			}
			if y := neteaseYear(al); y != "" {
				return y
			}
		}
		return ""
	})
}

func kuwoSongInfoYear(id, proxy string) string {
	id = strings.TrimPrefix(strings.TrimSpace(id), "MUSIC_")
	if id == "" {
		return ""
	}
	si := kuwoSongInfo(id, proxy)
	if si == nil {
		return ""
	}
	return parseYear(firstString(si, "releaseDate", "RELEASEDATE", "pubDate", "pub_time", "publishTime", "albumPubTime", "issueDate"))
}

func kugouSongInfoYear(id, albumID, proxy string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	return yearBackfillGet("kugou|"+id, func() string {
		headers := providerHeadersKugou()
		if proxy != "" {
			headers["Proxy"] = proxy
		}
		u := "https://m.kugou.com/app/i/getSongInfo.php?cmd=playInfo&hash=" + url.QueryEscape(id)
		b, err := httpGetBytesTimeout(u, headers, 8)
		if err != nil {
			return ""
		}
		var obj map[string]any
		if json.Unmarshal(b, &obj) != nil {
			return ""
		}
		return parseYear(firstString(obj, "pub_time", "album_pub_time", "publish_time", "release_date", "album_publish_time", "pubtime"))
	})
}

// lookupProviderYear tries to fill a missing year from the selected provider's
// song-detail endpoint. It returns "" when no release date can be found.
func lookupProviderYear(r ProviderResult, proxy string) string {
	switch strings.ToLower(strings.TrimSpace(r.Provider)) {
	case "netease":
		return neteaseSongDetailYear(r.ID, proxy)
	case "kuwo":
		return kuwoSongInfoYear(r.ID, proxy)
	case "kugou":
		return kugouSongInfoYear(r.ID, r.AlbumID, proxy)
	default:
		return ""
	}
}
