package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"musicassistant/internal/fingerprint"
)

const defaultOrganizeTemplate = "{artist}/{album}/{artist} - {title}.{ext}"

type OrganizeMove struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Conflict   bool   `json:"conflict"`
	Reason     string `json:"reason,omitempty"`
	AutoSuffix bool   `json:"autosuffix,omitempty"`
	Title      string `json:"title,omitempty"`
	Artist     string `json:"artist,omitempty"`
}

type OrganizePlan struct {
	Template  string         `json:"template"`
	Changes   []OrganizeMove `json:"changes"`
	Total     int            `json:"total"`
	Unchanged int            `json:"unchanged"`
	Conflicts int            `json:"conflicts"`
	Suffixed  int            `json:"suffixed,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
}

var templateVarRe = regexp.MustCompile(`\{[a-zA-Z_]+\}`)

func illegalPathChars(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 32 || strings.ContainsRune(`\/:*?"<>|`, r) {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeComponent(s, fallback string) string {
	s = strings.TrimSpace(illegalPathChars(s))
	s = strings.Trim(s, ". ")
	if s == "" {
		s = fallback
	}
	rs := []rune(s)
	if len(rs) > 120 {
		s = string(rs[:120])
	}
	return s
}

func trackNumberParts(track string) (num, total int) {
	track = strings.TrimSpace(track)
	if track == "" {
		return 0, 0
	}
	parts := strings.SplitN(track, "/", 2)
	num, _ = strconv.Atoi(strings.TrimSpace(parts[0]))
	if len(parts) > 1 {
		total, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	}
	return
}

func expandOrganizeTemplate(tpl string, s Song) (string, error) {
	tpl = strings.TrimSpace(tpl)
	if tpl == "" {
		tpl = defaultOrganizeTemplate
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(s.Path)), ".")
	if ext == "" {
		ext = s.Format
	}
	title := strings.TrimSpace(s.Title)
	if title == "" {
		base := filepath.Base(s.Path)
		title = strings.TrimSuffix(base, filepath.Ext(base))
	}
	artist := strings.TrimSpace(s.Artist)
	if isUnknown(artist) {
		artist = "未知歌手"
	}
	album := strings.TrimSpace(s.Album)
	if album == "" {
		album = "未知专辑"
	}
	year := strings.TrimSpace(s.Year)
	if year == "" {
		year = "未知年份"
	}
	num, _ := trackNumberParts(s.Track)
	track := "00"
	if num > 0 {
		track = fmt.Sprintf("%02d", num)
	}
	discNum, _ := trackNumberParts(s.Disc)
	disc := "00"
	if discNum > 0 {
		disc = fmt.Sprintf("%02d", discNum)
	}
	base := filepath.Base(s.Path)
	vals := map[string]string{
		"{artist}":   sanitizeComponent(artist, "未知歌手"),
		"{album}":    sanitizeComponent(album, "未知专辑"),
		"{title}":    sanitizeComponent(title, "未知标题"),
		"{year}":     sanitizeComponent(year, "未知年份"),
		"{track}":    track,
		"{disc}":     disc,
		"{ext}":      ext,
		"{format}":   sanitizeComponent(s.Format, ext),
		"{filename}": sanitizeComponent(strings.TrimSuffix(base, filepath.Ext(base)), "未命名"),
	}
	expanded := templateVarRe.ReplaceAllStringFunc(tpl, func(m string) string {
		if v, ok := vals[m]; ok {
			return v
		}
		return ""
	})
	expanded = strings.ReplaceAll(expanded, "\\", "/")
	segs := strings.Split(expanded, "/")
	clean := make([]string, 0, len(segs))
	for _, seg := range segs {
		seg = sanitizeComponent(seg, "")
		if seg == "" {
			continue
		}
		clean = append(clean, seg)
	}
	if len(clean) == 0 {
		return "", fmt.Errorf("模板展开结果为空")
	}
	rel := filepath.Join(clean...)
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("模板路径非法")
	}
	return rel, nil
}

func rootForPath(roots []string, p string) string {
	best := ""
	for _, r := range roots {
		r = filepath.Clean(r)
		rel, err := filepath.Rel(r, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if len(r) > len(best) {
			best = r
		}
	}
	return best
}

// metadataCompleteness counts filled core tag fields; richer metadata wins
// target-name priority when songs map to the same path.
func metadataCompleteness(s Song) int {
	n := 0
	if strings.TrimSpace(s.Title) != "" {
		n++
	}
	if strings.TrimSpace(s.Artist) != "" {
		n++
	}
	if strings.TrimSpace(s.Album) != "" {
		n++
	}
	if strings.TrimSpace(s.Year) != "" {
		n++
	}
	if strings.TrimSpace(s.Track) != "" {
		n++
	}
	if strings.TrimSpace(s.Disc) != "" {
		n++
	}
	if s.HasCover {
		n++
	}
	return n
}

// dupQualityNearPct 码率相差小于该百分比（%）视为“质量相近”，
// 相近时不再按码率分胜负，改比元数据完整度与文件大小。
const dupQualityNearPct = 10

// formatQualityTier 返回格式的质量档位：2=无损档（flac/dsf/dff/wav/aiff/ape），
// 1=有损/未知档（mp3/ogg/wma/m4a/mp4 等；m4a 无法低成本区分 AAC/ALAC，归有损档）。
func formatQualityTier(format string) int {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "flac", "dsf", "dff", "wav", "aiff", "ape":
		return 2
	default:
		return 1
	}
}

// bitrateNear 判断两个码率（kbps）是否相差小于 dupQualityNearPct%。
func bitrateNear(ka, kb int) bool {
	if ka <= 0 || kb <= 0 {
		return false // 无法判断，不算相近
	}
	hi, lo := ka, kb
	if kb > ka {
		hi, lo = kb, ka
	}
	return float64(hi-lo)*100/float64(hi) < dupQualityNearPct
}

// qualityClose 判断两首歌曲音质是否相近：同档位，且采样率/位深
// （已知时）相同，且码率相差 < dupQualityNearPct%。
func qualityClose(a, b Song) bool {
	if formatQualityTier(a.Format) != formatQualityTier(b.Format) {
		return false
	}
	if a.SampleRate > 0 && b.SampleRate > 0 {
		if a.SampleRate != b.SampleRate {
			return false
		}
		if a.BitDepth > 0 && b.BitDepth > 0 && a.BitDepth != b.BitDepth {
			return false
		}
	}
	return bitrateNear(derivedBitrateKbps(a), derivedBitrateKbps(b))
}

// qualityDecides 按音质维度判断 a 是否优先于 b：
// 档位 → 采样率（均已知时）→ 位深（均已知时）→ 码率（不相近时）。
// 第二返回值 decided 为 false 表示音质无法分出胜负，由调用方继续比其它维度。
func qualityDecides(a, b Song) (aWins bool, decided bool) {
	if ta, tb := formatQualityTier(a.Format), formatQualityTier(b.Format); ta != tb {
		return ta > tb, true
	}
	if a.SampleRate > 0 && b.SampleRate > 0 && a.SampleRate != b.SampleRate {
		return a.SampleRate > b.SampleRate, true
	}
	if a.BitDepth > 0 && b.BitDepth > 0 && a.BitDepth != b.BitDepth {
		return a.BitDepth > b.BitDepth, true
	}
	if !qualityClose(a, b) {
		ka, kb := derivedBitrateKbps(a), derivedBitrateKbps(b)
		if ka != kb {
			return ka > kb, true
		}
	}
	return false, false
}

// dupPrecedes 重复文件保留推荐比较器：a 是否应优先于 b 保留。
// mode 取 duplicate_priority 设置：quality（默认，音质优先）/ size / metadata。
// 音质优先：音质档 → 采样率/位深 → 码率（相近则不比）→ 元数据完整度 → 较小文件 → 路径。
func dupPrecedes(a, b Song, mode string) bool {
	switch mode {
	case "size":
		if a.Size != b.Size {
			return a.Size < b.Size
		}
		if am, bm := metadataCompleteness(a), metadataCompleteness(b); am != bm {
			return am > bm
		}
		return a.Path < b.Path
	case "metadata":
		if am, bm := metadataCompleteness(a), metadataCompleteness(b); am != bm {
			return am > bm
		}
		if win, ok := qualityDecides(a, b); ok {
			return win
		}
		if a.Size != b.Size {
			return a.Size < b.Size
		}
		return a.Path < b.Path
	default: // quality
		if win, ok := qualityDecides(a, b); ok {
			return win
		}
		if am, bm := metadataCompleteness(a), metadataCompleteness(b); am != bm {
			return am > bm
		}
		if a.Size != b.Size {
			return a.Size < b.Size
		}
		return a.Path < b.Path
	}
}

// dupDirStat 重复专辑目录级统计（保留目录推荐用）。
type dupDirStat struct {
	dir     string
	count   int
	meta    int
	size    int64
	bitrate int // 目录内推算码率之和（kbps）
}

func (s dupDirStat) avgBitrate() int {
	if s.count <= 0 {
		return 0
	}
	return s.bitrate / s.count
}

// dupDirPrecedes 目录保留推荐比较器（按 duplicate_priority 策略）。
func dupDirPrecedes(a, b dupDirStat, mode string) bool {
	switch mode {
	case "size":
		if a.size != b.size {
			return a.size < b.size
		}
		if a.meta != b.meta {
			return a.meta > b.meta
		}
		return a.dir < b.dir
	case "metadata":
		if a.meta != b.meta {
			return a.meta > b.meta
		}
		if a.count != b.count {
			return a.count > b.count
		}
		if a.size != b.size {
			return a.size < b.size
		}
		return a.dir < b.dir
	default: // quality
		if a.count != b.count {
			return a.count > b.count
		}
		ka, kb := a.avgBitrate(), b.avgBitrate()
		if ka > 0 && kb > 0 && !bitrateNear(ka, kb) {
			return ka > kb
		}
		if a.meta != b.meta {
			return a.meta > b.meta
		}
		if a.size != b.size {
			return a.size < b.size
		}
		return a.dir < b.dir
	}
}

// organizePrecedes orders songs competing for the same target name:
// flac first, then richer metadata, then larger file size.
// 重复文件保留推荐另用 dupPrecedes，此处行为保持不变。
func organizePrecedes(a, b Song) bool {
	af := strings.EqualFold(strings.TrimSpace(a.Format), "flac")
	bf := strings.EqualFold(strings.TrimSpace(b.Format), "flac")
	if af != bf {
		return af
	}
	am := metadataCompleteness(a)
	bm := metadataCompleteness(b)
	if am != bm {
		return am > bm
	}
	if a.Size != b.Size {
		return a.Size > b.Size
	}
	return a.Path < b.Path // deterministic tie-break
}

// insertNameSuffix adds " (N)" before the file extension.
func insertNameSuffix(path string, n int) string {
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	return fmt.Sprintf("%s (%d)%s", base, n, ext)
}

// pathOccupied reports whether a filesystem entry already exists at p.
func pathOccupied(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func buildOrganizePlan(a *App, tpl string, maxItems int) OrganizePlan {
	if strings.TrimSpace(tpl) == "" {
		tpl = defaultOrganizeTemplate
	}
	plan := OrganizePlan{Template: tpl, Changes: []OrganizeMove{}}
	snap := map[string]Song{}
	a.idxMu.RLock()
	for p, s := range a.Index.Songs {
		snap[p] = s
	}
	a.idxMu.RUnlock()
	paths := make([]string, 0, len(snap))
	for p := range snap {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	type pendingMove struct {
		path string
		song Song
		dest string
	}
	groups := map[string][]pendingMove{}
	groupOrder := []string{}
	for _, p := range paths {
		s := snap[p]
		plan.Total++
		root := rootForPath(a.Roots, p)
		if root == "" {
			plan.Unchanged++
			continue
		}
		rel, err := expandOrganizeTemplate(tpl, s)
		if err != nil {
			plan.Conflicts++
			plan.Changes = append(plan.Changes, OrganizeMove{From: p, To: "", Conflict: true, Reason: err.Error(), Title: s.Title, Artist: s.Artist})
			continue
		}
		dest := filepath.Join(root, rel)
		if dest == p {
			plan.Unchanged++
			continue
		}
		if _, ok := groups[dest]; !ok {
			groupOrder = append(groupOrder, dest)
		}
		groups[dest] = append(groups[dest], pendingMove{path: p, song: s, dest: dest})
	}

	// Resolve name collisions automatically: within each target group the
	// highest-priority song (flac > richer metadata > larger file) keeps the
	// default name and the rest receive " (N)" suffixes.
	taken := map[string]bool{}
	for _, dest := range groupOrder {
		grp := groups[dest]
		sort.SliceStable(grp, func(i, j int) bool { return organizePrecedes(grp[i].song, grp[j].song) })
		for _, pm := range grp {
			cand := pm.dest
			for n := 1; ; n++ {
				if !taken[cand] && !pathOccupied(cand) {
					break
				}
				if n > 64 {
					cand = "" // unresolvable collision; skip instead of looping forever
					break
				}
				cand = insertNameSuffix(pm.dest, n)
			}
			if cand == "" {
				plan.Conflicts++
				plan.Changes = append(plan.Changes, OrganizeMove{From: pm.path, To: "", Conflict: true, Reason: "目标名称冲突，无法分配可用文件名", Title: pm.song.Title, Artist: pm.song.Artist})
				continue
			}
			taken[cand] = true
			mv := OrganizeMove{From: pm.path, To: cand, Title: pm.song.Title, Artist: pm.song.Artist}
			if cand != pm.dest {
				mv.AutoSuffix = true
				plan.Suffixed++
			}
			plan.Changes = append(plan.Changes, mv)
		}
	}
	if maxItems > 0 && len(plan.Changes) > maxItems {
		plan.Truncated = true
		plan.Changes = plan.Changes[:maxItems]
	}
	return plan
}

func organizePreviewHandler(a *App, w http.ResponseWriter, req *http.Request) {
	tpl := queryValue(req, "template")
	if req.Method == http.MethodPost {
		body, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		if len(strings.TrimSpace(string(body))) > 0 {
			var r struct {
				Template string `json:"template"`
			}
			if json.Unmarshal(body, &r) == nil && strings.TrimSpace(r.Template) != "" {
				tpl = r.Template
			} else if v := parseFormTemplate(string(body)); v != "" {
				tpl = v
			}
		}
	}
	if tpl == "" {
		tpl = defaultOrganizeTemplate
	}
	// 预览与执行使用同一份完整计划（limit=0 表示不截断），前端只渲染前若干条。
	maxItems := parseIntSafe(queryValue(req, "limit"), 0)
	plan := buildOrganizePlan(a, tpl, maxItems)
	sendJson(w, 200, plan)
}

func parseFormTemplate(body string) string {
	for _, part := range strings.Split(body, "&") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 && (kv[0] == "template") {
			v, err := urlQueryUnescape(kv[1])
			if err == nil {
				return v
			}
		}
	}
	return ""
}

func urlQueryUnescape(s string) (string, error) {
	// Small wrapper to avoid another import in callers.
	s = strings.ReplaceAll(s, "+", " ")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String(), nil
}

// organizeJobStatus mirrors the scrapeJob status pattern so the frontend can
// poll real move progress while /api/organize/apply is in flight.
type organizeJobStatus struct {
	Running          bool   `json:"running"`
	Done             bool   `json:"done"`
	Total            int    `json:"total"`
	Processed        int    `json:"processed"`
	Moved            int    `json:"moved"`
	Suffixed         int    `json:"suffixed"`
	ConflictsSkipped int    `json:"conflicts_skipped"`
	Errors           int    `json:"errors"`
	Finalizing       bool   `json:"finalizing"`
	Current          string `json:"current,omitempty"`
	StartedAt        int64  `json:"started_at,omitempty"`
	FinishedAt       int64  `json:"finished_at,omitempty"`
}

type organizeJobManager struct {
	mu      sync.Mutex
	running bool
	status  organizeJobStatus
}

var organizeJobs = &organizeJobManager{}

func organizeProgressHandler(a *App, w http.ResponseWriter, req *http.Request) {
	organizeJobs.mu.Lock()
	st := organizeJobs.status
	organizeJobs.mu.Unlock()
	sendJson(w, 200, st)
}

// begin claims the single organize slot; false when one is already running.
func (m *organizeJobManager) begin(total int) bool {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return false
	}
	m.running = true
	m.status = organizeJobStatus{Running: true, Total: total, StartedAt: time.Now().Unix()}
	m.mu.Unlock()
	return true
}

func (m *organizeJobManager) update(fn func(s *organizeJobStatus)) {
	m.mu.Lock()
	fn(&m.status)
	m.mu.Unlock()
}

func (m *organizeJobManager) finish() {
	m.mu.Lock()
	m.running = false
	m.status.Running = false
	m.status.Done = true
	m.status.FinishedAt = time.Now().Unix()
	m.mu.Unlock()
}

func organizeApplyHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	var r struct {
		Template string `json:"template"`
	}
	body, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	if len(strings.TrimSpace(string(body))) > 0 {
		if json.Unmarshal(body, &r) != nil {
			r.Template = parseFormTemplate(string(body))
		}
	}
	if strings.TrimSpace(r.Template) == "" {
		r.Template = queryValue(req, "template")
	}
	if strings.TrimSpace(r.Template) == "" {
		r.Template = defaultOrganizeTemplate
	}
	plan := buildOrganizePlan(a, r.Template, 0)
	if !organizeJobs.begin(len(plan.Changes)) {
		sendError(w, 409, "整理正在进行中，请稍候再试")
		return
	}
	defer organizeJobs.finish()
	applied := []MovePair{}
	errorsList := []map[string]any{}
	skippedConflicts := 0
	suffixed := 0
	errCount := 0
	movedTracks := []fnMovedTrack{}
	for _, ch := range plan.Changes {
		organizeJobs.update(func(s *organizeJobStatus) {
			s.Processed++
			s.Current = ch.From
		})
		if ch.Conflict {
			skippedConflicts++
			organizeJobs.update(func(s *organizeJobStatus) { s.ConflictsSkipped++ })
			continue
		}
		if ch.To == "" || ch.From == "" {
			skippedConflicts++
			organizeJobs.update(func(s *organizeJobStatus) { s.ConflictsSkipped++ })
			continue
		}
		if _, err := os.Stat(ch.From); err != nil {
			errorsList = append(errorsList, map[string]any{"path": ch.From, "error": "源文件不存在"})
			errCount++
			organizeJobs.update(func(s *organizeJobStatus) { s.Errors++ })
			continue
		}
		if _, err := os.Stat(ch.To); err == nil {
			skippedConflicts++
			organizeJobs.update(func(s *organizeJobStatus) { s.ConflictsSkipped++ })
			continue
		}
		if err := os.MkdirAll(filepath.Dir(ch.To), 0755); err != nil {
			errorsList = append(errorsList, map[string]any{"path": ch.From, "error": err.Error()})
			errCount++
			organizeJobs.update(func(s *organizeJobStatus) { s.Errors++ })
			continue
		}
		if err := os.Rename(ch.From, ch.To); err != nil {
			errorsList = append(errorsList, map[string]any{"path": ch.From, "error": err.Error()})
			errCount++
			organizeJobs.update(func(s *organizeJobStatus) { s.Errors++ })
			continue
		}
		applied = append(applied, MovePair{From: ch.From, To: ch.To})
		if ch.AutoSuffix {
			suffixed++
		}
		organizeJobs.update(func(s *organizeJobStatus) {
			s.Moved++
			if ch.AutoSuffix {
				s.Suffixed++
			}
		})
		mt := fnMovedTrack{OldLocal: ch.From, NewLocal: ch.To}
		a.idxMu.Lock()
		if s, ok := a.Index.Songs[ch.From]; ok {
			delete(a.Index.Songs, ch.From)
			s.Path = ch.To
			s.PathNormalized = filepath.Clean(ch.To)
			s.CoverCacheKey = s.Path + ":" + fmt.Sprintf("%d", s.MTime) + ":" + fmt.Sprintf("%d", s.Size)
			a.Index.Songs[ch.To] = s
			mt.Title, mt.Artist, mt.Album, mt.Duration = s.Title, s.Artist, s.Album, s.Duration
		}
		a.idxMu.Unlock()
		movedTracks = append(movedTracks, mt)
	}
	if len(applied) > 0 {
		// Moves are done; signal the frontend that the (slower) database +
		// index bookkeeping is still running so the bar doesn't look stuck.
		organizeJobs.update(func(s *organizeJobStatus) { s.Finalizing = true })
		if a.DB != nil {
			if err := dbMoveSongs(a.DB, applied); err != nil {
				errorsList = append(errorsList, map[string]any{"path": "", "error": "数据库更新失败: " + err.Error()})
			}
		}
		opID, _ := dbRecordOperation(a.DB, Operation{
			Type: "organize", Time: time.Now().Unix(), Path: a.Roots[0], Source: "local",
			Details: map[string]any{"template": r.Template, "moves": applied},
		})
		_ = opID
		a.refreshCatalog()
		_ = saveIndex(a.DataDir, a.Index)
	}
	// Reconcile 飞牛音乐 playlist/favorite references for the moved tracks.
	// Best-effort and async so it never slows down or blocks the apply response;
	// unresolved moves are retried when playlists/favorites are next viewed.
	if a.FnMusic != nil && a.FnMusic.IsConfigured() && len(movedTracks) > 0 {
		go a.FnMusic.SyncMovedTracks(movedTracks)
	}
	sendJson(w, 200, map[string]any{
		"ok": true, "moved": len(applied), "conflicts_skipped": skippedConflicts,
		"suffixed": suffixed, "errors": errorsList, "template": r.Template,
	})
}

type SongBrief struct {
	Path     string  `json:"path"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	Year     string  `json:"year"`
	Track    string  `json:"track"`
	Disc     string  `json:"disc"`
	Duration float64 `json:"duration"`
	Format   string  `json:"format"`
	Size     int64   `json:"size"`
	// 质量提示（重复检测页展示）：未知时省略。
	BitrateKbps int  `json:"bitrate_kbps,omitempty"`
	SampleRate  int  `json:"sample_rate,omitempty"`
	BitDepth    int  `json:"bit_depth,omitempty"`
	HasCover    bool `json:"-"`
	// 版本与指纹校验信息（疑似同曲不同版本组展示）：
	VersionLabel     string  `json:"version_label,omitempty"`
	Cluster          int     `json:"cluster,omitempty"`
	FingerprintScore float64 `json:"fingerprint_score,omitempty"`
}

func songBrief(s Song) SongBrief {
	// -1 哨兵（解析失败标记）不外泄；0 表示未知。
	sr, bd := 0, 0
	if s.SampleRate > 0 {
		sr = s.SampleRate
	}
	if s.BitDepth > 0 {
		bd = s.BitDepth
	}
	return SongBrief{
		Path: s.Path, Title: s.Title, Artist: s.Artist, Album: s.Album,
		Year: s.Year, Track: s.Track, Disc: s.Disc,
		Duration: s.Duration, Format: s.Format, Size: s.Size,
		BitrateKbps: derivedBitrateKbps(s),
		SampleRate:  sr,
		BitDepth:    bd,
		HasCover:    s.HasCover,
	}
}

// dupBriefToSong 将缓存/分组中的 SongBrief 还原为比较所需的 Song 字段。
func dupBriefToSong(b SongBrief) Song {
	return Song{
		Path: b.Path, Title: b.Title, Artist: b.Artist, Album: b.Album,
		Year: b.Year, Track: b.Track, Disc: b.Disc,
		Duration: b.Duration, Format: b.Format, Size: b.Size,
		SampleRate: b.SampleRate, BitDepth: b.BitDepth, HasCover: b.HasCover,
	}
}

// dupBriefPrecedes 基于 SongBrief 的保留推荐比较器。
func dupBriefPrecedes(a, b SongBrief, mode string) bool {
	return dupPrecedes(dupBriefToSong(a), dupBriefToSong(b), mode)
}

// dupPickAlbumKeepDir 按当前策略为重复专辑组选出应保留的目录。
func dupPickAlbumKeepDir(songs []SongBrief, mode string) string {
	stats := map[string]*dupDirStat{}
	for _, b := range songs {
		s := dupBriefToSong(b)
		d := filepath.Dir(b.Path)
		if stats[d] == nil {
			stats[d] = &dupDirStat{dir: d}
		}
		st := stats[d]
		st.count++
		st.meta += metadataCompleteness(s)
		st.size += s.Size
		st.bitrate += derivedBitrateKbps(s)
	}
	keys := make([]string, 0, len(stats))
	for d := range stats {
		keys = append(keys, d)
	}
	sort.Strings(keys)
	var keepDir string
	var best *dupDirStat
	for _, d := range keys {
		st := stats[d]
		if best == nil || dupDirPrecedes(*st, *best, mode) {
			best = st
			keepDir = d
		}
	}
	return keepDir
}

// dupPickTrackKeep 为重复歌曲组选出应保留的文件：若组内存在位于所属重复专辑
// 保留目录中的副本，则优先在其中挑选，避免与专辑级推荐冲突导致删除后仍有重复。
func dupPickTrackKeep(songs []SongBrief, mode string, albumKeepByPath map[string]string) string {
	if len(songs) == 0 {
		return ""
	}
	candidates := make([]SongBrief, 0, len(songs))
	for _, s := range songs {
		if kd := albumKeepByPath[s.Path]; kd != "" && filepath.Dir(s.Path) == kd {
			candidates = append(candidates, s)
		}
	}
	if len(candidates) == 0 {
		candidates = songs
	}
	best := candidates[0]
	for _, s := range candidates[1:] {
		if dupBriefPrecedes(s, best, mode) {
			best = s
		}
	}
	return best.Path
}

var dupCopySuffixRe = regexp.MustCompile(`(?i)\s*[\(\[\{【（]\s*(?:副本|copy)?\s*\d+\s*[\)\]\}】）]\s*$`)

func normalizeTitleForDuplicate(title string) string {
	t := normDisplay(title)
	for i := 0; i < 8; i++ {
		nt := strings.TrimSpace(dupCopySuffixRe.ReplaceAllString(t, ""))
		if nt == t {
			break
		}
		t = nt
	}
	for _, suf := range []string{" - 副本", "_副本", " 副本", "(副本)", "（副本）"} {
		for strings.HasSuffix(t, suf) {
			t = strings.TrimSpace(strings.TrimSuffix(t, suf))
		}
	}
	return strings.TrimSpace(t)
}

// dupDetectStatus 重复检测进度状态：检测期间由前端轮询
// /api/duplicates/progress 展示进度条。
type dupDetectStatus struct {
	Running          bool   `json:"running"`
	Total            int    `json:"total"`
	Processed        int    `json:"processed"`
	Stage            string `json:"stage,omitempty"`
	FingerprintTotal int    `json:"fingerprint_total"`
	FingerprintDone  int    `json:"fingerprint_done"`
	FingerprintCache int    `json:"fingerprint_cached"`
	StartedAt        int64  `json:"started_at,omitempty"`
	FinishedAt       int64  `json:"finished_at,omitempty"`
}

var dupDetectStatusMu sync.Mutex
var dupDetectStatusCur dupDetectStatus

func dupDetectBegin(total int) {
	dupDetectStatusMu.Lock()
	dupDetectStatusCur = dupDetectStatus{Running: true, Total: total, Stage: "scanning", StartedAt: time.Now().Unix()}
	dupDetectStatusMu.Unlock()
}

func dupDetectFingerprintBegin(total int) {
	dupDetectStatusMu.Lock()
	if dupDetectStatusCur.Running {
		dupDetectStatusCur.Stage = "fingerprinting"
		dupDetectStatusCur.FingerprintTotal = total
		dupDetectStatusCur.FingerprintDone = 0
		dupDetectStatusCur.FingerprintCache = 0
	}
	dupDetectStatusMu.Unlock()
}

func dupDetectFingerprintUpdate(done, cached int) {
	dupDetectStatusMu.Lock()
	if dupDetectStatusCur.Running {
		dupDetectStatusCur.FingerprintDone = done
		dupDetectStatusCur.FingerprintCache = cached
	}
	dupDetectStatusMu.Unlock()
}

// dupDetectUpdate 每批歌曲更新一次进度（避免逐首加锁）。
func dupDetectUpdate(processed int) {
	dupDetectStatusMu.Lock()
	if dupDetectStatusCur.Running {
		dupDetectStatusCur.Processed = processed
	}
	dupDetectStatusMu.Unlock()
}

func dupDetectFinish() {
	dupDetectStatusMu.Lock()
	dupDetectStatusCur.Running = false
	dupDetectStatusCur.Stage = "done"
	dupDetectStatusCur.FinishedAt = time.Now().Unix()
	dupDetectStatusMu.Unlock()
}

func dupDetectProgressHandler(a *App, w http.ResponseWriter, req *http.Request) {
	dupDetectStatusMu.Lock()
	st := dupDetectStatusCur
	dupDetectStatusMu.Unlock()
	sendJson(w, 200, st)
}

func duplicatesHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.URL.Query().Get("async") == "1" {
		started := startDuplicatesDetectionAsync(a)
		sendJson(w, 200, map[string]any{"ok": true, "started": started})
		return
	}
	sendJson(w, 200, computeDuplicates(a))
}

func startDuplicatesDetectionAsync(a *App) bool {
	dupDetectStatusMu.Lock()
	if dupDetectStatusCur.Running {
		dupDetectStatusMu.Unlock()
		return false
	}
	dupDetectStatusCur = dupDetectStatus{Running: true, Stage: "starting", StartedAt: time.Now().Unix()}
	dupDetectStatusMu.Unlock()
	go func() {
		computeDuplicates(a)
	}()
	return true
}

func dupResultHandler(a *App, w http.ResponseWriter, req *http.Request) {
	groups, mode, tt, at, ok := dupCacheGet()
	if !ok {
		sendJson(w, 200, map[string]any{"ok": false, "error": "重复检测结果为空，请重新检测"})
		return
	}
	sendJson(w, 200, map[string]any{
		"ok": true, "priority": mode,
		"track_total": tt, "album_total": at, "version_total": dupCacheVersionTotal(),
		"summary": dupSummarize(groups),
	})
}

func computeDuplicates(a *App) map[string]any {
	mode := a.currentDuplicatePriority()
	trackGroups := map[string][]Song{}
	albumGroups := map[string][]Song{}
	songs := a.snapshotSongs()
	dupDetectBegin(len(songs))
	defer dupDetectFinish()
	for i := 0; i < len(songs); i++ {
		s := songs[i]
		rawArtist := strings.TrimSpace(s.Artist)
		ver := dupParseVersion(s.Title, s.Album)
		artistKey := normKey(rawArtist)
		if isUnknown(rawArtist) {
			artistKey = "__unknown__"
		}
		// 同歌手 + 去掉版本后缀后的基础歌名进入候选桶，再由指纹区分是否同一录音。
		if !isUnknown(rawArtist) && ver.BaseTitle != "" {
			k := normKey(rawArtist) + "|" + normKey(ver.BaseTitle)
			trackGroups[k] = append(trackGroups[k], s)
		}
		album := normKey(s.Album)
		if album != "" {
			ak := artistKey + "|" + album
			albumGroups[ak] = append(albumGroups[ak], s)
		}
		if i%256 == 255 || i == len(songs)-1 {
			dupDetectUpdate(i + 1)
		}
	}
	// 先收集需要指纹校验的候选歌曲。
	bucketKeys := make([]string, 0, len(trackGroups))
	for k := range trackGroups {
		bucketKeys = append(bucketKeys, k)
	}
	sort.Strings(bucketKeys)
	candMap := map[string]Song{}
	for _, k := range bucketKeys {
		list := trackGroups[k]
		if len(list) <= 1 {
			continue
		}
		for _, s := range list {
			candMap[s.Path] = s
		}
	}
	candPaths := make([]string, 0, len(candMap))
	for p := range candMap {
		candPaths = append(candPaths, p)
	}
	sort.Strings(candPaths)

	fpEnabled := dupFingerprintAvailable()
	fps := map[string]fingerprint.Fingerprint{}
	fingerprintTotal := len(candPaths)
	if !fpEnabled {
		fingerprintTotal = 0
	}
	dupDetectFingerprintBegin(fingerprintTotal)
	if fpEnabled {
		missingPaths := make([]string, 0)
		fpCached := 0
		for _, p := range candPaths {
			s := candMap[p]
			if fp, ok := dupLoadCachedFingerprint(a.DB, p, s.MTime, s.Size); ok {
				fps[p] = fp
				fpCached++
			} else {
				missingPaths = append(missingPaths, p)
			}
		}
		if len(missingPaths) == 0 {
			dupDetectFingerprintUpdate(len(candPaths), fpCached)
		} else {
			// 后台静默采集尚未完成：进入指纹采集阶段并实时更新进度。
			dupDetectFingerprintUpdate(fpCached, fpCached)
			fpDone := fpCached
			for _, p := range missingPaths {
				s := candMap[p]
				if fp, fromCache, ok := fingerprintComputeShared(a, s); ok {
					fps[p] = fp
					if fromCache {
						fpCached++
					}
				}
				fpDone++
				if fpDone%8 == 0 || fpDone == len(candPaths) {
					dupDetectFingerprintUpdate(fpDone, fpCached)
				}
			}
		}
	}

	// 专辑组先选保留目录，再据此约束歌曲组的保留项，保证两套推荐不冲突：
	// 若歌曲副本位于所属重复专辑的保留目录中，优先保留该目录内的最佳副本，
	// 其余非保留目录的文件统一推荐删除。
	albums := []dupGroup{}
	albumKeepByPath := map[string]string{}
	for k, list := range albumGroups {
		// Same album name by same artist across different folders is treated as duplicate album.
		if len(list) <= 1 {
			continue
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
		dirs := map[string]bool{}
		for _, s := range list {
			dirs[filepath.Dir(s.Path)] = true
		}
		if len(dirs) < 2 {
			continue
		}
		briefs := make([]SongBrief, 0, len(list))
		for _, s := range list {
			briefs = append(briefs, songBrief(s))
		}
		keepDir := dupPickAlbumKeepDir(briefs, mode)
		if keepDir == "" {
			continue
		}
		recDelete := []string{}
		for _, s := range list {
			albumKeepByPath[s.Path] = keepDir
			if filepath.Dir(s.Path) != keepDir {
				recDelete = append(recDelete, s.Path)
			}
		}
		albums = append(albums, dupGroup{Kind: "album", Key: k, Songs: briefs, KeepDir: keepDir, Delete: recDelete})
	}
	sort.Slice(albums, func(i, j int) bool {
		if len(albums[i].Songs) != len(albums[j].Songs) {
			return len(albums[i].Songs) > len(albums[j].Songs)
		}
		return albums[i].Key < albums[j].Key
	})

	tracks := []dupGroup{}
	versions := []dupGroup{}
	for _, k := range bucketKeys {
		list := trackGroups[k]
		if len(list) <= 1 {
			continue
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
		briefs := make([]SongBrief, 0, len(list))
		idxByPath := map[string]int{}
		paths := make([]string, 0, len(list))
		allFP := fpEnabled
		for _, s := range list {
			ver := dupParseVersion(s.Title, s.Album)
			br := songBrief(s)
			br.VersionLabel = ver.Label
			idxByPath[s.Path] = len(briefs)
			briefs = append(briefs, br)
			paths = append(paths, s.Path)
			if _, ok := fps[s.Path]; !ok {
				allFP = false
			}
		}
		var clusters [][]string
		scores := map[string]float64{}
		if allFP {
			clusters, scores = dupClusterRecordings(paths, fps)
		} else {
			// 指纹不可用/部分计算失败：若元数据已标注不同版本（如 Live 与录音室），
			// 无法校验时按「未校验的疑似版本组」处理，不自动推荐删除。
			labels := map[string]bool{}
			hasUnlabeled := false
			for _, br := range briefs {
				if br.VersionLabel != "" {
					labels[br.VersionLabel] = true
				} else {
					hasUnlabeled = true
				}
			}
			if len(labels) > 1 || (len(labels) > 0 && hasUnlabeled) {
				labelCluster := map[string]int{}
				for i := range briefs {
					lb := briefs[i].VersionLabel
					if lb == "" {
						lb = "未标注"
						briefs[i].VersionLabel = lb
					}
					cid, ok := labelCluster[lb]
					if !ok {
						cid = len(labelCluster) + 1
						labelCluster[lb] = cid
					}
					briefs[i].Cluster = cid
				}
				versions = append(versions, dupGroup{
					Kind: "version", Key: k, Songs: briefs,
					Verification: "unverified",
					Reason:       "未能计算音频指纹，仅依据版本标签识别到多个版本，未自动推荐删除",
				})
				continue
			}
			// 无版本标签差异：回退到既有元数据分组行为。
			clusters = [][]string{paths}
		}
		if len(clusters) <= 1 {
			for p, sc := range scores {
				if idx, ok := idxByPath[p]; ok {
					briefs[idx].FingerprintScore = dupRoundScore(sc)
				}
			}
			bestPath := dupPickTrackKeep(briefs, mode, albumKeepByPath)
			recDelete := []string{}
			for _, s := range list {
				if s.Path != bestPath {
					recDelete = append(recDelete, s.Path)
				}
			}
			tracks = append(tracks, dupGroup{Kind: "track", Key: k, Songs: briefs, Keep: bestPath, Delete: recDelete})
			continue
		}
		// 同一首歌存在多个不同录音（如现场版与录音室版）：单独分组，不推荐删除。
		usedLabels := map[string]int{}
		for ci, cl := range clusters {
			label := ""
			for _, p := range cl {
				if idx, ok := idxByPath[p]; ok && briefs[idx].VersionLabel != "" {
					label = briefs[idx].VersionLabel
					break
				}
			}
			if label == "" {
				label = dupVersionFallbackLabel(ci)
			}
			usedLabels[label]++
			if usedLabels[label] > 1 {
				label = fmt.Sprintf("%s #%d", label, usedLabels[label])
			}
			for _, p := range cl {
				idx := idxByPath[p]
				briefs[idx].Cluster = ci + 1
				briefs[idx].VersionLabel = label
				if sc, ok := scores[p]; ok {
					briefs[idx].FingerprintScore = dupRoundScore(sc)
				}
			}
		}
		versions = append(versions, dupGroup{
			Kind: "version", Key: k, Songs: briefs,
			Verification: "fingerprint",
			Reason:       fmt.Sprintf("检测到 %d 个不同录音版本，未自动推荐删除", len(clusters)),
		})
	}
	sort.Slice(tracks, func(i, j int) bool {
		if len(tracks[i].Songs) != len(tracks[j].Songs) {
			return len(tracks[i].Songs) > len(tracks[j].Songs)
		}
		return tracks[i].Key < tracks[j].Key
	})
	sort.Slice(versions, func(i, j int) bool {
		if len(versions[i].Songs) != len(versions[j].Songs) {
			return len(versions[i].Songs) > len(versions[j].Songs)
		}
		return versions[i].Key < versions[j].Key
	})
	groups := append(append(tracks, versions...), albums...)
	// 全量结果缓存在内存中：明细分页从这里读取，「移入回收站」基于缓存执行全部推荐项。
	dupCacheSet(groups, mode)
	return map[string]any{
		"ok": true, "priority": mode,
		"track_total": len(tracks), "album_total": len(albums), "version_total": len(versions),
		"summary": dupSummarize(groups),
	}
}

// dupGroup 重复检测的统一分组（歌曲组/专辑组/疑似版本组），供内存缓存、分页明细与批量删除共用。
type dupGroup struct {
	Kind         string      `json:"kind"`                   // track=重复歌曲组 / version=疑似同曲不同版本 / album=重复专辑组
	Key          string      `json:"key"`                    // 分组键（归一化歌手+歌名 / 歌手+专辑）
	Songs        []SongBrief `json:"songs"`                  // 组内歌曲（按路径排序）
	Keep         string      `json:"keep,omitempty"`         // 歌曲组：推荐保留的文件路径
	KeepDir      string      `json:"keep_dir,omitempty"`     // 专辑组：推荐保留的目录
	Delete       []string    `json:"delete,omitempty"`       // 推荐删除的文件路径
	Verification string      `json:"verification,omitempty"` // 版本组：fingerprint/unverified
	Reason       string      `json:"reason,omitempty"`       // 版本组：未自动推荐的原因
}

// dupSummary 重复检测统计概览（基于全量分组计算）。
type dupSummary struct {
	TrackGroups     int   `json:"track_groups"`
	TrackSongs      int   `json:"track_songs"`
	TrackDelete     int   `json:"track_delete"`
	TrackDeleteSize int64 `json:"track_delete_size"`
	VersionGroups   int   `json:"version_groups"`
	VersionSongs    int   `json:"version_songs"`
	AlbumGroups     int   `json:"album_groups"`
	AlbumSongs      int   `json:"album_songs"`
	AlbumDelete     int   `json:"album_delete"`
	AlbumDeleteSize int64 `json:"album_delete_size"`
	Recommended     int   `json:"recommended_delete"` // 去重后的推荐删除路径数（排除推荐保留项）
}

// dupCache 重复检测结果的内存缓存：检测完成后保存全量分组，
// 明细分页按页读取，「移入回收站」直接基于缓存执行全部推荐删除。
type dupCache struct {
	mu           sync.Mutex
	built        bool
	mode         string
	groups       []dupGroup
	trackTotal   int
	albumTotal   int
	versionTotal int
}

var dupCacheStore = &dupCache{}

func dupCacheSet(groups []dupGroup, mode string) {
	dupCacheStore.mu.Lock()
	defer dupCacheStore.mu.Unlock()
	tt, at, vt := 0, 0, 0
	for _, g := range groups {
		switch g.Kind {
		case "track":
			tt++
		case "version":
			vt++
		default:
			at++
		}
	}
	dupCacheStore.built = true
	dupCacheStore.mode = mode
	dupCacheStore.groups = groups
	dupCacheStore.trackTotal = tt
	dupCacheStore.albumTotal = at
	dupCacheStore.versionTotal = vt
}

// dupCacheGet 返回缓存副本；未执行过检测（缓存为空）时 ok=false。
func dupCacheGet() ([]dupGroup, string, int, int, bool) {
	dupCacheStore.mu.Lock()
	defer dupCacheStore.mu.Unlock()
	if !dupCacheStore.built {
		return nil, "", 0, 0, false
	}
	return append([]dupGroup(nil), dupCacheStore.groups...), dupCacheStore.mode, dupCacheStore.trackTotal, dupCacheStore.albumTotal, true
}

// dupCacheVersionTotal 返回缓存中的疑似版本组数量。
func dupCacheVersionTotal() int {
	dupCacheStore.mu.Lock()
	defer dupCacheStore.mu.Unlock()
	if !dupCacheStore.built {
		return 0
	}
	return dupCacheStore.versionTotal
}

// dupCacheRemovePaths 文件移入回收站后同步维护重复检测缓存：
// 从分组中移除对应歌曲，并基于当前保留策略重新计算 Keep/KeepDir/Delete，
// 不再构成重复的分组整体剔除，避免残留过期推荐项。
func dupCacheRemovePaths(paths []string) {
	if len(paths) == 0 {
		return
	}
	dupCacheStore.mu.Lock()
	defer dupCacheStore.mu.Unlock()
	if !dupCacheStore.built {
		return
	}
	del := map[string]bool{}
	for _, p := range paths {
		if p != "" {
			del[p] = true
		}
	}
	type leftoverGroup struct {
		kind  string
		songs []SongBrief
		orig  dupGroup
	}
	leftovers := make([]leftoverGroup, 0, len(dupCacheStore.groups))
	for _, g := range dupCacheStore.groups {
		songs := make([]SongBrief, 0, len(g.Songs))
		for _, s := range g.Songs {
			if !del[s.Path] {
				songs = append(songs, s)
			}
		}
		leftovers = append(leftovers, leftoverGroup{kind: g.Kind, songs: songs, orig: g})
	}
	// 先重算重复专辑组，得到新的保留目录映射。
	albumKeepByPath := map[string]string{}
	albumUpdates := map[int]dupGroup{}
	at := 0
	vt := 0
	for i, lg := range leftovers {
		if lg.kind != "album" {
			continue
		}
		if len(lg.songs) <= 1 {
			continue
		}
		dirs := map[string]bool{}
		for _, s := range lg.songs {
			dirs[filepath.Dir(s.Path)] = true
		}
		if len(dirs) < 2 {
			continue
		}
		keepDir := dupPickAlbumKeepDir(lg.songs, modeOrDefault(dupCacheStore.mode))
		if keepDir == "" {
			continue
		}
		recDelete := []string{}
		for _, s := range lg.songs {
			albumKeepByPath[s.Path] = keepDir
			if filepath.Dir(s.Path) != keepDir {
				recDelete = append(recDelete, s.Path)
			}
		}
		g := lg.orig
		g.Songs = lg.songs
		g.KeepDir = keepDir
		g.Delete = recDelete
		albumUpdates[i] = g
		at++
	}
	// 再按专辑保留目录约束重算重复歌曲组。
	kept := make([]dupGroup, 0, len(leftovers))
	tt := 0
	for i, lg := range leftovers {
		if lg.kind == "version" {
			if len(lg.songs) < 2 {
				continue
			}
			g := lg.orig
			g.Songs = lg.songs
			kept = append(kept, g)
			vt++
			continue
		}
		if lg.kind == "album" {
			if g, ok := albumUpdates[i]; ok {
				kept = append(kept, g)
			}
			continue
		}
		if len(lg.songs) <= 1 {
			continue
		}
		keep := dupPickTrackKeep(lg.songs, modeOrDefault(dupCacheStore.mode), albumKeepByPath)
		if keep == "" {
			continue
		}
		recDelete := []string{}
		for _, s := range lg.songs {
			if s.Path != keep {
				recDelete = append(recDelete, s.Path)
			}
		}
		g := lg.orig
		g.Songs = lg.songs
		g.Keep = keep
		g.KeepDir = ""
		g.Delete = recDelete
		kept = append(kept, g)
		tt++
	}
	dupCacheStore.groups = kept
	dupCacheStore.trackTotal = tt
	dupCacheStore.albumTotal = at
	dupCacheStore.versionTotal = vt
}

func modeOrDefault(mode string) string {
	if mode == "" {
		return "quality"
	}
	return mode
}

// dupCacheClear 清空重复检测缓存（曲库结构变化后需重新检测）。
func dupCacheClear() {
	dupCacheStore.mu.Lock()
	defer dupCacheStore.mu.Unlock()
	dupCacheStore.built = false
	dupCacheStore.groups = nil
	dupCacheStore.mode = ""
	dupCacheStore.trackTotal = 0
	dupCacheStore.albumTotal = 0
	dupCacheStore.versionTotal = 0
}

// dupSummarize 基于全量分组计算统计概览（与前端旧版 dupComputeStats 口径一致）。
func dupSummarize(groups []dupGroup) dupSummary {
	var st dupSummary
	for _, g := range groups {
		sizes := map[string]int64{}
		for _, s := range g.Songs {
			sizes[s.Path] = s.Size
		}
		switch g.Kind {
		case "track":
			st.TrackGroups++
			st.TrackSongs += len(g.Songs)
			for _, d := range g.Delete {
				st.TrackDelete++
				st.TrackDeleteSize += sizes[d]
			}
			continue
		case "version":
			st.VersionGroups++
			st.VersionSongs += len(g.Songs)
			continue
		}
		st.AlbumGroups++
		st.AlbumSongs += len(g.Songs)
		for _, d := range g.Delete {
			st.AlbumDelete++
			st.AlbumDeleteSize += sizes[d]
		}
	}
	st.Recommended = len(dupRecommendedPaths(groups))
	return st
}

// dupRecommendedPaths 汇总全部推荐删除路径（去重，排除推荐保留项）。
// 专辑级推荐优先：专辑保留目录内的文件不删除；歌曲保留项若本身位于专辑推荐
// 删除列表中，则以专辑去重为准，不再单独保护，避免删除后专辑仍重复。
func dupRecommendedPaths(groups []dupGroup) []string {
	albumDelete := map[string]bool{}
	for _, g := range groups {
		if g.Kind == "album" {
			for _, d := range g.Delete {
				if d != "" {
					albumDelete[d] = true
				}
			}
		}
	}
	protected := map[string]bool{}
	for _, g := range groups {
		if g.Kind == "track" && g.Keep != "" && !albumDelete[g.Keep] {
			protected[g.Keep] = true
		}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, g := range groups {
		for _, d := range g.Delete {
			if d == "" || seen[d] || protected[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// dupDetailHandler 重复检测明细分页接口：从内存缓存按页返回全量分组。
// page 从 1 开始，page_size 默认 50（上限 200）；越界页码收敛到最后一页。
func dupDetailHandler(a *App, w http.ResponseWriter, req *http.Request) {
	page := 1
	if v := queryValue(req, "page"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			page = n
		}
	}
	pageSize := 50
	if v := queryValue(req, "page_size"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			pageSize = n
		}
	}
	if pageSize > 200 {
		pageSize = 200
	}
	groups, mode, trackTotal, albumTotal, ok := dupCacheGet()
	if !ok {
		sendError(w, 400, "重复检测结果缓存为空，请先运行检测（刷新）")
		return
	}
	pages := (len(groups) + pageSize - 1) / pageSize
	if pages < 1 {
		pages = 1
	}
	if page > pages {
		page = pages
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > len(groups) {
		end = len(groups)
	}
	sendJson(w, 200, map[string]any{
		"ok": true, "page": page, "page_size": pageSize,
		"total": len(groups), "track_total": trackTotal, "album_total": albumTotal,
		"version_total": dupCacheVersionTotal(),
		"priority":      mode, "groups": groups[start:end],
	})
}

// dupDeleteAllHandler 重复检测批量删除：对缓存中的全部推荐删除项一次性执行
// （不再受前端可见分组数量限制），完成后同步刷新缓存并返回新概览。
// permanent=1 时彻底删除（不进回收站、不可恢复）。
func dupDeleteAllHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	groups, _, _, _, ok := dupCacheGet()
	if !ok {
		sendError(w, 400, "重复检测结果缓存为空，请先运行检测（刷新）")
		return
	}
	paths := dupRecommendedPaths(groups)
	if len(paths) == 0 {
		sendError(w, 400, "没有可删除的重复文件，请刷新重新检测")
		return
	}
	permanent := queryValue(req, "permanent") == "1" || queryValue(req, "permanent") == "true"
	deleted, errorsList := deleteBatchCore(a, paths, permanent)
	dupCacheRemovePaths(deleted)
	// 基于最新缓存返回概览，前端可直接用于刷新统计视图。
	groups2, mode2, tt2, at2, ok2 := dupCacheGet()
	var st dupSummary
	if ok2 {
		st = dupSummarize(groups2)
	}
	sendJson(w, 200, map[string]any{
		"ok": true, "deleted": deleted, "errors": errorsList,
		"priority": mode2, "track_total": tt2, "album_total": at2,
		"version_total": dupCacheVersionTotal(), "summary": st,
	})
}
