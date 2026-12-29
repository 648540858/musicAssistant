package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"musicassistant/internal/transcode"
)

type editRequestParams struct {
	path, title, artist, album, year, track, disc, lyrics string
	overwrite, coverUrl, coverProvider, coverId           string
}

var (
	repairMu   sync.Mutex
	repairJobs = map[string]bool{}
)

func beginRepairJob(p string) bool {
	repairMu.Lock()
	defer repairMu.Unlock()
	key := filepath.Clean(p)
	if repairJobs[key] {
		return false
	}
	repairJobs[key] = true
	return true
}

func endRepairJob(p string) {
	repairMu.Lock()
	delete(repairJobs, filepath.Clean(p))
	repairMu.Unlock()
}

// parseEditParams extracts the shared /api/edit + /api/repair request params.
func parseEditParams(a *App, w http.ResponseWriter, req *http.Request) editRequestParams {
	var jsonFields map[string]any
	var formFields url.Values
	if req.Method == http.MethodPost {
		ct := strings.ToLower(req.Header.Get("Content-Type"))
		if strings.Contains(ct, "application/json") {
			var m map[string]any
			if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<20)).Decode(&m); err == nil {
				jsonFields = m
			}
		} else {
			_ = req.ParseForm()
			formFields = req.PostForm
		}
	}
	param := func(key string) string {
		if jsonFields != nil {
			if v, ok := jsonFields[key]; ok {
				switch t := v.(type) {
				case string:
					return strings.TrimSpace(t)
				case nil:
					return ""
				default:
					return strings.TrimSpace(fmt.Sprintf("%v", t))
				}
			}
		}
		if formFields != nil {
			if v := formFields.Get(key); v != "" {
				return strings.TrimSpace(v)
			}
		}
		return queryValue(req, key)
	}
	ep := editRequestParams{
		path:          param("path"),
		title:         param("title"),
		artist:        param("artist"),
		album:         param("album"),
		year:          param("year"),
		track:         param("track"),
		disc:          param("disc"),
		lyrics:        param("lyrics"),
		overwrite:     param("overwrite"),
		coverUrl:      param("coverUrl"),
		coverProvider: param("coverProvider"),
		coverId:       param("coverId"),
	}
	if ep.overwrite == "" {
		ep.overwrite = a.Overwrite
	}
	return ep
}

// buildEditTagUpdate builds the desired tag update (including fetched cover)
// shared by editHandler and repairHandler.
func buildEditTagUpdate(a *App, old Tag, ep editRequestParams) (Tag, int, error) {
	replaceAll := ep.overwrite == "all" || ep.overwrite == "replace"
	upd := Tag{}
	choose := func(oldVal, newVal string) string {
		newVal = strings.TrimSpace(newVal)
		if newVal == "" {
			return ""
		}
		if replaceAll {
			return newVal
		}
		if strings.TrimSpace(oldVal) != "" && !isUnknown(oldVal) {
			return ""
		}
		return newVal
	}
	upd.Title = choose(old.Title, ep.title)
	upd.Artist = choose(old.Artist, normalizeArtist(ep.artist))
	upd.Album = choose(old.Album, ep.album)
	upd.Year = choose(old.Year, parseYear(ep.year))
	upd.Track = choose(old.Track, ep.track)
	upd.Disc = choose(old.Disc, ep.disc)
	upd.Lyrics = choose(old.Lyrics, ep.lyrics)
	if (ep.coverProvider != "" || ep.coverUrl != "") && (replaceAll || len(old.Cover) == 0) {
		var img []byte
		if ep.coverProvider != "" {
			p := providerByName(ep.coverProvider)
			if p.Name != "" {
				cand := ProviderResult{Provider: ep.coverProvider, ID: ep.coverId, CoverURL: ep.coverUrl}
				b, mime, err := p.Cover(cand, a.Proxy)
				if err != nil {
					return Tag{}, 502, fmt.Errorf("cover fetch: %v", err)
				}
				img = b
				if mime != "" {
					upd.CoverMime = mime
				}
			}
		} else {
			b, err := httpGetBytes(ep.coverUrl, map[string]string{})
			if err != nil {
				return Tag{}, 502, fmt.Errorf("cover fetch: %v", err)
			}
			img = b
		}
		if len(img) > 0 {
			upd.Cover = img
			mime := guessImageMime(img)
			if mime == "" {
				mime = "image/jpeg"
			}
			upd.CoverMime = mime
		}
	}
	return upd, 0, nil
}

func libraryRootForPath(a *App, p string) (string, bool) {
	if a == nil {
		return "", false
	}
	clean := filepath.Clean(p)
	for _, root := range a.currentLibraryRoots() {
		r := filepath.Clean(root)
		rel, err := filepath.Rel(r, clean)
		if err != nil || rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return r, true
	}
	return "", false
}

func canRepairPath(a *App, p string) bool {
	if !transcode.InProcessAvailable() {
		return false
	}
	_, ok := libraryRootForPath(a, p)
	return ok
}

type pendingRepair struct {
	Path          string
	Old           Tag
	Merged        Tag
	Changed       []string
	BeforeSources map[string]string
}

// repairSongFile re-encodes path as FLAC with the merged metadata, verifies
// the result, backs up the original into the trash and atomically replaces it.
// It returns the backup path, operation id and refreshed song entry. The caller
// is responsible for refreshing the catalog.
func repairSongFile(a *App, path, root string, old, merged Tag, changed []string, beforeSources map[string]string, source string) (string, int64, Song, error) {
	origInfo, err := os.Stat(path)
	if err != nil {
		return "", 0, Song{}, fmt.Errorf("读取文件信息失败: %v", err)
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".musicassistant-repair-*")
	if err != nil {
		return "", 0, Song{}, fmt.Errorf("创建临时文件失败: %v", err)
	}
	tmp := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmp)

	if err := transcode.RepairToFLAC(path, tmp); err != nil {
		return "", 0, Song{}, fmt.Errorf("该文件无法解码出音频，无法修复: %v", err)
	}
	if err := applyTagsFile(tmp, merged); err != nil {
		return "", 0, Song{}, fmt.Errorf("写入元数据失败: %v", err)
	}
	check, checkDur, err := readSongFile(tmp)
	if err != nil || !check.SupportedWrite || checkDur <= 0 {
		return "", 0, Song{}, fmt.Errorf("修复验证失败：生成的文件不是有效的 FLAC 音频")
	}
	if merged.Title != "" && check.Title != merged.Title ||
		merged.Artist != "" && check.Artist != merged.Artist ||
		merged.Album != "" && check.Album != merged.Album ||
		merged.Year != "" && check.Year != merged.Year ||
		merged.Track != "" && check.Track != merged.Track ||
		merged.Disc != "" && check.Disc != merged.Disc ||
		merged.Lyrics != "" && check.Lyrics != merged.Lyrics ||
		len(merged.Cover) > 0 && len(check.Cover) == 0 {
		return "", 0, Song{}, fmt.Errorf("修复验证失败：元数据回读不一致")
	}
	if err := os.Chmod(tmp, origInfo.Mode().Perm()); err != nil {
		logApp("修复文件设置权限失败: %s (%v)", tmp, err)
	}

	backupPath, err := moveToTrash(a, path, root)
	if err != nil {
		return "", 0, Song{}, fmt.Errorf("备份原文件到回收站失败: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		if rbErr := moveFileTo(backupPath, path); rbErr != nil {
			logApp("修复替换失败且回滚原文件失败: path=%s backup=%s err=%v rollback=%v", path, backupPath, err, rbErr)
		}
		return "", 0, Song{}, fmt.Errorf("替换原文件失败: %v", err)
	}

	if beforeSources == nil {
		beforeSources = dbGetFieldSources(a.DB, path)
	}
	mergedBefore := old
	details := map[string]any{
		"changed_fields": changed,
		"before_sources": beforeSources,
		"backup_path":    backupPath,
	}
	opID, _ := dbRecordOperation(a.DB, Operation{
		Type: "repair", Time: time.Now().Unix(), Path: path, Source: source,
		Before: &mergedBefore, After: &merged, Details: details,
	})
	if len(changed) > 0 {
		srcMap := map[string]string{}
		for _, f := range changed {
			srcMap[f] = source
		}
		_ = dbSetFieldSources(a.DB, path, srcMap)
	}
	prev := getSong(a, path)
	if prev.Path == "" {
		prev.Path = path
	}
	ns := makeSongEntry(path, prev)
	a.persistSong(ns)
	return backupPath, opID, ns, nil
}

func repairHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	ep := parseEditParams(a, w, req)
	s := getSong(a, ep.path)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	root, inRoot := libraryRootForPath(a, s.Path)
	if !inRoot {
		sendError(w, 400, "该文件不在音乐库目录内，无法修复")
		return
	}
	if !transcode.InProcessAvailable() {
		sendError(w, 501, "当前构建未启用内置音频解码，无法修复")
		return
	}
	if !beginRepairJob(s.Path) {
		sendError(w, 409, "该文件正在修复中，请稍候")
		return
	}
	defer endRepairJob(s.Path)

	old, _, err := readSongFile(s.Path)
	if err != nil {
		sendError(w, 500, "读取标签失败: "+friendlyReadError(s.Path, err))
		return
	}
	upd, status, err := buildEditTagUpdate(a, old, ep)
	if err != nil {
		sendError(w, status, err.Error())
		return
	}
	merged, changed := mergeTagUpdate(old, upd)
	merged.Exact = false

	backupPath, opID, ns, err := repairSongFile(a, s.Path, root, old, merged, changed, dbGetFieldSources(a.DB, s.Path), "user")
	if err != nil {
		sendError(w, 500, err.Error())
		return
	}
	scrapeJobs.clearPendingRepair(s.Path)
	a.refreshCatalog()
	sendJson(w, 200, map[string]any{
		"ok":             true,
		"path":           s.Path,
		"operation_id":   opID,
		"backup_path":    backupPath,
		"updated_fields": changed,
		"song":           songToMap(a, ns),
	})
}
