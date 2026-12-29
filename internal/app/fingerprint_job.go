package app

import (
	"sort"
	"strings"
	"sync"
	"time"

	"musicassistant/internal/fingerprint"
)

// fingerprintBgStatus 后台静默采集音频指纹的进度。
type fingerprintBgStatus struct {
	Running   bool   `json:"running"`
	Total     int    `json:"total"`
	Done      int    `json:"done"`
	Cached    int    `json:"cached"`
	Failed    int    `json:"failed"`
	Current   string `json:"current,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

var fingerprintBgStatusMu sync.Mutex
var fingerprintBgStatusCur fingerprintBgStatus

func fingerprintBgStatusSnapshot() fingerprintBgStatus {
	fingerprintBgStatusMu.Lock()
	defer fingerprintBgStatusMu.Unlock()
	return fingerprintBgStatusCur
}

func setFingerprintBgStatus(st fingerprintBgStatus) {
	st.UpdatedAt = time.Now().Unix()
	fingerprintBgStatusMu.Lock()
	fingerprintBgStatusCur = st
	fingerprintBgStatusMu.Unlock()
}

// 同一路径的指纹计算在后台采集与重复检测之间共享，避免重复解码同一首歌。
var fingerprintPathLocksMu sync.Mutex
var fingerprintPathLocks = map[string]*sync.Mutex{}

func fingerprintPathLock(path string) *sync.Mutex {
	fingerprintPathLocksMu.Lock()
	defer fingerprintPathLocksMu.Unlock()
	l := fingerprintPathLocks[path]
	if l == nil {
		l = &sync.Mutex{}
		fingerprintPathLocks[path] = l
	}
	return l
}

// fingerprintComputeShared 在路径锁下先查缓存，再计算并回写 SQLite。
// 返回的 cached 表示结果来自缓存（可能由后台采集刚刚写入）。
func fingerprintComputeShared(a *App, s Song) (fingerprint.Fingerprint, bool, bool) {
	if s.Path == "" {
		return fingerprint.Fingerprint{}, false, false
	}
	l := fingerprintPathLock(s.Path)
	l.Lock()
	defer l.Unlock()
	if a != nil {
		if fp, ok := dupLoadCachedFingerprint(a.DB, s.Path, s.MTime, s.Size); ok {
			return fp, true, true
		}
	}
	fp, err := dupFingerprintCompute(s.Path)
	if err != nil || len(fp.Raw) == 0 {
		return fingerprint.Fingerprint{}, false, false
	}
	if a != nil {
		dupSaveCachedFingerprint(a.DB, s, fp)
	}
	return fp, false, true
}

// dupCandidateSongs 返回重复检测会用到指纹的候选歌曲：同歌手 + 去掉版本后缀
// 后基础歌名相同的桶内且歌曲数 > 1 的全部歌曲。
func dupCandidateSongs(a *App) []Song {
	songs := a.snapshotSongs()
	trackGroups := map[string][]Song{}
	for _, s := range songs {
		rawArtist := strings.TrimSpace(s.Artist)
		if isUnknown(rawArtist) {
			continue
		}
		ver := dupParseVersion(s.Title, s.Album)
		if ver.BaseTitle == "" {
			continue
		}
		k := normKey(rawArtist) + "|" + normKey(ver.BaseTitle)
		trackGroups[k] = append(trackGroups[k], s)
	}
	candMap := map[string]Song{}
	for _, list := range trackGroups {
		if len(list) <= 1 {
			continue
		}
		for _, s := range list {
			if s.Path != "" {
				candMap[s.Path] = s
			}
		}
	}
	paths := make([]string, 0, len(candMap))
	for p := range candMap {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]Song, 0, len(paths))
	for _, p := range paths {
		out = append(out, candMap[p])
	}
	return out
}

// startFingerprintBackground 启动后台静默采集（单 worker）。若已有 worker 在运行，
// 只标记 dirty，让其在当前轮结束后重新快照一次。
func startFingerprintBackground(a *App) {
	if a == nil || !dupFingerprintAvailable() {
		return
	}
	a.fpBgMu.Lock()
	if a.fpBgRunning {
		a.fpBgDirty = true
		a.fpBgMu.Unlock()
		return
	}
	a.fpBgRunning = true
	a.fpBgDirty = false
	a.fpBgMu.Unlock()
	go runFingerprintBackground(a)
}

func runFingerprintBackground(a *App) {
	defer func() {
		a.fpBgMu.Lock()
		a.fpBgRunning = false
		a.fpBgMu.Unlock()
	}()
	for {
		songs := dupCandidateSongs(a)
		total := len(songs)
		cachedCount := 0
		missing := make([]Song, 0)
		for _, s := range songs {
			if _, ok := dupLoadCachedFingerprint(a.DB, s.Path, s.MTime, s.Size); ok {
				cachedCount++
			} else {
				missing = append(missing, s)
			}
		}
		if len(missing) == 0 {
			setFingerprintBgStatus(fingerprintBgStatus{
				Running: false, Total: total, Done: total, Cached: cachedCount,
			})
		} else {
			done := cachedCount
			failed := 0
			setFingerprintBgStatus(fingerprintBgStatus{
				Running: true, Total: total, Done: done, Cached: cachedCount, Current: missing[0].Path,
			})
			for _, s := range missing {
				setFingerprintBgStatus(fingerprintBgStatus{
					Running: true, Total: total, Done: done, Cached: cachedCount, Failed: failed, Current: s.Path,
				})
				_, fromCache, ok := fingerprintComputeShared(a, s)
				if ok {
					if fromCache {
						cachedCount++
					}
				} else {
					failed++
				}
				done++
				setFingerprintBgStatus(fingerprintBgStatus{
					Running: true, Total: total, Done: done, Cached: cachedCount, Failed: failed, Current: s.Path,
				})
			}
			setFingerprintBgStatus(fingerprintBgStatus{
				Running: false, Total: total, Done: done, Cached: cachedCount, Failed: failed,
			})
		}
		a.fpBgMu.Lock()
		dirty := a.fpBgDirty
		a.fpBgDirty = false
		a.fpBgMu.Unlock()
		if !dirty {
			break
		}
	}
}
