package app

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// fpScrapeJob 指纹刮削任务：先算指纹，再匹配库内指纹，未命中且配置了
// AcoustID Key 时调用 AcoustID 在线识别。阶段通过 stage 字段让前端展示进度。
type fpScrapeJob struct {
	mu         sync.Mutex
	id         string
	running    bool
	done       bool
	canceled   bool
	errMsg     string
	stage      string // fingerprint | library | acoustid | done
	note       string // 结束时的说明（例如未命中原因）
	items      []Candidate
	hardCap    int
	startedAt  int64
	finishedAt int64
}

func (j *fpScrapeJob) isCanceled() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.canceled
}

func (j *fpScrapeJob) setStage(stage string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.canceled {
		j.stage = stage
	}
}

func (j *fpScrapeJob) setNote(note string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.note = note
}

func (j *fpScrapeJob) publishBatch(list []Candidate) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.canceled {
		return
	}
	for _, c := range list {
		if len(j.items) >= j.hardCap {
			break
		}
		j.items = append(j.items, c)
	}
}

var (
	fpScrapeJobsMu   sync.Mutex
	fpScrapeJobsMap  = map[string]*fpScrapeJob{}
	fpScrapeJobSeqID uint64
)

func newFPScrapeJobID() string {
	n := atomic.AddUint64(&fpScrapeJobSeqID, 1)
	return fmt.Sprintf("fj-%d-%d", time.Now().UnixNano(), n)
}

func cleanupOldFPScrapeJobs() {
	cutoff := time.Now().Add(-15 * time.Minute).Unix()
	fpScrapeJobsMu.Lock()
	defer fpScrapeJobsMu.Unlock()
	for id, j := range fpScrapeJobsMap {
		j.mu.Lock()
		done := j.done
		fin := j.finishedAt
		j.mu.Unlock()
		if done && fin > 0 && fin < cutoff {
			delete(fpScrapeJobsMap, id)
		}
	}
}

func fpScrapeJobStartHandler(a *App, w http.ResponseWriter, req *http.Request) {
	cleanupOldFPScrapeJobs()
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		sendError(w, 404, "song not found")
		return
	}
	id := newFPScrapeJobID()
	job := &fpScrapeJob{
		id: id, running: true, stage: "fingerprint", hardCap: 24,
		startedAt: time.Now().Unix(),
	}
	fpScrapeJobsMu.Lock()
	fpScrapeJobsMap[id] = job
	fpScrapeJobsMu.Unlock()
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				logApp("指纹刮削任务异常: %v", rec)
				job.mu.Lock()
				job.errMsg = fmt.Sprintf("内部错误: %v", rec)
				job.mu.Unlock()
			}
			job.mu.Lock()
			job.running = false
			job.done = true
			job.stage = "done"
			job.finishedAt = time.Now().Unix()
			job.mu.Unlock()
		}()
		runFingerprintScrapeJob(a, job, s)
	}()
	sendJson(w, 200, map[string]any{"id": id, "path": s.Path})
}

func fpScrapeJobStatusHandler(a *App, w http.ResponseWriter, req *http.Request) {
	id := queryValue(req, "id")
	after := parseIntSafe(queryValue(req, "after"), 0)
	if after < 0 {
		after = 0
	}
	fpScrapeJobsMu.Lock()
	job := fpScrapeJobsMap[id]
	fpScrapeJobsMu.Unlock()
	if job == nil {
		sendError(w, 404, "指纹刮削任务不存在或已过期")
		return
	}
	job.mu.Lock()
	out := []Candidate{}
	if after < len(job.items) {
		out = append(out, job.items[after:]...)
	}
	resp := map[string]any{
		"id":         job.id,
		"running":    job.running,
		"done":       job.done,
		"canceled":   job.canceled,
		"stage":      job.stage,
		"note":       job.note,
		"seq":        len(job.items),
		"candidates": out,
	}
	if job.errMsg != "" {
		resp["error"] = job.errMsg
	}
	job.mu.Unlock()
	sendJson(w, 200, resp)
}

func fpScrapeJobCancelHandler(a *App, w http.ResponseWriter, req *http.Request) {
	id := queryValue(req, "id")
	fpScrapeJobsMu.Lock()
	job := fpScrapeJobsMap[id]
	fpScrapeJobsMu.Unlock()
	if job == nil {
		sendJson(w, 200, map[string]any{"ok": true, "cancelling": false})
		return
	}
	job.mu.Lock()
	was := job.running
	if was {
		job.canceled = true
	}
	job.mu.Unlock()
	sendJson(w, 200, map[string]any{"ok": true, "cancelling": was})
}

// runFingerprintScrapeJob 依次执行：计算指纹 → 库内指纹匹配（有命中即停）→
// AcoustID 在线识别（仅在配置了 AcoustID Key 且库内未命中时）。
func runFingerprintScrapeJob(a *App, job *fpScrapeJob, s Song) {
	// 1. 计算（或读取缓存）音频指纹
	job.setStage("fingerprint")
	if !dupFingerprintAvailable() {
		job.setNote("当前构建未启用音频指纹（需要 chromaprint 支持）")
		return
	}
	fp, _, ok := fingerprintComputeShared(a, s)
	if !ok || len(fp.Raw) == 0 {
		job.mu.Lock()
		job.errMsg = "计算音频指纹失败（文件可能无法解码）"
		job.mu.Unlock()
		return
	}
	if job.isCanceled() {
		return
	}

	// 2. 库内指纹匹配
	job.setStage("library")
	libHits := fingerprintLibraryMatches(a, s, fp)
	if len(libHits) > 0 {
		job.publishBatch(libHits)
		return
	}
	if job.isCanceled() {
		return
	}

	// 3. 库内未命中：检查 AcoustID Key
	key := a.currentAcoustIDKey()
	if key == "" {
		job.setNote("未找到库内指纹匹配；未配置 AcoustID Key，无法在线识别")
		return
	}

	// 4. AcoustID 在线识别
	job.setStage("acoustid")
	online, err := acoustidLookup(a, fp, key)
	if err != nil {
		job.mu.Lock()
		job.errMsg = err.Error()
		job.mu.Unlock()
		return
	}
	if job.isCanceled() {
		return
	}
	if len(online) == 0 {
		job.setNote("未找到库内指纹匹配；AcoustID 未返回匹配结果")
		return
	}
	job.publishBatch(online)
}
