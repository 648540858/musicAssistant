package app

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"time"

	"musicassistant/internal/fingerprint"
)

// dupFingerprintCompute 是可按测试替换的指纹计算入口。
var dupFingerprintCompute = fingerprint.Compute

// ---- 版本元数据解析 ----

type dupVersionInfo struct {
	BaseTitle string
	Label     string
	Tags      []string
}

type dupVersionTagRule struct {
	name  string
	label string
	re    *regexp.Regexp
}

var dupVersionTagRules = []dupVersionTagRule{
	{name: "live", label: "Live", re: regexp.MustCompile(`(?i)\b(live|unplugged|concert)\b|现场|演唱会|音乐会|不插电`)},
	{name: "dj", label: "DJ版", re: regexp.MustCompile(`(?i)\bdj\b|dj版|dj舞曲|舞曲版|慢摇|电音版`)},
	{name: "medley", label: "串烧", re: regexp.MustCompile(`(?i)串烧|联唱|连播|\b(medley|mashup|megamix)\b`)},
	{name: "instrumental", label: "伴奏", re: regexp.MustCompile(`(?i)\b(instrumental|karaoke|ktv|off[\s-]?vocal)\b|伴奏|纯音乐|卡拉ok|消音|ktv版`)},
	{name: "remix", label: "Remix", re: regexp.MustCompile(`(?i)\b(remix|bootleg)\b|混音`)},
	{name: "acoustic", label: "Acoustic", re: regexp.MustCompile(`(?i)\bacoustic\b|吉他版|木吉他|钢琴版|piano\s+version`)},
	{name: "demo", label: "Demo", re: regexp.MustCompile(`(?i)\bdemo\b|小样|试听`)},
	{name: "cover", label: "Cover", re: regexp.MustCompile(`(?i)\bcover\b|翻唱`)},
	{name: "edit", label: "Edit", re: regexp.MustCompile(`(?i)\b(radio\s*edit|short\s*edit|short\s*version|tv\s*size|edit)\b|剪辑版?|片段`)},
}

var dupVersionBracketRe = regexp.MustCompile(`(?i)[\(\[\{（【]([^\)\]\}）】]*)[\)\]\}）】]`)
var dupVersionTrailingRe = regexp.MustCompile(`(?i)\s*[-–—]\s*([^-–—]+)$`)
var dupVersionBareTailRe = regexp.MustCompile(`(?i)\s+(live|unplugged|concert|remix|dj|dj版|舞曲版|慢摇|电音版|medley|mashup|megamix|串烧|联唱|连播|acoustic|吉他版|木吉他|钢琴版|piano|demo|小样|试听|cover|翻唱|instrumental|karaoke|ktv|伴奏|纯音乐|现场|演唱会|不插电|混音|剪辑版|片段|edit)\s*$`)

func dupVersionTagsOfText(text string) []string {
	var tags []string
	seen := map[string]bool{}
	for _, rule := range dupVersionTagRules {
		if rule.re.MatchString(text) && !seen[rule.name] {
			seen[rule.name] = true
			tags = append(tags, rule.name)
		}
	}
	return tags
}

func dupVersionLabelOfTags(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	labels := make([]string, 0, len(tags))
	for _, t := range tags {
		for _, rule := range dupVersionTagRules {
			if rule.name == t {
				labels = append(labels, rule.label)
				break
			}
		}
	}
	return strings.Join(labels, "/")
}

// dupParseVersion 从标题/专辑中解析版本标签，并从标题中剥离版本后缀得到基础歌名。
func dupParseVersion(title, album string) dupVersionInfo {
	t := normalizeTitleForDuplicate(title)
	tagSeen := map[string]bool{}
	var tags []string
	addTags := func(ts []string) {
		for _, x := range ts {
			if !tagSeen[x] {
				tagSeen[x] = true
				tags = append(tags, x)
			}
		}
	}
	base := dupVersionBracketRe.ReplaceAllStringFunc(t, func(seg string) string {
		inner := dupVersionBracketRe.FindStringSubmatch(seg)
		content := seg
		if len(inner) > 1 {
			content = inner[1]
		}
		ts := dupVersionTagsOfText(content)
		if len(ts) > 0 {
			addTags(ts)
			return ""
		}
		return seg
	})
	for i := 0; i < 3; i++ {
		m := dupVersionTrailingRe.FindStringSubmatch(base)
		if len(m) < 2 {
			break
		}
		ts := dupVersionTagsOfText(m[1])
		if len(ts) == 0 {
			break
		}
		addTags(ts)
		base = strings.TrimSpace(strings.TrimSuffix(base, m[0]))
	}
	for i := 0; i < 3; i++ {
		m := dupVersionBareTailRe.FindStringSubmatch(base)
		if len(m) < 2 {
			break
		}
		addTags(dupVersionTagsOfText(m[1]))
		base = strings.TrimSpace(strings.TrimSuffix(base, m[0]))
	}
	if len(tags) == 0 && strings.TrimSpace(album) != "" {
		addTags(dupVersionTagsOfText(album))
	}
	base = normalizeTitleForDuplicate(strings.TrimSpace(base))
	if base == "" {
		base = normalizeTitleForDuplicate(title)
	}
	return dupVersionInfo{BaseTitle: base, Label: dupVersionLabelOfTags(tags), Tags: tags}
}

// ---- 指纹缓存（SQLite） ----

func dupLoadCachedFingerprint(db *sql.DB, path string, mtime, size int64) (fingerprint.Fingerprint, bool) {
	if db == nil || path == "" {
		return fingerprint.Fingerprint{}, false
	}
	var ver, alg, frames int
	var duration float64
	var data []byte
	err := db.QueryRow(`SELECT fp_version, algorithm, frames, duration, data FROM song_fingerprints
		WHERE path=? AND mtime=? AND size=?`, path, mtime, size).Scan(&ver, &alg, &frames, &duration, &data)
	if err != nil {
		return fingerprint.Fingerprint{}, false
	}
	if ver != fingerprint.Version || frames <= 0 {
		return fingerprint.Fingerprint{}, false
	}
	raw, err := fingerprint.DecodeRaw(data, frames)
	if err != nil || len(raw) != frames {
		return fingerprint.Fingerprint{}, false
	}
	return fingerprint.Fingerprint{
		Algorithm: alg, Frames: frames, Raw: raw, Duration: duration,
	}, true
}

func dupSaveCachedFingerprint(db *sql.DB, s Song, fp fingerprint.Fingerprint) {
	if db == nil || s.Path == "" || len(fp.Raw) == 0 {
		return
	}
	data, err := fingerprint.EncodeRaw(fp.Raw)
	if err != nil {
		return
	}
	_, _ = db.Exec(`INSERT INTO song_fingerprints
		(path, mtime, size, fp_version, algorithm, frames, duration, data, updated)
		VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET
			mtime=excluded.mtime, size=excluded.size, fp_version=excluded.fp_version,
			algorithm=excluded.algorithm, frames=excluded.frames, duration=excluded.duration,
			data=excluded.data, updated=excluded.updated`,
		s.Path, s.MTime, s.Size, fingerprint.Version, fp.Algorithm, fp.Frames, fp.Duration, data, time.Now().Unix())
}

// ---- 指纹聚类 ----

// dupClusterRecordings 按指纹相似度将候选歌曲划分为多个录音簇，
// 返回每个簇的路径列表（保持输入排序）以及每首歌与簇代表的相似度。
func dupClusterRecordings(paths []string, fps map[string]fingerprint.Fingerprint) ([][]string, map[string]float64) {
	type cluster struct {
		rep   fingerprint.Fingerprint
		repID string
		items []string
	}
	var clusters []cluster
	scores := map[string]float64{}
	for _, p := range paths {
		fp := fps[p]
		bestIdx := -1
		bestSim := -1.0
		for i := range clusters {
			sim := fingerprint.Compare(clusters[i].rep, fp)
			if sim > bestSim {
				bestSim = sim
				bestIdx = i
			}
		}
		if bestIdx >= 0 && bestSim >= fingerprint.SameThreshold {
			clusters[bestIdx].items = append(clusters[bestIdx].items, p)
			scores[p] = bestSim
			continue
		}
		clusters = append(clusters, cluster{rep: fp, repID: p, items: []string{p}})
		scores[p] = 1.0
	}
	out := make([][]string, 0, len(clusters))
	for _, c := range clusters {
		out = append(out, c.items)
	}
	return out, scores
}

// dupVersionFallbackLabel 为无元数据版本标签的录音簇生成可读标签。
func dupVersionFallbackLabel(index int) string {
	return fmt.Sprintf("录音版本 %d", index+1)
}

var dupFingerprintIsAvailable = fingerprint.Available

func dupFingerprintAvailable() bool { return dupFingerprintIsAvailable() }

func dupRoundScore(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return float64(int(v*1000+0.5)) / 1000
}
