package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
)

type ScoreWeights struct {
	Title  float64 `json:"title"`
	Artist float64 `json:"artist"`
	Cover  float64 `json:"cover"`
	Lyrics float64 `json:"lyrics"`
}

func defaultScoreWeights() ScoreWeights {
	return ScoreWeights{Title: 40, Artist: 30, Cover: 16, Lyrics: 14}
}

func (w ScoreWeights) total() float64 {
	return w.Title + w.Artist + w.Cover + w.Lyrics
}

func canonicalProviderIDs() []string {
	return []string{"qq", "kugou", "netease", "kuwo"}
}

func normalizeProviderIDs(list []string) []string {
	set := map[string]bool{}
	for _, p := range list {
		p = strings.ToLower(strings.TrimSpace(p))
		switch p {
		case "qq", "kugou", "netease", "kuwo":
			set[p] = true
		case "163":
			set["netease"] = true
		}
	}
	out := []string{}
	for _, p := range canonicalProviderIDs() {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

func sanitizeScoreWeights(w ScoreWeights) (ScoreWeights, error) {
	vals := []*float64{&w.Title, &w.Artist, &w.Cover, &w.Lyrics}
	for _, v := range vals {
		if math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 {
			return ScoreWeights{}, errors.New("权重必须为非负数字")
		}
		if *v > 10000 {
			return ScoreWeights{}, errors.New("权重数值不能超过 10000")
		}
	}
	if w.total() <= 0 {
		return ScoreWeights{}, errors.New("权重总和必须大于 0")
	}
	return w, nil
}

type AppSettings struct {
	Providers    []string     `json:"providers"`
	ScoreWeights ScoreWeights `json:"scoreWeights"`
	LibraryRoots []string     `json:"libraryRoots,omitempty"`
	// PreviewBitrate 播放压缩码率（kbps）。
	PreviewBitrate int `json:"previewBitrate,omitempty"`
	// TranscodeFormats 勾选需要转码为 MP3 预览流播放的格式。
	// nil 表示未设置（读取时回退默认列表），空列表表示全部格式直接输出。
	// JSON 标签不带 omitempty，以区分落盘时的 null 与 []。
	TranscodeFormats []string `json:"transcode_formats"`
	// HistoryRetentionDays 操作历史与回收站文件的自动清理保留期（天）。
	// 0 表示不自动清理；未落盘时回退默认值 30。
	HistoryRetentionDays int `json:"history_retention_days"`
	// DuplicatePriority 重复文件保留策略：quality（音质优先，默认）/ size / metadata。
	// 未落盘或非法时回退默认值。
	DuplicatePriority string `json:"duplicate_priority,omitempty"`
	// CleanupNotBefore 自动清理在此时间（Unix 秒）之前不执行。
	// 保存清理设置时置为 now+2 小时，避免误选保留期导致立即清理；
	// 0 表示无延迟。
	CleanupNotBefore int64 `json:"cleanup_not_before,omitempty"`
}

type storedAppSettings struct {
	Providers            []string      `json:"providers"`
	ScoreWeights         *ScoreWeights `json:"scoreWeights,omitempty"`
	LibraryRoots         []string      `json:"libraryRoots,omitempty"`
	PreviewBitrate       int           `json:"previewBitrate,omitempty"`
	TranscodeFormats     *[]string     `json:"transcode_formats,omitempty"`
	// 指针类型以区分「未设置」（nil → 回退默认 30 天）与
	// 「显式选择 0 天（不自动清理）」。
	HistoryRetentionDays *int `json:"history_retention_days,omitempty"`
	DuplicatePriority    string `json:"duplicate_priority,omitempty"`
	// CleanupNotBefore 自动清理延迟执行的截止时间（Unix 秒）。
	CleanupNotBefore int64 `json:"cleanup_not_before,omitempty"`
}

func loadStoredAppSettings(configPath string) (storedAppSettings, error) {
	var out storedAppSettings
	if strings.TrimSpace(configPath) == "" {
		return out, errors.New("empty settings path")
	}
	b, err := os.ReadFile(configPath)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return storedAppSettings{}, err
	}
	return out, nil
}

func saveAppSettingsFile(configPath string, s AppSettings) error {
	if strings.TrimSpace(configPath) == "" {
		return nil
	}
	if err := os.MkdirAll(path.Dir(configPath), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := configPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0600)
	if err := os.Rename(tmp, configPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (a *App) currentProviders() []string {
	if a == nil {
		return canonicalProviderIDs()
	}
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	out := append([]string{}, a.Settings.Providers...)
	return out
}

func (a *App) currentScoreWeights() ScoreWeights {
	if a == nil {
		return defaultScoreWeights()
	}
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	w := a.Settings.ScoreWeights
	if w.total() <= 0 {
		return defaultScoreWeights()
	}
	return w
}

const defaultPreviewBitrate = 96

var previewBitrateOptions = []int{64, 96, 128, 192}

func validPreviewBitrate(kbps int) bool {
	for _, o := range previewBitrateOptions {
		if kbps == o {
			return true
		}
	}
	return false
}

// defaultHistoryRetentionDays 操作历史与回收站文件的默认保留期（天）。
const defaultHistoryRetentionDays = 30

// cleanupSaveDelay 保存清理设置后延迟执行自动清理的时长，
// 避免误选保留期导致回收站文件被立即清理。
const cleanupSaveDelay = 2 * time.Hour

// defaultDuplicatePriority 重复文件保留的默认策略：音质优先。
const defaultDuplicatePriority = "quality"

// duplicatePriorityOptions 设置页可选的重复保留策略。
var duplicatePriorityOptions = []string{"quality", "size", "metadata"}

// duplicatePriorityLabels 策略的中文标签（设置页/提示文案用）。
var duplicatePriorityLabels = map[string]string{
	"quality":  "音质优先",
	"size":     "大小优先",
	"metadata": "元数据优先",
}

func validDuplicatePriority(p string) bool {
	for _, o := range duplicatePriorityOptions {
		if p == o {
			return true
		}
	}
	return false
}

// historyRetentionOptions 设置页可选的保留期（天），0 表示不自动清理。
var historyRetentionOptions = []int{0, 7, 15, 30, 90}

func validHistoryRetentionDays(days int) bool {
	for _, o := range historyRetentionOptions {
		if days == o {
			return true
		}
	}
	return false
}

// currentHistoryRetentionDays 返回当前保留期天数；非法值回退默认。
func (a *App) currentHistoryRetentionDays() int {
	if a == nil {
		return defaultHistoryRetentionDays
	}
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	d := a.Settings.HistoryRetentionDays
	if !validHistoryRetentionDays(d) {
		return defaultHistoryRetentionDays
	}
	return d
}

// saveHistoryRetention 校验并持久化操作历史自动清理保留期。
func (a *App) saveHistoryRetention(days int) error {
	if !validHistoryRetentionDays(days) {
		return fmt.Errorf("无效的保留期，可选值：0（不自动清理）/ 7 / 15 / 30 / 90 天")
	}
	settingsPath := a.settingsPath
	if strings.TrimSpace(settingsPath) == "" {
		settingsPath = path.Join(a.DataDir, "settings.json")
	}
	a.settingsMu.RLock()
	s := AppSettings{
		Providers:            append([]string{}, a.Settings.Providers...),
		ScoreWeights:         a.Settings.ScoreWeights,
		LibraryRoots:         append([]string{}, a.Settings.LibraryRoots...),
		PreviewBitrate:       a.Settings.PreviewBitrate,
		TranscodeFormats:     cloneTranscodeFormats(a.Settings.TranscodeFormats),
		HistoryRetentionDays: a.Settings.HistoryRetentionDays,
		DuplicatePriority:    a.Settings.DuplicatePriority,
	}
	a.settingsMu.RUnlock()
	s.HistoryRetentionDays = days
	// 保存后延迟两小时再执行清理，避免误选保留期导致立即清理。
	s.CleanupNotBefore = time.Now().Add(cleanupSaveDelay).Unix()
	if err := saveAppSettingsFile(settingsPath, s); err != nil {
		return err
	}
	a.settingsMu.Lock()
	a.Settings.HistoryRetentionDays = days
	a.Settings.CleanupNotBefore = s.CleanupNotBefore
	a.settingsMu.Unlock()
	return nil
}

// audioFormatOptions 设置界面可选的音频格式（与 supportedFormat 保持一致）。
var audioFormatOptions = []string{"mp3", "flac", "ogg", "m4a", "wav", "dsf", "dff", "ape", "wma", "aiff"}

// defaultTranscodeFormats 默认勾选转码的格式：浏览器无法直接播放的无损/特殊格式。
func defaultTranscodeFormats() []string {
	return []string{"flac", "dsf", "dff", "ape", "wma", "aiff"}
}

func validAudioFormat(f string) bool {
	for _, o := range audioFormatOptions {
		if f == o {
			return true
		}
	}
	return false
}

// normalizeTranscodeFormats 清洗转码格式列表：小写、去重、过滤非法值，并按固定顺序输出。
// 输入为空时返回非 nil 的空列表，用于保留「全部直接输出」与「未设置」的区别。
func normalizeTranscodeFormats(list []string) []string {
	seen := map[string]bool{}
	for _, f := range list {
		f = strings.ToLower(strings.TrimSpace(f))
		if f == "" || !validAudioFormat(f) {
			continue
		}
		seen[f] = true
	}
	out := []string{}
	for _, f := range audioFormatOptions {
		if seen[f] {
			out = append(out, f)
		}
	}
	return out
}

// cloneTranscodeFormats 复制转码格式列表并保留 nil / 空列表的区别。
func cloneTranscodeFormats(s []string) []string {
	if s == nil {
		return nil
	}
	return append([]string{}, s...)
}

// currentPreviewBitrate 返回当前播放压缩码率（kbps），未配置时回退到默认值。
func (a *App) currentPreviewBitrate() int {
	if a == nil {
		return defaultPreviewBitrate
	}
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	b := a.Settings.PreviewBitrate
	if b <= 0 {
		return defaultPreviewBitrate
	}
	return b
}

// currentDuplicatePriority 返回当前重复保留策略；未设置/非法时回退默认（音质优先）。
func (a *App) currentDuplicatePriority() string {
	if a == nil {
		return defaultDuplicatePriority
	}
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	p := a.Settings.DuplicatePriority
	if !validDuplicatePriority(p) {
		return defaultDuplicatePriority
	}
	return p
}

// currentTranscodeFormats 返回勾选转码播放的格式副本；未设置时回退到默认列表。
func (a *App) currentTranscodeFormats() []string {
	if a == nil {
		return defaultTranscodeFormats()
	}
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	f := a.Settings.TranscodeFormats
	if f == nil {
		return defaultTranscodeFormats()
	}
	return append([]string{}, f...)
}

func (a *App) settingsSnapshot() AppSettings {
	if a == nil {
		return AppSettings{Providers: canonicalProviderIDs(), ScoreWeights: defaultScoreWeights(), PreviewBitrate: defaultPreviewBitrate, TranscodeFormats: defaultTranscodeFormats(), HistoryRetentionDays: defaultHistoryRetentionDays, DuplicatePriority: defaultDuplicatePriority}
	}
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	providers := append([]string{}, a.Settings.Providers...)
	weights := a.Settings.ScoreWeights
	libraryRoots := append([]string{}, a.Settings.LibraryRoots...)
	bitrate := a.Settings.PreviewBitrate
	formats := cloneTranscodeFormats(a.Settings.TranscodeFormats)
	retention := a.Settings.HistoryRetentionDays
	priority := a.Settings.DuplicatePriority
	cleanupNotBefore := a.Settings.CleanupNotBefore
	if weights.total() <= 0 {
		weights = defaultScoreWeights()
	}
	if bitrate <= 0 {
		bitrate = defaultPreviewBitrate
	}
	if formats == nil {
		formats = defaultTranscodeFormats()
	}
	if !validHistoryRetentionDays(retention) {
		retention = defaultHistoryRetentionDays
	}
	if !validDuplicatePriority(priority) {
		priority = defaultDuplicatePriority
	}
	return AppSettings{Providers: providers, ScoreWeights: weights, LibraryRoots: libraryRoots, PreviewBitrate: bitrate, TranscodeFormats: formats, HistoryRetentionDays: retention, DuplicatePriority: priority, CleanupNotBefore: cleanupNotBefore}
}

// currentLibraryRoots 返回运行中的音乐库根目录副本。
func (a *App) currentLibraryRoots() []string {
	if a == nil {
		return nil
	}
	return append([]string{}, a.Roots...)
}

func (a *App) saveAppSettings(providers []string, weights ScoreWeights) error {
	norm := normalizeProviderIDs(providers)
	if len(norm) == 0 {
		return errors.New("至少启用一个刮削数据库")
	}
	w, err := sanitizeScoreWeights(weights)
	if err != nil {
		return err
	}
	settingsPath := a.settingsPath
	if strings.TrimSpace(settingsPath) == "" {
		settingsPath = path.Join(a.DataDir, "settings.json")
	}
	a.settingsMu.RLock()
	libraryRoots := append([]string{}, a.Settings.LibraryRoots...)
	bitrate := a.Settings.PreviewBitrate
	formats := cloneTranscodeFormats(a.Settings.TranscodeFormats)
	retention := a.Settings.HistoryRetentionDays
	priority := a.Settings.DuplicatePriority
	cleanupNotBefore := a.Settings.CleanupNotBefore
	a.settingsMu.RUnlock()
	s := AppSettings{Providers: norm, ScoreWeights: w, LibraryRoots: libraryRoots, PreviewBitrate: bitrate, TranscodeFormats: formats, HistoryRetentionDays: retention, DuplicatePriority: priority, CleanupNotBefore: cleanupNotBefore}
	if err := saveAppSettingsFile(settingsPath, s); err != nil {
		return err
	}
	a.settingsMu.Lock()
	a.Settings = s
	a.settingsMu.Unlock()
	return nil
}

// saveAudioSettings 校验并持久化播放码率、转码格式与重复保留策略（至少提供一个字段）。
// formatsProvided 为 true 时允许保存空列表，表示所有格式直接输出不转码。
// priority 为空时保持现有策略不变；非空时必须合法。
func (a *App) saveAudioSettings(bitrate int, formats []string, formatsProvided bool, priority string) error {
	if bitrate <= 0 && !formatsProvided && priority == "" {
		return errors.New("请至少提供播放码率、转码格式或重复保留策略")
	}
	if bitrate > 0 && !validPreviewBitrate(bitrate) {
		return errors.New("无效的播放码率，可选值：64 / 96 / 128 / 192")
	}
	if priority != "" && !validDuplicatePriority(priority) {
		return errors.New("无效的重复保留策略，可选值：quality（音质优先）/ size（大小优先）/ metadata（元数据优先）")
	}
	settingsPath := a.settingsPath
	if strings.TrimSpace(settingsPath) == "" {
		settingsPath = path.Join(a.DataDir, "settings.json")
	}
	a.settingsMu.RLock()
	s := AppSettings{
		Providers:            append([]string{}, a.Settings.Providers...),
		ScoreWeights:         a.Settings.ScoreWeights,
		LibraryRoots:         append([]string{}, a.Settings.LibraryRoots...),
		PreviewBitrate:       a.Settings.PreviewBitrate,
		TranscodeFormats:     cloneTranscodeFormats(a.Settings.TranscodeFormats),
		HistoryRetentionDays: a.Settings.HistoryRetentionDays,
		DuplicatePriority:    a.Settings.DuplicatePriority,
		CleanupNotBefore:     a.Settings.CleanupNotBefore,
	}
	a.settingsMu.RUnlock()
	if bitrate > 0 {
		s.PreviewBitrate = bitrate
	}
	if formatsProvided {
		s.TranscodeFormats = normalizeTranscodeFormats(formats)
	}
	if priority != "" {
		s.DuplicatePriority = priority
	}
	if err := saveAppSettingsFile(settingsPath, s); err != nil {
		return err
	}
	a.settingsMu.Lock()
	a.Settings = s
	a.settingsMu.Unlock()
	return nil
}

func settingsResponse(a *App) map[string]any {
	snap := a.settingsSnapshot()
	available := []map[string]string{}
	for _, id := range canonicalProviderIDs() {
		available = append(available, map[string]string{
			"id":    id,
			"label": providerLabel(id),
		})
	}
	return map[string]any{
		"providers":                 snap.Providers,
		"available_providers":       available,
		"score_weights":             snap.ScoreWeights,
		"library_roots":             a.currentLibraryRoots(),
		"preview_bitrate":           snap.PreviewBitrate,
		"preview_bitrate_options":   previewBitrateOptions,
		"transcode_formats":         snap.TranscodeFormats,
		"transcode_format_options":  audioFormatOptions,
		"history_retention_days":    snap.HistoryRetentionDays,
		"history_retention_options": historyRetentionOptions,
		"duplicate_priority":        snap.DuplicatePriority,
		"duplicate_priority_options": duplicatePriorityOptions,
		"duplicate_priority_labels":  duplicatePriorityLabels,
		"defaults": map[string]any{
			"providers":              canonicalProviderIDs(),
			"score_weights":          defaultScoreWeights(),
			"preview_bitrate":        defaultPreviewBitrate,
			"transcode_formats":      defaultTranscodeFormats(),
			"history_retention_days": defaultHistoryRetentionDays,
			"duplicate_priority":     defaultDuplicatePriority,
		},
	}
}

func settingsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet {
		sendJson(w, 200, settingsResponse(a))
		return
	}
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	var body struct {
		Providers    []string     `json:"providers"`
		ScoreWeights ScoreWeights `json:"score_weights"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	if body.Providers == nil {
		body.Providers = a.currentProviders()
	}
	if body.ScoreWeights.total() <= 0 {
		sendError(w, 400, "权重总和必须大于 0")
		return
	}
	if err := a.saveAppSettings(body.Providers, body.ScoreWeights); err != nil {
		sendError(w, 400, err.Error())
		return
	}
	sendJson(w, 200, settingsResponse(a))
}

// audioSettingsHandler 提供播放码率与转码格式的读取与保存（独立于刮削设置，避免相互覆盖）。
func audioSettingsHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet {
		sendJson(w, 200, map[string]any{
			"preview_bitrate":           a.currentPreviewBitrate(),
			"preview_bitrate_options":   previewBitrateOptions,
			"transcode_formats":         a.currentTranscodeFormats(),
			"transcode_format_options":  audioFormatOptions,
			"duplicate_priority":        a.currentDuplicatePriority(),
			"duplicate_priority_options": duplicatePriorityOptions,
			"duplicate_priority_labels":  duplicatePriorityLabels,
		})
		return
	}
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	var body struct {
		PreviewBitrate    int      `json:"preview_bitrate"`
		TranscodeFormats  []string `json:"transcode_formats"`
		DuplicatePriority string   `json:"duplicate_priority"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	if err := a.saveAudioSettings(body.PreviewBitrate, body.TranscodeFormats, body.TranscodeFormats != nil, body.DuplicatePriority); err != nil {
		sendError(w, 400, err.Error())
		return
	}
	sendJson(w, 200, map[string]any{
		"ok":                 true,
		"preview_bitrate":    a.currentPreviewBitrate(),
		"transcode_formats":  a.currentTranscodeFormats(),
		"duplicate_priority": a.currentDuplicatePriority(),
	})
}

// historyRetentionResponse 组装「操作历史自动清理」设置的响应内容。
func historyRetentionResponse(a *App) map[string]any {
	retention := a.currentHistoryRetentionDays()
	opCount := 0
	if a.DB != nil {
		if n, err := dbCountOperations(a.DB); err == nil {
			opCount = n
		}
	}
	trashFiles, trashBytes := trashTotals(a)
	return map[string]any{
		"ok":                      true,
		"history_retention_days":  retention,
		"history_retention_options": historyRetentionOptions,
		"history_retention_labels": map[string]string{
			"0":  "不自动清理",
			"7":  "7 天",
			"15": "15 天",
			"30": "30 天",
			"90": "90 天",
		},
		"operations_count": opCount,
		"trash_files":      trashFiles,
		"trash_bytes":      trashBytes,
	}
}

// historyRetentionHandler 处理 GET/POST /api/settings/history：
// 读取与保存「操作历史自动清理」保留期（同时作用于回收站文件清理）。
func historyRetentionHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet {
		sendJson(w, 200, historyRetentionResponse(a))
		return
	}
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	var body struct {
		HistoryRetentionDays int `json:"history_retention_days"`
	}
	if err := fnReadJSONBody(req, &body); err != nil {
		sendError(w, 400, "请求体格式错误")
		return
	}
	if err := a.saveHistoryRetention(body.HistoryRetentionDays); err != nil {
		sendError(w, 400, err.Error())
		return
	}
	logApp("操作历史自动清理保留期更新为 %d 天", body.HistoryRetentionDays)
	sendJson(w, 200, historyRetentionResponse(a))
}
