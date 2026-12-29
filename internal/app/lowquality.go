package app

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	lqCodeLowBitrate    = "low_bitrate"
	lqCodeLowSampleRate = "low_sample_rate"
	lqCodeWorseQuality  = "worse_quality"
	lqCodeShortDuration = "short_duration"
	lqCodeDJ            = "dj"
	lqCodeMedley        = "medley"
	lqCodeRemix         = "remix"
	lqCodeLive          = "live"
	lqCodeInstrumental  = "instrumental"
	lqCodeAcoustic      = "acoustic"
	lqCodeCover         = "cover"
	lqCodeDemo          = "demo"
	lqCodeEdit          = "edit"
)

type lowQualityFilterOption struct {
	Code        string `json:"code"`
	Label       string `json:"label"`
	Group       string `json:"group"` // quality=音质/时长，version=版本类型
	Description string `json:"description"`
	Default     bool   `json:"default"`
}

var lowQualityFilterOptions = []lowQualityFilterOption{
	{Code: lqCodeLowBitrate, Label: "低码率", Group: "quality", Description: "有损格式推算码率低于 128 kbps", Default: true},
	{Code: lqCodeLowSampleRate, Label: "低采样率", Group: "quality", Description: "采样率低于 32 kHz", Default: true},
	{Code: lqCodeWorseQuality, Label: "同曲音质较差", Group: "quality", Description: "同歌手、同歌名存在格式/采样率/位深/码率明显更佳的版本", Default: true},
	{Code: lqCodeShortDuration, Label: "时长过短", Group: "quality", Description: "时长低于 60 秒，或比同曲最长版本短 30% 以上", Default: true},
	{Code: lqCodeDJ, Label: "DJ版", Group: "version", Description: "标题/专辑含 DJ、DJ版、DJ舞曲、舞曲版、慢摇、电音版", Default: true},
	{Code: lqCodeMedley, Label: "串烧", Group: "version", Description: "标题/专辑含 串烧、联唱、连播、Medley、Mashup、Megamix", Default: true},
	{Code: lqCodeRemix, Label: "Remix/混音", Group: "version", Description: "标题/专辑含 Remix、混音、Bootleg", Default: false},
	{Code: lqCodeLive, Label: "现场版", Group: "version", Description: "标题/专辑含 Live、现场、演唱会、Unplugged", Default: false},
	{Code: lqCodeInstrumental, Label: "伴奏/纯音乐", Group: "version", Description: "标题/专辑含 伴奏、纯音乐、Instrumental、Karaoke、KTV、消音", Default: false},
	{Code: lqCodeAcoustic, Label: "原声/吉他/钢琴版", Group: "version", Description: "标题/专辑含 Acoustic、木吉他、吉他版、钢琴版", Default: false},
	{Code: lqCodeCover, Label: "翻唱", Group: "version", Description: "标题/专辑含 Cover、翻唱", Default: false},
	{Code: lqCodeDemo, Label: "Demo/小样/试听", Group: "version", Description: "标题/专辑含 Demo、小样、试听", Default: false},
	{Code: lqCodeEdit, Label: "剪辑版/片段", Group: "version", Description: "标题/专辑含 Radio Edit、Short Version、TV Size、剪辑版、片段", Default: false},
}

var defaultLowQualityFilters = func() []string {
	out := make([]string, 0, len(lowQualityFilterOptions))
	for _, o := range lowQualityFilterOptions {
		if o.Default {
			out = append(out, o.Code)
		}
	}
	return out
}()

func validLowQualityCode(code string) bool {
	for _, o := range lowQualityFilterOptions {
		if o.Code == code {
			return true
		}
	}
	return false
}

func lowQualityFilterLabel(code string) string {
	for _, o := range lowQualityFilterOptions {
		if o.Code == code {
			return o.Label
		}
	}
	return code
}

func cloneStringSlice(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

// normalizeLowQualityFilters 去重并按固定顺序排列；忽略未知 code（用于读取旧配置）。
func normalizeLowQualityFilters(filters []string) []string {
	set := map[string]bool{}
	for _, f := range filters {
		f = strings.TrimSpace(f)
		if validLowQualityCode(f) {
			set[f] = true
		}
	}
	out := make([]string, 0, len(set))
	for _, o := range lowQualityFilterOptions {
		if set[o.Code] {
			out = append(out, o.Code)
		}
	}
	return out
}

func validateLowQualityFilters(filters []string) error {
	for _, f := range filters {
		if !validLowQualityCode(strings.TrimSpace(f)) {
			return fmt.Errorf("无效的低质识别选项: %s", f)
		}
	}
	return nil
}

type lowQualityReason struct {
	Code   string `json:"code"`
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

type lowQualityItem struct {
	Path         string             `json:"path"`
	Title        string             `json:"title"`
	Artist       string             `json:"artist"`
	Album        string             `json:"album"`
	Year         string             `json:"year"`
	Track        string             `json:"track"`
	Disc         string             `json:"disc"`
	Duration     float64            `json:"duration"`
	Format       string             `json:"format"`
	Size         int64              `json:"size"`
	BitrateKbps  int                `json:"bitrate_kbps,omitempty"`
	SampleRate   int                `json:"sample_rate,omitempty"`
	BitDepth     int                `json:"bit_depth,omitempty"`
	VersionLabel string             `json:"version_label,omitempty"`
	Reasons      []lowQualityReason `json:"reasons"`
}

type lowQualitySummary struct {
	TotalSongs int            `json:"total_songs"`
	TotalBytes int64          `json:"total_bytes"`
	Counts     map[string]int `json:"counts"`
}

type lowQualityResult struct {
	Items   []lowQualityItem
	Summary lowQualitySummary
}

func formatLQDuration(sec float64) string {
	total := int(math.Round(sec))
	if total < 0 {
		total = 0
	}
	return fmt.Sprintf("%d:%02d", total/60, total%60)
}

func lqQualityDesc(s Song) string {
	parts := []string{}
	if f := strings.ToUpper(strings.TrimSpace(s.Format)); f != "" {
		parts = append(parts, f)
	}
	if b := derivedBitrateKbps(s); b > 0 {
		parts = append(parts, fmt.Sprintf("%dkbps", b))
	}
	if s.SampleRate > 0 {
		parts = append(parts, fmt.Sprintf("%dHz", s.SampleRate))
	}
	if s.Duration > 0 {
		parts = append(parts, formatLQDuration(s.Duration))
	}
	if len(parts) == 0 {
		return "更佳版本"
	}
	return strings.Join(parts, " ")
}

// lowQualityAnalyze 根据现有索引字段扫描全库低质音频与版本标签歌曲。
func lowQualityAnalyze(a *App, filters []string) lowQualityResult {
	norm := normalizeLowQualityFilters(filters)
	enabled := make(map[string]bool, len(norm))
	for _, f := range norm {
		enabled[f] = true
	}
	songs := a.snapshotSongs()

	// 同歌手 + 基础歌名分组（未知歌手不参与相对音质/时长判断）。
	groups := map[string][]Song{}
	groupKeys := make([]string, 0)
	keyByPath := map[string]string{}
	for _, s := range songs {
		if isUnknown(s.Artist) {
			continue
		}
		ver := dupParseVersion(s.Title, s.Album)
		if ver.BaseTitle == "" {
			continue
		}
		k := normKey(s.Artist) + "|" + normKey(ver.BaseTitle)
		if _, ok := groups[k]; !ok {
			groupKeys = append(groupKeys, k)
		}
		groups[k] = append(groups[k], s)
		keyByPath[s.Path] = k
	}

	tagRuleByName := map[string]dupVersionTagRule{}
	for _, rule := range dupVersionTagRules {
		tagRuleByName[rule.name] = rule
	}

	items := make([]lowQualityItem, 0)
	counts := map[string]int{}
	var totalBytes int64
	for _, s := range songs {
		reasonsByCode := map[string]lowQualityReason{}
		addReason := func(code, detail string) {
			if !enabled[code] {
				return
			}
			if _, ok := reasonsByCode[code]; ok {
				return
			}
			reasonsByCode[code] = lowQualityReason{Code: code, Label: lowQualityFilterLabel(code), Detail: detail}
		}
		bitrate := derivedBitrateKbps(s)
		if enabled[lqCodeLowBitrate] && formatQualityTier(s.Format) == 1 && bitrate > 0 && bitrate < 128 {
			addReason(lqCodeLowBitrate, fmt.Sprintf("码率 %dkbps（<128kbps）", bitrate))
		}
		if enabled[lqCodeLowSampleRate] && s.SampleRate > 0 && s.SampleRate < 32000 {
			addReason(lqCodeLowSampleRate, fmt.Sprintf("采样率 %dHz（<32kHz）", s.SampleRate))
		}
		if key := keyByPath[s.Path]; key != "" {
			list := groups[key]
			var maxDuration float64
			var better *Song
			for i := range list {
				other := list[i]
				if other.Duration > maxDuration {
					maxDuration = other.Duration
				}
				if other.Path != s.Path {
					if wins, decided := qualityDecides(other, s); decided && wins && better == nil {
						cp := other
						better = &cp
					}
				}
			}
			if enabled[lqCodeWorseQuality] && better != nil {
				addReason(lqCodeWorseQuality, "同曲更佳版本："+lqQualityDesc(*better))
			}
			if enabled[lqCodeShortDuration] && s.Duration > 0 {
				absShort := s.Duration < 60
				relShort := maxDuration > 0 && s.Duration < maxDuration && s.Duration <= maxDuration*0.7
				if absShort || relShort {
					detail := fmt.Sprintf("时长 %s（<60秒）", formatLQDuration(s.Duration))
					if relShort {
						detail = fmt.Sprintf("时长 %s，同曲最长 %s（短于最长版本30%%以上）", formatLQDuration(s.Duration), formatLQDuration(maxDuration))
					}
					addReason(lqCodeShortDuration, detail)
				}
			}
		} else if enabled[lqCodeShortDuration] && s.Duration > 0 && s.Duration < 60 {
			addReason(lqCodeShortDuration, fmt.Sprintf("时长 %s（<60秒）", formatLQDuration(s.Duration)))
		}

		text := strings.TrimSpace(s.Title + " " + s.Album)
		if text != "" {
			for _, o := range lowQualityFilterOptions {
				if o.Group != "version" || !enabled[o.Code] {
					continue
				}
				rule, ok := tagRuleByName[o.Code]
				if !ok {
					continue
				}
				if m := rule.re.FindString(text); m != "" {
					addReason(o.Code, fmt.Sprintf("标题/专辑匹配「%s」", m))
				}
			}
		}

		if len(reasonsByCode) == 0 {
			continue
		}
		ordered := make([]lowQualityReason, 0, len(reasonsByCode))
		for _, o := range lowQualityFilterOptions {
			if r, ok := reasonsByCode[o.Code]; ok {
				ordered = append(ordered, r)
			}
		}
		item := lowQualityItem{
			Path: s.Path, Title: s.Title, Artist: s.Artist, Album: s.Album,
			Year: s.Year, Track: s.Track, Disc: s.Disc,
			Duration: s.Duration, Format: s.Format, Size: s.Size,
			BitrateKbps:  bitrate,
			VersionLabel: dupVersionLabelOfTags(dupVersionTagsOfText(text)),
			Reasons:      ordered,
		}
		if s.SampleRate > 0 {
			item.SampleRate = s.SampleRate
		}
		if s.BitDepth > 0 {
			item.BitDepth = s.BitDepth
		}
		items = append(items, item)
		for _, r := range ordered {
			counts[r.Code]++
		}
		totalBytes += s.Size
	}
	for _, code := range norm {
		if _, ok := counts[code]; !ok {
			counts[code] = 0
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if len(items[i].Reasons) != len(items[j].Reasons) {
			return len(items[i].Reasons) > len(items[j].Reasons)
		}
		if items[i].Size != items[j].Size {
			return items[i].Size > items[j].Size
		}
		return items[i].Path < items[j].Path
	})
	return lowQualityResult{
		Items: items,
		Summary: lowQualitySummary{
			TotalSongs: len(items),
			TotalBytes: totalBytes,
			Counts:     counts,
		},
	}
}

// lowQualityCache 保存最近一次扫描结果，明细分页与删除后同步维护使用。
type lowQualityCache struct {
	mu         sync.Mutex
	built      bool
	filters    []string
	items      []lowQualityItem
	counts     map[string]int
	totalBytes int64
	scannedAt  int64
}

var lowQualityCacheStore = &lowQualityCache{}

func lowQualityCacheSet(filters []string, res lowQualityResult) {
	lowQualityCacheStore.mu.Lock()
	defer lowQualityCacheStore.mu.Unlock()
	lowQualityCacheStore.built = true
	lowQualityCacheStore.filters = cloneStringSlice(filters)
	lowQualityCacheStore.items = append([]lowQualityItem(nil), res.Items...)
	lowQualityCacheStore.counts = make(map[string]int, len(res.Summary.Counts))
	for k, v := range res.Summary.Counts {
		lowQualityCacheStore.counts[k] = v
	}
	lowQualityCacheStore.totalBytes = res.Summary.TotalBytes
	lowQualityCacheStore.scannedAt = time.Now().Unix()
}

func lowQualityCacheGet() ([]lowQualityItem, map[string]int, int64, int64, bool) {
	lowQualityCacheStore.mu.Lock()
	defer lowQualityCacheStore.mu.Unlock()
	if !lowQualityCacheStore.built {
		return nil, nil, 0, 0, false
	}
	items := append([]lowQualityItem(nil), lowQualityCacheStore.items...)
	counts := make(map[string]int, len(lowQualityCacheStore.counts))
	for k, v := range lowQualityCacheStore.counts {
		counts[k] = v
	}
	return items, counts, lowQualityCacheStore.totalBytes, lowQualityCacheStore.scannedAt, true
}

func lowQualityCacheRemovePaths(paths []string) {
	if len(paths) == 0 {
		return
	}
	lowQualityCacheStore.mu.Lock()
	defer lowQualityCacheStore.mu.Unlock()
	if !lowQualityCacheStore.built {
		return
	}
	del := map[string]bool{}
	for _, p := range paths {
		if p != "" {
			del[p] = true
		}
	}
	kept := make([]lowQualityItem, 0, len(lowQualityCacheStore.items))
	counts := map[string]int{}
	var totalBytes int64
	for _, item := range lowQualityCacheStore.items {
		if del[item.Path] {
			continue
		}
		kept = append(kept, item)
		totalBytes += item.Size
		for _, r := range item.Reasons {
			counts[r.Code]++
		}
	}
	for _, f := range lowQualityCacheStore.filters {
		if _, ok := counts[f]; !ok {
			counts[f] = 0
		}
	}
	lowQualityCacheStore.items = kept
	lowQualityCacheStore.counts = counts
	lowQualityCacheStore.totalBytes = totalBytes
}

func lowQualityCacheClear() {
	lowQualityCacheStore.mu.Lock()
	defer lowQualityCacheStore.mu.Unlock()
	lowQualityCacheStore.built = false
	lowQualityCacheStore.filters = nil
	lowQualityCacheStore.items = nil
	lowQualityCacheStore.counts = nil
	lowQualityCacheStore.totalBytes = 0
	lowQualityCacheStore.scannedAt = 0
}

// GET /api/lowquality：按当前设置重新扫描并写入缓存。
func lowQualityScanHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if a == nil {
		sendError(w, 500, "应用未初始化")
		return
	}
	filters := a.currentLowQualityFilters()
	res := lowQualityAnalyze(a, filters)
	lowQualityCacheSet(filters, res)
	sendJson(w, 200, map[string]any{
		"ok":         true,
		"filters":    filters,
		"summary":    res.Summary,
		"total":      len(res.Items),
		"scanned_at": time.Now().Unix(),
	})
}

// GET /api/lowquality/detail?page=&page_size=&reason=
func lowQualityDetailHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		sendError(w, 405, "method not allowed")
		return
	}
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
	reason := strings.TrimSpace(queryValue(req, "reason"))
	if reason != "" && !validLowQualityCode(reason) {
		sendError(w, 400, "未知的筛选类型: "+reason)
		return
	}
	items, _, _, _, ok := lowQualityCacheGet()
	if !ok {
		sendError(w, 400, "请先扫描低质音频")
		return
	}
	if reason != "" {
		filtered := make([]lowQualityItem, 0, len(items))
		for _, it := range items {
			matched := false
			for _, r := range it.Reasons {
				if r.Code == reason {
					matched = true
					break
				}
			}
			if matched {
				filtered = append(filtered, it)
			}
		}
		items = filtered
	}
	total := len(items)
	pages := (total + pageSize - 1) / pageSize
	if pages < 1 {
		pages = 1
	}
	if page > pages {
		page = pages
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	if start > total {
		start = total
	}
	pageItems := make([]lowQualityItem, 0, end-start)
	pageItems = append(pageItems, items[start:end]...)
	sendJson(w, 200, map[string]any{
		"ok":        true,
		"page":      page,
		"page_size": pageSize,
		"total":     total,
		"pages":     pages,
		"items":     pageItems,
	})
}
