package app

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"musicassistant/internal/transcode"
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
	NeedRepair   int            `json:"need_repair"`

	RepairRunning    bool   `json:"repair_running"`
	RepairDone       bool   `json:"repair_done"`
	RepairTotal      int    `json:"repair_total"`
	RepairProcessed  int    `json:"repair_processed"`
	RepairOK         int    `json:"repair_ok"`
	RepairErrors     int    `json:"repair_errors"`
	RepairCurrent    string `json:"repair_current,omitempty"`
	RepairLastError  string `json:"repair_last_error,omitempty"`
	RepairStartedAt  int64  `json:"repair_started_at,omitempty"`
	RepairFinishedAt int64  `json:"repair_finished_at,omitempty"`
}

type scrapeJobManager struct {
	mu            sync.Mutex
	status        scrapeJobStatus
	cancel        bool
	running       bool
	repairRunning bool
	repairs       map[string]*pendingRepair
	repairOrder   []string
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
	st.NeedRepair = len(m.repairOrder)
	return st
}

func (m *scrapeJobManager) resetRepairsLocked() {
	m.repairs = map[string]*pendingRepair{}
	m.repairOrder = nil
	m.repairRunning = false
	m.status.NeedRepair = 0
	m.status.RepairRunning = false
	m.status.RepairDone = false
	m.status.RepairTotal = 0
	m.status.RepairProcessed = 0
	m.status.RepairOK = 0
	m.status.RepairErrors = 0
	m.status.RepairCurrent = ""
	m.status.RepairLastError = ""
	m.status.RepairStartedAt = 0
	m.status.RepairFinishedAt = 0
}

func (m *scrapeJobManager) addPendingRepair(pr *pendingRepair) {
	if pr == nil || pr.Path == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.repairs == nil {
		m.repairs = map[string]*pendingRepair{}
	}
	if _, exists := m.repairs[pr.Path]; !exists {
		m.repairs[pr.Path] = pr
		m.repairOrder = append(m.repairOrder, pr.Path)
	}
	m.status.NeedRepair = len(m.repairOrder)
}

func (m *scrapeJobManager) clearPendingRepair(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.repairs[path]; !ok {
		return
	}
	delete(m.repairs, path)
	next := m.repairOrder[:0]
	for _, p := range m.repairOrder {
		if p != path {
			next = append(next, p)
		}
	}
	m.repairOrder = next
	m.status.NeedRepair = len(m.repairOrder)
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
	if scrapeJobs.repairRunning {
		scrapeJobs.mu.Unlock()
		sendError(w, 409, "批量修复任务正在运行，请稍后再刮削")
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
		scrapeJobs.resetRepairsLocked()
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
	scrapeJobs.resetRepairsLocked()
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
					var pending *pendingRepair
					if pr, ok := r["_repair"].(*pendingRepair); ok {
						pending = pr
						delete(r, "_repair")
					}
					if pending != nil {
						scrapeJobs.addPendingRepair(pending)
					}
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

func scrapeJobRepairHandler(a *App, w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		sendError(w, 405, "method not allowed")
		return
	}
	scrapeJobs.mu.Lock()
	if scrapeJobs.running {
		scrapeJobs.mu.Unlock()
		sendError(w, 409, "刮削元数据任务正在运行，请稍后再修复")
		return
	}
	if scrapeJobs.repairRunning {
		scrapeJobs.mu.Unlock()
		sendError(w, 409, "批量修复任务正在运行，请稍候")
		return
	}
	items := make([]*pendingRepair, 0, len(scrapeJobs.repairOrder))
	for _, p := range scrapeJobs.repairOrder {
		if pr := scrapeJobs.repairs[p]; pr != nil {
			items = append(items, pr)
		}
	}
	if len(items) == 0 {
		scrapeJobs.mu.Unlock()
		sendJson(w, 200, map[string]any{"started": false, "total": 0, "need_repair": 0})
		return
	}
	if !transcode.InProcessAvailable() {
		scrapeJobs.mu.Unlock()
		sendError(w, 501, "当前构建未启用内置音频解码，无法修复")
		return
	}
	scrapeJobs.repairRunning = true
	scrapeJobs.status.RepairRunning = true
	scrapeJobs.status.RepairDone = false
	scrapeJobs.status.RepairTotal = len(items)
	scrapeJobs.status.RepairProcessed = 0
	scrapeJobs.status.RepairOK = 0
	scrapeJobs.status.RepairErrors = 0
	scrapeJobs.status.RepairCurrent = ""
	scrapeJobs.status.RepairLastError = ""
	scrapeJobs.status.RepairStartedAt = time.Now().Unix()
	scrapeJobs.status.RepairFinishedAt = 0
	scrapeJobs.mu.Unlock()

	logApp("批量修复开始: 共 %d 首", len(items))
	go func() {
		repairedAny := false
		defer func() {
			if rec := recover(); rec != nil {
				logApp("批量修复任务异常: %v", rec)
				scrapeJobs.mu.Lock()
				scrapeJobs.status.RepairErrors++
				scrapeJobs.status.RepairLastError = fmt.Sprintf("内部错误: %v", rec)
				scrapeJobs.mu.Unlock()
			}
			scrapeJobs.mu.Lock()
			scrapeJobs.repairRunning = false
			scrapeJobs.status.RepairRunning = false
			scrapeJobs.status.RepairDone = true
			scrapeJobs.status.RepairCurrent = ""
			scrapeJobs.status.RepairFinishedAt = time.Now().Unix()
			scrapeJobs.status.NeedRepair = len(scrapeJobs.repairOrder)
			final := scrapeJobs.status
			scrapeJobs.mu.Unlock()
			if repairedAny {
				a.refreshCatalog()
			}
			logApp("批量修复结束: 修复成功=%d 失败=%d 剩余=%d", final.RepairOK, final.RepairErrors, final.NeedRepair)
		}()
		for _, pr := range items {
			scrapeJobs.mu.Lock()
			scrapeJobs.status.RepairCurrent = pr.Path
			scrapeJobs.mu.Unlock()

			var err error
			root, inRoot := libraryRootForPath(a, pr.Path)
			if !inRoot {
				err = fmt.Errorf("该文件不在音乐库目录内，无法修复")
			} else if !beginRepairJob(pr.Path) {
				err = fmt.Errorf("该文件正在修复中，请稍候")
			} else {
				_, _, _, err = repairSongFile(a, pr.Path, root, pr.Old, pr.Merged, pr.Changed, pr.BeforeSources, "scrape")
				endRepairJob(pr.Path)
			}
			scrapeJobs.mu.Lock()
			scrapeJobs.status.RepairProcessed++
			if err != nil {
				scrapeJobs.status.RepairErrors++
				scrapeJobs.status.RepairLastError = pr.Path + ": " + err.Error()
			} else {
				scrapeJobs.status.RepairOK++
				repairedAny = true
			}
			scrapeJobs.mu.Unlock()
			if err == nil {
				scrapeJobs.clearPendingRepair(pr.Path)
			}
		}
	}()
	sendJson(w, 200, map[string]any{"started": true, "total": len(items), "need_repair": len(items)})
}
