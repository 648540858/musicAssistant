package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"musicassistant/internal/fingerprint"
)

// AcoustID 指纹识别服务参数。
const (
	// acoustidAppKey 内置应用 API Key；留空时回退使用用户配置的 Key 作为 client 参数。
	acoustidAppKey = ""
	// acoustidMinScore AcoustID 返回结果的最低相似度阈值。
	acoustidMinScore = 0.60
	// acoustidTimeoutSec AcoustID 单次请求超时（秒）；公共 API 响应偏慢，
	// 放宽到 20 秒减少超时失败。
	acoustidTimeoutSec = 20
	// acoustidLookupRetries 超时/网络错误的重试次数（0 表示不重试）；
	// 实测公共 API 偶发挂起（连接成功但无响应），多次重试提高成功率。
	acoustidLookupRetries = 2
	// acoustidMaxCandidates 单次在线识别最多返回的候选数。
	acoustidMaxCandidates = 12
	// acoustidRateLimitInterval 两次 AcoustID 请求的最小间隔；AcoustID 公共 API
	// 限制约 3 次/秒，超限会返回错误。全局共享，并行指纹刮削任务也受此限速。
	acoustidRateLimitInterval = time.Second / 3
)

var (
	// acoustidLookupURL AcoustID lookup API 端点（测试可替换）。
	acoustidLookupURL = "https://api.acoustid.org/v2/lookup"
	// acoustidApplyURL AcoustID API Key 申请页面（登录页）。
	acoustidApplyURL = "https://acoustid.org/login"

	// acoustidRateMu / acoustidRateLast 全局限速状态：保证任意两次发出的
	// AcoustID 请求间隔 ≥ acoustidRateLimitInterval（即每秒不超过 3 次）。
	acoustidRateMu   sync.Mutex
	acoustidRateLast time.Time
)

// acoustidRateWait 阻塞直到可以发出新的 AcoustID 请求；多个并发调用按到达
// 顺序排队，全局请求速率不超过 3 次/秒。
func acoustidRateWait() {
	for {
		acoustidRateMu.Lock()
		now := time.Now()
		wait := acoustidRateLast.Add(acoustidRateLimitInterval).Sub(now)
		if wait <= 0 {
			acoustidRateLast = now
			acoustidRateMu.Unlock()
			return
		}
		acoustidRateMu.Unlock()
		time.Sleep(wait)
	}
}

// acoustidTestTimeoutSec 连通性测试请求超时（秒）；比正式请求超时短，
// 测试按钮快速给出结果，不让界面长时间等待。
const acoustidTestTimeoutSec = 10

// acoustidConnectivityTest 测试 AcoustID 服务的连通性：用假 client 发送一次
// 最小 lookup 请求，不重试。只要收到正常 HTTP 响应（含 API 业务错误，如
// invalid key）即视为可达；仅连接失败/超时视为不可达。
// 返回耗时（毫秒）、描述信息、是否可达。
func acoustidConnectivityTest() (int64, string, bool) {
	form := url.Values{}
	form.Set("client", "test")
	form.Set("meta", "recordings")
	form.Set("duration", "1")
	form.Set("fingerprint", fingerprint.EncodeAcoustIDWire([]uint32{0}, fingerprint.AlgorithmDefault))

	// AcoustID v2 lookup 支持 GET；参数全部放查询串，与官方示例一致。
	reqURL := acoustidLookupURL + "?" + form.Encode()
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return 0, fmt.Sprintf("构造请求失败: %v", err), false
	}
	req.Header.Set("User-Agent", "MusicAssistant/1.0")

	// 同样受全局限速，避免测试请求挤占正式识别的配额。
	acoustidRateWait()
	logApp("AcoustID 连通性测试请求: GET %s", reqURL)

	client := &http.Client{Timeout: time.Duration(acoustidTestTimeoutSec) * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	latencyMs := time.Since(start).Milliseconds()
	if err != nil {
		return latencyMs, fmt.Sprintf("无法连接 AcoustID 服务: %v", err), false
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var parsed acoustidResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		// 收到响应但不是合法 JSON：服务（或中间代理）可达，但响应异常。
		return latencyMs, fmt.Sprintf("服务可达，但响应不是合法 JSON（HTTP %d）", resp.StatusCode), true
	}
	if resp.StatusCode == 200 {
		return latencyMs, fmt.Sprintf("服务可达，延迟 %d ms", latencyMs), true
	}
	// 业务级错误（如 invalid key）也算可达；附上 API 错误信息供参考。
	msg := fmt.Sprintf("服务可达（HTTP %d）", resp.StatusCode)
	if parsed.Error.Message != "" {
		msg += "：" + parsed.Error.Message
	}
	return latencyMs, msg, true
}

// acoustidTestHandler 测试 AcoustID 服务连通性（POST /api/settings/acoustid/test）。
func acoustidTestHandler(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	latencyMs, msg, reachable := acoustidConnectivityTest()
	sendJson(w, 200, map[string]any{
		"ok":         true,
		"reachable":  reachable,
		"latency_ms": latencyMs,
		"message":    msg,
	})
}

type acoustidResponse struct {
	Status string `json:"status"`
	Error  struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Results []acoustidResult `json:"results"`
}

type acoustidResult struct {
	ID         string              `json:"id"`
	Score      float64             `json:"score"`
	Recordings []acoustidRecording `json:"recordings"`
}

type acoustidRecording struct {
	ID            string            `json:"id"`
	Title         string            `json:"title"`
	Duration      float64           `json:"duration"`
	Artists       []acoustidArtist  `json:"artists"`
	ReleaseGroups []acoustidRelease `json:"releasegroups"`
}

type acoustidArtist struct {
	Name string `json:"name"`
}

type acoustidRelease struct {
	Title            string `json:"title"`
	Type             string `json:"type"`
	FirstReleaseDate string `json:"first-release-date"`
}

func acoustidArtistNames(list []acoustidArtist) string {
	names := make([]string, 0, len(list))
	for _, a := range list {
		n := strings.TrimSpace(a.Name)
		if n != "" {
			names = append(names, n)
		}
	}
	return strings.Join(names, " / ")
}

func acoustidYear(date string) string {
	date = strings.TrimSpace(date)
	if len(date) < 4 {
		return ""
	}
	y := date[:4]
	for _, r := range y {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return y
}

// acoustidLookup 调用 AcoustID lookup API 把 Chromaprint 指纹识别为候选录音。
// key 为用户配置的 API Key；acoustidAppKey 非空时作为 client，否则以 key 兼作 client。
func acoustidLookup(a *App, fp fingerprint.Fingerprint, key string) ([]Candidate, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("未配置 AcoustID Key")
	}
	fpEnc := fingerprint.EncodeAcoustIDWire(fp.Raw, fp.Algorithm)
	if fpEnc == "" {
		return nil, errors.New("指纹编码失败（Chromaprint 不可用或指纹为空）")
	}
	client := strings.TrimSpace(acoustidAppKey)
	if client == "" {
		client = key
	}
	form := url.Values{}
	form.Set("client", client)
	// 不发送 user 字段：lookup 仅需 client（应用程序 Key），user 为可选的
	// MusicBrainz 用户名，传 Key 值无意义。
	if fp.Duration > 0 {
		form.Set("duration", strconv.Itoa(int(fp.Duration+0.5)))
	}
	form.Set("meta", "recordings+releasegroups")
	form.Set("fingerprint", fpEnc)
	headers := map[string]string{
		"User-Agent": "MusicAssistant/1.0",
	}
	// AcoustID v2 lookup 支持 GET；参数全部放查询串，与官方示例一致。
	// 日志记录请求完整地址，便于排查 Key / 端点问题。
	reqURL := acoustidLookupURL + "?" + form.Encode()
	logApp("AcoustID lookup 请求: GET %s", reqURL)
	// 全局限速（每秒不超过 3 次）+ 超时/网络错误重试一次：公共 API 响应慢，
	// 重试可显著降低偶发超时导致的识别失败。
	var body []byte
	var lastErr error
	for attempt := 0; attempt <= acoustidLookupRetries; attempt++ {
		acoustidRateWait()
		body, lastErr = requestBytes("GET", reqURL, nil, headers, acoustidTimeoutSec)
		if lastErr == nil {
			break
		}
		if attempt < acoustidLookupRetries {
			time.Sleep(time.Second)
		}
	}
	if lastErr != nil {
		// 不把完整请求地址（含 Key / 指纹）返回前端；详情已记录在 app.log。
		return nil, fmt.Errorf("AcoustID 请求失败: %v", strings.ReplaceAll(lastErr.Error(), reqURL, "AcoustID 服务"))
	}
	var resp acoustidResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("AcoustID 响应解析失败: %v", err)
	}
	if resp.Status != "ok" {
		msg := strings.TrimSpace(resp.Error.Message)
		if msg == "" {
			msg = "未知错误"
		}
		return nil, fmt.Errorf("AcoustID 返回错误: %s", msg)
	}
	type scored struct {
		key string
		c   Candidate
	}
	all := []scored{}
	for _, r := range resp.Results {
		if r.Score < acoustidMinScore {
			continue
		}
		for _, rec := range r.Recordings {
			title := strings.TrimSpace(rec.Title)
			if title == "" {
				continue
			}
			artist := normalizeArtist(acoustidArtistNames(rec.Artists))
			c := Candidate{
				Provider:      "acoustid",
				ProviderLabel: "AcoustID",
				ID:            strings.TrimSpace(rec.ID),
				Title:         title,
				Artist:        artist,
				Duration:      rec.Duration,
				Score:         round3(r.Score),
				Confidence:    candidateDisplayConfidence(r.Score),
			}
			for _, rg := range rec.ReleaseGroups {
				if t := strings.TrimSpace(rg.Title); t != "" {
					c.Album = t
					c.Year = acoustidYear(rg.FirstReleaseDate)
					break
				}
			}
			k := c.ID
			if k == "" {
				k = title + "|" + artist
			}
			all = append(all, scored{key: k, c: c})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].c.Score > all[j].c.Score })
	seen := map[string]bool{}
	out := make([]Candidate, 0, len(all))
	for _, it := range all {
		if seen[it.key] {
			continue
		}
		seen[it.key] = true
		out = append(out, it.c)
		if len(out) >= acoustidMaxCandidates {
			break
		}
	}
	return out, nil
}
