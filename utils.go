package main

import (
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"unicode/utf16"
)

type Tag struct {
	Title, Artist, Album, Year string
	Track, Disc                string
	Lyrics                     string
	Cover                      []byte
	CoverMime                  string
	CoverPresent               bool
	SupportedWrite             bool
	Exact                      bool
	Extra                      map[string]string
}

type Song struct {
	Path                       string
	Title, Artist, Album, Year string
	Track, Disc                string
	Lyrics                     string
	HasCover                   bool
	HasLyrics                  bool
	Duration                   float64
	Size                       int64
	MTime                      int64
	Format                     string
	SampleRate                 int // 采样率（Hz），0 表示未知（旧索引或未解析）
	BitDepth                   int // 位深，0 表示未知（DSD/Vorbis 等不适用）
	UnknownArtist              bool
	Updated                    int64
	ScrapeStatus               string
	CoverCacheKey              string
	PathNormalized             string
}

type ProviderResult struct {
	ID                         string
	AlbumID                    string
	Provider                   string
	Title, Artist, Album, Year string
	Track, Disc                string
	Duration                   float64
	CoverURL                   string
	CoverBytes                 []byte
	CoverMime                  string
	Score                      float64
	Lyrics                     string
	Raw                        map[string]string
}

func normKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = reReplace(`[\p{Z}\p{P}\s]+`, s, "")
	return s
}

func normDisplay(s string) string {
	s = reReplace(`[\s]+`, strings.TrimSpace(s), " ")
	return strings.TrimSpace(s)
}

func isUnknown(s string) bool {
	s = normKey(s)
	if s == "" {
		return true
	}
	return s == "unknown" || s == "未知" || s == "va" || s == "various" || s == "variousartists" || s == "未知歌手"
}

func normalizeArtist(s string) string {
	s = strings.TrimSpace(s)
	if isUnknown(s) {
		return ""
	}
	return s
}

var titleOuterBracketPairs = map[rune]rune{
	'（': '）',
	'(': ')',
	'【': '】',
	'[': ']',
	'《': '》',
	'〈': '〉',
	'<': '>',
}

// stripWrappedTitleBrackets strips an outer bracket pair only when it wraps
// the whole title (《平凡之路》→平凡之路). Internal or unbalanced brackets such
// as 歌名（Live） or 我热恋的故乡（我的故乡并不美） stay intact so titles never lose
// their closing bracket and end up with "half a parenthesis".
func stripWrappedTitleBrackets(t string) string {
	for {
		t = strings.TrimSpace(t)
		rs := []rune(t)
		if len(rs) < 2 {
			return t
		}
		open := rs[0]
		closer, ok := titleOuterBracketPairs[open]
		if !ok || rs[len(rs)-1] != closer {
			return t
		}
		depth := 0
		closesAt := -1
		for i, r := range rs {
			if r == open {
				depth++
			} else if r == closer {
				depth--
				if depth == 0 {
					closesAt = i
					break
				}
			}
		}
		if closesAt != len(rs)-1 {
			return t
		}
		t = string(rs[1 : len(rs)-1])
	}
}

func normTitle(t string) string {
	t = normDisplay(t)
	t = strings.Trim(t, " -–—_")
	t = stripWrappedTitleBrackets(t)
	t = strings.Trim(t, " -–—_")
	t = reReplace(`^\s*[-–—:]+\s*`, t, "")
	return strings.TrimSpace(t)
}

func guessNameFromFile(p string, existing Tag, out *Tag) {
	base := path.Base(p)
	extIdx := strings.LastIndex(base, ".")
	if extIdx > 0 {
		base = base[:extIdx]
	}
	out.Title = normTitle(base)
	out.Artist = ""
	for _, sep := range []string{" - ", " – ", " — ", " - ", " _ ", " _ ", " _ "} {
		pos := strings.Index(base, sep)
		if pos >= 0 {
			a := normTitle(base[:pos])
			t := normTitle(base[pos+len(sep):])
			if !isUnknown(a) && (len(a) <= 80 || len(a) > len(t)) {
				out.Artist = a
				out.Title = t
			} else if !isUnknown(t) {
				out.Artist = t
				out.Title = a
			}
			return
		}
	}
	pos := strings.Index(base, "-")
	if pos > 0 {
		a := normTitle(base[:pos])
		t := normTitle(base[pos+1:])
		if !isUnknown(a) {
			out.Artist = a
			out.Title = t
		}
	}
	if out.Title == "" {
		out.Title = existing.Title
	}
	if out.Artist == "" {
		out.Artist = existing.Artist
	}
}

func similarity(a, b string) float64 {
	a = normKey(a)
	b = normKey(b)
	if a == "" && b == "" {
		return 1
	}
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	common := 0
	for i := 0; i < len(a); i++ {
		if strings.Index(b, string(a[i:i+1])) >= 0 {
			common++
		}
	}
	denom := maxInt(len(a), len(b))
	s := float64(common) / float64(maxInt(1, denom))
	if strings.Index(a, b) >= 0 || strings.Index(b, a) >= 0 {
		s = maxFloat(s, 0.78)
	}
	return s
}

func overlapArtist(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	partsA := strings.Split(normDisplay(a), " ")
	partsB := strings.Split(normDisplay(b), " ")
	hit := 0
	for _, pa := range partsA {
		pa = normKey(pa)
		if pa == "" {
			continue
		}
		for _, pb := range partsB {
			pb = normKey(pb)
			if pa == pb || (len(pb) >= 2 && strings.Index(pa, pb) >= 0) || (len(pa) >= 2 && strings.Index(pb, pa) >= 0) {
				hit++
				break
			}
		}
	}
	if len(partsA) == 0 {
		return 0
	}
	return float64(hit) / float64(len(partsA))
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func isASCII(s string) bool {
	for _, c := range s {
		if c > 127 {
			return false
		}
	}
	return true
}

func decodeUTF16(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		return decodeUTF16LE(b[2:])
	}
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		return decodeUTF16BE(b[2:])
	}
	return string(b)
}

func decodeUTF16LE(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		cp := uint16(b[i]) | (uint16(b[i+1]) << 8)
		if cp == 0 {
			continue
		}
		u = append(u, cp)
	}
	return string(utf16.Decode(u))
}

func decodeUTF16BE(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		cp := (uint16(b[i]) << 8) | uint16(b[i+1])
		if cp == 0 {
			continue
		}
		u = append(u, cp)
	}
	return string(utf16.Decode(u))
}

func encodeID3Text(s string) ([]byte, byte) {
	if isASCII(s) {
		return []byte(s), byte(0)
	}
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, 2+len(u)*2)
	out = append(out, 0xFE, 0xFF)
	for _, c := range u {
		out = append(out, byte(c>>8), byte(c))
	}
	return out, byte(1)
}

func safeName(s string) string {
	s = reReplace(`[^a-zA-Z0-9_.-]+`, strings.TrimSpace(s), "_")
	if s == "" {
		return "cover"
	}
	return s
}

func writeTempRename(pathTo string, data []byte) error {
	dir := path.Dir(pathTo)
	tmp := path.Join(dir, ".musicassistant_"+safeName(path.Base(pathTo))+".tmp")
	err := os.WriteFile(tmp, data, 0666)
	if err != nil {
		return err
	}
	err = os.Rename(tmp, pathTo)
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var yearRe = regexp.MustCompile(`([12][0-9]{3})`)

func parseYear(s string) string {
	m := yearRe.FindStringSubmatch(s)
	if len(m) > 1 && len(m[1]) == 4 {
		return m[1]
	}
	return ""
}

var reCache sync.Map

func reReplace(pattern, src, repl string) string {
	if v, ok := reCache.Load(pattern); ok {
		return string(v.(*regexp.Regexp).ReplaceAll([]byte(src), []byte(repl)))
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return src
	}
	v, _ := reCache.LoadOrStore(pattern, compiled)
	return string(v.(*regexp.Regexp).ReplaceAll([]byte(src), []byte(repl)))
}
