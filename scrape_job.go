package main

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type scrapeJobStatus struct {
	Running      bool           `json:"running"`
	Done         bool           `json:"done"`
	Canceled     bool           `json:"canceled"`
	Error        string         `json:"error,omitempty"`
	TotalMissing int            `json:"total_missing"`
	Target       int            `json:"target"`
	Processed    int            `json:"processed"`
	OK           int            `json:"ok"`
	Noop         int            `json:"noop"`
	Errors       int            `json:"errors"`
	Current      string         `json:"current,omitempty"`
	FieldCounts  map[string]int `json:"field_counts,omitempty"`
	StartedAt    int64          `json:"started_at,omitempty"`
	FinishedAt   int64          `json:"finished_at,omitempty"`
}

type scrapeJobManager struct {
	mu      sync.Mutex
	status  scrapeJobStatus
	cancel  bool
	running bool
}

var scrapeJobs = &scrapeJobManager{}

func (m *scrapeJobManager) snapshot() scrapeJobStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.status
	if m.status.FieldCounts != nil {
		fc := map[string]int{}
		for k, v := range m.status.FieldCounts {
			fc[k] = v
		}
		st.FieldCounts = fc
	}
	return st
}

func scrapeJobStatusHandler(a *App, w http.ResponseWriter, req *http.Request) {
	sendJson(w, 200, scrapeJobs.snapshot())
}

func scrapeJobCancelHandler(a *App, w http.ResponseWriter, req *http.Request) {
	scrapeJobs.mu.Lock()
	wasRunning := scrapeJobs.running
	if wasRunning {
		scrapeJobs.cancel = true
	}
	scrapeJobs.mu.Unlock()
	sendJson(w, 200, map[string]any{"ok": true, "cancelling": wasRunning})
}

func scrapeScopeUsesListFilter(scope string) bool {
	return strings.EqualFold(strings.TrimSpace(scope), "filtered")
}

func songMatchesScrapeListFilter(s Song, req *http.Request) bool {
	return songPass(s, queryValue(req, "q"), queryValue(req, "artist")) &&
		songInFolder(s, queryValue(req, "folder")) &&
		songPassFilter(s, queryValue(req, "filter"))
}

func scrapeJobStartHandler(a *App, w http.ResponseWriter, req *http.Request) {
	fieldsRaw := queryValue(req, "fields")
	fields := parseScrapeFields(fieldsRaw)
	scope := queryValue(req, "scope")
	onlyUnknown := queryValue(req, "unknown") != "" || scope == "unknown"
	useListFilter := scrapeScopeUsesListFilter(scope)
	limit := parseIntSafe(queryValue(req, "limit"), 0)
	if limit < 0 {
		limit = 0
	}
	provider := queryValue(req, "provider")
	overwrite := queryValue(req, "overwrite") != "0"
	skipComplete := queryValue(req, "skip_complete") != "0"
	scrapeJobs.mu.Lock()
	if scrapeJobs.running {
		scrapeJobs.mu.Unlock()
		sendError(w, 409, "已有刮削元数据任务正在运行")
		return
	}
	scrapeJobs.mu.Unlock()

	songs := a.snapshotSongs()
	sort.Slice(songs, func(i, j int) bool { return songs[i].Path < songs[j].Path })
	allMissing := []Song{}
	totalSongs := 0
	totalMissing := 0
	for _, s := range songs {
		if onlyUnknown && !isUnknown(s.Artist) {
			continue
		}
		if useListFilter && !songMatchesScrapeListFilter(s, req) {
			continue
		}
		totalSongs++
		isMissing := len(missingFieldsForSong(s, fields)) > 0
		if isMissing {
			totalMissing++
		}
		if skipComplete {
			if isMissing {
				allMissing = append(allMissing, s)
			}
			continue
		}
		// When not skipping complete songs, complete songs only need processing
		// if overwrite mode is enabled; otherwise there is nothing to fill.
		if overwrite || isMissing {
			allMissing = append(allMissing, s)
		}
	}
	eligibleCount := len(allMissing)
	target := eligibleCount
	if limit > 0 && limit < target {
		target = limit
	}
	if target == 0 {
		scrapeJobs.mu.Lock()
		scrapeJobs.status = scrapeJobStatus{
			Running: false, Done: true, TotalMissing: totalMissing, Target: 0,
			FieldCounts: map[string]int{}, StartedAt: time.Now().Unix(), FinishedAt: time.Now().Unix(),
		}
		scrapeJobs.cancel = false
		scrapeJobs.mu.Unlock()
		sendJson(w, 200, map[string]any{"started": false, "done": true, "total_missing": totalMissing, "total_songs": totalSongs, "eligible_count": eligibleCount, "target": 0})
		return
	}
	work := append([]Song{}, allMissing[:target]...)
	scrapeJobs.mu.Lock()
	scrapeJobs.running = true
	scrapeJobs.cancel = false
	scrapeJobs.status = scrapeJobStatus{
		Running: true, TotalMissing: totalMissing, Target: target,
		FieldCounts: map[string]int{}, StartedAt: time.Now().Unix(),
	}
	scrapeJobs.mu.Unlock()
	logApp("刮削元数据任务开始: 缺失=%d 目标=%d 字段=%v 范围=%s", totalMissing, target, selectedFieldNames(fields), firstNonEmpty(scope, "all"))
	if useListFilter {
		logApp("刮削元数据列表筛选: q=%q artist=%q filter=%q folder=%q", queryValue(req, "q"), queryValue(req, "artist"), queryValue(req, "filter"), queryValue(req, "folder"))
	}

	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				logApp("刮削元数据任务异常: %v", rec)
				scrapeJobs.mu.Lock()
				scrapeJobs.status.Error = fmt.Sprintf("内部错误: %v", rec)
				scrapeJobs.mu.Unlock()
			}
			scrapeJobs.mu.Lock()
			wasCanceled := scrapeJobs.cancel
			scrapeJobs.running = false
			scrapeJobs.status.Running = false
			scrapeJobs.status.Done = true
			scrapeJobs.status.Canceled = wasCanceled
			scrapeJobs.status.Current = ""
			scrapeJobs.status.FinishedAt = time.Now().Unix()
			final := scrapeJobs.status
			scrapeJobs.mu.Unlock()
			logApp("刮削元数据任务结束: 处理=%d 成功=%d 无变化=%d 失败=%d 取消=%v 错误=%s", final.Processed, final.OK, final.Noop, final.Errors, final.Canceled, final.Error)
		}()
		const workers = 4
		jobCh := make(chan Song)
		var workWG sync.WaitGroup
		for w := 0; w < workers; w++ {
			workWG.Add(1)
			go func() {
				defer workWG.Done()
				defer func() {
					if rec := recover(); rec != nil {
						logApp("刮削元数据 worker 异常: %v", rec)
						scrapeJobs.mu.Lock()
						scrapeJobs.status.Errors++
						if scrapeJobs.status.Error == "" {
							scrapeJobs.status.Error = fmt.Sprintf("内部错误: %v", rec)
						}
						scrapeJobs.mu.Unlock()
					}
				}()
				for s := range jobCh {
					scrapeJobs.mu.Lock()
					if scrapeJobs.cancel {
						scrapeJobs.mu.Unlock()
						return
					}
					scrapeJobs.status.Current = s.Path
					scrapeJobs.mu.Unlock()

					r := scrapeSong(a, s, provider, true, "missing", fields, true, overwrite)
					scrapeJobs.mu.Lock()
					scrapeJobs.status.Processed++
					if r["ok"] == true {
						scrapeJobs.status.OK++
						uf, _ := r["updated_fields"].([]string)
						if len(uf) == 0 || r["noop"] == true {
							scrapeJobs.status.Noop++
						}
						for _, f := range uf {
							scrapeJobs.status.FieldCounts[f]++
						}
					} else {
						scrapeJobs.status.Errors++
						if scrapeJobs.status.Error == "" {
							if msg, ok := r["error"].(string); ok && strings.TrimSpace(msg) != "" {
								scrapeJobs.status.Error = msg
							}
						}
					}
					scrapeJobs.mu.Unlock()
				}
			}()
		}
		for _, s := range work {
			scrapeJobs.mu.Lock()
			canceled := scrapeJobs.cancel
			scrapeJobs.mu.Unlock()
			if canceled {
				break
			}
			jobCh <- s
		}
		close(jobCh)
		workWG.Wait()
	}()
	sendJson(w, 200, map[string]any{
		"started":        true,
		"total_missing":  totalMissing,
		"total_songs":    totalSongs,
		"eligible_count": eligibleCount,
		"target":         target,
		"fields":         selectedFieldNames(fields),
		"overwrite":      overwrite,
		"skip_complete":  skipComplete,
		"async":          true,
	})
}
