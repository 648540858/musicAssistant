package main

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type folderCrumb struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type folderEntry struct {
	Kind          string `json:"kind"` // dir | file
	Path          string `json:"path"`
	Name          string `json:"name"`
	Title         string `json:"title,omitempty"`
	Artist        string `json:"artist,omitempty"`
	Album         string `json:"album,omitempty"`
	Format        string `json:"format,omitempty"`
	Size          int64  `json:"size,omitempty"`
	HasCover      bool   `json:"has_cover,omitempty"`
	HasLyrics     bool   `json:"has_lyrics,omitempty"`
	UnknownArtist bool   `json:"unknown_artist,omitempty"`
}

func foldersHandler(a *App, w http.ResponseWriter, req *http.Request) {
	roots := append([]string{}, a.Roots...)
	if len(roots) == 0 {
		sendError(w, 200, "未配置音乐库目录")
		return
	}
	p := strings.TrimSpace(queryValue(req, "path"))
	if p == "" {
		p = roots[0]
	}
	absClean, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		sendError(w, 400, "路径无效")
		return
	}
	root := rootForPath(roots, absClean)
	if root == "" {
		sendError(w, 403, "拒绝访问：路径不在音乐库目录内")
		return
	}
	rootAbs, _ := filepath.Abs(filepath.Clean(root))
	resolved, err := filepath.EvalSymlinks(absClean)
	if err != nil {
		sendError(w, 404, "无法访问目录: "+friendlyReadError(absClean, err))
		return
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		resolvedRoot = rootAbs
	}
	if resolved != resolvedRoot && !strings.HasPrefix(resolved, resolvedRoot+string(filepath.Separator)) {
		sendError(w, 403, "拒绝访问：路径超出音乐库目录")
		return
	}
	st, err := os.Stat(absClean)
	if err != nil {
		sendError(w, 404, "无法访问目录: "+friendlyReadError(absClean, err))
		return
	}
	if !st.IsDir() {
		sendError(w, 400, "目标不是文件夹")
		return
	}
	entries, err := os.ReadDir(absClean)
	if err != nil {
		sendError(w, 403, friendlyReadError(absClean, err))
		return
	}
	exts := supportedExtensions()

	dirNames := []string{}
	fileNames := []string{}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		info, lerr := e.Info()
		if lerr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if e.IsDir() {
			dirNames = append(dirNames, name)
			continue
		}
		if !exts[strings.ToLower(filepath.Ext(name))] {
			continue
		}
		fileNames = append(fileNames, name)
	}
	sort.Slice(dirNames, func(i, j int) bool { return strings.ToLower(dirNames[i]) < strings.ToLower(dirNames[j]) })
	sort.Slice(fileNames, func(i, j int) bool { return strings.ToLower(fileNames[i]) < strings.ToLower(fileNames[j]) })
	totalDirs := len(dirNames)
	totalFiles := len(fileNames)
	total := totalDirs + totalFiles

	// 分页参数：offset / limit，供前端滚动时逐页加载。
	offset := 0
	limit := 300
	if v := queryValue(req, "offset"); v != "" {
		if n, aerr := strconv.Atoi(v); aerr == nil && n > 0 {
			offset = n
		}
	}
	if v := queryValue(req, "limit"); v != "" {
		if n, aerr := strconv.Atoi(v); aerr == nil && n > 0 {
			limit = n
		}
	}
	if limit > 1000 {
		limit = 1000
	}
	end := offset + limit
	if end > total {
		end = total
	}

	songMap := map[string]Song{}
	if end > totalDirs {
		// 仅当当前页包含文件时才构建索引映射，避免大目录逐页请求时重复全量扫描。
		a.idxMu.RLock()
		for _, s := range a.Index.Songs {
			songMap[filepath.Clean(s.Path)] = s
		}
		a.idxMu.RUnlock()
	}

	page := []folderEntry{}
	for i := offset; i < end; i++ {
		if i < totalDirs {
			name := dirNames[i]
			page = append(page, folderEntry{Kind: "dir", Path: filepath.Join(absClean, name), Name: name})
			continue
		}
		name := fileNames[i-totalDirs]
		full := filepath.Join(absClean, name)
		item := folderEntry{Kind: "file", Path: full, Name: name, Format: strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")}
		if st, serr := os.Stat(full); serr == nil {
			item.Size = st.Size()
		}
		if s, ok := songMap[full]; ok {
			item.Title = s.Title
			item.Artist = s.Artist
			item.Album = s.Album
			item.Format = s.Format
			item.Size = s.Size
			item.HasCover = s.HasCover
			item.HasLyrics = s.HasLyrics
			item.UnknownArtist = isUnknown(s.Artist)
		}
		if item.Title == "" {
			item.Title = strings.TrimSuffix(name, filepath.Ext(name))
		}
		page = append(page, item)
	}
	crumbs := []folderCrumb{{Name: filepath.Base(rootAbs), Path: rootAbs}}
	rel, err := filepath.Rel(rootAbs, absClean)
	if err == nil && rel != "." && rel != "" {
		cur := rootAbs
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if part == "" {
				continue
			}
			cur = filepath.Join(cur, part)
			crumbs = append(crumbs, folderCrumb{Name: part, Path: cur})
		}
	}
	sendJson(w, 200, map[string]any{
		"root":        rootAbs,
		"path":        absClean,
		"breadcrumbs": crumbs,
		"entries":     page,
		"total":       total,
		"total_dirs":  totalDirs,
		"total_files": totalFiles,
		"offset":      offset,
		"limit":       limit,
		"has_more":    end < total,
	})
}

func songInFolder(s Song, folder string) bool {
	folder = strings.TrimSpace(folder)
	if folder == "" {
		return true
	}
	f := filepath.Clean(folder)
	p := filepath.Clean(s.Path)
	if p == f {
		return true
	}
	return strings.HasPrefix(p, f+string(filepath.Separator))
}
