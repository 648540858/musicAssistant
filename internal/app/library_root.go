package app

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// setLibraryRootHandler 处理 POST /api/library-root：
// 设置音乐库目录（应用内目录选择器选出的路径，或手动填写的路径）。
// 本次选择的目录将替换现有音乐库根目录，并触发后台增量扫描。
func setLibraryRootHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	var body struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	roots := body.Paths
	if len(roots) == 0 && strings.TrimSpace(body.Path) != "" {
		roots = []string{body.Path}
	}
	cleaned, err := sanitizeLibraryRoots(roots)
	if err != nil {
		sendError(w, 400, err.Error())
		return
	}
	previous := append([]string{}, a.Roots...)
	scanStarted, scanBusy, warn := applyLibraryRoots(a, cleaned)
	logApp("音乐库目录更新: %v -> %v scanStarted=%v scanBusy=%v warn=%s", previous, cleaned, scanStarted, scanBusy, warn)
	sendJson(w, 200, map[string]any{
		"ok":             true,
		"library_roots":  cleaned,
		"previous_roots": previous,
		"scan_started":   scanStarted,
		"scan_busy":      scanBusy,
		"scan_warning":   warn,
	})
}

// isVolumePath 判断路径是否位于 /vol1、/vol2 等飞牛存储卷下。
// 仅接受 /volN 或 /volN/... 形式，避免 /volume-fake 等前缀伪装。
func isVolumePath(p string) bool {
	if !strings.HasPrefix(p, "/vol") {
		return false
	}
	rest := p[len("/vol"):]
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 {
		return false
	}
	if i == len(rest) {
		return true // 恰好是 /volN
	}
	return rest[i] == '/'
}

// sanitizeLibraryRoots 校验并规范化用户选择/填写的音乐库目录。
func sanitizeLibraryRoots(roots []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !strings.HasPrefix(r, "/") {
			return nil, fmt.Errorf("请输入以 / 开头的绝对路径: %s", r)
		}
		clean := path.Clean(r)
		if !isVolumePath(clean) {
			return nil, fmt.Errorf("音乐库目录必须位于 /vol1、/vol2 等存储卷下: %s", clean)
		}
		// 解析符号链接后再次校验，防止路径指向存储卷之外
		if resolved, err := filepath.EvalSymlinks(clean); err == nil && !isVolumePath(resolved) {
			return nil, fmt.Errorf("路径指向存储卷之外，已拒绝: %s", clean)
		}
		st, err := os.Stat(clean)
		if err != nil {
			return nil, fmt.Errorf("目录不存在或无法访问: %s", clean)
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("不是一个目录: %s", clean)
		}
		f, err := os.Open(clean)
		if err != nil {
			return nil, fmt.Errorf("目录无读取权限: %s。请使用「选择目录」将该目录授权给音乐助手", clean)
		}
		_, _ = f.Readdirnames(1)
		f.Close()
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("请选择音乐库目录")
	}
	return out, nil
}

// normalizeLibraryRoots 清洗 settings.json 中加载的音乐库目录（不要求存在）。
func normalizeLibraryRoots(list []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, r := range list {
		r = strings.TrimSpace(r)
		if r == "" || r == "." || r == "/" {
			continue
		}
		c := path.Clean(r)
		if seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	return out
}

// persistLibraryRoots 将音乐库目录写入 settings.json 并更新内存中的设置。
func persistLibraryRoots(a *App, roots []string) error {
	settingsPath := a.settingsPath
	if strings.TrimSpace(settingsPath) == "" {
		settingsPath = path.Join(a.DataDir, "settings.json")
	}
	a.settingsMu.Lock()
	s := AppSettings{
		Providers:            append([]string{}, a.Settings.Providers...),
		ScoreWeights:         a.Settings.ScoreWeights,
		LibraryRoots:         append([]string{}, roots...),
		PreviewBitrate:       a.Settings.PreviewBitrate,
		HistoryRetentionDays: a.Settings.HistoryRetentionDays,
		DuplicatePriority:    a.Settings.DuplicatePriority,
		CleanupNotBefore:     a.Settings.CleanupNotBefore,
		LowQualityFilters:    cloneStringSlice(a.Settings.LowQualityFilters),
		AcoustIDKey:          a.Settings.AcoustIDKey,
	}
	a.Settings.LibraryRoots = append([]string{}, roots...)
	a.settingsMu.Unlock()
	return saveAppSettingsFile(settingsPath, s)
}

// applyLibraryRoots 更新运行中的音乐库目录、持久化配置，并触发后台增量扫描。
// 返回是否已启动扫描、是否因已有扫描而跳过、以及启动扫描失败时的提示。
func applyLibraryRoots(a *App, roots []string) (scanStarted bool, scanBusy bool, warn string) {
	if err := persistLibraryRoots(a, roots); err != nil {
		return false, false, "保存音乐库配置失败: " + err.Error()
	}
	a.writeMu.Lock()
	a.Roots = append([]string{}, roots...)
	a.idxMu.Lock()
	a.Index.Roots = append([]string{}, roots...)
	a.idxMu.Unlock()
	if a.DB != nil {
		_ = dbSaveRoots(a.DB, roots)
	}
	a.writeMu.Unlock()
	migrateLegacyTrash(a)
	switch e := startLibraryScan(a); {
	case e == nil:
		scanStarted = true
	case e == errScanBusy:
		scanBusy = true
	default:
		warn = "启动扫描失败: " + e.Error()
	}
	return
}

// libraryDirOptionsHandler 处理 GET /api/library-dir-options：
// 返回设置页可直接选用的音乐库目录候选：应用已被授权访问的目录
// （TRIM_DATA_ACCESSIBLE_PATHS，由飞牛宿主注入）与当前音乐库目录的合并去重列表。
// 选中已授权目录无需再走授权流程，直接设为音乐库目录即可。
func libraryDirOptionsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	authorized := normalizeLibraryRoots(splitColonPaths(os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS")))
	current := a.currentLibraryRoots()
	merged := normalizeLibraryRoots(append(authorized, current...))
	options := make([]string, 0, len(merged))
	for _, p := range merged {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			options = append(options, p)
		}
	}
	sendJson(w, 200, map[string]any{
		"ok":            true,
		"current_roots": current,
		"options":       options,
	})
}
