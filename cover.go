package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Embedded covers are cached in memory (LRU, byte-capped). Extracting a cover
// reads the whole tag block from disk, which is slow for large files; the
// artist list and song cards request many covers at once, so the cache turns
// repeat and concurrent requests into plain memory copies. Keys embed
// mtime+size (CoverCacheKey), so edited files never hit stale entries.
var coverCacheMaxBytes = int64(192 << 20) // 192 MiB

type coverCacheItem struct {
	mime     string
	data     []byte
	lastUsed int64
	seq      uint64 // 单调序号：lastUsed（秒级）相同时作为 LRU 平局裁决，避免随机淘汰
}

var (
	coverFileMu    sync.Mutex
	coverFileCache = map[string]coverCacheItem{}
	coverFileBytes int64
	coverFileSeq   uint64
)

func coverFileCacheGet(key string) (string, []byte, bool) {
	coverFileMu.Lock()
	defer coverFileMu.Unlock()
	it, ok := coverFileCache[key]
	if !ok {
		return "", nil, false
	}
	it.lastUsed = time.Now().Unix()
	coverFileSeq++
	it.seq = coverFileSeq
	coverFileCache[key] = it
	return it.mime, it.data, true
}

func coverFileCachePut(key string, mime string, data []byte) {
	if len(data) <= 0 || int64(len(data)) > coverCacheMaxBytes {
		return // single cover bigger than the whole cache: not worth caching
	}
	coverFileMu.Lock()
	defer coverFileMu.Unlock()
	if _, ok := coverFileCache[key]; ok {
		return
	}
	for coverFileBytes+int64(len(data)) > coverCacheMaxBytes && len(coverFileCache) > 0 {
		var oldestKey string
		var oldest int64
		var oldestSeq uint64
		first := true
		for k, it := range coverFileCache {
			if first || it.lastUsed < oldest || (it.lastUsed == oldest && it.seq < oldestSeq) {
				first = false
				oldest = it.lastUsed
				oldestSeq = it.seq
				oldestKey = k
			}
		}
		if oldestKey == "" {
			break
		}
		coverFileBytes -= int64(len(coverFileCache[oldestKey].data))
		delete(coverFileCache, oldestKey)
	}
	coverFileSeq++
	coverFileCache[key] = coverCacheItem{mime: mime, data: append([]byte(nil), data...), lastUsed: time.Now().Unix(), seq: coverFileSeq}
	coverFileBytes += int64(len(data))
}

func coverCacheKeyOf(s Song) string {
	k := strings.TrimSpace(s.CoverCacheKey)
	if k != "" {
		return k
	}
	return s.Path + ":" + strconv.FormatInt(s.MTime, 10) + ":" + strconv.FormatInt(s.Size, 10)
}

func serveCoverBytes(w http.ResponseWriter, mime string, data []byte) {
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

func coverGetHandler(a *App, w http.ResponseWriter, req *http.Request) {
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		serveErrorText(w, 404, "song not found")
		return
	}
	if mime, data, ok := coverFileCacheGet(coverCacheKeyOf(s)); ok {
		serveCoverBytes(w, mime, data)
		return
	}
	tag, _, err := readSongFile(s.Path)
	if err != nil {
		if os.IsPermission(err) || strings.Contains(strings.ToLower(err.Error()), "permission denied") {
			serveErrorText(w, 403, friendlyReadError(s.Path, err))
			return
		}
		serveErrorText(w, 404, "no cover")
		return
	}
	if len(tag.Cover) == 0 {
		serveErrorText(w, 404, "no cover")
		return
	}
	mime := tag.CoverMime
	if !strings.HasPrefix(mime, "image/") {
		mime = guessImageMime(tag.Cover)
	}
	if mime == "" {
		mime = http.DetectContentType(tag.Cover)
	}
	if !strings.HasPrefix(mime, "image/") {
		mime = "image/jpeg"
	}
	coverFileCachePut(coverCacheKeyOf(s), mime, tag.Cover)
	serveCoverBytes(w, mime, tag.Cover)
}

func serveErrorText(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(msg))
}

func coverUploadHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	// Allow both multipart/form-data (field "file") and raw image body.
	var img []byte
	var err error
	ct := strings.ToLower(req.Header.Get("Content-Type"))
	const maxCover = 12 * 1024 * 1024
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := req.ParseMultipartForm(maxCover); err != nil {
			sendError(w, 400, "解析上传内容失败: "+err.Error())
			return
		}
		file, _, ferr := req.FormFile("file")
		if ferr != nil {
			if file2, _, ferr2 := req.FormFile("cover"); ferr2 == nil {
				file = file2
			} else {
				sendError(w, 400, "缺少上传文件字段 file")
				return
			}
		}
		defer file.Close()
		img, err = io.ReadAll(io.LimitReader(file, maxCover+1))
	} else {
		img, err = io.ReadAll(io.LimitReader(req.Body, maxCover+1))
	}
	if err != nil {
		sendError(w, 400, "读取上传文件失败: "+err.Error())
		return
	}
	if len(img) == 0 {
		sendError(w, 400, "上传文件为空")
		return
	}
	if len(img) > maxCover {
		sendError(w, 400, "封面图片不能超过 12MB")
		return
	}
	mime := http.DetectContentType(img)
	if mime == "" || !strings.HasPrefix(mime, "image/") {
		mime = guessImageMime(img)
	}
	if mime == "" || !strings.HasPrefix(mime, "image/") {
		sendError(w, 400, "上传文件不是支持的图片格式")
		return
	}
	if !isAllowedCoverMime(mime) {
		sendError(w, 400, "仅支持 JPG / PNG / GIF / WEBP / BMP 图片")
		return
	}
	old, _, err := readSongFile(s.Path)
	if err != nil {
		sendError(w, 500, "读取标签失败: "+err.Error())
		return
	}
	beforeSources := dbGetFieldSources(a.DB, s.Path)
	merged := old
	merged.Cover = img
	merged.CoverMime = mime
	merged.Exact = false
	if err := applyTagsFile(s.Path, merged); err != nil {
		sendError(w, 500, "写入封面失败: "+err.Error())
		return
	}
	opID := recordMetadataOperation(a, "edit", "user", s.Path, old, merged, []string{"cover"}, beforeSources)
	_ = dbSetFieldSources(a.DB, s.Path, map[string]string{"cover": "user"})
	ns := makeSongEntry(s.Path, s)
	ns.ScrapeStatus = firstNonEmpty(ns.ScrapeStatus, s.ScrapeStatus)
	a.persistSong(ns)
	a.refreshCatalog()
	sendJson(w, 200, map[string]any{"ok": true, "operation_id": opID, "updated_fields": []string{"cover"}, "song": songToMap(a, ns)})
}

func isAllowedCoverMime(m string) bool {
	m = strings.ToLower(strings.TrimSpace(strings.SplitN(m, ";", 2)[0]))
	switch m {
	case "image/jpeg", "image/jpg", "image/png", "image/gif", "image/webp", "image/bmp":
		return true
	}
	return false
}

func candidateCoverGetHandler(a *App, w http.ResponseWriter, req *http.Request) {
	provider := queryValue(req, "provider")
	id := queryValue(req, "id")
	coverURL := queryValue(req, "url")
	if strings.TrimSpace(coverURL) == "" || strings.TrimSpace(provider) == "" {
		serveErrorText(w, 404, "no cover")
		return
	}
	p := providerByName(provider)
	if p.Name == "" {
		serveErrorText(w, 400, "unknown provider")
		return
	}
	cand := ProviderResult{Provider: provider, ID: id, CoverURL: coverURL}
	img, mime, err := p.Cover(cand, a.Proxy)
	if err != nil || len(img) == 0 {
		// Fallback for providers whose cover URL needs no special headers.
		if b, e2 := httpGetBytes(coverURL, map[string]string{}); e2 == nil {
			img = b
			mime = ""
		}
	}
	if len(img) == 0 {
		serveErrorText(w, 404, "cover fetch failed")
		return
	}
	if mime == "" || !strings.HasPrefix(mime, "image/") {
		mime = guessImageMime(img)
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(img)))
	w.WriteHeader(200)
	_, _ = w.Write(img)
}

type coverPreviewCacheItem struct {
	data    []byte
	mime    string
	expires int64
}

var (
	coverPreviewMu    sync.Mutex
	coverPreviewCache = map[string]coverPreviewCacheItem{}
)

func coverPreviewHandler(a *App, w http.ResponseWriter, req *http.Request) {
	provider := queryValue(req, "provider")
	id := queryValue(req, "id")
	coverURL := queryValue(req, "cover_url")
	if coverURL == "" {
		serveErrorText(w, 404, "no cover url")
		return
	}
	key := provider + "|" + id + "|" + coverURL
	now := time.Now().Unix()
	coverPreviewMu.Lock()
	if it, ok := coverPreviewCache[key]; ok && it.expires > now {
		img, mime := it.data, it.mime
		coverPreviewMu.Unlock()
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(img)
		return
	}
	coverPreviewMu.Unlock()
	p := providerByName(provider)
	if p.Name == "" {
		serveErrorText(w, 404, "unknown provider")
		return
	}
	proxy := ""
	if a != nil {
		proxy = a.Proxy
	}
	cand := ProviderResult{Provider: provider, ID: id, CoverURL: coverURL}
	img, mime, err := p.Cover(cand, proxy)
	if err != nil || len(img) == 0 {
		if strings.TrimSpace(coverURL) != "" {
			if b, e2 := httpGetBytes(coverURL, map[string]string{"User-Agent": "Mozilla/5.0"}); e2 == nil && len(b) > 0 {
				img = b
				mime = guessImageMime(b)
			}
		}
	}
	if len(img) == 0 {
		serveErrorText(w, 404, "cover fetch failed")
		return
	}
	if mime == "" {
		mime = guessImageMime(img)
	}
	if mime == "" {
		mime = "image/jpeg"
	}
	coverPreviewMu.Lock()
	if len(coverPreviewCache) > 200 {
		coverPreviewCache = map[string]coverPreviewCacheItem{}
	}
	coverPreviewCache[key] = coverPreviewCacheItem{data: append([]byte(nil), img...), mime: mime, expires: now + 3600}
	coverPreviewMu.Unlock()
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(img)
}
