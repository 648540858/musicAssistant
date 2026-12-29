package app

import (
	"sort"

	"musicassistant/internal/fingerprint"
)

const (
	// fpLibraryDurationWindow 库内指纹匹配的时长预筛窗口（秒）。
	fpLibraryDurationWindow = 15.0
	// fpLibraryMaxMatches 库内指纹匹配最多返回的候选数。
	fpLibraryMaxMatches = 5
)

// fingerprintLibraryMatches 在库内已缓存指纹中查找与目标指纹相似的其它歌曲，
// 返回候选（分数为指纹相似度）。仅扫描 song_fingerprints 中已有缓存的歌曲。
func fingerprintLibraryMatches(a *App, s Song, target fingerprint.Fingerprint) []Candidate {
	if a == nil || len(target.Raw) == 0 {
		return nil
	}
	songs := a.snapshotSongs()
	type match struct {
		song  Song
		score float64
	}
	matches := []match{}
	for _, m := range songs {
		if m.Path == "" || m.Path == s.Path {
			continue
		}
		if target.Duration > 0 && m.Duration > 0 {
			d := target.Duration - m.Duration
			if d < 0 {
				d = -d
			}
			if d > fpLibraryDurationWindow {
				continue
			}
		}
		fp, ok := dupLoadCachedFingerprint(a.DB, m.Path, m.MTime, m.Size)
		if !ok || len(fp.Raw) == 0 {
			continue
		}
		score := fingerprint.Compare(target, fp)
		if score < fingerprint.SameThreshold {
			continue
		}
		matches = append(matches, match{song: m, score: score})
	}
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score > matches[j].score })
	if len(matches) > fpLibraryMaxMatches {
		matches = matches[:fpLibraryMaxMatches]
	}
	out := make([]Candidate, 0, len(matches))
	for _, mt := range matches {
		m := mt.song
		out = append(out, Candidate{
			Provider:      "library",
			ProviderLabel: "库内指纹匹配",
			ID:            m.Path,
			Title:         m.Title,
			Artist:        m.Artist,
			Album:         m.Album,
			Year:          m.Year,
			Track:         m.Track,
			Disc:          m.Disc,
			Duration:      m.Duration,
			Score:         round3(mt.score),
			Confidence:    candidateDisplayConfidence(mt.score),
		})
	}
	return out
}
