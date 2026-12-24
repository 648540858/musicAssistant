package main

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const candidateHighScoreThreshold = 0.80

type candidateJob struct {
	mu         sync.Mutex
	id         string
	running    bool
	done       bool
	canceled   bool
	errMsg     string
	items      []Candidate
	limit      int
	hardCap    int
	startedAt  int64
	finishedAt int64
}

func (j *candidateJob) isCanceled() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.canceled
}

func (j *candidateJob) publish(c Candidate) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.canceled || len(j.items) >= j.hardCap {
		return
	}
	j.items = append(j.items, c)
}

func (j *candidateJob) publishBatch(list []Candidate) {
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
	candidateJobsMu   sync.Mutex
	candidateJobsMap  = map[string]*candidateJob{}
	candidateJobSeqID uint64
)

func newCandidateJobID() string {
	n := atomic.AddUint64(&candidateJobSeqID, 1)
	return fmt.Sprintf("cj-%d-%d", time.Now().UnixNano(), n)
}

func cleanupOldCandidateJobs() {
	cutoff := time.Now().Add(-15 * time.Minute).Unix()
	candidateJobsMu.Lock()
	defer candidateJobsMu.Unlock()
	for id, j := range candidateJobsMap {
		j.mu.Lock()
		done := j.done
		fin := j.finishedAt
		j.mu.Unlock()
		if done && fin > 0 && fin < cutoff {
			delete(candidateJobsMap, id)
		}
	}
}

func resolveCandidateJobSong(a *App, req *http.Request) (Song, bool) {
	p := queryValue(req, "path")
	s := getSong(a, p)
	if s.Path == "" {
		return Song{}, false
	}
	if queryValue(req, "use_form") == "1" {
		s.Title = queryValue(req, "title")
		s.Artist = normalizeArtist(queryValue(req, "artist"))
		s.Album = queryValue(req, "album")
		s.Year = parseYear(queryValue(req, "year"))
		s.Track = queryValue(req, "track")
		s.Disc = queryValue(req, "disc")
		if strings.TrimSpace(s.Title) == "" {
			guess := Tag{}
			guessNameFromFile(s.Path, Tag{}, &guess)
			s.Title = guess.Title
		}
	}
	return s, true
}

func candidateJobStartHandler(a *App, w http.ResponseWriter, req *http.Request) {
	cleanupOldCandidateJobs()
	s, ok := resolveCandidateJobSong(a, req)
	if !ok {
		sendError(w, 404, "song not found")
		return
	}
	if strings.TrimSpace(metadataQuery(s)) == "" {
		sendJson(w, 200, map[string]any{"id": "", "query": "", "error": "搜索词为空"})
		return
	}
	limit := parseIntSafe(queryValue(req, "limit"), 6)
	if limit <= 0 || limit > 15 {
		limit = 6
	}
	withLyrics := queryValue(req, "lyrics") == "1" || queryValue(req, "lyrics") == "true"
	id := newCandidateJobID()
	job := &candidateJob{
		id: id, running: true, limit: limit, hardCap: 24,
		startedAt: time.Now().Unix(),
	}
	if job.hardCap < limit*2 {
		job.hardCap = limit * 2
	}
	candidateJobsMu.Lock()
	candidateJobsMap[id] = job
	candidateJobsMu.Unlock()
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				logApp("候选刮削任务异常: %v", rec)
				job.mu.Lock()
				job.errMsg = fmt.Sprintf("内部错误: %v", rec)
				job.mu.Unlock()
			}
			job.mu.Lock()
			job.running = false
			job.done = true
			job.finishedAt = time.Now().Unix()
			job.mu.Unlock()
		}()
		runCandidateJob(a, job, s, withLyrics)
	}()
	sendJson(w, 200, map[string]any{
		"id":    id,
		"query": metadataQuery(s),
		"limit": limit,
	})
}

func candidateJobStatusHandler(a *App, w http.ResponseWriter, req *http.Request) {
	id := queryValue(req, "id")
	after := parseIntSafe(queryValue(req, "after"), 0)
	if after < 0 {
		after = 0
	}
	candidateJobsMu.Lock()
	job := candidateJobsMap[id]
	candidateJobsMu.Unlock()
	if job == nil {
		sendError(w, 404, "刮削任务不存在或已过期")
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
		"seq":        len(job.items),
		"candidates": out,
	}
	if job.errMsg != "" {
		resp["error"] = job.errMsg
	}
	job.mu.Unlock()
	sendJson(w, 200, resp)
}

func candidateJobCancelHandler(a *App, w http.ResponseWriter, req *http.Request) {
	id := queryValue(req, "id")
	candidateJobsMu.Lock()
	job := candidateJobsMap[id]
	candidateJobsMu.Unlock()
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

func runCandidateJob(a *App, job *candidateJob, s Song, withLyrics bool) {
	query := metadataQuery(s)
	if strings.TrimSpace(query) == "" {
		return
	}
	queries := []string{query}
	title := strings.TrimSpace(s.Title)
	if title == "" {
		guess := Tag{}
		guessNameFromFile(s.Path, Tag{}, &guess)
		title = strings.TrimSpace(guess.Title)
	}
	if title != "" && normDisplay(title) != normDisplay(query) {
		queries = append(queries, normDisplay(title))
	}
	type searchTask struct {
		provider Provider
		query    string
	}
	tasks := []searchTask{}
	weights := a.currentScoreWeights()
	for _, name := range a.currentProviders() {
		p := providerByName(name)
		if p.Name == "" {
			continue
		}
		for _, q := range queries {
			if strings.TrimSpace(q) != "" {
				tasks = append(tasks, searchTask{provider: p, query: q})
			}
		}
	}
	resCh := make(chan []ProviderResult, len(tasks)+1)
	for _, t := range tasks {
		go func(tk searchTask) {
			arr, err := providerSearchCached(tk.provider, tk.query, 8, a.Proxy)
			if err != nil {
				resCh <- nil
				return
			}
			resCh <- arr
		}(t)
	}
	seen := map[string]bool{}
	var poolMu sync.Mutex
	finalPool := []Candidate{}
	var enrichWG sync.WaitGroup
	enrichSem := make(chan struct{}, 6)
	enrichOne := func(c Candidate, r ProviderResult) {
		defer enrichWG.Done()
		enrichSem <- struct{}{}
		defer func() { <-enrichSem }()
		if job.isCanceled() {
			return
		}
		var coverWG sync.WaitGroup
		var lyricsWG sync.WaitGroup
		var ly string
		// Snapshot before any goroutine mutates c, so concurrent readers stay race-free.
		lr := candidateToProviderResult(c)
		providerName := c.Provider
		if strings.TrimSpace(c.CoverURL) == "" {
			coverWG.Add(1)
			go func() {
				defer coverWG.Done()
				if job.isCanceled() {
					return
				}
				switch c.Provider {
				case "kugou":
					c.CoverURL = kugouDetailCoverURL(c.ID, c.AlbumID, a.Proxy)
				case "netease":
					c.CoverURL = neteaseDetailCoverURL(c.ID, a.Proxy)
				case "kuwo":
					c.CoverURL = kuwoDetailCoverURL(c.ID, a.Proxy)
				}
				if strings.TrimSpace(c.CoverURL) == "" {
					c.CoverURL = itunesCoverURL(c.Title, c.Artist, a.Proxy)
				}
			}()
		}
		if withLyrics && strings.TrimSpace(c.Lyrics) == "" {
			lyricsWG.Add(1)
			go func() {
				defer lyricsWG.Done()
				if job.isCanceled() {
					return
				}
				v := fetchLyricsWithFallback(providerName, lr, a.Proxy)
				if len([]rune(v)) > 20000 {
					v = string([]rune(v)[:20000])
				}
				ly = v
			}()
		}
		coverWG.Wait()
		lyricsWG.Wait()
		if strings.TrimSpace(ly) != "" {
			c.Lyrics = ly
		}
		if job.isCanceled() {
			return
		}
		c.Score = candidateWeightedScore(s, c, weights)
		c.Confidence = candidateDisplayConfidence(c.Score)
		if job.isCanceled() {
			return
		}
		if c.Score >= candidateHighScoreThreshold {
			job.publish(c)
			return
		}
		poolMu.Lock()
		finalPool = append(finalPool, c)
		poolMu.Unlock()
	}
	for i := 0; i < len(tasks); i++ {
		if job.isCanceled() {
			return
		}
		rs := <-resCh
		for _, r := range rs {
			if r.Title == "" && r.Artist == "" {
				continue
			}
			base := matchScore(s, r)
			if base < 0.35 {
				continue
			}
			key := r.Provider + "|" + r.ID + "|" + normKey(r.Title) + "|" + normKey(r.Artist)
			if seen[key] {
				continue
			}
			seen[key] = true
			c := Candidate{
				Provider: r.Provider, ProviderLabel: providerLabel(r.Provider), ID: r.ID,
				Title: r.Title, Artist: normalizeArtist(r.Artist), Album: r.Album, Year: r.Year,
				Track: r.Track, Disc: r.Disc, Duration: r.Duration,
				CoverURL: r.CoverURL, AlbumID: r.AlbumID,
			}
			enrichWG.Add(1)
			go enrichOne(c, r)
		}
	}
	if job.isCanceled() {
		return
	}
	enrichWG.Wait()
	if job.isCanceled() {
		return
	}
	sort.SliceStable(finalPool, func(i, j int) bool {
		if finalPool[i].Score == finalPool[j].Score {
			return strings.TrimSpace(finalPool[i].CoverURL) != "" && strings.TrimSpace(finalPool[j].CoverURL) == ""
		}
		return finalPool[i].Score > finalPool[j].Score
	})
	job.publishBatch(finalPool)
}
