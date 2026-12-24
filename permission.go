package main

import (
	"io/fs"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type permissionProblem struct {
	Path            string   `json:"path"`
	Kind            string   `json:"kind"`
	Error           string   `json:"error"`
	Readable        bool     `json:"readable"`
	Writable        bool     `json:"writable"`
	UnreadableCount int      `json:"unreadable_count"`
	UnwritableCount int      `json:"unwritable_count"`
	Samples         []string `json:"samples"`
}

type permissionScanState struct {
	root            string
	exts            map[string]bool
	entries         int
	files           int
	dirs            int
	unreadableFiles int
	unwritableFiles int
	truncated       bool
	dirsMap         map[string]*permissionProblem
}

const permScanMaxEntries = 30000

func checkAccessMode(path string, mode uint32) bool {
	err := syscall.Access(path, mode)
	if err == nil {
		return true
	}
	// Some virtual filesystems do not implement access(2); fall back to stat.
	if err == syscall.ENOSYS || err == syscall.EOPNOTSUPP {
		_, stErr := os.Stat(path)
		return stErr == nil
	}
	return false
}

func addPermProblem(st *permissionScanState, path, kind string, readable, writable bool, errMsg string, unreadable, unwritable bool, sample string) {
	p := path
	if kind == "files" {
		p = filepath.Dir(path)
	}
	item, ok := st.dirsMap[p]
	if !ok {
		item = &permissionProblem{Path: p, Kind: kind, Readable: readable, Writable: writable, Samples: []string{}}
		st.dirsMap[p] = item
	}
	if errMsg != "" && item.Error == "" {
		item.Error = errMsg
	}
	if unreadable {
		item.UnreadableCount++
	}
	if unwritable {
		item.UnwritableCount++
	}
	if sample != "" && len(item.Samples) < 6 {
		for _, s := range item.Samples {
			if s == sample {
				return
			}
		}
		item.Samples = append(item.Samples, sample)
	}
}

func permissionProblemsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	roots := append([]string{}, a.Roots...)
	state := &permissionScanState{
		exts:    supportedExtensions(),
		dirsMap: map[string]*permissionProblem{},
	}
	rootInfos := []map[string]any{}
	for _, root := range roots {
		info := map[string]any{"path": root, "readable": true, "writable": true, "error": ""}
		if fi, err := os.Stat(root); err != nil {
			info["readable"] = false
			info["writable"] = false
			info["error"] = friendlyReadError(root, err)
			addPermProblem(state, root, "dir", false, false, friendlyReadError(root, err), true, true, "")
		} else if !fi.IsDir() {
			info["readable"] = true
			info["writable"] = false
			info["error"] = "不是目录"
		} else {
			readable := checkAccessMode(root, 4|1)
			writable := checkAccessMode(root, 2)
			info["readable"] = readable
			info["writable"] = writable
			if !readable || !writable {
				msg := "目录权限不足"
				if !readable {
					msg = "无法读取目录（缺少读取/遍历权限）"
				} else if !writable {
					msg = "目录不可写（无法编辑或删除文件）"
				}
				info["error"] = msg
				addPermProblem(state, root, "dir", readable, writable, msg, !readable, !writable, "")
			} else {
				permScanWalk(state, root)
			}
		}
		rootInfos = append(rootInfos, info)
	}
	problems := make([]permissionProblem, 0, len(state.dirsMap))
	for _, p := range state.dirsMap {
		problems = append(problems, *p)
	}
	sort.Slice(problems, func(i, j int) bool {
		if problems[i].UnreadableCount != problems[j].UnreadableCount {
			return problems[i].UnreadableCount > problems[j].UnreadableCount
		}
		return problems[i].Path < problems[j].Path
	})
	uname := ""
	if u, err := user.Current(); err == nil {
		uname = u.Username
	}
	groups, _ := os.Getgroups()
	accessible := os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS")
	logApp("权限检查: roots=%v uid=%d user=%s files=%d dirs=%d unreadableFiles=%d problemDirs=%d truncated=%v accessible=%s", roots, os.Getuid(), uname, state.files, state.dirs, state.unreadableFiles, len(problems), state.truncated, accessible)
	sendJson(w, 200, map[string]any{
		"uid":              os.Getuid(),
		"gid":              os.Getgid(),
		"user":             uname,
		"groups":           groups,
		"accessible_raw":   accessible,
		"accessible_paths": splitColonPaths(accessible),
		"roots":            rootInfos,
		"total_files":      state.files,
		"total_dirs":       state.dirs,
		"unreadable_files": state.unreadableFiles,
		"unwritable_files": state.unwritableFiles,
		"truncated":        state.truncated,
		"max_entries":      permScanMaxEntries,
		"problems":         problems,
	})
}

func splitColonPaths(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ":") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func permScanWalk(st *permissionScanState, root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if st.entries >= permScanMaxEntries {
			st.truncated = true
			return fs.SkipAll
		}
		st.entries++
		if walkErr != nil {
			if d != nil && d.IsDir() {
				msg := friendlyReadError(p, walkErr)
				st.dirs++
				addPermProblem(st, p, "dir", false, false, msg, true, false, "")
				return fs.SkipDir
			}
			st.files++
			st.unreadableFiles++
			addPermProblem(st, p, "files", false, false, friendlyReadError(p, walkErr), true, false, p)
			return nil
		}
		if p == root {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			st.dirs++
			if !checkAccessMode(p, 4|1) {
				st.unreadableFiles += 0
				addPermProblem(st, p, "dir", false, checkAccessMode(p, 2), "无法读取目录（缺少读取/遍历权限）", true, !checkAccessMode(p, 2), "")
				return fs.SkipDir
			}
			return nil
		}
		if !st.exts[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		st.files++
		f, err := os.Open(p)
		readable := err == nil
		if err == nil {
			_ = f.Close()
		}
		writable := checkAccessMode(p, 2)
		if !readable {
			st.unreadableFiles++
			addPermProblem(st, p, "files", false, writable, friendlyReadError(p, err), true, !writable, p)
			return nil
		}
		if !writable {
			st.unwritableFiles++
			addPermProblem(st, p, "files", true, false, "文件可读但不可写（缺少写权限）", false, true, p)
		}
		return nil
	})
}
