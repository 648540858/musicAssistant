package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type MemReader struct {
	Data []byte
	Pos  int
}

func (r *MemReader) Read(p []byte) (int, error) {
	if r.Pos >= len(r.Data) {
		return 0, io.EOF
	}
	n := len(p)
	if n > len(r.Data)-r.Pos {
		n = len(r.Data) - r.Pos
	}
	for i := 0; i < n; i++ {
		p[i] = r.Data[r.Pos+i]
	}
	r.Pos += n
	return n, nil
}

func (r *MemReader) Close() error {
	r.Pos = len(r.Data)
	return nil
}

func bytesReader(b []byte) io.ReadCloser {
	return io.NopCloser(&MemReader{Data: b, Pos: 0})
}

func hasKey(m map[string]string, key string) bool {
	for k, _ := range m {
		if k == key {
			return true
		}
	}
	return false
}

func httpGetBytes(url string, headers map[string]string) ([]byte, error) {
	return requestBytes("GET", url, nil, headers, 0)
}

func httpGetBytesTimeout(url string, headers map[string]string, timeoutSec int) ([]byte, error) {
	return requestBytes("GET", url, nil, headers, timeoutSec)
}

func httpPostBytes(url string, body []byte, headers map[string]string) ([]byte, error) {
	return requestBytes("POST", url, body, headers, 0)
}

func requestBytes(method string, url string, body []byte, headers map[string]string, timeoutSec int) ([]byte, error) {
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Body = bytesReader(body)
		req.ContentLength = int64(len(body))
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if method == "POST" && !hasKey(headers, "Content-Type") {
		req.Header.Set("Content-Type", "application/json")
	}
	timeout := time.Duration(timeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	client := http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		// 附带响应体片段，便于定位 invalid key / invalid fingerprint 等服务端错误原因。
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := strings.TrimSpace(string(snippet))
		if len([]rune(msg)) > 200 {
			msg = string([]rune(msg)[:200]) + "…"
		}
		if msg == "" {
			return nil, fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
		}
		return nil, fmt.Errorf("HTTP %d for %s: %s", resp.StatusCode, url, msg)
	}
	return io.ReadAll(resp.Body)
}

func searchProviderOrder() []string {
	return []string{"qq", "kugou", "netease", "kuwo"}
}

func providerHeaders() map[string]string {
	return map[string]string{
		"User-Agent": "Mozilla/5.0 (X11-compatible)",
		"Referer":    "https://y.qq.com/",
		"Accept":     "application/json, text/plain, */*",
	}
}

func providerHeadersKugou() map[string]string {
	return map[string]string{
		"User-Agent": "Mozilla/5.0 (X11-compatible)",
		"Referer":    "https://www.kugou.com/",
		"Accept":     "application/json, text/plain, */*",
	}
}

type Provider struct {
	Name   string
	Search func(query string, limit int, proxy string) ([]ProviderResult, error)
	Lyric  func(r ProviderResult, proxy string) (string, error)
	Cover  func(r ProviderResult, proxy string) ([]byte, string, error)
}

func providerQQ() Provider {
	return Provider{
		Name:   "qq",
		Search: searchQQ,
		Lyric:  lyricQQ,
		Cover:  coverQQ,
	}
}

func providerKugou() Provider {
	return Provider{
		Name:   "kugou",
		Search: searchKugou,
		Lyric:  lyricKugou,
		Cover:  coverKugou,
	}
}

func providerNetease() Provider {
	return Provider{
		Name:   "netease",
		Search: searchNetease,
		Lyric:  lyricNetease,
		Cover:  coverNetease,
	}
}

func providerKuwo() Provider {
	return Provider{
		Name:   "kuwo",
		Search: searchKuwo,
		Lyric:  lyricKuwo,
		Cover:  coverKuwo,
	}
}

func getPath(obj any, keys ...string) any {
	cur := obj
	for _, k := range keys {
		if cur == nil {
			return nil
		}
		if mm, ok := cur.(map[string]any); ok {
			if mm[k] != nil {
				cur = mm[k]
			} else {
				return nil
			}
		} else {
			return nil
		}
	}
	return cur
}

func findAny(obj any, keys ...string) any {
	for _, k := range keys {
		v := getPath(obj, k)
		if v != nil {
			return v
		}
	}
	return nil
}

func toMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func toSlice(v any) []any {
	if arr, ok := v.([]any); ok {
		return arr
	}
	return []any{}
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return fmt.Sprintf("%v", v)
}

func asFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	if i, ok := v.(int); ok {
		return float64(i)
	}
	if s, ok := v.(string); ok {
		n, err := strconv.ParseFloat(strings.TrimSpace(s), 10)
		if err == nil {
			return n
		}
	}
	return 0
}

func normalizeDuration(secs any) float64 {
	v := asFloat(secs)
	if v > 0 && v < 10000 {
		return v
	}
	if v >= 10000 && v < 10000000 {
		return v / 1000.0
	}
	return v
}

func getList(obj any, keys ...string) []any {
	cur := obj
	if len(keys) > 0 {
		cur = getPath(obj, keys...)
	}
	return toSlice(cur)
}

func firstString(obj any, keys ...string) string {
	for _, k := range keys {
		v := getPath(obj, k)
		if v != nil {
			s := asString(v)
			if s != "" {
				return s
			}
		}
	}
	return ""
}

func singerName(item any) string {
	s := getPath(item, "singer")
	if s == nil {
		s = getPath(item, "singers")
	}
	if arr := toSlice(s); len(arr) > 0 {
		names := []string{}
		for _, x := range arr {
			nm := getPath(x, "name")
			if nm == nil {
				nm = x
			}
			v := asString(nm)
			if v != "" {
				names = append(names, v)
			}
		}
		if len(names) > 0 {
			return strings.Join(names, " / ")
		}
	}
	return asString(s)
}

func albumName(item any) string {
	al := getPath(item, "album")
	if al == nil {
		al = getPath(item, "album_info")
	}
	if al == nil {
		al = getPath(item, "albumInfo")
	}
	if al != nil {
		return firstString(al, "name", "title", "albumName")
	}
	return firstString(item, "albumname", "AlbumName", "album_name")
}

func albumMid(item any) string {
	al := getPath(item, "album")
	mid := firstString(al, "mid", "pmid")
	if mid == "" {
		mid = firstString(item, "albummid", "album_id", "AlbumID")
	}
	return mid
}

func songMid(item any) string {
	mid := firstString(item, "mid", "songmid", "song_mid")
	if mid == "" {
		mid = asString(findAny(item, "songmid", "mid"))
	}
	return mid
}

func qqSongList(body any) []any {
	list := getList(body, "music.search.SearchCgiService", "data", "body", "song", "list")
	if len(list) > 0 {
		return list
	}
	return getList(body, "req_0", "data", "body", "song", "list")
}

func searchQQ(query string, limit int, proxy string) ([]ProviderResult, error) {
	limit = clampInt(limit, 1, 30)
	bodyMap := map[string]any{
		"module": "music.search.SearchCgiService",
		"method": "DoSearchForQQMusicDesktop",
		"param": map[string]any{
			"search_type":  0,
			"query":        query,
			"page_num":     1,
			"num_per_page": limit,
		},
	}
	reqBody := map[string]any{"music.search.SearchCgiService": bodyMap}
	b, err := json.Marshal(reqBody)
	if err != nil {
		return []ProviderResult{}, err
	}
	headers := providerHeaders()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	data, err := httpPostBytes("https://u.y.qq.com/cgi-bin/musicu.fcg", b, headers)
	if err != nil {
		return []ProviderResult{}, err
	}
	var obj map[string]any
	err = json.Unmarshal(data, &obj)
	if err != nil {
		return []ProviderResult{}, err
	}
	out := []ProviderResult{}
	for _, item := range qqSongList(obj) {
		r := ProviderResult{}
		r.Provider = "qq"
		r.ID = songMid(item)
		r.Title = normTitle(asString(findAny(item, "title", "name", "song_name")))
		r.Artist = normalizeArtist(singerName(item))
		r.Album = normDisplay(albumName(item))
		r.Duration = normalizeDuration(findAny(item, "interval", "duration"))
		r.Year = parseYear(firstString(item, "time_public", "release_date", "pub_time"))
		mid := albumMid(item)
		if mid != "" {
			r.CoverURL = "https://y.gtimg.cn/music/photo_new/T002R500x500M000" + mid + ".jpg"
		}
		r.Score = 0.5
		out = append(out, r)
	}
	return out, nil
}

func lyricQQ(r ProviderResult, proxy string) (string, error) {
	if r.ID == "" {
		return "", nil
	}
	q := url.QueryEscape(r.ID)
	u := "https://c.y.qq.com/lyric/fcgi-bin/fcg_query_lyric_new.fcg?songmid=" + q + "&format=json&g_tk=5381&loginflag=1&utf8=1"
	headers := providerHeaders()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	b, err := httpGetBytes(u, headers)
	if err != nil {
		return "", err
	}
	var obj map[string]any
	err = json.Unmarshal(b, &obj)
	if err != nil {
		return "", nil
	}
	l := firstString(obj, "lyric", "lyrics")
	if l == "" {
		return "", nil
	}
	dec := base64Decode(l)
	if len(dec) > 0 && dec[0] == '{' {
		var lyr map[string]any
		err = json.Unmarshal(dec, &lyr)
		if err == nil {
			return firstString(lyr, "lyric", "lyrics"), nil
		}
	}
	return string(dec), nil
}

func coverQQ(r ProviderResult, proxy string) ([]byte, string, error) {
	if r.CoverURL == "" {
		return nil, "", nil
	}
	headers := providerHeaders()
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

func searchKugou(query string, limit int, proxy string) ([]ProviderResult, error) {
	limit = clampInt(limit, 1, 30)
	u := "https://songsearch.kugou.com/song_search_v2?keyword=" + url.QueryEscape(query) + "&page=1&pagesize=" + strconv.Itoa(limit) + "&userid=0&platform=WebFilter&filter=2&iscorrection=1&privilege_filter=0&area_code=1"
	headers := providerHeadersKugou()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	b, err := httpGetBytes(u, headers)
	if err != nil {
		return []ProviderResult{}, err
	}
	var obj map[string]any
	err = json.Unmarshal(b, &obj)
	if err != nil {
		return []ProviderResult{}, err
	}
	out := []ProviderResult{}
	for _, item := range getList(obj, "data", "lists") {
		r := ProviderResult{}
		r.Provider = "kugou"
		r.ID = firstString(item, "FileHash", "filehash", "songmid", "ID")
		title := firstString(item, "SongName", "OriSongName", "songname", "ori_audio_name")
		if title == "" {
			fn := firstString(item, "FileName", "filename")
			pos := strings.Index(fn, " - ")
			if pos >= 0 {
				title = fn[pos+3:]
			} else {
				title = fn
			}
		}
		r.Title = normTitle(title)
		r.Artist = normalizeArtist(firstString(item, "SingerName", "singer_name", "author_name"))
		r.Album = normDisplay(firstString(item, "AlbumName", "album_name"))
		r.Duration = normalizeDuration(findAny(item, "Duration", "duration"))
		r.Year = parseYear(firstString(item, "release_date", "album_time", "pub_time"))
		mid := firstString(item, "AlbumID", "album_id")
		r.AlbumID = mid
		pic := firstString(item, "album_img", "album_image", "cover", "sizable_cover", "Image")
		if pic != "" {
			r.CoverURL = normalizeKugouCoverURL(pic)
		}
		r.Score = 0.45
		out = append(out, r)
	}
	return out, nil
}

func lyricKugou(r ProviderResult, proxy string) (string, error) {
	dur := int(r.Duration * 1000)
	keyword := r.Artist
	if keyword != "" && r.Title != "" {
		keyword = keyword + "-" + r.Title
	} else {
		keyword = r.Title
	}
	if keyword == "" {
		return "", nil
	}
	headers := providerHeadersKugou()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	u := "http://lyrics.kugou.com/search?ver=1&man=yes&client=pc&keyword=" + url.QueryEscape(keyword) + "&duration=" + strconv.Itoa(dur) + "&hash="
	b, err := httpGetBytes(u, headers)
	if err != nil {
		return "", err
	}
	var obj map[string]any
	err = json.Unmarshal(b, &obj)
	if err != nil {
		return "", nil
	}
	for _, cand := range getList(obj, "candidates") {
		id := firstString(cand, "id")
		key := firstString(cand, "accesskey")
		if id == "" || key == "" {
			continue
		}
		u2 := "http://lyrics.kugou.com/download?ver=1&client=pc&id=" + id + "&accesskey=" + key + "&fmt=lrc&charset=utf8"
		b2, err := httpGetBytes(u2, headers)
		if err != nil {
			return "", err
		}
		var obj2 map[string]any
		err = json.Unmarshal(b2, &obj2)
		if err != nil {
			continue
		}
		enc := firstString(obj2, "lyric", "lyrics")
		if enc == "" {
			continue
		}
		dec := base64Decode(enc)
		if len(dec) > 0 {
			return string(dec), nil
		}
	}
	return "", nil
}

var (
	kugouCoverMu    sync.Mutex
	kugouCoverCache = map[string]string{}
)

func normalizeKugouCoverURL(u string) string {
	u = strings.TrimSpace(u)
	if u == "" {
		return ""
	}
	u = strings.ReplaceAll(u, "{size}", "500")
	u = strings.ReplaceAll(u, "{Size}", "500")
	if strings.HasPrefix(u, "http://") {
		u = "https://" + strings.TrimPrefix(u, "http://")
	}
	return u
}

func kugouDetailCoverURL(id, albumID, proxy string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	key := id + "|" + strings.TrimSpace(albumID)
	kugouCoverMu.Lock()
	if u, ok := kugouCoverCache[key]; ok {
		kugouCoverMu.Unlock()
		return u
	}
	kugouCoverMu.Unlock()
	headers := providerHeadersKugou()
	if proxy != "" {
		headers["Proxy"] = proxy
	}
	coverURL := ""
	// Primary: mobile song info by hash.
	u1 := "https://m.kugou.com/app/i/getSongInfo.php?cmd=playInfo&hash=" + url.QueryEscape(id)
	if b, err := httpGetBytes(u1, headers); err == nil {
		var obj map[string]any
		if json.Unmarshal(b, &obj) == nil {
			coverURL = normalizeKugouCoverURL(firstString(obj, "album_img", "albumImg", "cover"))
		}
	}
	if coverURL == "" {
		// Fallback: web play/getdata by hash + album_id.
		u2 := "https://www.kugou.com/yy/index.php?r=play/getdata&hash=" + url.QueryEscape(id) + "&album_id=" + url.QueryEscape(strings.TrimSpace(albumID)) + "&_=" + strconv.FormatInt(time.Now().UnixMilli(), 10)
		if b, err := httpGetBytes(u2, headers); err == nil {
			var obj map[string]any
			if json.Unmarshal(b, &obj) == nil {
				if data := getPath(obj, "data"); data != nil {
					coverURL = normalizeKugouCoverURL(firstString(data, "img", "album_img", "cover"))
				}
			}
		}
	}
	if coverURL != "" {
		kugouCoverMu.Lock()
		if len(kugouCoverCache) > 500 {
			kugouCoverCache = map[string]string{}
		}
		kugouCoverCache[key] = coverURL
		kugouCoverMu.Unlock()
	}
	return coverURL
}

func coverKugou(r ProviderResult, proxy string) ([]byte, string, error) {
	if r.CoverURL == "" {
		r.CoverURL = kugouDetailCoverURL(r.ID, r.AlbumID, proxy)
	}
	if r.CoverURL == "" {
		return nil, "", nil
	}
	headers := providerHeadersKugou()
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

func matchScore(local Song, r ProviderResult) float64 {
	tscore := similarity(local.Title, r.Title)
	ascore := 0.0
	if isUnknown(local.Artist) && !isUnknown(r.Artist) {
		ascore = 0.15
	} else {
		ascore = overlapArtist(local.Artist, r.Artist)
	}
	dscore := 0.0
	if local.Duration > 0 && r.Duration > 0 {
		diff := local.Duration - r.Duration
		if diff < 0 {
			diff = -diff
		}
		if diff <= 8 {
			dscore = 0.35
		} else if diff <= 20 {
			dscore = 0.15
		}
	}
	return 0.65*tscore + 0.20*ascore + dscore
}

func chooseBest(local Song, results []ProviderResult) ProviderResult {
	best := ProviderResult{}
	bestScore := 0.52
	for _, r := range results {
		s := matchScore(local, r)
		if s > bestScore {
			bestScore = s
			best = r
		}
	}
	return best
}

func stripLrc(s string) string {
	lines := strings.Split(s, "\n")
	out := []string{}
	for _, ln := range lines {
		ln = strings.TrimSpace(strings.ReplaceAll(ln, "\r", ""))
		for strings.HasPrefix(ln, "[") {
			close := strings.Index(ln, "]")
			if close < 0 {
				break
			}
			ln = strings.TrimSpace(ln[close+1:])
		}
		if ln != "" {
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

type providerCacheEntry struct {
	expires int64
	results []ProviderResult
}

var providerCacheMu sync.Mutex
var providerCacheMap = map[string]providerCacheEntry{}
var providerLastCall = map[string]time.Time{}
var providerSemMu sync.Mutex
var providerSems = map[string]chan struct{}{}

func providerSemaphore(name string) chan struct{} {
	providerSemMu.Lock()
	defer providerSemMu.Unlock()
	ch := providerSems[name]
	if ch == nil {
		ch = make(chan struct{}, 2)
		providerSems[name] = ch
	}
	return ch
}

func cloneProviderResults(in []ProviderResult) []ProviderResult {
	out := make([]ProviderResult, len(in))
	copy(out, in)
	return out
}

// providerSearchCached adds simple per-provider throttling and a 10-minute
// in-memory cache to reduce API rate-limit/captcha pressure.
func providerSearchCached(p Provider, query string, limit int, proxy string) ([]ProviderResult, error) {
	if p.Name == "" || p.Search == nil {
		return nil, fmt.Errorf("provider unavailable")
	}
	key := p.Name + "|" + strconv.Itoa(limit) + "|" + query
	now := time.Now().Unix()
	providerCacheMu.Lock()
	if e, ok := providerCacheMap[key]; ok && e.expires > now {
		res := cloneProviderResults(e.results)
		providerCacheMu.Unlock()
		return res, nil
	}
	providerCacheMu.Unlock()
	sem := providerSemaphore(p.Name)
	sem <- struct{}{}
	defer func() { <-sem }()
	// Space requests per provider without holding the cache lock while sleeping.
	for {
		providerCacheMu.Lock()
		last := providerLastCall[p.Name]
		nowT := time.Now()
		if last.IsZero() || nowT.Sub(last) >= 250*time.Millisecond {
			providerLastCall[p.Name] = nowT
			providerCacheMu.Unlock()
			break
		}
		wait := 250*time.Millisecond - nowT.Sub(last)
		providerCacheMu.Unlock()
		time.Sleep(wait)
	}

	res, err := p.Search(query, limit, proxy)
	if err != nil {
		return nil, err
	}
	providerCacheMu.Lock()
	providerCacheMap[key] = providerCacheEntry{expires: time.Now().Add(10 * time.Minute).Unix(), results: cloneProviderResults(res)}
	providerCacheMu.Unlock()
	return res, nil
}
